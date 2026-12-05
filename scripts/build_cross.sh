#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIST="$ROOT/dist"
rm -rf "$DIST"
mkdir -p "$DIST"

PLATFORMS=(
  "linux/amd64"
  "linux/arm64"
  "darwin/arm64"
  "darwin/amd64"
  "windows/amd64"
)

for plat in "${PLATFORMS[@]}"; do
  GOOS="${plat%/*}"
  GOARCH="${plat#*/}"
  EXT=""
  if [ "$GOOS" = "windows" ]; then
    EXT=".exe"
  fi
  OUT_DIR="$DIST/${GOOS}_${GOARCH}"
  mkdir -p "$OUT_DIR"
  echo "[build] building media & bff for ${GOOS}/${GOARCH}..."
  (cd "$ROOT/media" && CGO_ENABLED=0 GOOS="$GOOS" GOARCH="$GOARCH" go build -ldflags="-s -w" -o "$OUT_DIR/media${EXT}" ./cmd/media)
  (cd "$ROOT/bff" && CGO_ENABLED=0 GOOS="$GOOS" GOARCH="$GOARCH" go build -ldflags="-s -w" -o "$OUT_DIR/bff${EXT}" ./cmd/bff)
  cp -R "$ROOT/bff/migrations" "$OUT_DIR/migrations"
done

if [ -d "$ROOT/web/dist" ]; then
  echo "[build] copying web/dist..."
  cp -R "$ROOT/web/dist" "$DIST/web_dist"
fi

echo "[build] cross-platform artifacts ready in $DIST:"
ls -lh "$DIST"/*
