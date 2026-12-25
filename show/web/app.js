(function () {
  "use strict";

  var layers = [document.getElementById("a"), document.getElementById("b")];
  var activeLayer = 0;
  var videoSuffixes = [".mp4"];
  var overlay = document.getElementById("overlay");
  // One or more cameras round-robin through this sentinel path, as
  // "live_video:<camera-name>" (see data/data.go's GetFeatureItems and
  // show/display.go's liveVideoPathPrefix, which both parse the same
  // convention).
  var LIVE_VIDEO_PATH_PREFIX = "live_video:";
  // same-origin; the show server reverse-proxies /<name>/ straight through
  // to that camera's own path on mediamtx (see show/slideshow.go's
  // LiveCameraHandler — no shared URL prefix, since mediamtx's own WHEP
  // session Location header is root-relative to its own path name and
  // knows nothing about any prefix we might invent). controls=false drops
  // mediamtx's native play/pause/volume bar — see its reader.js page
  // source, which reads display options from these query params
  // (defaulting controls to true otherwise).
  function cameraUrl(name) {
    return "/" + name + "/?controls=false";
  }

  function isVideo(path) {
    return videoSuffixes.some(function (s) { return path.toLowerCase().endsWith(s); });
  }

  // Builds whichever element type this slide needs. All three share the
  // "slide" class, so the existing crossfade CSS (position/size/opacity
  // transition) applies identically to images, video, and the live camera
  // feed — no separate styling needed.
  function makeLayerElement(featureItemData) {
    var el;
    if (featureItemData.path.startsWith(LIVE_VIDEO_PATH_PREFIX)) {
      var cameraName = featureItemData.path.slice(LIVE_VIDEO_PATH_PREFIX.length);
      el = document.createElement("iframe");
      el.allow = "autoplay; fullscreen";
      el.src = cameraUrl(cameraName);
    } else if (isVideo(featureItemData.path)) {
      el = document.createElement("video");
      // No autoplay: on slow hardware (the Pi, not a desktop), decoding can
      // lag far enough behind that autoplay has already advanced playback
      // a second or more before our "loadeddata" handler even runs — the
      // video is then revealed mid-playback. Starting playback ourselves in
      // reveal() below, at the exact moment it's actually shown, fixes that.
      el.muted = true;
      el.playsInline = true; // avoid iOS/Safari forcing fullscreen takeover on autoplay
      el.preload = "auto"; // buffer eagerly rather than conservatively — reduces jerky playback on the Pi
      el.src = `/images/${featureItemData.path}`;
    } else {
      el = document.createElement("img");
      el.src = `/images/${featureItemData.path}`;
    }
    el.className = "slide";
    return el;
  }

  // Crossfades to featureItemData's slide. There's no local deck or timer
  // here — the server decides what to show and when by pushing one
  // FeatureItem per SSE message; this just renders whatever arrives.
  function showSlide(featureItemData) {
    var nextLayer = 1 - activeLayer;
    var oldEl = layers[nextLayer];
    var newEl = makeLayerElement(featureItemData);

    var reveal = function () {
      // Force a reflow so the browser commits newEl's current (not yet
      // "visible") state as an actual painted frame before the next line
      // changes it. Without this, a load that resolves fast enough (an
      // already-cached image, a very short video) can have the insertion
      // and the class change coalesced into a single style recalculation —
      // no transition happens, it just snaps straight to the end state.
      void newEl.offsetWidth;
      // Pausing the outgoing element (if it's a video) here, rather than
      // leaving it to decode/play in the background until garbage
      // collected, frees up decode capacity right when it matters most —
      // the crossfade below briefly has two layers on screen at once,
      // and the Pi can barely keep up decoding even one video smoothly.
      if (layers[activeLayer].tagName === "VIDEO") {
        layers[activeLayer].pause();
      }
      layers[activeLayer].classList.remove("visible");
      newEl.classList.add("visible");
      activeLayer = nextLayer;
      notifyAdvance(); // tell the server this slide is actually showing, so its dwell timer starts now
      if (newEl.tagName === "VIDEO") {
        // Explicit start, not autoplay — see makeLayerElement's comment:
        // this guarantees playback visibly begins at frame 0 the moment
        // it's actually revealed, regardless of how long decoding took to
        // get here.
        newEl.currentTime = 0;
        newEl.play();
      }
    };
    // A missing file (404, bad codec, etc.) fires "error" instead of
    // "load"/"loadeddata". There's no local queue to skip ahead to — but
    // we still need to tell the server this slide is a lost cause so it
    // doesn't sit waiting the full maxRevealWait before moving on.
    var onLoadError = function () {
      console.error("Failed to load slide:", featureItemData.path);
      notifyAdvance();
    };
    // Images fire "load"; video elements don't — "loadeddata" is their
    // equivalent "ready to show a frame" event.
    if (newEl.tagName === "VIDEO") {
      newEl.addEventListener("loadeddata", reveal, { once: true });
      newEl.addEventListener("error", onLoadError, { once: true });
    } else if (newEl.tagName === "IFRAME") {
      // The iframe's own "load" only means mediamtx's page has parsed —
      // the WebRTC/WHEP handshake behind it still takes several more
      // seconds. Revealing on page-load alone would crossfade in
      // mediamtx's blank "connecting" box well before any actual video.
      // Since this is reverse-proxied same-origin (see cameraProxyTarget
      // in show/slideshow.go), we can reach into the frame and wait for
      // its own <video id="video"> to actually start playing instead —
      // so the previous slide just stays up a little longer.
      newEl.addEventListener("load", function () {
        var innerVideo;
        try {
          innerVideo = newEl.contentDocument && newEl.contentDocument.getElementById("video");
        } catch (e) {
          innerVideo = null;
        }
        if (innerVideo) {
          innerVideo.style.background = "url('/bkgd.jpg')";
          innerVideo.style.objectFit = "cover";
          innerVideo.addEventListener("playing", reveal, { once: true });
          innerVideo.addEventListener("error", onLoadError, { once: true });
        } else {
          reveal(); // unexpected player markup — reveal rather than hang; the server's own maxRevealWait is the final backstop either way
        }
      }, { once: true });
      newEl.onerror = onLoadError;
    } else {
      newEl.onload = reveal;
      newEl.onerror = onLoadError;
    }

    oldEl.parentNode.replaceChild(newEl, oldEl);
    layers[nextLayer] = newEl; // keep the array pointed at the real current DOM element
  }

  // Pushed by this server's own /featureItem route — each message's data is the
  // next slide's URL to show. No polling: the server alone decides what
  // plays and when, and the page just reacts. EventSource reconnects on
  // its own after a drop, so no manual retry handling is needed here.
  var featureItemEventSource = new EventSource("/featureItem");
  featureItemEventSource.onopen = function () {
    document.getElementById("error").textContent = "";
  };

  // Listen for the custom "data" event sent by Go (see sseHandler).
  featureItemEventSource.addEventListener("data", function (event) {
    const featureItemData = JSON.parse(event.data);
    showSlide(featureItemData);
    if (overlay.style.opacity === "1") {
      overlay.style.opacity = "0";
    }
  });

  featureItemEventSource.onerror = function () {
    document.getElementById("error").textContent = "Failed to connect to server";
  };

  var featureEventSource = new EventSource("/feature");
  featureEventSource.onopen = function () {
    document.getElementById("error").textContent = "";
  };

  featureEventSource.addEventListener("data", function (event) {
    if (!event.data) return;
    const featureData = JSON.parse(event.data);
    const text = featureData.title && featureData.artist ? `Now playing: ${featureData.title}` : '';
    overlay.innerHTML = text
    overlay.style.opacity = "1";
  });

  featureEventSource.onerror = function () {
    console.log("Feature SSE connection error; the browser will retry automatically");
    document.getElementById("error").textContent = "Failed to connect to server";
  };

  // Tells the server this slide is actually showing (or has definitively
  // failed to), so its dwell timer can start from real reveal time rather
  // than from whenever it pushed the URL — see displayData's doc comment.
  // Fire-and-forget: there's nothing useful to do with the response, and
  // a failed POST here just means the server falls back to its own
  // maxRevealWait timeout instead of hanging.
  function notifyAdvance() {
    fetch("/advance", { method: "POST" }).catch(function () {});
  }
})();