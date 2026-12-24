#!/usr/bin/env bash
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
[ "$(id -u)" != 0 ] || { echo "run this as an ordinary user: as root it would install gcloud for real" >&2; exit 2; }
T=$(cd "$(mktemp -d)" && pwd -P)
trap 'rm -rf "$T"' EXIT

n=0; failed=0
ok() { n=$((n+1)); if [ "$2" = "1" ]; then echo "PASS  [$n] $1"; else failed=$((failed+1)); echo "FAIL  [$n] $1${3:+  — $3}"; fi; }

ROOT=$T/root TREES=$T/root/usr/local/lib/the-broker/gcloud LAUNCHER=$T/root/usr/local/bin/gcloud
SDK=https://dl.google.com/dl/cloudsdk/channels/rapid
PBS=https://github.com/astral-sh/python-build-standalone/releases/download
mkdir -p "$T/stub" "$T/www" "$ROOT/usr/local/bin"
cat > "$T/stub/curl" <<SH
#!/bin/bash
echo "\$*" >> "$T/curl.log"
while [ \$# -gt 0 ]; do case \$1 in -o) out=\$2; shift 2 ;; https://*) url=\$1; shift ;; *) shift ;; esac; done
file="$T/www/\$(printf '%s' "\$url" | tr -c 'A-Za-z0-9.\n' _)"
[ -f "\$file" ] || exit 22
cat "\$file" > "\$out"
SH
printf '#!/bin/sh\necho "Darwin arm64"\n' > "$T/stub/uname"
chmod 755 "$T/stub"/*

serve() { cat > "$T/www/$(printf '%s' "$1" | tr -c 'A-Za-z0-9.\n' _)"; }
sum() { shasum -a 256 "$1" | cut -d' ' -f1; }
pack() { tar -czf "$1" -C "$2" .; }

publish() {
  local version=$1 python=$2 id src list="" minor=${2%.*}
  rm -rf "$T/build"; mkdir -p "$T/build/core/bin" "$T/build/core/lib" "$T/build/gcloud-deps/lib/third_party" "$T/build/gcloud-crc32c-darwin-arm/bin" "$T/build/py/python/bin"
  printf '#!/bin/sh\n[ -x "$CLOUDSDK_PYTHON" ] || exit 9\n[ "$1" != version ] || { echo "Google Cloud SDK %s"; exit; }\nprintf "ran"; printf " [%%s]" "$@"; echo " with $CLOUDSDK_PYTHON"\n' "${3:-$version}" > "$T/build/core/bin/gcloud"
  printf '#!/bin/sh\nexit %s\n' "${4:-0}" > "$T/build/py/python/bin/python3"
  touch "$T/build/gcloud-deps/lib/third_party/dep.py" "$T/build/gcloud-crc32c-darwin-arm/bin/gcloud-crc32c"
  chmod 777 "$T/build/core/lib"; chmod 6777 "$T/build/core/bin/gcloud"; chmod 755 "$T/build/py/python/bin/python3"
  for id in core gcloud-deps gcloud-crc32c-darwin-arm; do
    src=components/$id-$version.tar.gz
    pack "$T/part" "$T/build/$id"
    serve "$SDK/$src" < "$T/part"
    list+="{\"id\":\"$id\",\"data\":{\"source\":\"$src\",\"checksum\":\"$(sum "$T/part")\"}},"
  done
  serve "$SDK/components-2.json" <<<"{\"version\":\"$version\",\"components\":[$list{\"id\":\"bundled-python3-unix\",\"version\":{\"version_string\":\"$minor.0\"},\"data\":null}]}"
  pack "$T/part" "$T/build/py"
  serve "$PBS/1/py-$python.tar.gz" < "$T/part"
  serve https://api.github.com/repos/astral-sh/python-build-standalone/releases/latest <<<"{\"assets\":[
    {\"name\":\"cpython-3.99.1+1-aarch64-apple-darwin-install_only_stripped.tar.gz\",\"digest\":\"sha256:00\",\"browser_download_url\":\"$PBS/1/wrong\"},
    {\"name\":\"cpython-$python+1-x86_64-apple-darwin-install_only_stripped.tar.gz\",\"digest\":\"sha256:00\",\"browser_download_url\":\"$PBS/1/wrong\"},
    {\"name\":\"cpython-$python+1-aarch64-apple-darwin-install_only_stripped.tar.gz\",\"digest\":\"sha256:$(sum "$T/part")\",\"browser_download_url\":\"$PBS/1/py-$python.tar.gz\"}]}"
}
edit() { local file; file="$T/www/$(printf '%s' "$1" | tr -c 'A-Za-z0-9.\n' _)"; sed "$2" "$file" > "$T/edited" && cat "$T/edited" > "$file"; }
update() { : > "$T/curl.log"; OUT=$(PATH="$T/stub:$PATH" BROKER_GCLOUD_PREFIX=$ROOT host/broker-gcloud-update 2>&1); RC=$?; }
state() { find "$ROOT" -exec ls -ld {} + | awk '/^d/ { $5 = $6 = $7 = $8 = "" } 1' | sort; [ ! -f "$LAUNCHER" ] || cat "$LAUNCHER"; }
installed() { ls "$TREES" 2>/dev/null | tr '\n' ' '; }
fails() {
  local before; touch -t 202001010000 "$TREES"; before=$(state); update
  ok "$1" "$([ $RC = 1 ] && grep -q "FAILED: .*$2" <<<"$OUT" && [ "$(state)" = "$before" ] && echo 1 || echo 0)" "rc=$RC $OUT $(diff <(echo "$before") <(state))"
}

OUT=$(host/broker-gcloud-update 2>&1); RC=$?
ok "an ordinary user cannot run it" "$([ $RC = 1 ] && grep -q 'must run as root' <<<"$OUT" && echo 1 || echo 0)" "$OUT"

publish 1.0.0 3.14.1
update
A=1.0.0-python-3.14.1+1
ok "the first run installs both parts and a launcher" "$([ $RC = 0 ] && [ "$(installed)" = "$A " ] && [ -e "$TREES/$A/sdk/lib/third_party/dep.py" ] && [ -e "$TREES/$A/sdk/bin/gcloud-crc32c" ] && echo 1 || echo 0)" "rc=$RC $OUT"
ok "the launcher passes its arguments on and uses the Python beside it" "$([ "$("$LAUNCHER" storage 'a b' '*')" = "ran [storage] [a b] [*] with $TREES/$A/python/bin/python3" ] && echo 1 || echo 0)" "$("$LAUNCHER" storage 'a b' '*' 2>&1)"
ok "nothing it unpacks is setuid or writable by others" "$([ -z "$(find "$ROOT/usr/local/lib" "$LAUNCHER" ! -type l \( -perm -020 -o -perm -002 -o -perm -4000 -o -perm -2000 \))" ] && echo 1 || echo 0)" "$(find "$TREES" -exec ls -ld {} + | head)"
ok "every download is https only and ignores curl's own settings file" "$([ "$(grep -c . "$T/curl.log")" = 6 ] && [ "$(grep -c -- "^-q .*--proto =https --proto-redir =https" "$T/curl.log")" = 6 ] && echo 1 || echo 0)" "$(cat "$T/curl.log")"

before=$(state); update
ok "with nothing new it only reads the two lists" "$([ $RC = 0 ] && grep -q "up to date at $A" <<<"$OUT" && [ "$(grep -c . "$T/curl.log")" = 2 ] && [ "$(state | grep -v ' gcloud$\|/gcloud$')" = "$(grep -v ' gcloud$\|/gcloud$' <<<"$before")" ] && echo 1 || echo 0)" "rc=$RC $OUT"

publish 2.0.0 3.14.1
update
ok "a new gcloud replaces it and the previous copy stays for commands still running" "$([ $RC = 0 ] && [ "$(installed)" = "$A 2.0.0-python-3.14.1+1 " ] && [ "$("$LAUNCHER" version)" = 'Google Cloud SDK 2.0.0' ] && echo 1 || echo 0)" "rc=$RC $OUT $(installed)"
publish 2.0.0 3.15.2
update
ok "the Python follows the version Google ships, and the oldest copy goes" "$([ $RC = 0 ] && [ "$(installed)" = "2.0.0-python-3.14.1+1 2.0.0-python-3.15.2+1 " ] && echo 1 || echo 0)" "rc=$RC $OUT $(installed)"

rm "$TREES/2.0.0-python-3.15.2+1/python/bin/python3"
update
ok "a current copy that no longer runs is fetched again" "$([ $RC = 0 ] && "$LAUNCHER" version >/dev/null 2>&1 && echo 1 || echo 0)" "rc=$RC $OUT"

core=$SDK/components/core-3.0.0.tar.gz
publish 3.0.0 3.15.2; echo x >> "$T/www/$(printf '%s' "$core" | tr -c 'A-Za-z0-9.\n' _)"
fails "a changed gcloud download is refused and the old gcloud stays" "sha256 mismatch for $core"
publish 3.0.0 3.15.2; echo x >> "$T/www/$(printf '%s' "$PBS/1/py-3.15.2.tar.gz" | tr -c 'A-Za-z0-9.\n' _)"
fails "so is a changed Python" "sha256 mismatch for $PBS"
publish 3.0.0 3.15.2; edit "$SDK/components-2.json" 's/"checksum":"[0-9a-f]*"/"checksum":null/'
fails "a part with no published checksum is refused" "no sha256 is published"
publish 3.0.0 3.15.2; edit https://api.github.com/repos/astral-sh/python-build-standalone/releases/latest 's/"digest":"[^"]*"/"digest":null/'
fails "so is a Python with none" "there is no single Python 3.15 build\|no sha256 is published"
publish 3.0.0 3.15.2; edit "$SDK/components-2.json" 's#"components/core#"../../core#'
fails "a part outside Google's folder is refused" "no usable core"
publish 3.0.0 3.15.2; edit https://api.github.com/repos/astral-sh/python-build-standalone/releases/latest "s#$PBS#https://example.com#"
fails "a Python from another address is refused" "no single Python 3.15"
publish 3.0.0 3.15.2; edit "$SDK/components-2.json" 's/"version":"3.0.0"/"version":"..\/x"/'
fails "a version that is not a version is refused" "no usable version"
publish 3.0.0 3.15.2 9.9.9
fails "a gcloud that reports another version is not switched to" "does not run; keeping 2.0.0"
publish 3.0.0 3.15.2 3.0.0 1
fails "nor is one whose Python cannot load what gcloud needs" "does not run; keeping 2.0.0"
rm "$T/www"/*
fails "with no network the old gcloud stays" "could not download"

publish 3.0.0 3.15.2
printf '#!/bin/sh\nexec /opt/mine/gcloud "$@"\n' > "$LAUNCHER"
fails "somebody else's gcloud is not replaced" "is not this updater's"
rm "$LAUNCHER"; ln -s /opt/mine/gcloud "$LAUNCHER"
fails "nor is a link" "is not this updater's"
rm "$LAUNCHER"
mkdir "$TREES/.new.left"
update
ok "it recovers from a run that was cut short" "$([ $RC = 0 ] && [ -z "$(find "$TREES" -name '.new*')" ] && echo 1 || echo 0)" "rc=$RC $OUT"
printf '#!/bin/sh\necho "Darwin x86_64"\n' > "$T/stub/uname"
fails "an Intel Mac is refused" "arm64 builds only"

EXPECTED=23
echo "$n assertions executed (expected $EXPECTED), $failed failed"
[ "$failed" = 0 ] && [ "$n" = "$EXPECTED" ]
