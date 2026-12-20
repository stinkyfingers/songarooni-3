// Package camera supervises the two subprocesses behind the live camera
// feed: mediamtx (the streaming server) and ffmpeg (the webcam publisher).
// Both are optional, best-effort, and never fatal to the rest of the show —
// see Run's doc comment.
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

// Camera supervises mediamtx and ffmpeg for one webcam.
type Camera struct {
	device string // ffmpeg's platform-specific -i value; "" disables the whole feature
}

// New prepares a Camera for device — the exact value to pass to ffmpeg's
// input flag (an AVFoundation index like "1" on macOS, a v4l2 path like
// /dev/video0 on the Pi). An empty device disables the camera feature
// entirely: Run starts nothing.
func New(device string) *Camera {
	return &Camera{device: device}
}

// Run launches mediamtx and ffmpeg as two independent supervised loops and
// returns immediately; each keeps restarting its own process until ctx is
// done, regardless of what the other is doing. Any error returned here
// (missing device config aside, which is not an error) should be logged by
// the caller and otherwise ignored — unlike show/control_panel/kiosk, a
// camera failure must never be fatal to the main application.
func (c *Camera) Run(ctx context.Context) (func(context.Context) error, error) {
	if c.device == "" {
		return func(context.Context) error { return nil }, nil
	}

	ffmpegCmd, err := resolveFFmpegCommand(c.device)
	if err != nil {
		return func(context.Context) error { return nil }, err
	}

	ctx, cancel := context.WithCancel(ctx)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		supervise(ctx, "mediamtx", []string{"mediamtx"}, mediamtxEnv())
	}()
	go func() {
		defer wg.Done()
		supervise(ctx, "ffmpeg", ffmpegCmd, nil)
	}()

	shutdown := func(context.Context) error {
		cancel()
		wg.Wait()
		return nil
	}
	return shutdown, nil
}

// mediamtxEnv configures mediamtx entirely through its MTX_* environment
// variables (one per YAML key) rather than a generated/embedded config
// file — the only setting that actually needs overriding is allowing
// ffmpeg to publish to the "cam" path at all; everything else keeps
// mediamtx's own defaults (RTSP :8554, WebRTC :8889).
func mediamtxEnv() []string {
	return append(os.Environ(), "MTX_PATHS_CAM_SOURCE=publisher")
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
