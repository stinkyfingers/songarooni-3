# Songarooni

An offline app for running a media show, controlled by phone and m-Vave Chocolate foot controller.

## Running & Deploying

```
make build      # native build, for Mac development
make build-pi   # cross-compile for the Pi (aarch64, no CGO/Docker needed)
make test
```

Deploy the whole app bundle (binary, songs, every `scripts/` file `start.sh` depends on, and `config.prod.yaml` — renamed to `config.yaml` on the Pi) in one shot:

```
make deploy HOST=admin@<host>   # defaults to admin@songarooni.local if omitted
```

`config.prod.yaml` is gitignored and machine-local — it holds this Pi's actual hardware settings (its USB slide directory, real audio device, etc.), separate from the plain `config.yaml` in this repo, which is a Mac-side dev/test config and must never be deployed. Slide images themselves aren't part of this — they're copied onto the Pi by hand over USB.

Then on the Pi itself:

```
./start.sh        # or scripts/run.sh — started by hand, no systemd (see plans/initial-plan.md Phase 6)
```

## Need to kill Chromium after a crash
- `pkill -f 'songarooni/kiosk-browser-profile'`

## Setting up a new Pi (full checklist)

Everything needed to go from a blank SD card to a working show Pi, in order. Steps that already have their own detailed section below are linked rather than repeated — treat this as the table of contents for a from-scratch setup, not a replacement for them.

1. **Flash the SD card with Raspberry Pi Imager**, using its Advanced Options (gear icon, or Ctrl+Shift+X) to preconfigure everything before first boot:
   - **Hostname**: `songarooni` (so it comes up as `songarooni.local` immediately — see "Setting the Pi's hostname" below if you ever need to change it after the fact).
   - **Username**: `admin` — matches the Makefile's default `HOST ?= admin@songarooni.local` and every command below; using a different username means overriding `HOST` everywhere instead.
   - **Enable SSH**, authorizing your Mac's public key (`~/.ssh/id_ed25519.pub` or similar) directly in the imager if it offers that option — this skips needing password auth at all on first boot.

2. **Confirm SSH access, then add the `ssh songarooni` shortcut** on your Mac so you don't have to type `admin@songarooni.local` everywhere:
   ```bash
   ssh admin@songarooni.local   # confirm this works first (password prompt is fine if you didn't preload a key above)
   ```
   Add to `~/.ssh/config` on your Mac:
   ```
   Host songarooni
       User admin
       Hostname songarooni.local
   ```
   If step 1 didn't preload your key (so you're still typing a password), copy it over once so this, `make deploy`'s `rsync`, and everything else stop prompting:
   ```bash
   ssh-copy-id songarooni
   ```
   From here on, `ssh songarooni` and `make deploy HOST=songarooni` (or just `make deploy`, since `admin@songarooni.local` is already the default) both just work.

3. **Install base packages** the app needs that aren't on every Raspberry Pi OS image by default:
   ```bash
   sudo apt install alsa-utils chromium
   ```
   (`chromium-browser` on older Raspberry Pi OS versions — `make deploy` / `start.sh` will tell you if the name's wrong for this image; see "Venue display" below.)

4. **Set up the network** the phone and Pi will share at a show — see "Network setup" below for both options (dedicated router vs. the Pi as its own access point).

5. **Connect the foot pedal (USB)**. Plug it in, then confirm it enumerates and find its exact device name:
   ```bash
   cat /proc/bus/input/devices
   ```
   Look for the `N: Name=` line that isn't your mouse/keyboard — set `pedal_device_name` in `config.prod.yaml` (step 6) to match it (a substring is fine; the match is case-insensitive `contains`, not exact).

   Then put the Pi user in the `input` group, so `songarooni` can read `/dev/input/eventN` directly without running as root:
   ```bash
   sudo usermod -aG input "$(whoami)"
   ```
   Log out and back in (or reboot) for the group change to take effect.

6. **Write this Pi's `config.prod.yaml`** on your Mac (gitignored — never commit it) with its real hardware settings before the first deploy: `slide_dir` (wherever the slide images will live on this Pi — see step 8), `audio_device` (`aplay -l` on the Pi to find the right card/device string), `pedal_device_name` (from step 5), and `addr` if you're not using the default port. See `internal/config/config.go`'s `Config` struct for every available key and its default.

7. **Deploy and run**:
   ```bash
   make deploy HOST=songarooni
   ```
   Then on the Pi:
   ```bash
   ./start.sh
   ```

8. **Copy the slide images onto the Pi.** These are never part of `make deploy` — copy them by hand over USB (or now that SSH works, `rsync -av ./generated_band_photos/ songarooni:~/songarooni/media/` works just as well) to wherever `config.prod.yaml`'s `slide_dir` points.

9. **Work through the remaining one-time setup below**, each only needed once per new Pi, order doesn't matter: "One-time Pi setup: easy single-click start" and "One-time Pi setup: GPU memory for smooth video".

10. **Smoke-test the whole thing** before trusting it at a show: phone reaches the control panel, a song's slides display and crossfade, the click plays at the right tempo and volume, the pedal's Start/Next/Previous/Default all work, and the kiosk browser comes up fullscreen on its own.


## Setting the Pi's hostname (`songarooni.local`)

This is what actually makes `songarooni.local` resolve on the network — relevant any time you set up a new Pi, or need to repeat/change it.

1. **Set the system hostname**, if it isn't already what you want:
   ```bash
   hostname   # check the current one
   ```
   If it's not `songarooni` (or whatever name you want): `sudo raspi-config` → System Options → Hostname, then reboot for it to fully take effect.

2. **Make sure Avahi (mDNS) is installed and running** — this is what actually answers `<hostname>.local` lookups on the network; it's usually already present on Raspberry Pi OS Desktop images, but if not:
   ```bash
   sudo apt install avahi-daemon
   sudo systemctl enable --now avahi-daemon
   ```

That's it — no other configuration needed. The hostname becomes `<hostname>.local` automatically; there's no separate "domain" to set. See "Network setup" below for the fallback if mDNS doesn't resolve reliably on a given venue's network (some router firmwares block it).


## Set permanent USB mount point on PI

- Identify drive and filesystem:
  - `lsblk -f`
  - Example: `sda1 exfat GIGASTONE ABCD-1234`
  - Record the UUID and filesystem type.
- Create mount directory:
  - `sudo mkdir -p /mnt/gigastone`
- Edit fstab:
  - `sudo nano /etc/fstab`
  - Add line (replace UUID and filesystem type as appropriate):
    - `UUID=ABCD-1234 /mnt/gigastone exfat defaults,nofail,x-systemd.device-timeout=10,uid=1000,gid=1000,umask=0022 0 0`
- Reload systemd:
  - `sudo systemctl daemon-reload`
- Unmount existing automount, if applicable:
  - `sudo umount /media/admin/GIGASTONE`
  - (Use the actual existing mount point from `lsblk -f`.)
- Test new mount:
  - `sudo mount -a`
  - `findmnt /mnt/gigastone`
  - Confirm the drive is mounted at `/mnt/gigastone` with the expected filesystem.
- Test read/write access:
  - `touch /mnt/gigastone/test.txt`
  - `rm /mnt/gigastone/test.txt`
- Reboot and verify:
  - `sudo reboot`
  - `findmnt /mnt/gigastone`

**Notes:**
- Use `exfat` for exFAT drives, `vfat` for FAT32 drives, etc.
- If the drive is already mounted at `/mnt/gigastone`, unmount that path instead.
- If files are owned by root or the `admin` user cannot write, configure `uid`, `gid`, and `umask` mount options in fstab.
- `nofail` allows boot to continue if the USB drive is absent.
- The fixed mount point prevents automount naming changes from affecting application paths.

## One-time Pi setup: GPU memory for smooth video

This was an issue on a PI 2, but not so much on a PI 3.

The default GPU memory split (as little as 76M on some Raspberry Pi OS images) isn't enough for a video-heavy slideshow — Chromium will report `memory_throttled` on `chrome://gpu` and fall back to slower rendering paths, showing up as jerky video/transitions and occasional blank-white flashes.

1. **Check the current split**: `vcgencmd get_mem gpu`.
2. **Increase it** — add (or edit) this line in whichever of `/boot/firmware/config.txt` (current Raspberry Pi OS) or `/boot/config.txt` (older versions) your Pi actually boots from — check both with `grep -n gpu /boot/firmware/config.txt /boot/config.txt 2>/dev/null` first:
   ```ini
   gpu_mem=128
   ```
   Check total RAM first (`free -h`) before picking a number — 128 is a safe default on a 1GB Pi; 256 is fine on 2GB+. The exact directive name matters (`gpu_mem`, not `gpu`) and unknown keys are silently ignored, so a typo here produces no error at all, just no change.
3. **Reboot** — this is a boot-time allocation, not something that can change live. `vcgencmd get_mem gpu` only reflects what was actually set at the last boot.
4. **Confirm it took**: `vcgencmd get_mem gpu` should now show the new value, and `chrome://gpu` (reachable by temporarily setting `no_kiosk: true` in `config.yaml` for a normal, non-fullscreen window) should no longer show `memory_throttled`.

**If video is still jerky after that**, two further things worth checking:
- **Thermal throttling**: `vcgencmd measure_temp` and `vcgencmd get_throttled`. Decoding the latter: bit `0x4` means *currently* throttled, `0x2` means frequency *currently* capped — both low/0 is good; `0x20000`/`0x40000` etc. mean capping/throttling happened *at some point since boot*, historical only. Sustained video decode generates real heat; if temps are consistently near 80°C, a heatsink/fan is worth adding.
- **Video encoding**: an oversized or high-profile H.264 encode can silently fall back to slow software decoding even with hardware decode available. Re-encoding at a resolution matching the actual display, Baseline or Main profile, moderate bitrate, is usually the single biggest win for a Pi 3/4-class board.

## One-time Pi setup: live camera feed(s)

Optional: one or more live camera feeds shown alongside the slideshow,
each either a USB webcam or an RTSP IP camera (e.g. a TP-Link Tapo C113)
— mix and match freely. With more than one, they round-robin through the
show's "live_video" category one at a time, the same way other rotating
categories (e.g. candid photos) already cycle. Either way, songarooni
itself launches and supervises every subprocess involved the same way it
already supervises the kiosk browser, so there's nothing to add to
`start.sh` or systemd. If a subprocess is missing, crashes, or a camera is
unreachable, the rest of the slideshow is unaffected — that camera's turn
is just skipped quickly and the rotation moves on to the next one.

**Install ffmpeg and mediamtx first** (once per Pi, needed for either kind
of camera — a USB webcam needs both, an RTSP camera only needs mediamtx
but there's no harm installing ffmpeg too):
```bash
./scripts/install-camera-deps.sh
```
This pins a specific mediamtx version — check
[github.com/bluenviron/mediamtx/releases](https://github.com/bluenviron/mediamtx/releases)
and bump `MEDIAMTX_VERSION` in the script if you want a newer one.

**Config shape**: `config.prod.yaml` takes a `cameras:` list, one entry per
camera:
```yaml
cameras:
  - name: front
    device: /dev/video0                                   # USB webcam, OR:
  - name: stage
    rtsp_url: rtsp://user:pass@192.168.1.60:554/stream1   # RTSP IP camera
```
`name` must be a short alnum/underscore identifier (e.g. `front`, `stage`)
— it's used as both the camera's URL segment (`/cam/<name>/`) and its
mediamtx path name, so keep it simple. Each entry is `device` *or*
`rtsp_url`, never both (if somehow both are set, `rtsp_url` wins —
songarooni logs that this happened). Leaving `cameras:` empty/unset
disables the live camera feature entirely — no subprocesses are launched
at all.

### Adding a USB webcam

1. **Find its device path**:
   ```bash
   ls /dev/video*          # or: v4l2-ctl --list-devices
   ```
2. Add an entry under `cameras:` in `config.prod.yaml` with that `device`.
3. **Deploy and run** as usual (`make deploy` + `./start.sh`) — no extra
   steps.

### Adding an RTSP IP camera (e.g. TP-Link Tapo C113)

An IP camera does its own H.264 encoding onboard, so mediamtx pulls the
stream directly — no ffmpeg involved at all for that camera, which
matters on a Pi 3, where software-encoding a USB webcam's raw frames is
the main source of latency and CPU contention with the kiosk browser.

1. **Enable RTSP in the Tapo app**: Camera Settings → Advanced Settings →
   Camera Account. This creates a *local* RTSP username/password — separate
   from your TP-Link cloud login, and the one you actually use below.

2. **Give the camera a stable LAN IP** — a DHCP reservation on your router,
   or a static IP set in the Tapo app's network settings — so the RTSP URL
   below doesn't silently break when the camera's address changes.

3. **Test the stream directly** before wiring it into songarooni:
   ```bash
   ffplay "rtsp://<cam-user>:<cam-pass>@<camera-ip>:554/stream1"
   ```
   `stream1` is the full HD feed; `stream2` is lower-resolution/bitrate —
   worth trying on a Pi 3 over WiFi if `stream1` struggles.

4. Add an entry under `cameras:` in `config.prod.yaml` with that `rtsp_url`.
   This URL contains a password, so it must only ever go in
   `config.prod.yaml` (gitignored) — never the committed `config.yaml`.

5. **Deploy and run** as usual (`make deploy` + `./start.sh`) — no extra
   steps.

## Venue display: kiosk browser

`songarooni` serves a kiosk-mode slideshow page on its own port (`browser_slideshow_addr`, default `:8888`) and launches a fullscreen kiosk browser window pointed at it, auto-detecting a Chromium-family browser on `PATH` (`chromium-browser`, `chromium`, `google-chrome`, in that order — covers both older and current Raspberry Pi OS versions, which renamed the binary across releases). Set `browser_command` in `config.yaml` to override the auto-detected command entirely (a full command + args list; `{{url}}` is replaced with the slideshow page's URL) if you need something else. See `internal/slideshow` and `plans/browser-slideshow-plan.md` (which also covers an earlier `feh`-based display, since removed in favor of this).

No extra one-time Pi setup is strictly required beyond having a Chromium-family browser installed (Raspberry Pi OS ships one by default) — but if `make deploy` ever logs `no kiosk-capable browser found on PATH`, install one (`sudo apt install chromium` on current Raspberry Pi OS) or set `browser_command` explicitly.