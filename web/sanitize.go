package main

import (
	"strings"
	"unicode"
)

func clean(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n':
			b.WriteByte('\n')
		case r == '\t':
			b.WriteByte(' ')
		case r == '\u2028' || r == '\u2029':
			continue
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func cleanLine(s string) string {
	return strings.ReplaceAll(clean(s), "\n", "")
}

func cleanBlock(s string) string {
	parts := strings.Split(s, "\n")
	for i, p := range parts {
		parts[i] = cleanLine(p)
	}
	return strings.Join(parts, "\n")
}

func cleanLines(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		out = append(out, cleanLine(s))
	}
	return out
}

func tokenHasSpace(token string) bool {
	for _, r := range token {
		if unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func tokenHasControlOrFormat(token string) bool {
	for _, r := range token {
		if r == '\u2028' || r == '\u2029' || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

func cleanChatText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case r == '\u2028' || r == '\u2029' || unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(cleanChatText(s)), " ")
}
