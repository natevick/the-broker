#!/bin/sh
set -eu
port=${1:?usage: serve.sh <port>}
here=$(cd "$(dirname "$0")" && pwd)
cache=${BROKER_WEB_PREVIEW_CACHE:-$HOME/.cache/broker-web-preview}
mkdir -p "$cache"
cd "$here/.."
go test -c -tags preview -o "$cache/preview.test" .
BROKER_WEB_PREVIEW_PORT=$port exec "$cache/preview.test" -test.run '^TestPreviewServer$' -test.timeout 0
