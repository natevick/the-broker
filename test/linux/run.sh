#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
out=${1:?usage: test/linux/run.sh <out-dir> [step-timeout-seconds]}
limit=${2:-900}
machine=${BROKER_LINUX_MACHINE:-broker-ref}
orbctl info "$machine" >/dev/null 2>&1 || orbctl create ubuntu:24.04 "$machine" >/dev/null
user=$(orb -m "$machine" whoami)
COPYFILE_DISABLE=1 tar -C "$root" --exclude=./node_modules --exclude=./bin --exclude=./dist -cf - . 2>/dev/null \
  | orb -m "$machine" bash -c 'rm -rf ~/broker && mkdir -p ~/broker && tar -C ~/broker -xf -'
orb -m "$machine" sudo bash "/home/$user/broker/test/linux/provision.sh" "$user"
orb -m "$machine" bash -lc "export BROKER_TEST_PEER_USER=agent PATH=/usr/local/go/bin:\$PATH; cd ~/broker && mkdir -p dist/go/native && CGO_ENABLED=0 go build -o dist/go/native/the-broker ./cmd/the-broker && rm -rf ~/steps && test/run_steps.sh ~/steps $limit"
mkdir -p "$out"
orb -m "$machine" bash -c 'tar -C ~/steps -cf - .' | tar -C "$out" -xf -
