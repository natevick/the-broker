package aws

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"broker/internal/jscompat"
)

const (
	portalTokenHeader = "x-amz-sso_bearer_token"
	maxPortalBody     = 1024 * 1024
	maxErrorBody      = 64 * 1024
	maxFailureText    = 300
)

var tokenShaped = mustCompile(`[A-Za-z0-9+/=_.:~-]{20,}`, "g")

func scrub(text, token string) string {
	if token != "" {
		text = strings.ReplaceAll(text, token, "[redacted]")
	}
	return tokenShaped.ReplaceLiteral(text, "[redacted]")
}

func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func portalMessage(raw []byte) string {
	parsed, err := jscompat.Parse(jscompat.DecodeUTF8(raw))
	if err != nil {
		return ""
	}
	obj, ok := parsed.(*jscompat.Object)
	if !ok {
		return ""
	}
	message, _ := field(obj, "message").(string)
	return message
}

func (m *Manager) fetchRoleCredentials(p *Profile, token string) (string, error) {
	name := p.Name
	fail := func(detail string) error {
		return &Error{&name, "aws sso get-role-credentials failed for '" + name + "': " + jscompat.Slice(detail, 0, maxFailureText)}
	}
	base, ok := m.opts.PortalURL(p.SSORegion)
	if !ok {
		return "", fail("the SSO region is not a plain region name")
	}
	ctx := context.Background()
	if limit := execTimeout(m.opts.TimeoutMs); limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, limit)
		defer cancel()
	}
	target := base + "?role_name=" + url.QueryEscape(string(jscompat.ToUTF8(p.RoleName))) + "&account_id=" + url.QueryEscape(string(jscompat.ToUTF8(p.AccountID)))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", fail("the request could not be built")
	}
	req.Header.Set(portalTokenHeader, string(jscompat.ToUTF8(token)))
	req.Header.Set("Accept", "application/json")
	client := *m.opts.HTTP
	client.CheckRedirect = refuseRedirect
	res, err := client.Do(req)
	if err != nil {
		return "", fail(scrub(transportMessage(err, ctx), token))
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		detail := "SSO portal answered HTTP " + strconv.Itoa(res.StatusCode)
		raw, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
		if message := portalMessage(raw); message != "" {
			detail += ": " + scrub(message, token)
		}
		return "", fail(detail)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxPortalBody+1))
	if err != nil {
		return "", fail("the response could not be read")
	}
	if len(raw) > maxPortalBody {
		return "", fail("the response is larger than 1 MiB")
	}
	return jscompat.DecodeUTF8(raw), nil
}

func cacheKey(p *Profile) string {
	return p.Name + "\x00" + p.AccountID + "\x00" + p.RoleName
}

func (m *Manager) MintFor(p *Profile) (*jscompat.Object, error) {
	key := cacheKey(p)
	m.mu.Lock()
	if hit, ok := m.cache[key]; ok && hit.expiresAt-m.opts.Now() > expiryBufferMs {
		creds := hit.creds.Clone()
		m.mu.Unlock()
		return creds, nil
	}
	delete(m.cache, key)
	if existing, ok := m.minting[key]; ok {
		m.mu.Unlock()
		<-existing.done
		return cloneOrNil(existing.creds), existing.err
	}
	f := &flight{done: make(chan struct{})}
	m.minting[key] = f
	m.mu.Unlock()

	f.creds, f.err = m.doMint(p, key)

	m.mu.Lock()
	delete(m.minting, key)
	m.mu.Unlock()
	close(f.done)
	return cloneOrNil(f.creds), f.err
}

func cloneOrNil(o *jscompat.Object) *jscompat.Object {
	if o == nil {
		return nil
	}
	return o.Clone()
}

func loginHint(sessionName string) string {
	return "broker-run --aws-login " + sessionName + "\n  (or, on the broker host: aws sso login --sso-session " + sessionName + " --use-device-code --no-browser)"
}

func (m *Manager) doMint(p *Profile, key string) (*jscompat.Object, error) {
	name := p.Name
	entry := m.readSsoToken(p.SessionName, p.StartURL)
	hint := loginHint(p.SessionName)
	if entry == nil {
		return nil, &Error{&name, "No cached SSO token for sso-session '" + p.SessionName + "'. Refresh with:\n  " + hint}
	}
	accessToken := field(entry.cache, "accessToken")
	expiresAt := dateOf(field(entry.cache, "expiresAt"))
	if expiresAt-m.opts.Now() < expiryBufferMs {
		refreshed, err := m.refreshSsoToken(entry.path, entry.cache)
		if err != nil {
			return nil, err
		}
		if refreshed != nil {
			accessToken = field(refreshed, "accessToken")
			expiresAt = dateOf(field(refreshed, "expiresAt"))
		}
	}
	if !(expiresAt > m.opts.Now()) {
		return nil, &Error{&name, "SSO session '" + p.SessionName + "' expired and could not be refreshed. Refresh with:\n  " + hint}
	}

	token := stringOf(accessToken)
	stdout, err := m.fetchRoleCredentials(p, token)
	if err != nil {
		return nil, err
	}

	parsed, err := jscompat.Parse(stdout)
	if err != nil {
		return nil, &Error{&name, "aws sso get-role-credentials returned non-JSON for '" + name + "'"}
	}
	if parsed == nil {
		return nil, typeError("roleCredentials")
	}
	var rc *jscompat.Object
	if top, ok := parsed.(*jscompat.Object); ok {
		rc, _ = field(top, "roleCredentials").(*jscompat.Object)
	}
	if rc == nil || !truthyValue(field(rc, "accessKeyId")) || !truthyValue(field(rc, "secretAccessKey")) || !truthyValue(field(rc, "sessionToken")) {
		return nil, &Error{&name, "aws sso get-role-credentials response incomplete for '" + name + "'"}
	}

	creds := jscompat.NewObject()
	creds.Set("AWS_ACCESS_KEY_ID", stringOf(field(rc, "accessKeyId")))
	creds.Set("AWS_SECRET_ACCESS_KEY", stringOf(field(rc, "secretAccessKey")))
	creds.Set("AWS_SESSION_TOKEN", stringOf(field(rc, "sessionToken")))
	if truthy(p.Region) {
		creds.Set("AWS_DEFAULT_REGION", *p.Region)
	}
	expiration := m.opts.Now() + defaultStsLifeMs
	if given := field(rc, "expiration"); given != nil {
		expiration = numberOf(given)
	}
	m.mu.Lock()
	m.cache[key] = cacheEntry{creds: creds, expiresAt: expiration}
	m.mu.Unlock()
	return creds, nil
}

type TypeError struct{ Message string }

func (e *TypeError) Error() string { return e.Message }

func typeError(property string) error {
	return &TypeError{"Cannot read properties of null (reading '" + property + "')"}
}

func execTimeout(ms float64) time.Duration {
	if !(ms > 0) {
		return 0
	}
	return time.Duration(ms * float64(time.Millisecond))
}
