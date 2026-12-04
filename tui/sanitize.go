package main

import (
	"strings"
	"unicode"
)

const shellMeta = "'\"`\\$&|;<>()*?[]{}!#~"

type argvToken struct {
	text   string
	quoted bool
}

func quoteToken(token string) argvToken {
	t := cleanLine(strings.ReplaceAll(token, "\n", " "))
	if t != "" && !strings.ContainsAny(t, shellMeta) && strings.IndexFunc(t, unicode.IsSpace) < 0 {
		return argvToken{t, false}
	}
	return argvToken{"'" + strings.ReplaceAll(t, "'", `'\''`) + "'", true}
}

func quoteArgvTokens(argv []string) []argvToken {
	tokens := make([]argvToken, len(argv))
	for i, a := range argv {
		tokens[i] = quoteToken(a)
	}
	return tokens
}

func quoteArgv(argv []string) string {
	parts := make([]string, len(argv))
	for i, t := range quoteArgvTokens(argv) {
		parts[i] = t.text
	}
	return strings.Join(parts, " ")
}

// clean drops characters a terminal would act on or that can spoof a line.
// A newline stays so a multi-line field (Details) can be cleaned one line at
// a time. A tab becomes a space. Every other C0 control, DEL, C1
// (U+0080–U+009F), line and paragraph separators, bidi controls, and the
// rest of Unicode Cf are removed.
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

// cleanLine is clean for one displayed row. Newlines do not survive.
func cleanLine(s string) string {
	return strings.ReplaceAll(clean(s), "\n", "")
}

// cleanBlock keeps the line breaks of a multi-line field and cleans each line.
func cleanBlock(s string) string {
	parts := strings.Split(s, "\n")
	for i, p := range parts {
		parts[i] = cleanLine(p)
	}
	return strings.Join(parts, "\n")
}

// tokenHasControlOrFormat reports a token that must not be copied into a
// grant pattern. Whitespace is handled separately. Tab and newline are
// controls; they are included here so a caller cannot forget them.
func tokenHasControlOrFormat(token string) bool {
	for _, r := range token {
		if r == '\u2028' || r == '\u2029' || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}
