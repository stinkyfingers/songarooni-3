// Package camera supervises the subprocess(es) behind the live camera
// feed: mediamtx (the streaming server) always, and ffmpeg (the USB
// webcam publisher) only when there's no directly-pullable IP camera
// configured instead. Both are optional, best-effort, and never fatal to
// the rest of the show — see Run's doc comment.
package camera

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"time"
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

// Camera supervises mediamtx and (for the USB path only) ffmpeg for one
// camera. Exactly one of device or rtspURL should be set; if both are,
// rtspURL wins (see Run).
type Camera struct {
	device  string // ffmpeg's platform-specific -i value; "" if using rtspURL or disabled
	rtspURL string // a directly-pullable IP camera's RTSP URL (credentials included); "" if using device or disabled
}

// New prepares a Camera. device is the exact value to pass to ffmpeg's
// input flag (an AVFoundation index like "1" on macOS, a v4l2 path like
// /dev/video0 on the Pi) for a USB webcam that needs software-encoding.
// rtspURL is a full RTSP URL (e.g. rtsp://user:pass@192.168.1.50:554/stream1)
// for an IP camera that already encodes its own H.264 — mediamtx pulls it
// directly, with no ffmpeg involved at all. Leaving both empty disables
// the camera feature entirely: Run starts nothing.
func New(device, rtspURL string) *Camera {
	return &Camera{device: device, rtspURL: rtspURL}
}

// Run launches mediamtx (always, if either source is configured) and, only
// for the USB-webcam path, ffmpeg — as independent supervised loops that
// return immediately; each keeps restarting its own process until ctx is
// done, regardless of what the other is doing. Any error returned here
// (no source configured aside, which is not an error) should be logged by
// the caller and otherwise ignored — unlike show/control_panel/kiosk, a
// camera failure must never be fatal to the main application.
func (c *Camera) Run(ctx context.Context) (func(context.Context) error, error) {
	if c.device == "" && c.rtspURL == "" {
		return func(context.Context) error { return nil }, nil
	}
	if c.device != "" && c.rtspURL != "" {
		log.Println("camera: both camera_device and camera_rtsp_url are set; camera_rtsp_url takes precedence")
	}

	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup

	if c.rtspURL != "" {
		wg.Go(func() {
			supervise(ctx, "mediamtx", []string{"mediamtx"}, mediamtxEnv(c.rtspURL))
		})
	} else {
		ffmpegCmd, err := resolveFFmpegCommand(c.device)
		if err != nil {
			cancel()
			return func(context.Context) error { return nil }, err
		}
		wg.Add(2)
		go func() {
			defer wg.Done()
			supervise(ctx, "mediamtx", []string{"mediamtx"}, mediamtxEnv("publisher"))
		}()
		go func() {
			defer wg.Done()
			supervise(ctx, "ffmpeg", ffmpegCmd, nil)
		}()
	}

	shutdown := func(context.Context) error {
		cancel()
		wg.Wait()
		return nil
	}
	return shutdown, nil
}

// mediamtxEnv configures mediamtx entirely through its MTX_* environment
// variables (one per YAML key) rather than a generated/embedded config
// file. source is either "publisher" (ffmpeg pushes to it, USB-webcam
// path) or a full RTSP URL (mediamtx pulls directly, IP-camera path);
// everything else keeps mediamtx's own defaults (RTSP :8554, WebRTC
// :8889).
//
// logLevel is "warn" rather than mediamtx's own "info" default: mediamtx's
// stdout/stderr is piped straight into songarooni's shared log (see
// supervise below), and at "info" every single WebRTC viewer
// connect/disconnect gets logged — the kiosk page's own camera iframe
// auto-retries every ~2s whenever no stream is available, which floods
// the log with routine session churn. "warn" still surfaces real
// failures (e.g. the RTSP source being unreachable, logged at "error").
//
// MTX_API=yes turns on mediamtx's own status API (default :9997) — see
// show/slideshow.go's mediamtxPathReady, which polls it to detect a dead
// camera far faster and more reliably than guessing from the browser side.
func mediamtxEnv(source string) []string {
	return append(os.Environ(), "MTX_PATHS_CAM_SOURCE="+source, "MTX_LOGLEVEL=warn", "MTX_API=yes")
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
// publishes device to mediamtx's "cam" RTSP path. Plain runtime.GOOS
// branching, same as show/kiosk.go's darwin/linux command split — this is
// just string/exec construction, not a syscall API, so no build tags are
// needed.
func resolveFFmpegCommand(device string) ([]string, error) {
	switch runtime.GOOS {
	case "darwin":
		return darwinFFmpegCommand(device), nil
	case "linux":
		return linuxFFmpegCommand(device), nil
	default:
		return nil, fmt.Errorf("camera: unsupported platform %s", runtime.GOOS)
	}
}

// ffmpegOutputArgs is the common tail of the ffmpeg command, independent of
// how the platform captures the device: no audio, H.264 encoded as fast
// and low-latency as possible (this is a live venue feed, not a recording),
// published over RTSP/TCP to the local mediamtx instance.
var ffmpegOutputArgs = []string{
	"-an",
	"-c:v", "libx264",
	"-preset", "ultrafast",
	"-tune", "zerolatency",
	"-pix_fmt", "yuv420p",
	"-f", "rtsp",
	"-rtsp_transport", "tcp",
	"rtsp://127.0.0.1:8554/cam",
}

// darwinFFmpegCommand captures from an AVFoundation device (device is its
// numeric index, e.g. "0") — for Mac dev-testing only. AVFoundation's
// default framerate negotiation (29.97fps) isn't supported by every
// webcam — some only offer discrete 15/30fps modes — so an explicit,
// widely-supported framerate/size is requested rather than left to
// autodetect, which otherwise fails outright with "Selected framerate is
// not supported by the device."
func darwinFFmpegCommand(device string) []string {
	args := []string{
		"ffmpeg", "-f", "avfoundation",
		"-framerate", "30", "-video_size", "1280x720",
		"-i", device,
	}
	return append(args, ffmpegOutputArgs...)
}

// linuxFFmpegCommand captures from a v4l2 device path (e.g. /dev/video0) —
// the Pi's actual deployment target.
func linuxFFmpegCommand(device string) []string {
	args := []string{"ffmpeg", "-f", "v4l2", "-i", device}
	return append(args, ffmpegOutputArgs...)
}
