package asks

import (
	"strconv"
	"strings"

	"broker/internal/jscompat"
)

const linkMax = 512

var linkHosts = map[string]bool{"app.honeybadger.io": true, "one.newrelic.com": true}

func inSet(c byte, set string) bool { return strings.IndexByte(set, c) >= 0 }

const (
	pathExtra     = " \"#<>?`{}"
	queryExtra    = " \"#<>'"
	fragmentExtra = " \"<>`"
)

func encodeByte(b *strings.Builder, c byte, extra string) {
	if c < 0x20 || c >= 0x7f || inSet(c, extra) {
		const hex = "0123456789ABCDEF"
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
		return
	}
	b.WriteByte(c)
}

func encodeText(text, extra string) string {
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		encodeByte(&b, text[i], extra)
	}
	return b.String()
}

func isDotSegment(s string) int {
	switch strings.ToLower(s) {
	case ".", "%2e":
		return 1
	case "..", ".%2e", "%2e.", "%2e%2e":
		return 2
	}
	return 0
}

func stripURLInput(raw string) string {
	start, end := 0, len(raw)
	for start < end && raw[start] <= 0x20 {
		start++
	}
	for end > start && raw[end-1] <= 0x20 {
		end--
	}
	var b strings.Builder
	for i := start; i < end; i++ {
		if c := raw[i]; c != '\t' && c != '\n' && c != '\r' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func allowedLink(raw string) (string, bool) {
	s := stripURLInput(string(jscompat.ToUTF8(raw)))
	colon := strings.IndexByte(s, ':')
	if colon < 0 || !strings.EqualFold(s[:colon], "https") {
		return "", false
	}
	rest := s[colon+1:]
	i := 0
	for i < len(rest) && (rest[i] == '/' || rest[i] == '\\') {
		i++
	}
	rest = rest[i:]
	end := strings.IndexAny(rest, "/\\?#")
	if end < 0 {
		end = len(rest)
	}
	authority, tail := rest[:end], rest[end:]
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		if credentials := authority[:at]; credentials != "" && credentials != ":" {
			return "", false
		}
		authority = authority[at+1:]
	}
	host, port := authority, ""
	if colon := strings.IndexByte(authority, ':'); colon >= 0 {
		host, port = authority[:colon], authority[colon+1:]
	}
	host = strings.ToLower(host)
	if !linkHosts[host] {
		return "", false
	}
	if port != "" {
		for _, c := range []byte(port) {
			if c < '0' || c > '9' {
				return "", false
			}
		}
		digits := strings.TrimLeft(port, "0")
		if digits != "" {
			n, err := strconv.Atoi(digits)
			if len(digits) > 5 || err != nil || n != 443 {
				return "", false
			}
		} else {
			return "", false
		}
	}
	var path, query, fragment string
	hasQuery, hasFragment := false, false
	if hash := strings.IndexByte(tail, '#'); hash >= 0 {
		fragment, hasFragment = tail[hash+1:], true
		tail = tail[:hash]
	}
	if q := strings.IndexByte(tail, '?'); q >= 0 {
		query, hasQuery = tail[q+1:], true
		tail = tail[:q]
	}
	path = tail
	var segments []string
	if path == "" {
		segments = []string{""}
	} else {
		if path[0] == '/' || path[0] == '\\' {
			path = path[1:]
		}
		start := 0
		flush := func(end int, slashFollows bool) {
			segment := path[start:end]
			start = end + 1
			switch isDotSegment(segment) {
			case 2:
				if len(segments) > 0 {
					segments = segments[:len(segments)-1]
				}
				if !slashFollows {
					segments = append(segments, "")
				}
			case 1:
				if !slashFollows {
					segments = append(segments, "")
				}
			default:
				segments = append(segments, encodeText(segment, pathExtra))
			}
		}
		for i := 0; i < len(path); i++ {
			if path[i] == '/' || path[i] == '\\' {
				flush(i, true)
			}
		}
		flush(len(path), false)
	}
	var b strings.Builder
	b.WriteString("https://")
	b.WriteString(host)
	for _, seg := range segments {
		b.WriteByte('/')
		b.WriteString(seg)
	}
	if hasQuery {
		b.WriteByte('?')
		b.WriteString(encodeText(query, queryExtra))
	}
	if hasFragment {
		b.WriteByte('#')
		b.WriteString(encodeText(fragment, fragmentExtra))
	}
	href := b.String()
	if len(href) > linkMax {
		return "", false
	}
	return href, true
}

func AllowedLink(raw string) (string, bool) { return allowedLink(raw) }
