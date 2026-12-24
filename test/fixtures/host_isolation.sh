. "$(dirname "${BASH_SOURCE[0]}")/portable.sh"

setup_host_isolation() {
  local root=$1
  mkdir -p "$root/bin" "$root/etc/curlhome"
  : > "$root/etc/curlhome/.curlrc"
  cp deploy/the-broker-gitconfig "$root/etc/gitconfig"
  chmod 755 "$root/etc" "$root/etc/curlhome"
  chmod 644 "$root/etc/curlhome/.curlrc" "$root/etc/gitconfig"
  sed "s#/usr/local/lib/the-broker/runner.py#$PWD/host/runner.py#" host/broker-umask-exec > "$root/bin/broker-umask-exec"
  chmod 755 "$root/bin/broker-umask-exec"
  export BROKER_UMASK_WRAPPER="$root/bin/broker-umask-exec" BROKER_RUNNER_PY="$PWD/host/runner.py" BROKER_HOST_ETC="$root/etc" BROKER_HOST_OWNER_UID="$(id -u)"
}

killgrp() {
  local pid alive pids=()
  for pid in "$@"; do
    [[ "$pid" =~ ^[1-9][0-9]*$ ]] && [ "$pid" -gt 1 ] || continue
    kill -TERM -- "-$pid" 2>/dev/null || kill -TERM "$pid" 2>/dev/null
    pids+=("$pid")
  done
  [ "${#pids[@]}" -gt 0 ] || return 0
  for _ in $(seq 1 20); do
    alive=0
    for pid in "${pids[@]}"; do
      if kill -0 -- "-$pid" 2>/dev/null || kill -0 "$pid" 2>/dev/null; then alive=1; fi
    done
    [ "$alive" = 0 ] && return 0
    sleep 0.1
  done
  for pid in "${pids[@]}"; do kill -KILL -- "-$pid" 2>/dev/null || kill -KILL "$pid" 2>/dev/null; done
  return 0
}
