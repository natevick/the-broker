#!/usr/bin/env bash
set -u
cd "$(dirname "$0")/.."
out=${1:?usage: test/run_steps.sh <out-dir> [timeout-seconds]}
limit=${2:-900}
mkdir -p "$out"; : > "$out/summary.txt"
steps=$(sed -n "/^STEPS=\$(cat <<'LIST'/,/^LIST/p" test/run_all.sh | sed '1d;$d')
[ -f test/suite.private ] && steps=$(printf '%s\n%s\n' "$steps" "$(cat test/suite.private)")
i=0
while IFS= read -r step; do
  case "$step" in ''|'#'*) continue ;; 'LINUX_ONLY=1 '*) [ "$(uname -s)" = Linux ] || continue ;; esac
  i=$((i+1)); log="$out/$(printf %02d $i).log"
  perl -e 'alarm shift; exec @ARGV' "$limit" bash -c "$step" > "$log" 2>&1
  rc=$?
  case $rc in 0) r=PASS ;; 142) r=TIMEOUT ;; *) r="FAIL($rc)" ;; esac
  printf '%-9s %02d %s\n' "$r" "$i" "$step" >> "$out/summary.txt"
done <<< "$steps"
printf 'pass %s of %s\n' "$(grep -c '^PASS' "$out/summary.txt")" "$i" >> "$out/summary.txt"
