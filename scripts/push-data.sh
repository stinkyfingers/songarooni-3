#!/bin/sh

REMOTE="${HOST:-admin@songarooni.local}"

# video
VIDEO_SRC="${HOME}/Desktop/gemini_*"
VIDEO_DEST="${REMOTE}:/home/admin/songarooni/songarooni_images/$1"
VIDEO_LOCAL_DEST="${LOCAL_DIR:-data_directory/$1}"

# images
IMG_SRC="${HOME}/Desktop/Gemini_*"
IMG_DEST="${REMOTE}:/home/admin/songarooni/songarooni_images/$1"
IMG_LOCAL_DEST="${LOCAL_DIR:-data_directory/$1}"

if [[ -z "$1" ]]; then
    echo "Missing video folder arg - skipping videos"
else
    # Check whether matching files exist
    for f in $VIDEO_SRC; do
        [[ -f "$f" ]] || continue
        scp "$f" "$VIDEO_DEST"
        scp "$f" "$VIDEO_LOCAL_DEST"
    done

    # images
    for f in $IMG_SRC; do
        [[ -f "$f" ]] || continue
        scp "$f" "$IMG_DEST"
        scp "$f" "$IMG_LOCAL_DEST"
    done

fi