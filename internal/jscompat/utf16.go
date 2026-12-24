package jscompat

import (
	"strings"
	"unicode/utf8"
)

const replacement = "\uFFFD"

func isHigh(u uint16) bool { return u >= 0xD800 && u <= 0xDBFF }
func isLow(u uint16) bool  { return u >= 0xDC00 && u <= 0xDFFF }

func lone(s string, i int) (uint16, bool) {
	if i+2 < len(s) && s[i] == 0xED && s[i+1]&0xE0 == 0xA0 && s[i+2]&0xC0 == 0x80 {
		return uint16(0xD000 | int(s[i+1]&0x3F)<<6 | int(s[i+2]&0x3F)), true
	}
	return 0, false
}

func Units(s string) []uint16 {
	out := make([]uint16, 0, len(s))
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && w == 1 {
			if u, ok := lone(s, i); ok {
				out = append(out, u)
				i += 3
				continue
			}
		}
		if r >= 0x10000 {
			r -= 0x10000
			out = append(out, uint16(0xD800+(r>>10)), uint16(0xDC00+(r&0x3FF)))
		} else {
			out = append(out, uint16(r))
		}
		i += w
	}
	return out
}

func FromUnits(units []uint16) string {
	var b strings.Builder
	for i := 0; i < len(units); i++ {
		u := units[i]
		switch {
		case isHigh(u) && i+1 < len(units) && isLow(units[i+1]):
			b.WriteRune(0x10000 + (rune(u)-0xD800)<<10 + (rune(units[i+1]) - 0xDC00))
			i++
		case isHigh(u) || isLow(u):
			b.WriteByte(0xED)
			b.WriteByte(byte(0x80 | (u>>6)&0x3F))
			b.WriteByte(byte(0x80 | u&0x3F))
		default:
			b.WriteRune(rune(u))
		}
	}
	return b.String()
}

func Len(s string) int { return len(Units(s)) }

func CodePointLen(s string) int {
	n := 0
	units := Units(s)
	for i := 0; i < len(units); i++ {
		if isHigh(units[i]) && i+1 < len(units) && isLow(units[i+1]) {
			i++
		}
		n++
	}
	return n
}

func clampIndex(i, n int) int {
	if i < 0 {
		i += n
		if i < 0 {
			return 0
		}
		return i
	}
	if i > n {
		return n
	}
	return i
}

func Slice(s string, start, end int) string {
	units := Units(s)
	from, to := clampIndex(start, len(units)), clampIndex(end, len(units))
	if from >= to {
		return ""
	}
	return FromUnits(units[from:to])
}

func IndexOfByte(s string, byteOffset int) int {
	return Len(s[:byteOffset])
}

func HasLoneSurrogate(s string) bool {
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && w == 1 {
			if _, ok := lone(s, i); ok {
				return true
			}
		}
		i += w
	}
	return false
}

func ToUTF8(s string) []byte {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && w == 1 {
			if _, ok := lone(s, i); ok {
				out = append(out, replacement...)
				i += 3
				continue
			}
		}
		out = append(out, s[i:i+w]...)
		i += w
	}
	return out
}

func DecodeUTF8(b []byte) string {
	var out strings.Builder
	for i := 0; i < len(b); {
		n, ok := validSequence(b[i:])
		if ok {
			out.Write(b[i : i+n])
		} else {
			out.WriteString(replacement)
		}
		i += n
	}
	return out.String()
}

func validSequence(b []byte) (int, bool) {
	lead := b[0]
	lower, upper := byte(0x80), byte(0xBF)
	var need int
	switch {
	case lead < 0x80:
		return 1, true
	case lead >= 0xC2 && lead <= 0xDF:
		need = 1
	case lead >= 0xE0 && lead <= 0xEF:
		need = 2
		switch lead {
		case 0xE0:
			lower = 0xA0
		case 0xED:
			upper = 0x9F
		}
	case lead >= 0xF0 && lead <= 0xF4:
		need = 3
		switch lead {
		case 0xF0:
			lower = 0x90
		case 0xF4:
			upper = 0x8F
		}
	default:
		return 1, false
	}
	for k := 1; k <= need; k++ {
		if k >= len(b) || b[k] < lower || b[k] > upper {
			return k, false
		}
		lower, upper = 0x80, 0xBF
	}
	return need + 1, true
}
