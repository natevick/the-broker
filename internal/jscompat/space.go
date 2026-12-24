package jscompat

import "unicode/utf8"

func IsSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xA0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

func TrimLeft(s string) string {
	for len(s) > 0 {
		r, w := utf8.DecodeRuneInString(s)
		if !IsSpace(r) {
			break
		}
		s = s[w:]
	}
	return s
}

func TrimRight(s string) string {
	for len(s) > 0 {
		r, w := utf8.DecodeLastRuneInString(s)
		if !IsSpace(r) {
			break
		}
		s = s[:len(s)-w]
	}
	return s
}

func Trim(s string) string { return TrimRight(TrimLeft(s)) }
