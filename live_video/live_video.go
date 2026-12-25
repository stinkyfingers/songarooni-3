// Package live_video supervises the subprocess(es) behind the live camera
// feed(s): a single mediamtx (the streaming server), configured with one
// path per configured camera, that needs software-encoding rather than pulling an already-
// encoded RTSP source directly. All of this is optional, best-effort, and
// never fatal to the rest of the show — see Run's doc comment.
package live_video

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"songarooni/config"
)

// retryDelay is how long a supervised loop waits after a subprocess exits
// before trying to start it again. Unlike show/kiosk.go's kiosk-browser
// supervision, there is no give-up threshold here: a webcam can be
// reconnected, or mediamtx installed, at any moment, and the show
// must never stall waiting on video hardware.
const retryDelay = 3 * time.Second

// shutdownGrace mirrors show/kiosk.go's kioskShutdownGrace: how long a
// subprocess gets to exit on its own after SIGTERM before being killed.
const shutdownGrace = 3 * time.Second

// LiveVideo supervises one mediamtx process (serving every configured
// camera's own path)
type LiveVideo struct {
	cameras []config.CameraConfig
}

// New prepares a LiveVideo for cameras. An empty list disables the live
// camera feature entirely: Run starts nothing. See config.CameraConfig
// for each entry's fields.
func New(cameras []config.CameraConfig) *LiveVideo {
	return &LiveVideo{cameras: cameras}
}

// Run launches mediamtx (once, configured with every camera's own path)
// as independent supervised loop that returns immediately.
// A camera failure must never be fatal to the main application.
func (c *LiveVideo) Run(ctx context.Context) (func(context.Context) error, error) {
	if len(c.cameras) == 0 {
		return func(context.Context) error { return nil }, nil
	}

	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup

	mediamtxEnv := baseMediamtxEnv()
	for _, cam := range c.cameras {
		if cam.RTSPURL == "" {
			log.Printf("camera: %q has no rtsp_url set; skipping", cam.Name)
			continue
		}
		pathEnvName := strings.ToUpper(cam.Name)
		mediamtxEnv = append(mediamtxEnv, fmt.Sprintf("MTX_PATHS_%s_SOURCE=%s", pathEnvName, cam.RTSPURL))
		// mediamtx's default ("automatic") negotiates UDP when the camera
		// offers it, which has no retransmission — any WiFi signal
		// weakness/interference on the path to that specific camera shows
		// up as dropped RTP packets and visible H.264 decode corruption
		// (frame tearing/artifacts). Forcing TCP trades a little latency
		// for reliable delivery, which matters far more for a venue
		// display than the latency cost.
		mediamtxEnv = append(mediamtxEnv, fmt.Sprintf("MTX_PATHS_%s_RTSPTRANSPORT=tcp", pathEnvName))
	}

	wg.Go(func() {
		supervise(ctx, "mediamtx", []string{"mediamtx"}, mediamtxEnv)
	})

	shutdown := func(context.Context) error {
		cancel()
		wg.Wait()
		return nil
	}
	return shutdown, nil
}

// baseMediamtxEnv is the env every mediamtx invocation shares, before any
// per-camera MTX_PATHS_<NAME>_SOURCE entries are appended.
//
// logLevel is "warn" rather than mediamtx's own "info" default: mediamtx's
// stdout/stderr is piped straight into songarooni's shared log (see
// supervise below), and at "info" every single WebRTC viewer
// connect/disconnect gets logged — the kiosk page's own camera iframe
// auto-retries every ~2s whenever no stream is available, which floods
// the log with routine session churn. "warn" still surfaces real
// failures (e.g. an RTSP source being unreachable, logged at "error").
//
// MTX_API=yes turns on mediamtx's own status API (default :9997) — see
// show/slideshow.go's mediamtxPathReady, which polls it to detect a dead
// camera far faster and more reliably than guessing from the browser side.
func baseMediamtxEnv() []string {
	return append(os.Environ(), "MTX_LOGLEVEL=warn", "MTX_API=yes")
}

// supervise runs name in an infinite restart loop: start it, wait for exit,
// log, sleep retryDelay, try again — until ctx is done. Mirrors
// show/kiosk.go's SIGTERM-then-grace-kill shutdown, but never gives up
// after repeated fast exits (see retryDelay's doc comment for why).
func supervise(ctx context.Context, name string, cmd []string, env []string) {
	for {
		if ctx.Err() != nil {
			return
		}

		execCmd := exec.CommandContext(ctx, cmd[0], cmd[1:]...)
		execCmd.Env = env
		execCmd.Stdout = log.Writer()
		execCmd.Stderr = log.Writer()
		execCmd.Cancel = func() error {
			return execCmd.Process.Signal(syscall.SIGTERM)
		}
		execCmd.WaitDelay = shutdownGrace

		runErr := execCmd.Run()
		if ctx.Err() != nil {
			return
		}

		log.Printf("camera: %s exited (%v); restarting in %s", name, runErr, retryDelay)
		select {
		case <-time.After(retryDelay):
		case <-ctx.Done():
			return
		}
	}
}
