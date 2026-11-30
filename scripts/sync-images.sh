#!/bin/sh
# Mirrors the Pi's real slide images into a local directory for dev/testing
# — generated_band_photos (config.yaml's slide_dir) is just a placeholder
# set for the Mac; this pulls the actual show photos down instead of
# needing to plug in the USB drive by hand (see README.md's "Copy the
# slide images onto the Pi" step, which this is the reverse of). Pull-only
# by default (remote -> local); set PUSH=1 to go the other way.
#
# Usage:
#   scripts/sync-images.sh                            # pull, all defaults below
#   HOST=admin@songarooni.local scripts/sync-images.sh
#   LOCAL_DIR=generated_band_photos REMOTE_DIR=/media/admin/GIGASTONE/songarooni_images scripts/sync-images.sh
#   PUSH=1 scripts/sync-images.sh                      # push local -> remote instead
#   DELETE=1 scripts/sync-images.sh                    # also remove files on the destination that are gone from the source
set -e
cd "$(dirname "$0")/.."

HOST="${HOST:-admin@songarooni.local}"
LOCAL_DIR="${LOCAL_DIR:-generated_band_photos}"

# Defaults to whatever config.prod.yaml's slide_dir is currently set to
# (the Pi's real, machine-specific USB path) — same sed-parsing approach
# scripts/start.sh already uses for addr, so this stays correct if that
# path ever changes without needing an edit here too. config.prod.yaml is
# gitignored (machine-local), so this falls back to today's actual value
# if it's missing — the `|| true` keeps a missing/unreadable file from
# tripping set -e above.
REMOTE_DIR="${REMOTE_DIR:-$(sed -nE 's/^[[:space:]]*slide_dir:[[:space:]]*"?([^"]+)"?.*/\1/p' config.prod.yaml 2>/dev/null || true)}"
REMOTE_DIR="${REMOTE_DIR:-/media/admin/GIGASTONE/songarooni_images}"

# --delete is opt-in, not the default: this mirrors a remote directory of
# real show photos, and silently deleting local-only files on a routine
# sync is a worse failure mode than an occasionally-stale local copy.
RSYNC_FLAGS="-av"
[ -n "$DELETE" ] && RSYNC_FLAGS="$RSYNC_FLAGS --delete"

mkdir -p "$LOCAL_DIR"

# Trailing slashes on both sides throughout: rsync copies a source
# directory's *contents* into the destination with one, or nests the
# whole directory inside it without one — these are written for the
# former (mirroring contents directly into $LOCAL_DIR), not the latter.
if [ -n "$PUSH" ]; then
	echo "Pushing $LOCAL_DIR/ -> $HOST:$REMOTE_DIR/"
	rsync $RSYNC_FLAGS "$LOCAL_DIR/" "$HOST:$REMOTE_DIR/"
else
	echo "Pulling $HOST:$REMOTE_DIR/ -> $LOCAL_DIR/"
	rsync $RSYNC_FLAGS "$HOST:$REMOTE_DIR/" "$LOCAL_DIR/"
fi
