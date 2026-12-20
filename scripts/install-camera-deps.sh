#!/bin/bash
# One-time Pi setup for the live camera feed — see README.md's "One-time
# Pi setup: live camera feed" section. Not part of `make deploy`: this
# needs sudo and internet access, and only ever needs to run once per Pi.
set -euo pipefail

# Bump deliberately, not automatically — see README.md.
MEDIAMTX_VERSION="v1.22.1"
MEDIAMTX_ASSET="mediamtx_${MEDIAMTX_VERSION}_linux_arm64.tar.gz"
MEDIAMTX_URL="https://github.com/bluenviron/mediamtx/releases/download/${MEDIAMTX_VERSION}/${MEDIAMTX_ASSET}"

echo "Installing ffmpeg..."
sudo apt install -y ffmpeg

if command -v mediamtx >/dev/null 2>&1 && mediamtx --version 2>&1 | grep -qF "$MEDIAMTX_VERSION"; then
	echo "mediamtx $MEDIAMTX_VERSION already installed, skipping download."
else
	echo "Installing mediamtx $MEDIAMTX_VERSION..."
	tmpdir="$(mktemp -d)"
	trap 'rm -rf "$tmpdir"' EXIT
	curl -fsSL -o "$tmpdir/mediamtx.tar.gz" "$MEDIAMTX_URL"
	tar -xzf "$tmpdir/mediamtx.tar.gz" -C "$tmpdir" mediamtx
	sudo mv "$tmpdir/mediamtx" /usr/local/bin/mediamtx
	sudo chmod +x /usr/local/bin/mediamtx
fi

echo "Done. mediamtx: $(mediamtx --version 2>&1 | head -n1); ffmpeg: $(ffmpeg -version | head -n1)"
