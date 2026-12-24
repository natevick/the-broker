package gcp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"broker/internal/aws"
	"broker/internal/childproc"
	"broker/internal/gcpname"
	"broker/internal/jscompat"
)

const (
	maxIAMBody   = 1024 * 1024
	maxErrorBody = 64 * 1024
	maxToolOut   = 64 * 1024
)

const roleHint = " (the account the broker signed in with needs the Service Account Token Creator role on this service account)"

var tokenText = mustCompile(`^[A-Za-z0-9._~+/=-]+$`, "")

func validToken(s string) bool { return len(s) <= maxOperatorToken && tokenText.Test(s) }

func (m *Manager) timeout() time.Duration {
	ms := m.opts.TimeoutMs
	if math.IsNaN(ms) || ms < 1 || ms > maxTimerDelayMs {
		return 15 * time.Second
	}
	return time.Duration(ms * float64(time.Millisecond))
}

func (m *Manager) fail(p Profile, detail string) error {
	name := p.Name
	return &Error{&name, "GCP token mint failed for '" + p.Name + "' (" + p.ServiceAccount + "): " + jscompat.Slice(detail, 0, maxFailureText)}
}

func (m *Manager) scrubAll(text string, tokens ...string) string {
	for _, token := range tokens {
		text = aws.Scrub(text, token)
	}
	return aws.Scrub(text, "")
}

func (m *Manager) operatorToken(p Profile) (string, error) {
	res := childproc.Run(childproc.Spec{
		File:      m.opts.Bin,
		Args:      []string{"auth", "print-access-token"},
		Env:       m.operatorEnv(),
		Dir:       "/",
		Timeout:   m.timeout(),
		MaxBuffer: maxToolOut,
		Stdin:     childproc.StdinIgnore,
	})
	if res.SpawnErr != nil {
		return "", m.fail(p, "could not run "+m.opts.Bin+": "+m.scrubAll(res.SpawnErr.Error()))
	}
	token := jscompat.Trim(res.Stdout)
	if res.Failed {
		tail := jscompat.Trim(res.Stderr)
		detail := "the operator's gcloud could not print an access token (exit " + strconv.Itoa(res.ExitCode) + "). Log in with: broker-run --gcp-login"
		if tail != "" {
			detail += ": " + m.scrubAll(jscompat.Slice(tail, -maxFailureText, jscompat.Len(tail)), token)
		}
		return "", m.fail(p, detail)
	}
	if !validToken(token) {
		return "", m.fail(p, "gcloud auth print-access-token did not print an access token. Log in with: broker-run --gcp-login")
	}
	return token, nil
}

func (m *Manager) generate(p Profile, operator string) (Token, error) {
	if !gcpname.ValidServiceAccount(p.ServiceAccount) {
		return Token{}, m.fail(p, "the service account is not a valid email")
	}
	ctx, cancel := context.WithTimeout(context.Background(), m.timeout())
	defer cancel()
	body := jscompat.NewObject()
	body.Set("scope", []any{cloudPlatform})
	body.Set("lifetime", lifetimeSeconds)
	payload, err := jscompat.Marshal(body)
	if err != nil {
		return Token{}, m.fail(p, "the request could not be built")
	}
	target := m.opts.IAMURL + "/v1/projects/-/serviceAccounts/" + url.PathEscape(p.ServiceAccount) + ":generateAccessToken"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(jscompat.ToUTF8(payload)))
	if err != nil {
		return Token{}, m.fail(p, "the request could not be built")
	}
	req.Header.Set("Authorization", "Bearer "+operator)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	client := *m.opts.HTTP
	client.CheckRedirect = aws.RefuseRedirect
	res, err := client.Do(req)
	if err != nil {
		return Token{}, m.fail(p, m.scrubAll(transportMessage(err, ctx), operator))
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		detail := "IAM Credentials answered HTTP " + strconv.Itoa(res.StatusCode)
		raw, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
		message := errorMessage(raw)
		hint := ""
		if res.StatusCode == http.StatusForbidden && strings.Contains(message, "iam.serviceAccounts.getAccessToken") {
			hint = roleHint
		}
		if message != "" {
			detail += ": " + jscompat.Slice(m.scrubAll(message, operator), 0, maxFailureText-jscompat.Len(detail+": "+hint))
		}
		detail += hint
		return Token{}, m.fail(p, detail)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxIAMBody+1))
	if err != nil {
		return Token{}, m.fail(p, "the response could not be read")
	}
	if len(raw) > maxIAMBody {
		return Token{}, m.fail(p, "the response is larger than 1 MiB")
	}
	return m.parseToken(p, raw, operator)
}

func transportMessage(err error, ctx context.Context) string {
	if ctx.Err() == context.DeadlineExceeded {
		return "the request timed out"
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err.Error()
	}
	return err.Error()
}

func errorMessage(raw []byte) string {
	parsed, err := jscompat.Parse(jscompat.DecodeUTF8(raw))
	if err != nil {
		return ""
	}
	obj, ok := parsed.(*jscompat.Object)
	if !ok {
		return ""
	}
	if nested, ok := fieldOf(obj, "error").(*jscompat.Object); ok {
		if message, ok := fieldOf(nested, "message").(string); ok {
			return message
		}
	}
	if message, ok := fieldOf(obj, "error_description").(string); ok {
		return message
	}
	message, _ := fieldOf(obj, "message").(string)
	return message
}

func fieldOf(obj *jscompat.Object, key string) any {
	v, _ := obj.Get(key)
	return v
}

func (m *Manager) parseToken(p Profile, raw []byte, operator string) (Token, error) {
	parsed, err := jscompat.Parse(jscompat.DecodeUTF8(raw))
	if err != nil {
		return Token{}, m.fail(p, "IAM Credentials returned non-JSON")
	}
	obj, ok := parsed.(*jscompat.Object)
	if !ok {
		return Token{}, m.fail(p, "IAM Credentials response incomplete")
	}
	value, _ := fieldOf(obj, "accessToken").(string)
	expire, _ := fieldOf(obj, "expireTime").(string)
	if !validToken(value) || expire == "" {
		return Token{}, m.fail(p, "IAM Credentials response incomplete")
	}
	expiresAt := jscompat.ParseDate(expire)
	if math.IsNaN(expiresAt) {
		return Token{}, m.fail(p, "IAM Credentials returned an expireTime that is not a date")
	}
	now := m.opts.Now()
	if ceiling := now + maxLifetimeMs; expiresAt > ceiling {
		expiresAt = ceiling
	}
	if expiresAt-now <= expiryBufferMs {
		return Token{}, m.fail(p, "IAM Credentials returned a token that is about to expire")
	}
	return Token{Value: value, ExpiresAt: expiresAt}, nil
}

func (m *Manager) Mint(p Profile) (Token, error) {
	key := p.ServiceAccount
	m.mu.Lock()
	if hit, ok := m.cache[key]; ok && hit.expiresAt-m.opts.Now() > expiryBufferMs {
		token := Token{Value: hit.token, ExpiresAt: hit.expiresAt}
		m.mu.Unlock()
		return token, nil
	}
	delete(m.cache, key)
	if existing, ok := m.minting[key]; ok {
		m.mu.Unlock()
		<-existing.done
		return existing.token, existing.err
	}
	f := &flight{done: make(chan struct{})}
	m.minting[key] = f
	generation := m.generation
	m.mu.Unlock()

	f.token, f.err = m.doMint(p, key, generation)

	m.mu.Lock()
	delete(m.minting, key)
	m.mu.Unlock()
	close(f.done)
	return f.token, f.err
}

func (m *Manager) doMint(p Profile, key string, generation uint64) (Token, error) {
	operator, err := m.operatorToken(p)
	if err != nil {
		return Token{}, err
	}
	token, err := m.generate(p, operator)
	if err != nil {
		return Token{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.generation != generation {
		return Token{}, m.fail(p, "the broker entered lockdown while this token was being minted")
	}
	m.cache[key] = cacheEntry{token: token.Value, expiresAt: token.ExpiresAt}
	return token, nil
}
