. "$(dirname "${BASH_SOURCE[0]}")/portable.sh"

broker_cmd() {
  local bin=${BROKER_GO_BIN:-$PWD/dist/go/native/the-broker}
  mkdir -p "$(dirname "$bin")"
  CGO_ENABLED=0 go build -o "$bin" ./cmd/the-broker || return 1
  BROKER_CMD=("$bin")
}
