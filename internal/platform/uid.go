package platform

import (
	"strings"

	"broker/internal/jscompat"
)

func ParsePasswdUID(passwd, name string) (uint64, bool) {
	for _, line := range strings.Split(passwd, "\n") {
		fields := strings.Split(line, ":")
		if len(fields) < 3 || fields[0] != name {
			continue
		}
		if n, ok := safeInteger(jscompat.ToNumber(fields[2])); ok && n >= 0 {
			return uint64(n), true
		}
	}
	return 0, false
}

func ParseDsclUniqueID(output string) (uint64, bool) {
	value, ok := strings.CutPrefix(output, "UniqueID:")
	if !ok {
		return 0, false
	}
	text := jscompat.Trim(value)
	if text == "" || leadingDigits(text) != text {
		return 0, false
	}
	n, ok := safeInteger(jscompat.ToNumber(text))
	if !ok {
		return 0, false
	}
	return uint64(n), true
}
