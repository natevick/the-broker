package aws

import (
	"strings"
)

type DeviceCode struct {
	VerificationURL string
	UserCode        string
}

const (
	urlText      = `https://[^\s<>"']+`
	deviceWord   = `[dD][eE][vV][iI][cC][eE]`
	userCodeText = `\b[A-Z0-9]{4}-[A-Z0-9]{4}\b`
)

var (
	urlInText      = mustCompile(urlText, "g")
	userCodeInURL  = mustCompile(`[?&][uU][sS][eE][rR]_[cC][oO][dD][eE]=([A-Za-z0-9-]+)`, "")
	userCodeInText = mustCompile(userCodeText, "")
	userCodeGlobal = mustCompile(userCodeText, "g")
	deviceInURL    = mustCompile(deviceWord, "")
	signinHost     = mustCompile(`^[a-z0-9-]+\.signin\.aws$`, "")
	redactedURL    = mustCompile(
		`[hH][tT][tT][pP][sS]://[^\s<>"']*(?:`+deviceWord+`|[uU][sS][eE][rR]_[cC][oO][dD][eE]=|[rR][eE][qQ][uU][eE][sS][tT]_[uU][rR][iI]=|\.[sS][iI][gG][nN][iI][nN]\.[aA][wW][sS])[^\s<>"']*`,
		"g",
	)
)

func isSigninURL(raw string) bool {
	rest := strings.TrimPrefix(raw, "https:")
	if len(rest) == len(raw) {
		return false
	}
	i := 0
	for i < len(rest) && (rest[i] == '/' || rest[i] == '\\') {
		i++
	}
	rest = rest[i:]
	end := strings.IndexAny(rest, "/\\?#")
	if end < 0 {
		end = len(rest)
	}
	authority := rest[:end]
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		if credentials := authority[:at]; credentials != "" && credentials != ":" {
			return false
		}
		authority = authority[at+1:]
	}
	host, port := authority, ""
	if colon := strings.IndexByte(authority, ':'); colon >= 0 {
		host, port = authority[:colon], authority[colon+1:]
	}
	if port != "" {
		for _, c := range []byte(port) {
			if c < '0' || c > '9' {
				return false
			}
		}
		digits := strings.TrimLeft(port, "0")
		if len(digits) > 5 {
			return false
		}
		if digits != "" && atoi(digits) > 65535 {
			return false
		}
	}
	return signinHost.Test(asciiLower(host))
}

func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

func atoi(digits string) int {
	n := 0
	for _, c := range []byte(digits) {
		n = n*10 + int(c-'0')
	}
	return n
}

func trimTrailingPunctuation(u string) string {
	return strings.TrimRight(u, ").,;:")
}

func ParseDeviceCode(text string) *DeviceCode {
	var urls []string
	seen := map[string]bool{}
	for _, match := range urlInText.MatchAll(text) {
		cleaned := trimTrailingPunctuation(match)
		if !seen[cleaned] {
			seen[cleaned] = true
			urls = append(urls, cleaned)
		}
	}
	find := func(test func(string) bool) (string, bool) {
		for _, u := range urls {
			if test(u) {
				return u, true
			}
		}
		return "", false
	}
	verificationURL, ok := find(userCodeInURL.Test)
	if !ok {
		verificationURL, ok = find(deviceInURL.Test)
	}
	if !ok {
		verificationURL, ok = find(isSigninURL)
	}
	if !ok && len(urls) == 1 {
		verificationURL, ok = urls[0], true
	}
	if !ok {
		return nil
	}
	var userCode string
	if m := userCodeInURL.Exec(verificationURL); m != nil && m.Groups[1] != nil {
		userCode = *m.Groups[1]
	} else if m := userCodeInText.Exec(urlInText.ReplaceLiteral(text, " ")); m != nil && m.Groups[0] != nil {
		userCode = *m.Groups[0]
	} else {
		return nil
	}
	return &DeviceCode{VerificationURL: verificationURL, UserCode: userCode}
}

func RedactDeviceCode(text string) string {
	return userCodeGlobal.ReplaceLiteral(redactedURL.ReplaceLiteral(text, "[url redacted]"), "[code redacted]")
}
