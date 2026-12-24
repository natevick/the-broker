package policy

import (
	"strings"
	"unicode/utf8"

	"broker/internal/jscompat"
)

type Command struct {
	line   string
	argv   []string
	isArgv bool
}

func Line(s string) Command { return Command{line: s} }

func Argv(a []string) Command { return Command{argv: a, isArgv: true} }

func splitSpace(s string) []string {
	out := []string{}
	start := -1
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		if jscompat.IsSpace(r) {
			if start >= 0 {
				out = append(out, s[start:i])
				start = -1
			}
		} else if start < 0 {
			start = i
		}
		i += w
	}
	if start >= 0 {
		out = append(out, s[start:])
	}
	return out
}

func (c Command) Args() []string {
	if c.isArgv {
		return append([]string{}, c.argv...)
	}
	return splitSpace(c.line)
}

func (c Command) Joined() string {
	if c.isArgv {
		return strings.Join(c.argv, " ")
	}
	return c.line
}

func CommandArgv(c Command) []string { return c.Args() }

func CommandJoined(c Command) string { return c.Joined() }

func decodeAt(s string, i int) (rune, int) { return utf8.DecodeRuneInString(s[i:]) }
