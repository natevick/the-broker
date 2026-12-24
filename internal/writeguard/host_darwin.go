package writeguard

import (
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const searchFolder = 0x40000000

var hostDenyRoots = []string{"/private/etc", "/var/root", "/private/var/root", "/System/Volumes/Data/usr"}

func deniedRoots() []string { return append(append([]string{}, denyRoots...), hostDenyRoots...) }

func fold(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return norm.NFD.String(cases.Fold().String(s))
		}
	}
	return strings.ToLower(s)
}

func aliasPrefix(path string) bool {
	first, rest := "", path
	for rest != "" && (first == "" || first == ".") {
		first, rest, _ = strings.Cut(rest, "/")
	}
	switch fold(first) {
	case ".vol", ".nofollow", ".resolve":
		return true
	}
	return false
}
