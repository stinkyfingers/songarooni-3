package show

import (
	"context"
	"log"
	"strings"
	"time"

	"songarooni/data"
)

type Display interface {
	Show(id int)
}

// crossfadePadding is added to every slide's dwell time, matching the
// client's own crossfade transition length — without it the next slide
// would start loading/revealing before the current one finishes fading
// out.
const crossfadePadding = 1 * time.Second

const videoFadePadding = 3 * time.Second

// maxRevealWait caps how long displayData waits for the browser's
// POST /advance before giving up and moving on anyway.
const maxRevealWait = 10 * time.Second

// liveVideoPathPrefix prefixes the sentinel FeatureItem.Path for every
// live camera feed — data.Feature's "live_video" category builds one
// "live_video:<camera-name>" item per configured camera (see
// data/data.go's GetFeatureItems), and show/web/app.js's own
// LIVE_VIDEO_PATH_PREFIX parses the same convention. Kept in sync across
// both by convention.
const liveVideoPathPrefix = "live_video:"

// Show implements state.Display: it looks up id's already-resolved slide
// deck (see LoadJSON/GetFeatureItems) and starts cycling it, pushing each
// slide's URL to every connected SSE client.
func (s *Slideshow) Show(id int) {
	feature, err := s.data.GetFeature(id)
	if err != nil || feature == nil {
		log.Printf("display: error resolving slides for song id %d", id)
		return
	}

	s.showMu.Lock()
	if s.cancelShow != nil {
		s.cancelShow()
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.cancelShow = cancel
	s.showMu.Unlock()

	go s.cycle(ctx, *feature)
	go func() {
		select {
		case s.featureChan <- *feature:
		case <-ctx.Done():
			return
		}
	}()
}

// cycle pushes deck's slides to featureItemChan one at a time, holding each on
// screen for its own dwell duration (see dwell) before moving to the next,
// until ctx is done.
func (s *Slideshow) cycle(ctx context.Context, feature data.Feature) {
	if len(feature.FeatureItems) == 0 {
		return
	}
	i := 0
	advanceIndex := func() {
		i = (i + 1) % len(feature.FeatureItems)
	}

	for {
		featureItemData := feature.FeatureItems[i]
		if !s.displayData(ctx, featureItemData) {
			return // ctx was canceled (or the path was unjoinable) — stop the goroutine, same as the old inline return did
		}
		for j, category := range s.data.Features {
			if category.Category == "" || category.Category == feature.Category {
				continue
			}

			categoryFrequency := s.data.GetCategoryFrequencyForFeature(feature.ID, category.Category)
			index := s.data.Features[j].GetFeatureItemIndex()

			if categoryFrequency > 0 && i%categoryFrequency == categoryFrequency-1 && len(category.FeatureItems) > index {
				if !s.displayData(ctx, category.FeatureItems[index]) {
					log.Println("error displaying category", category.Category)
					continue
				}
				s.data.Features[j].IncrementFeatureItemIndex()
			}
		}
		advanceIndex()
	}
}

// displayData pushes data featureItem's URL, waits for the browser to actually reveal
// it (POST /advance — see app.js's reveal() and its load-error path,
// which both call it), and only then dwells for data's own duration.
func (s *Slideshow) displayData(ctx context.Context, featureItem data.FeatureItem) bool {
	fadePadding := crossfadePadding
	if featureItem.IsVideo() {
		fadePadding = videoFadePadding
	}
	select {
	case s.featureItemChan <- featureItem:
	case <-ctx.Done():
		return false
	}

	// Discard any stale signal left over from a previous slide (e.g. a
	// late POST that arrived after we'd already given up waiting for it)
	// so it can't short-circuit this slide's own wait below.
	select {
	case <-s.advanceChan:
	default:
	}

	var cameraFailed <-chan struct{}
	if cameraName, ok := strings.CutPrefix(featureItem.Path, liveVideoPathPrefix); ok {
		cameraFailed = cameraNeverReady(ctx, cameraName)
	}

	select {
	case <-s.advanceChan:
	case <-cameraFailed:
		// Unlike the ctx.Done() cases below, this does NOT return false:
		// a dead camera should still count as its turn in the round-robin
		// (see data.Feature's "live_video" category) so the next camera
		// gets a chance next time, rather than this same dead one being
		// retried forever. Falling through still skips the dwell-wait
		// below (no point waiting out HoldDuration on nothing), but the
		// caller's normal success path — including
		// IncrementFeatureItemIndex — still runs.
		log.Printf("display: %s never became available on mediamtx; advancing early", featureItem.Path)
		return true
	case <-time.After(maxRevealWait):
		log.Printf("display: %s never acknowledged within %s; advancing anyway", featureItem.Path, maxRevealWait)
	case <-ctx.Done():
		return false
	}

	select {
	case <-time.After(featureItem.Length + fadePadding):
	case <-ctx.Done():
		return false
	}

	return true
}
