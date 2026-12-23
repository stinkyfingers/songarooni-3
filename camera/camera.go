// Package camera supervises the subprocess(es) behind the live camera
// feed(s): a single mediamtx (the streaming server), configured with one
// path per configured camera, and one ffmpeg (a USB webcam publisher) per
// camera that needs software-encoding rather than pulling an already-
// encoded RTSP source directly. All of this is optional, best-effort, and
// never fatal to the rest of the show — see Run's doc comment.
package camera

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"songarooni/config"
)

// retryDelay is how long a supervised loop waits after a subprocess exits
// before trying to start it again. Unlike show/kiosk.go's kiosk-browser
// supervision, there is no give-up threshold here: a webcam can be
// reconnected, or mediamtx/ffmpeg installed, at any moment, and the show
// must never stall waiting on video hardware.
const retryDelay = 3 * time.Second

// shutdownGrace mirrors show/kiosk.go's kioskShutdownGrace: how long a
// subprocess gets to exit on its own after SIGTERM before being killed.
const shutdownGrace = 3 * time.Second

// Camera supervises one mediamtx process (serving every configured
// camera's own path) and one ffmpeg process per USB-sourced camera.
type Camera struct {
	cameras []config.CameraConfig
}

// New prepares a Camera for cameras. An empty list disables the live
// camera feature entirely: Run starts nothing. See config.CameraConfig
// for each entry's fields.
func New(cameras []config.CameraConfig) *Camera {
	return &Camera{cameras: cameras}
}

// Run launches mediamtx (once, configured with every camera's own path)
// and, one per USB-webcam camera, ffmpeg — all as independent supervised
// loops that return immediately; each keeps restarting its own process
// until ctx is done, regardless of what the others are doing. Any error
// returned here should be logged by the caller and otherwise ignored —
// unlike show/control_panel/kiosk, a camera failure must never be fatal
// to the main application.
func (c *Camera) Run(ctx context.Context) (func(context.Context) error, error) {
	if len(c.cameras) == 0 {
		return func(context.Context) error { return nil }, nil
	}

	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup

	mediamtxEnv := baseMediamtxEnv()
	for _, cam := range c.cameras {
		if cam.Device == "" && cam.RTSPURL == "" {
			log.Printf("camera: %q has neither device nor rtsp_url set; skipping", cam.Name)
			continue
		}
		if cam.Device != "" && cam.RTSPURL != "" {
			log.Printf("camera: %q has both device and rtsp_url set; rtsp_url takes precedence", cam.Name)
		}

		pathEnvName := strings.ToUpper(cam.Name)
		if cam.RTSPURL != "" {
			mediamtxEnv = append(mediamtxEnv, fmt.Sprintf("MTX_PATHS_%s_SOURCE=%s", pathEnvName, cam.RTSPURL))
			continue
		}

		mediamtxEnv = append(mediamtxEnv, fmt.Sprintf("MTX_PATHS_%s_SOURCE=publisher", pathEnvName))
		ffmpegCmd, err := resolveFFmpegCommand(cam.Device, cam.Name)
		if err != nil {
			cancel()
			return func(context.Context) error { return nil }, err
		}
		wg.Go(func() {
			supervise(ctx, "ffmpeg:"+cam.Name, ffmpegCmd, nil)
		})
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

// resolveFFmpegCommand builds the platform-specific ffmpeg invocation that
// publishes device to mediamtx's "<name>" RTSP path. Plain runtime.GOOS
// branching, same as show/kiosk.go's darwin/linux command split — this is
// just string/exec construction, not a syscall API, so no build tags are
// needed.
func resolveFFmpegCommand(device, name string) ([]string, error) {
	switch runtime.GOOS {
	case "darwin":
		return darwinFFmpegCommand(device, name), nil
	case "linux":
		return linuxFFmpegCommand(device, name), nil
	default:
		return nil, fmt.Errorf("camera: unsupported platform %s", runtime.GOOS)
	}
}

// ffmpegOutputArgs is the common tail of the ffmpeg command, independent of
// how the platform captures the device: no audio, H.264 encoded as fast
// and low-latency as possible (this is a live venue feed, not a recording),
// published over RTSP/TCP to this camera's own path on the local mediamtx
// instance.
func ffmpegOutputArgs(name string) []string {
	return []string{
		"-an",
		"-c:v", "libx264",
		"-preset", "ultrafast",
		"-tune", "zerolatency",
		"-pix_fmt", "yuv420p",
		"-f", "rtsp",
		"-rtsp_transport", "tcp",
		"rtsp://127.0.0.1:8554/" + name,
	}
}

// darwinFFmpegCommand captures from an AVFoundation device (device is its
// numeric index, e.g. "0") — for Mac dev-testing only. AVFoundation's
// default framerate negotiation (29.97fps) isn't supported by every
// webcam — some only offer discrete 15/30fps modes — so an explicit,
// widely-supported framerate/size is requested rather than left to
// autodetect, which otherwise fails outright with "Selected framerate is
// not supported by the device."
func darwinFFmpegCommand(device, name string) []string {
	args := []string{
		"ffmpeg", "-f", "avfoundation",
		"-framerate", "30", "-video_size", "1280x720",
		"-i", device,
	}
	return append(args, ffmpegOutputArgs(name)...)
}

// linuxFFmpegCommand captures from a v4l2 device path (e.g. /dev/video0) —
// the Pi's actual deployment target.
func linuxFFmpegCommand(device, name string) []string {
	args := []string{"ffmpeg", "-f", "v4l2", "-i", device}
	return append(args, ffmpegOutputArgs(name)...)
}
