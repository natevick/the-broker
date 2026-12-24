package policy

import (
	"strings"
	"sync"

	"broker/internal/jscompat"
)

type PatternToken struct {
	Text   string
	Quoted bool
}

type ParsedPattern struct {
	Tokens []PatternToken
	Error  string
}

func (p ParsedPattern) Failed() bool { return p.Error != "" }

const (
	cachedPatternBytes = 4096
	cachedPatterns     = 4096
)

var (
	parsedMu       sync.Mutex
	parsedPatterns = map[string]ParsedPattern{}
)

func ParsePattern(pattern string) ParsedPattern {
	if len(pattern) > cachedPatternBytes {
		return tokenizePattern(pattern)
	}
	parsedMu.Lock()
	defer parsedMu.Unlock()
	if p, ok := parsedPatterns[pattern]; ok {
		return p
	}
	p := tokenizePattern(pattern)
	if len(parsedPatterns) >= cachedPatterns {
		clear(parsedPatterns)
	}
	parsedPatterns[pattern] = p
	return p
}

func tokenizePattern(pattern string) ParsedPattern {
	tokens := []PatternToken{}
	i := 0
	for i < len(pattern) {
		if isSpaceAt(pattern, i) {
			_, w := decodeAt(pattern, i)
			i += w
			continue
		}
		if pattern[i] == '"' {
			var text strings.Builder
			i++
			closed := false
			for i < len(pattern) {
				ch := pattern[i]
				if ch == '\\' {
					if i+1 >= len(pattern) || (pattern[i+1] != '"' && pattern[i+1] != '\\') {
						return ParsedPattern{Error: `quoted token: only \" and \\ are escapes`}
					}
					text.WriteByte(pattern[i+1])
					i += 2
				} else if ch == '"' {
					closed = true
					i++
					break
				} else {
					text.WriteByte(ch)
					i++
				}
			}
			if !closed {
				return ParsedPattern{Error: "unterminated quote in pattern"}
			}
			if i < len(pattern) && !isSpaceAt(pattern, i) {
				return ParsedPattern{Error: "quoted token must be followed by whitespace or the end of the pattern"}
			}
			tokens = append(tokens, PatternToken{Text: text.String(), Quoted: true})
			continue
		}
		start := i
		for i < len(pattern) && !isSpaceAt(pattern, i) {
			if pattern[i] == '"' {
				return ParsedPattern{Error: "a quote must start a token, not sit inside one"}
			}
			_, w := decodeAt(pattern, i)
			i += w
		}
		tokens = append(tokens, PatternToken{Text: pattern[start:i]})
	}
	return ParsedPattern{Tokens: tokens}
}

func DenyQuoteError(pattern string) (string, bool) {
	if strings.Contains(pattern, `"`) {
		return "quotes are only for allow and ask patterns; a deny globs the joined command", true
	}
	return "", false
}

func StarStarError(pattern string) (string, bool) {
	parsed := ParsePattern(pattern)
	if parsed.Failed() {
		return parsed.Error, true
	}
	at := -1
	for i, t := range parsed.Tokens {
		if !t.Quoted && t.Text == "**" {
			at = i
			break
		}
	}
	if at != -1 && at != len(parsed.Tokens)-1 {
		return "`**` is only legal as the final token — it matches the rest of the positional arguments", true
	}
	return "", false
}

func containsLineTerminator(s string) bool {
	return strings.ContainsAny(s, "\n\r") || strings.Contains(s, "\u2028") || strings.Contains(s, "\u2029")
}

func globMatch(segments []string, s string, wildcardSpansLines bool) bool {
	if len(segments) == 1 {
		return s == segments[0]
	}
	prefix, suffix := segments[0], segments[len(segments)-1]
	if len(prefix)+len(suffix) > len(s) || !strings.HasPrefix(s, prefix) || !strings.HasSuffix(s, suffix) {
		return false
	}
	pos, limit := len(prefix), len(s)-len(suffix)
	for _, seg := range segments[1 : len(segments)-1] {
		if seg == "" {
			continue
		}
		at := strings.Index(s[pos:limit], seg)
		if at < 0 || (!wildcardSpansLines && containsLineTerminator(s[pos:pos+at])) {
			return false
		}
		pos += at + len(seg)
	}
	return wildcardSpansLines || !containsLineTerminator(s[pos:limit])
}

func strictGlobSegments(pattern string) []string { return strings.Split(pattern, "*") }

func broadGlobSegments(pattern string) []string {
	segments := []string{}
	var cur strings.Builder
	for i := 0; i < len(pattern); i++ {
		ch := pattern[i]
		if ch == '\\' && i+1 < len(pattern) && pattern[i+1] == '*' {
			cur.WriteByte('*')
			i++
			continue
		}
		if ch == '*' {
			segments = append(segments, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	return append(segments, cur.String())
}

func broadMatches(joined, pattern string) bool {
	return globMatch(broadGlobSegments(pattern), joined, true)
}

var singleBranchGlobs = map[string]bool{"agent/ci-fix-*": true, "agent/alarm-fix-*": true}

func strictToken(pt PatternToken, token string, refuseParentSegments bool) bool {
	if pt.Quoted {
		return pt.Text == token
	}
	pattern := pt.Text
	if pattern == "**" {
		return false
	}
	if pattern == "*" {
		return !strings.HasPrefix(token, "-")
	}
	if !strings.Contains(pattern, "*") {
		return pattern == token
	}
	if singleBranchGlobs[pattern] && (strings.Contains(token, ":") || strings.HasPrefix(token, "+")) {
		return false
	}
	if refuseParentSegments {
		for _, part := range strings.Split(token, "/") {
			if part == ".." {
				return false
			}
		}
	}
	return globMatch(strictGlobSegments(pattern), token, false)
}

func StrictArgvMatches(argv []string, pattern string, refuseParentSegments bool) bool {
	parsed := ParsePattern(pattern)
	if parsed.Failed() {
		return false
	}
	tokens := parsed.Tokens
	if len(tokens) == 0 {
		return len(argv) == 0
	}
	last := tokens[len(tokens)-1]
	rest := !last.Quoted && last.Text == "**"
	fixed := tokens
	if rest {
		fixed = tokens[:len(tokens)-1]
	}
	if len(argv) < len(fixed) {
		return false
	}
	if !rest && len(argv) != len(fixed) {
		return false
	}
	for i, t := range fixed {
		if !strictToken(t, argv[i], refuseParentSegments) {
			return false
		}
	}
	if rest {
		for _, a := range argv[len(fixed):] {
			if strings.HasPrefix(a, "-") {
				return false
			}
		}
	}
	return true
}

func OptionsArgvMatches(argv []string, pattern string, options *jscompat.Object) bool {
	parsed := ParsePattern(pattern)
	if parsed.Failed() {
		return false
	}
	start := 0
	for _, t := range parsed.Tokens {
		if !t.Quoted && strings.Contains(t.Text, "*") {
			break
		}
		if start >= len(argv) || argv[start] != t.Text {
			return false
		}
		start++
	}
	if start == 0 {
		return false
	}
	positional := append([]string{}, argv[:start]...)
	seen := map[string]bool{}
	for i := start; i < len(argv); i++ {
		token := argv[i]
		if !strings.HasPrefix(token, "-") {
			positional = append(positional, token)
			continue
		}
		eq := strings.Index(token, "=")
		name := token
		if eq != -1 {
			name = token[:eq]
		}
		var spec any
		found := false
		if options != nil {
			spec, found = options.Get(name)
		}
		if !found || seen[name] {
			return false
		}
		seen[name] = true
		specText, isText := spec.(string)
		if !isText {
			return false
		}
		if specText == "switch" {
			if eq != -1 {
				return false
			}
			continue
		}
		var value string
		if eq == -1 {
			i++
			if i < len(argv) {
				value = argv[i]
			}
		} else {
			value = token[eq+1:]
		}
		if value == "" || strings.HasPrefix(value, "-") {
			return false
		}
		valueParsed := ParsePattern(specText)
		if valueParsed.Failed() || len(valueParsed.Tokens) != 1 {
			return false
		}
		if !strictToken(valueParsed.Tokens[0], value, true) {
			return false
		}
	}
	return StrictArgvMatches(positional, pattern, true)
}

func GlobToken(pattern, token string) bool {
	return globMatch(strictGlobSegments(pattern), token, false)
}

func GlobDeny(joined, pattern string) bool { return broadMatches(joined, pattern) }
