package writeguard

import (
	"slices"
	"strings"
)

func flyioRemoteCommandIndex(argv []string) int {
	if len(argv) < 3 || argv[0] != "flyio" || argv[1] != "ssh" || argv[2] != "console" || slices.Contains(argv, "--") {
		return -1
	}
	at := -1
	for i, arg := range argv[3:] {
		if !strings.HasPrefix(arg, "--command") && !isShortFlagWithC(arg) {
			continue
		}
		if at >= 0 {
			return -1
		}
		at = i + 3
	}
	if at < 0 || strings.HasPrefix(argv[at-1], "-") {
		return -1
	}
	switch flag := argv[at]; {
	case flag == "-C" || flag == "--command":
		if at+1 < len(argv) && !strings.HasPrefix(argv[at+1], "-") {
			return at + 1
		}
	case strings.HasPrefix(flag, "--command="):
		return at
	}
	return -1
}

func isShortFlagWithC(arg string) bool {
	return len(arg) > 1 && arg[0] == '-' && arg[1] != '-' && strings.Contains(arg, "C")
}
