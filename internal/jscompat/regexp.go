package jscompat

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var ErrUnsupported = errors.New("jscompat: regular expression construct has no RE2 equivalent")

const (
	spaceRanges    = `\x{9}-\x{d}\x{20}\x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}`
	nonSpaceRanges = `\x{0}-\x{8}\x{e}-\x{1f}\x{21}-\x{9f}\x{a1}-\x{167f}\x{1681}-\x{1fff}\x{200b}-\x{2027}\x{202a}-\x{202e}\x{2030}-\x{205e}\x{2060}-\x{2fff}\x{3001}-\x{fefe}\x{ff00}-\x{10ffff}`
	lineTerminator = `\n\r\x{2028}\x{2029}`
)

type Regexp struct {
	re     *regexp.Regexp
	Source string
	Flags  string
	Global bool
}

type Match struct {
	Index  int
	Groups []*string
}

func Compile(source, flags string) (*Regexp, error) {
	seen := map[rune]bool{}
	for _, f := range flags {
		if !strings.ContainsRune("dgimsuy", f) || seen[f] {
			return nil, fmt.Errorf("jscompat: invalid regular expression flags %q", flags)
		}
		seen[f] = true
	}
	goSource, err := translate([]rune(source), seen['u'], seen['s'])
	if err != nil {
		return nil, err
	}
	prefix := ""
	if seen['i'] {
		prefix += "(?i)"
	}
	if seen['m'] {
		prefix += "(?m)"
	}
	re, err := regexp.Compile(prefix + goSource)
	if err != nil {
		return nil, err
	}
	return &Regexp{re: re, Source: source, Flags: flags, Global: seen['g']}, nil
}

func (r *Regexp) Test(s string) bool { return r.re.MatchString(s) }

func (r *Regexp) Exec(s string) *Match {
	loc := r.re.FindStringSubmatchIndex(s)
	if loc == nil {
		return nil
	}
	m := &Match{Index: IndexOfByte(s, loc[0])}
	for i := 0; i < len(loc); i += 2 {
		if loc[i] < 0 {
			m.Groups = append(m.Groups, nil)
			continue
		}
		g := s[loc[i]:loc[i+1]]
		m.Groups = append(m.Groups, &g)
	}
	return m
}

func (r *Regexp) ReplaceLiteral(s, replacement string) string {
	limit := 1
	if r.Global {
		limit = -1
	}
	locs := r.re.FindAllStringIndex(s, limit)
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		b.WriteString(s[last:loc[0]])
		b.WriteString(replacement)
		last = loc[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

func (r *Regexp) Split(s string) []*string {
	piece := func(v string) *string { return &v }
	if s == "" {
		if r.re.MatchString("") {
			return []*string{}
		}
		return []*string{piece("")}
	}
	out := []*string{}
	start := 0
	for _, loc := range r.re.FindAllStringSubmatchIndex(s, -1) {
		if loc[1] == loc[0] && (loc[0] == start || loc[0] >= len(s)) {
			continue
		}
		out = append(out, piece(s[start:loc[0]]))
		for i := 2; i < len(loc); i += 2 {
			if loc[i] < 0 {
				out = append(out, nil)
			} else {
				out = append(out, piece(s[loc[i]:loc[i+1]]))
			}
		}
		start = loc[1]
	}
	return append(out, piece(s[start:]))
}

func hex(r rune) string { return `\x{` + strconv.FormatInt(int64(r), 16) + `}` }

func translate(src []rune, unicodeMode, dotAll bool) (string, error) {
	var out strings.Builder
	inClass := false
	for i := 0; i < len(src); {
		c := src[i]
		switch {
		case c == '\\':
			if i+1 >= len(src) {
				return "", errors.New("jscompat: trailing backslash")
			}
			text, n, err := translateEscape(src[i+1:], inClass, unicodeMode)
			if err != nil {
				return "", err
			}
			out.WriteString(text)
			i += 1 + n
		case inClass && c == ']':
			inClass = false
			out.WriteRune(c)
			i++
		case inClass && c == '[':
			out.WriteString(`\[`)
			i++
		case inClass:
			out.WriteRune(c)
			i++
		case c == '[':
			switch {
			case i+1 < len(src) && src[i+1] == ']':
				out.WriteString(`[^\x{0}-\x{10ffff}]`)
				i += 2
			case i+2 < len(src) && src[i+1] == '^' && src[i+2] == ']':
				out.WriteString(`(?s:.)`)
				i += 3
			default:
				inClass = true
				out.WriteRune(c)
				i++
				if i < len(src) && src[i] == '^' {
					out.WriteRune('^')
					i++
				}
			}
		case c == '.':
			if dotAll {
				out.WriteString(`(?s:.)`)
			} else {
				out.WriteString(`[^` + lineTerminator + `]`)
			}
			i++
		case c == '(' && i+1 < len(src) && src[i+1] == '?':
			rest := string(src[i+2:])
			switch {
			case strings.HasPrefix(rest, ":"), strings.HasPrefix(rest, "="), strings.HasPrefix(rest, "!"):
				out.WriteString("(?")
				i += 2
			case strings.HasPrefix(rest, "<=") || strings.HasPrefix(rest, "<!"):
				return "", ErrUnsupported
			case strings.HasPrefix(rest, "<"):
				out.WriteString("(?P")
				i += 2
			default:
				return "", errors.New("jscompat: invalid group")
			}
		default:
			out.WriteRune(c)
			i++
		}
	}
	if inClass {
		return "", errors.New("jscompat: unterminated character class")
	}
	return out.String(), nil
}

func isHexDigits(r []rune) bool {
	for _, c := range r {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return len(r) > 0
}

func unitAt(src []rune, i int) (rune, bool) {
	if i+4 > len(src) || !isHexDigits(src[i:i+4]) {
		return 0, false
	}
	n, _ := strconv.ParseUint(string(src[i:i+4]), 16, 32)
	return rune(n), true
}

func wrapSet(ranges string, inClass, negate bool) string {
	if inClass {
		return ranges
	}
	if negate {
		return "[^" + ranges + "]"
	}
	return "[" + ranges + "]"
}

func translateEscape(src []rune, inClass, unicodeMode bool) (string, int, error) {
	e := src[0]
	switch e {
	case 'd', 'D', 'w', 'W':
		return `\` + string(e), 1, nil
	case 'b':
		if inClass {
			return `\x{8}`, 1, nil
		}
		return `\b`, 1, nil
	case 'B':
		return `\B`, 1, nil
	case 's':
		return wrapSet(spaceRanges, inClass, false), 1, nil
	case 'S':
		if inClass {
			return nonSpaceRanges, 1, nil
		}
		return wrapSet(spaceRanges, false, true), 1, nil
	case 'n', 'r', 't', 'f', 'v':
		return `\` + string(e), 1, nil
	case '0':
		if len(src) > 1 && src[1] >= '0' && src[1] <= '9' {
			return "", 0, ErrUnsupported
		}
		return `\x{0}`, 1, nil
	case '1', '2', '3', '4', '5', '6', '7', '8', '9', 'k':
		return "", 0, ErrUnsupported
	case 'c':
		if len(src) > 1 && src[1] < 0x80 && unicode.IsLetter(src[1]) {
			return hex(src[1] % 32), 2, nil
		}
		return `\\c`, 1, nil
	case 'x':
		if len(src) >= 3 && isHexDigits(src[1:3]) {
			return `\x{` + string(src[1:3]) + `}`, 3, nil
		}
		if unicodeMode {
			return "", 0, errors.New("jscompat: invalid escape")
		}
		return "x", 1, nil
	case 'u':
		return translateUnicodeEscape(src, unicodeMode)
	case 'p', 'P':
		if !unicodeMode {
			return string(e), 1, nil
		}
		return translateProperty(src, inClass)
	}
	if e < 0x80 && !unicode.IsLetter(e) && !unicode.IsDigit(e) {
		return `\` + string(e), 1, nil
	}
	if e >= 0x80 {
		return hex(e), 1, nil
	}
	if unicodeMode {
		return "", 0, errors.New("jscompat: invalid identity escape")
	}
	return string(e), 1, nil
}

func translateUnicodeEscape(src []rune, unicodeMode bool) (string, int, error) {
	if unicodeMode && len(src) > 1 && src[1] == '{' {
		end := 2
		for end < len(src) && src[end] != '}' {
			end++
		}
		if end >= len(src) || !isHexDigits(src[2:end]) {
			return "", 0, errors.New("jscompat: invalid unicode escape")
		}
		n, err := strconv.ParseUint(string(src[2:end]), 16, 32)
		if err != nil || n > 0x10FFFF || (n >= 0xD800 && n <= 0xDFFF) {
			return "", 0, ErrUnsupported
		}
		return hex(rune(n)), end + 1, nil
	}
	hi, ok := unitAt(src, 1)
	if !ok {
		if unicodeMode {
			return "", 0, errors.New("jscompat: invalid unicode escape")
		}
		return "u", 1, nil
	}
	if unicodeMode && isHigh(uint16(hi)) && len(src) >= 11 && src[5] == '\\' && src[6] == 'u' {
		if lo, ok := unitAt(src, 7); ok && isLow(uint16(lo)) {
			return hex(0x10000 + (hi-0xD800)<<10 + (lo - 0xDC00)), 11, nil
		}
	}
	if hi >= 0xD800 && hi <= 0xDFFF {
		return "", 0, ErrUnsupported
	}
	return hex(hi), 5, nil
}

func translateProperty(src []rune, inClass bool) (string, int, error) {
	if len(src) < 2 || src[1] != '{' {
		return "", 0, errors.New("jscompat: invalid property escape")
	}
	end := 2
	for end < len(src) && src[end] != '}' {
		end++
	}
	if end >= len(src) {
		return "", 0, errors.New("jscompat: invalid property escape")
	}
	name := string(src[2:end])
	negate := src[0] == 'P'
	if key, value, ok := strings.Cut(name, "="); ok {
		switch key {
		case "Script", "sc":
			if _, known := unicode.Scripts[value]; !known {
				return "", 0, ErrUnsupported
			}
			return `\` + string(src[0]) + `{` + value + `}`, end + 1, nil
		case "General_Category", "gc":
			name = value
		default:
			return "", 0, ErrUnsupported
		}
	}
	if name == "Cn" {
		return wrapSet(unassignedRanges(negate), inClass, false), end + 1, nil
	}
	if _, known := unicode.Categories[name]; !known {
		return "", 0, ErrUnsupported
	}
	return `\` + string(src[0]) + `{` + name + `}`, end + 1, nil
}

func unassignedRanges(negate bool) string {
	var b strings.Builder
	start := rune(-1)
	flush := func(last rune) {
		if start >= 0 {
			b.WriteString(hex(start) + "-" + hex(last))
			start = -1
		}
	}
	for r := rune(0); r <= unicode.MaxRune; r++ {
		assigned := unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Z, unicode.Cc, unicode.Cf, unicode.Co, unicode.Cs)
		if assigned == negate {
			if start < 0 {
				start = r
			}
		} else {
			flush(r - 1)
		}
	}
	flush(unicode.MaxRune)
	return b.String()
}

func (r *Regexp) MatchAll(s string) []string {
	return r.re.FindAllString(s, -1)
}
