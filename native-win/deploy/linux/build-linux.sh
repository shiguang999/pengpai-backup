#!/usr/bin/env sh
# Cross-compile the native.6 Go management backend for Linux without CGO.
# Usage: ./native-win/deploy/linux/build-linux.sh [output-path]
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/../../.." && pwd)
SRC_DIR="$REPO_ROOT/native-win/src"
OUTPUT=${1:-"$REPO_ROOT/native-win/dist-linux/pengpai-web-linux-amd64"}

if ! command -v "${GO_BIN:-go}" >/dev/null 2>&1; then
    echo "error: Go toolchain not found. Install Go >= 1.23 or set GO_BIN." >&2
    exit 1
fi

mkdir -p "$(dirname -- "$OUTPUT")"
cd "$SRC_DIR"
CGO_ENABLED=0 GOOS="${GOOS:-linux}" GOARCH="${GOARCH:-amd64}" \
    "${GO_BIN:-go}" build -trimpath -buildvcs=false -ldflags="-s -w" -o "$OUTPUT" .

echo "Built: $OUTPUT"
echo "Run:   PENGPAI_SMB=off \"$OUTPUT\" --data-dir ./pengpai-data --share-dir ./pengpai-data/share --listen 127.0.0.1:8080 --no-browser"
echo "Open:  http://127.0.0.1:8080/app/pengpai-yueqihe/"
