package asks

import (
	"sort"
	"strings"
	"unicode"

	"broker/internal/jscompat"
)

func isUnassigned(r rune) bool {
	i := sort.Search(len(unassigned), func(i int) bool { return unassigned[i][1] >= r })
	return i < len(unassigned) && unassigned[i][0] <= r
}

func unsafeRune(r rune) bool {
	switch {
	case unicode.Is(unicode.Cc, r), unicode.Is(unicode.Cf, r), unicode.Is(unicode.Co, r), isUnassigned(r):
		return true
	case r == 0x2028, r == 0x2029, r == 0x034f, r == 0x115f, r == 0x1160, r == 0x17b4, r == 0x17b5:
		return true
	case r >= 0x180b && r <= 0x180f, r == 0x2800, r == 0x3164, r == 0xffa0:
		return true
	case r >= 0xfe00 && r <= 0xfe0f, r >= 0xe0100 && r <= 0xe01ef:
		return true
	}
	return false
}

func Unsafe(s string) bool {
	if jscompat.HasLoneSurrogate(s) {
		return true
	}
	for _, r := range s {
		if unsafeRune(r) {
			return true
		}
	}
	return false
}

func cleanLine(text string, max int) string {
	var b strings.Builder
	units := jscompat.Units(text)
	for i := 0; i < len(units); i++ {
		u := units[i]
		switch {
		case u >= 0xd800 && u <= 0xdbff && i+1 < len(units) && units[i+1] >= 0xdc00 && units[i+1] <= 0xdfff:
			r := rune(0x10000 + (int(u)-0xd800)<<10 + (int(units[i+1]) - 0xdc00))
			i++
			if unsafeRune(r) {
				b.WriteByte(' ')
			} else {
				b.WriteRune(r)
			}
		case u >= 0xd800 && u <= 0xdfff:
			b.WriteByte(' ')
		default:
			if unsafeRune(rune(u)) {
				b.WriteByte(' ')
			} else {
				b.WriteRune(rune(u))
			}
		}
	}
	var collapsed strings.Builder
	inSpace := false
	for _, r := range b.String() {
		if jscompat.IsSpace(r) {
			if !inSpace {
				collapsed.WriteByte(' ')
			}
			inSpace = true
			continue
		}
		inSpace = false
		collapsed.WriteRune(r)
	}
	return jscompat.Slice(jscompat.Trim(collapsed.String()), 0, max)
}

func CleanLine(text string, max int) string { return cleanLine(text, max) }
