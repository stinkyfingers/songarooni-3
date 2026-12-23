package show

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"time"

	"songarooni/data"
)

//go:embed web/bkgd.jpg
var embeddedBkgd []byte

//go:embed web/ChadTV.png
var embeddedChadTV []byte

// cameraProxyTarget is mediamtx's own default WebRTC port. Proxying /cam/
// through the show server (rather than having the page's iframe hit this
// port directly) keeps every URL on the slideshow page same-origin and
// root-relative, and means a camera that's down/not installed just yields
// a 502 here — already handled by app.js's generic iframe onerror path,
// with no camera-specific code needed in the slideshow itself.
var cameraProxyTarget = &url.URL{Scheme: "http", Host: "localhost:8889"}

// mediamtxAPIAddr is mediamtx's own status API (enabled via MTX_API=yes —
// see camera/camera.go's mediamtxEnv), used by mediamtxPathReady to ask
// mediamtx directly whether the camera is actually live, rather than
// guessing from the browser side.
const mediamtxAPIAddr = "http://localhost:9997"

// mediamtxReadyCheckTimeout bounds each individual readiness poll so a
// slow/hung API call can't itself stall cameraNeverReady's own 5s grace
// window.
const mediamtxReadyCheckTimeout = 2 * time.Second

// mediamtxPathReady asks mediamtx's own status API whether pathName
// currently has a live source. ok is false for any network/decode error —
// callers should treat that as "couldn't tell," not as a confirmed
// failure; see cameraNeverReady.
func mediamtxPathReady(ctx context.Context, pathName string) (ready bool, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, mediamtxReadyCheckTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mediamtxAPIAddr+"/v3/paths/get/"+pathName, nil)
	if err != nil {
		return false, false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, false
	}

	var body struct {
		Ready bool `json:"ready"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return false, false
	}
	return body.Ready, true
}

// cameraNeverReadyGrace is how long cameraNeverReady waits — confirming
// mediamtx never reports the camera ready — before giving up on a
// live_video item early. Comfortably under the ~1-3s real-world WebRTC
// negotiation time seen when a camera does work, and well under
// maxRevealWait (10s), the existing backstop this supplements rather than
// replaces.
const cameraNeverReadyGrace = 3 * time.Second
const cameraReadyPollInterval = 500 * time.Millisecond

// cameraNeverReady polls mediamtx's readiness (for the pathName camera)
// every cameraReadyPollInterval and sends once on the returned channel
// only if that camera is never confirmed ready within
// cameraNeverReadyGrace — including the case where mediamtx's API can't
// be reached at all (e.g. the camera feature isn't configured, or
// mediamtx is mid-restart), since there's equally no point waiting out
// the full maxRevealWait in either case. If the camera does become
// ready, the goroutine simply returns without signaling anything,
// leaving the existing browser-driven /advance path to take it from
// there exactly as it does today. The channel is buffered so this send
// never blocks/leaks even if displayData has already moved on via
// another select case.
func cameraNeverReady(ctx context.Context, pathName string) <-chan struct{} {
	out := make(chan struct{}, 1)
	go func() {
		deadline := time.Now().Add(cameraNeverReadyGrace)
		for {
			if ready, ok := mediamtxPathReady(ctx, pathName); ok && ready {
				return
			}
			if time.Now().After(deadline) {
				out <- struct{}{}
				return
			}
			select {
			case <-time.After(cameraReadyPollInterval):
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

// Slideshow serves the kiosk page over HTTP.
type Slideshow struct {
	showPort  int
	parentDir string // config's SlideDir
	data      *data.Data

	defaultLength    time.Duration
	controlPanelPort int
	cameraNames      []string // see Run's extra per-camera route registration
	featureItemChan  chan data.FeatureItem
	featureChan      chan data.Feature

	// advanceChan carries one signal per POST /advance — the browser's way
	// of telling displayData it actually revealed the current slide, so
	// the real dwell timer can start from when it was genuinely shown
	// rather than from whenever it was pushed. Buffered so a POST never
	// blocks waiting for displayData to be ready to receive it.
	advanceChan chan struct{}

	showMu     sync.Mutex
	ctx        context.Context    // set by Run; Show's cycling goroutines exit when this is done
	cancelShow context.CancelFunc // cancels whichever deck Show previously started cycling, if any
}

// New prepares a Slideshow listening on addr. apiPort is the main server's
// listen port (parsed from config.yaml's addr) — the kiosk browser always
// reaches the main server at the same hostname it reaches this one at,
// just a different port, so only the port number needs to travel to the
// page, not a full URL.
func New(showPort int, parentDir string, featureData *data.Data, defaultLength time.Duration, controlPanelPort int, cameraNames []string) *Slideshow {
	return &Slideshow{
		showPort:         showPort,
		parentDir:        parentDir,
		data:             featureData,
		defaultLength:    defaultLength,
		controlPanelPort: controlPanelPort,
		cameraNames:      cameraNames,
		featureItemChan:  make(chan data.FeatureItem),
		featureChan:      make(chan data.Feature),
		advanceChan:      make(chan struct{}, 1),
		ctx:              context.Background(), // overwritten by Run; keeps Show safe to call even earlier
	}
}

// Run serves the kiosk page and its assets until ctx is done.
func (s *Slideshow) Run(ctx context.Context) (func(context.Context) error, error) {
	s.showMu.Lock()
	s.ctx = ctx
	s.showMu.Unlock()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /bkgd.jpg", s.handleBkgd)
	mux.HandleFunc("GET /ChadTV.png", s.handleChadTV)
	mux.HandleFunc("GET /images/", s.handleImages)
	mux.HandleFunc("GET /featureItem", s.sseFeatureItemHandler)
	mux.HandleFunc("GET /feature", s.sseFeatureHandler)
	mux.HandleFunc("POST /advance", s.handleAdvance)
	// mediamtx's WebRTC (WHEP) page needs more than GET here — it POSTs its
	// SDP offer to /cam/<name>/whep and may PATCH/DELETE for ICE
	// trickle/session teardown — so each method it uses gets its own
	// explicit pattern. (A single method-less "/cam/" pattern is overided
	// by "/".
	methods := []string{"GET", "POST", "PATCH", "DELETE", "OPTIONS"}
	for _, method := range methods {
		mux.Handle(method+" /cam/", s.LiveCameraHandler())
	}
	// mediamtx's own WHEP session Location header is root-relative to
	// mediamtx's own path name (e.g. "/bob/whep/<id>"), not our "/cam/"
	// URL namespace — mediamtx has no idea we prefix things that way. The
	// browser's WHEP client follows that header directly, so every
	// configured camera's bare name (no "/cam" prefix) needs its own
	// route too, proxying straight through with no rewrite (see
	// LiveCameraHandler's Rewrite: it only strips "/cam" when present).
	// This is why a single camera literally named "cam" never showed this
	// bug — its bare name and its "/cam/" URL prefix were the same string.
	for _, name := range s.cameraNames {
		for _, method := range methods {
			mux.Handle(method+" /"+name+"/", s.LiveCameraHandler())
		}
	}
	mux.Handle("GET /", http.FileServerFS(webAssets)) // index.html, app.js, styles.css

	server := &http.Server{Addr: fmt.Sprintf(":%d", s.showPort), Handler: mux}
	shutdown := server.Shutdown
	go func() {
		err := server.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Println("error starting show server", err)
		}
	}()
	return shutdown, nil
}

// LiveCameraHandler returns a reverse proxy to mediamtx's WebRTC port, which
// is where the kiosk page's iframe connects to get the live camera feed. The
// proxy keeps the kiosk page same-origin and root-relative, and means a
// camera that's down/not installed just yields a 502 here — already handled
// by app.js's generic iframe onerror path, with no camera-specific code
// needed in the slideshow itself.
//
// Our own URL namespace groups every camera under "/cam/" (e.g.
// "/cam/front/whep"), but mediamtx's own namespace is flat, one path per
// camera name with no shared prefix (e.g. "/front/whep") — so the "/cam"
// prefix is stripped before forwarding. With a single camera literally
// named "cam" this would be a no-op (our prefix happens to equal
// mediamtx's path name), which is why no rewrite was needed before
// multiple cameras existed.
func (s *Slideshow) LiveCameraHandler() http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(cameraProxyTarget)
			r.Out.URL.Path = strings.TrimPrefix(r.In.URL.Path, "/cam")
			r.Out.Host = r.In.Host
		},
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Printf("error proxying camera request %s %s: %v", r.Method, r.URL.Path, err)
		http.Error(w, "camera unavailable", http.StatusBadGateway)
	}
	return proxy
}

// handleAdvance is the browser's "I actually revealed the current slide"
// signal (called from app.js's reveal() and its load-error path alike —
// either way, displayData should stop waiting). Non-blocking send: if a
// signal is already pending (a duplicate POST, or one that arrived after
// displayData gave up on it), this is a no-op rather than piling up a
// second one that would wrongly short-circuit a later slide's own wait.
func (s *Slideshow) handleAdvance(w http.ResponseWriter, r *http.Request) {
	select {
	case s.advanceChan <- struct{}{}:
	default:
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Slideshow) sseFeatureItemHandler(w http.ResponseWriter, r *http.Request) {
	// Set required SSE headers
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	// Ensure the ResponseWriter supports flushing
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
		return
	}

	for {
		select {
		case msg := <-s.featureItemChan:
			j, err := json.Marshal(msg)
			if err != nil {
				log.Printf("error marshaling data")
				continue
			}
			w.Write([]byte("event: data\ndata:" + string(j) + "\n\n"))
			flusher.Flush()
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		}
	}
}

func (s *Slideshow) sseFeatureHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
		return
	}

	for {
		select {
		case msg := <-s.featureChan:
			j, err := json.Marshal(msg)
			if err != nil {
				log.Printf("error marshaling data")
				continue
			}
			w.Write([]byte("event: data\ndata:" + string(j) + "\n\n"))
			flusher.Flush()
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		}
	}
}

func (s *Slideshow) handleImages(w http.ResponseWriter, r *http.Request) {
	http.StripPrefix("/images/", http.FileServer(http.Dir(s.parentDir))).ServeHTTP(w, r)
}

func (s *Slideshow) handleBkgd(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/jpeg")
	_, _ = w.Write(embeddedBkgd)
}

func (s *Slideshow) handleChadTV(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(embeddedChadTV)
}
