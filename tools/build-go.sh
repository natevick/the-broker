#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
out=${1:-dist/go}
for target in linux/amd64 linux/arm64 darwin/arm64; do
  goos=${target%/*}
  goarch=${target#*/}
  mkdir -p "$out/$goos-$goarch"
  CGO_ENABLED=0 GOOS=$goos GOARCH=$goarch go build -trimpath -o "$out/$goos-$goarch/the-broker" ./cmd/the-broker
  echo "built $out/$goos-$goarch/the-broker"
done
