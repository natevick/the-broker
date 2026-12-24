package jscompat

import (
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

func ToLower(s string) string { return mapCase(s, cases.Lower) }

func ToUpper(s string) string { return mapCase(s, cases.Upper) }

func mapCase(s string, caser func(language.Tag, ...cases.Option) cases.Caser) string {
	if !HasLoneSurrogate(s) {
		return caser(language.Und).String(s)
	}
	var out strings.Builder
	start := 0
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && w == 1 {
			if _, ok := lone(s, i); ok {
				out.WriteString(caser(language.Und).String(s[start:i]))
				out.WriteString(s[i : i+3])
				i += 3
				start = i
				continue
			}
		}
		i += w
	}
	out.WriteString(caser(language.Und).String(s[start:]))
	return out.String()
}
