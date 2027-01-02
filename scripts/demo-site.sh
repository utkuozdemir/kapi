#!/usr/bin/env bash
# Builds the browser demo, a static website in which kapi runs as WebAssembly.
set -euo pipefail

cd "$(dirname "$0")/.."
out="${1:-web/dist-demo}"
base="${DEMO_BASE:-/kapi/}" # path on the web server

npm run build:demo --prefix web -- --base "$base" --outDir "$PWD/$out"
cp -R internal/admin/static "$out/static"
cp internal/admin/static/manifest.webmanifest "$out/manifest.webmanifest"
cp "$out/index.html" "$out/404.html" # GitHub Pages serves it for paths such as /kapi/usage
goroot="$(go env GOROOT)"
cp "$goroot/lib/wasm/wasm_exec.js" "$out/"
GOOS=js GOARCH=wasm go build -trimpath -ldflags='-s -w' -o "$out/kapi.wasm" ./cmd/kapi
gzip -9 -n -f "$out/kapi.wasm"
