command -v setsid >/dev/null 2>&1 || PATH="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/bin:$PATH"
export PATH

file_mode() { perl -e '@s = stat $ARGV[0] or exit 1; printf "%o\n", $s[2] & 07777' "$1"; }
file_uid() { perl -e '@s = stat $ARGV[0] or exit 1; print "$s[4]\n"' "$1"; }
file_user() { perl -e '@s = stat $ARGV[0] or exit 1; print scalar(getpwuid($s[4])), "\n"' "$1"; }
sha256_of() { shasum -a 256 "$1" | cut -d' ' -f1; }
