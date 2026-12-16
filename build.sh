#!/usr/bin/env bash
set -euo pipefail

VERSION="${VERSION:-1.0.0}"
GO_BIN="${GO_BIN:-go}"
OUT_DIR="${OUT_DIR:-dist}"

mkdir -p "$OUT_DIR"

TARGETS=(
  "linux/amd64"
  "linux/arm64"
  "darwin/amd64"
  "darwin/arm64"
  "windows/amd64"
  "windows/arm64"
)

echo "Building EasyDAV v${VERSION} single binaries..."

for target in "${TARGETS[@]}"; do
  GOOS="${target%/*}"
  GOARCH="${target#*/}"
  EXT=""
  if [ "$GOOS" = "windows" ]; then
    EXT=".exe"
  fi
  OUT_PATH="${OUT_DIR}/easydav-${GOOS}-${GOARCH}${EXT}"
  echo "  -> ${OUT_PATH}"
  CGO_ENABLED=0 GOOS="$GOOS" GOARCH="$GOARCH" \
    "$GO_BIN" build -trimpath -ldflags="-s -w -X main.Version=${VERSION}" \
    -o "$OUT_PATH" .
done

if command -v sha256sum >/dev/null 2>&1; then
  (cd "$OUT_DIR" && sha256sum easydav-* > checksums.txt)
elif command -v shasum >/dev/null 2>&1; then
  (cd "$OUT_DIR" && shasum -a 256 easydav-* > checksums.txt)
fi

echo ""
echo "Done! Built binaries:"
ls -lh "$OUT_DIR"
