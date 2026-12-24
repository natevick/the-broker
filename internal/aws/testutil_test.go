package aws

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"broker/internal/jscompat"
)

type checks struct {
	t *testing.T
	n int
}

func (c *checks) ok(name string, cond bool, detail ...any) {
	c.t.Helper()
	c.n++
	if !cond {
		c.t.Errorf("[%d] %s %v", c.n, name, detail)
	}
}

func (c *checks) done(expected int) {
	c.t.Helper()
	if c.n != expected {
		c.t.Fatalf("harness defect: %d assertions executed, expected %d", c.n, expected)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	text := strings.TrimSpace(b.buf.String())
	if text == "" {
		return nil
	}
	return strings.Split(text, "\n")
}

type rig struct {
	t        *testing.T
	root     string
	config   string
	cacheDir string
	bin      string
	calls    string
	logs     *syncBuffer
	portal   *portalFake
	m        *Manager
}

func tokenName(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:]) + ".json"
}

func newRig(t *testing.T, script string, edit func(*Options)) *rig {
	t.Helper()
	root := t.TempDir()
	r := &rig{
		t:        t,
		root:     root,
		config:   filepath.Join(root, "aws", "config"),
		cacheDir: filepath.Join(root, "aws", "sso", "cache"),
		bin:      filepath.Join(root, "aws-bin"),
		calls:    filepath.Join(root, "aws-calls.log"),
		logs:     &syncBuffer{},
		portal:   &portalFake{},
	}
	t.Setenv("HOME", root)
	t.Setenv("AWS_HOME", filepath.Join(root, "aws"))
	t.Setenv("AWS_CONFIG_FILE", r.config)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(root, "aws", "credentials"))
	t.Setenv("AWS_SSO_CACHE_DIR", r.cacheDir)
	t.Setenv("AWS_PROFILE", "")
	if err := os.MkdirAll(r.cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if script != "" {
		r.writeBin(script)
	}
	opts := Options{
		ConfigFile:     r.config,
		SSOCacheDir:    r.cacheDir,
		Bin:            r.bin,
		TimeoutMs:      15000,
		LoginTimeoutMs: 660000,
		Stderr:         r.logs,
	}
	if edit != nil {
		edit(&opts)
	}
	var other http.RoundTripper = refusingTransport{}
	if opts.HTTP != nil && opts.HTTP.Transport != nil {
		other = opts.HTTP.Transport
	}
	opts.HTTP = &http.Client{Transport: &routedTransport{portal: r.portal, other: other}}
	r.m = New(opts)
	return r
}

func (r *rig) mintLines() []string {
	r.portal.mu.Lock()
	defer r.portal.mu.Unlock()
	out := make([]string, len(r.portal.seen))
	for i, q := range r.portal.seen {
		out[i] = "role=" + q.role + " account=" + q.account + " token=" + q.token
	}
	return out
}

func (r *rig) writeBin(script string) {
	r.t.Helper()
	text := strings.ReplaceAll(script, "@CALLS@", r.calls)
	if err := os.WriteFile(r.bin, []byte(text), 0o755); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) writeConfig(text string) {
	r.t.Helper()
	if err := os.WriteFile(r.config, []byte(text), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) tokenPath(session string) string {
	return filepath.Join(r.cacheDir, tokenName(session))
}

func (r *rig) writeToken(session string, fields *jscompat.Object) {
	r.t.Helper()
	text, err := jscompat.Marshal(fields)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(r.tokenPath(session), []byte(text), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) callLines() []string {
	data, err := os.ReadFile(r.calls)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

func obj(pairs ...any) *jscompat.Object {
	o := jscompat.NewObject()
	for i := 0; i < len(pairs); i += 2 {
		o.Set(pairs[i].(string), pairs[i+1])
	}
	return o
}

func isoIn(ms float64) string {
	text, _ := jscompat.ISOString(float64(nowMs()) + ms)
	return text
}

type stubTransport struct {
	mu      sync.Mutex
	seen    []seenRequest
	respond func(seenRequest) (*http.Response, error)
	entered chan struct{}
}

type seenRequest struct {
	url         string
	method      string
	contentType string
	body        string
}

func (s *stubTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(req.Body)
	seen := seenRequest{url: req.URL.String(), method: req.Method, contentType: req.Header.Get("Content-Type"), body: string(body)}
	s.mu.Lock()
	s.seen = append(s.seen, seen)
	respond := s.respond
	entered := s.entered
	s.mu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if respond == nil {
		return reply(500, "{}"), nil
	}
	return respond(seen)
}

func (s *stubTransport) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.seen)
}

func (s *stubTransport) reset(respond func(seenRequest) (*http.Response, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = nil
	s.respond = respond
}

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Status: fmt.Sprint(status), Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}
}

func nowMs() int64 { return time.Now().UnixMilli() }

type portalRequest struct {
	url     string
	method  string
	host    string
	role    string
	account string
	token   string
	accept  string
}

type portalFake struct {
	mu      sync.Mutex
	seen    []portalRequest
	respond func(portalRequest) (*http.Response, error)
	delay   time.Duration
}

func (p *portalFake) setRespond(respond func(portalRequest) (*http.Response, error)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.respond = respond
}

func (p *portalFake) serve(req *http.Request) (*http.Response, error) {
	q := portalRequest{
		url:     req.URL.String(),
		method:  req.Method,
		host:    req.URL.Host,
		role:    req.URL.Query().Get("role_name"),
		account: req.URL.Query().Get("account_id"),
		token:   req.Header.Get("x-amz-sso_bearer_token"),
		accept:  req.Header.Get("Accept"),
	}
	p.mu.Lock()
	p.seen = append(p.seen, q)
	respond := p.respond
	delay := p.delay
	p.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if respond != nil {
		return respond(q)
	}
	return reply(200, grantedBody(q.role, q.account, nowMs()+3_600_000)), nil
}

func grantedBody(role, account string, expiration int64) string {
	return fmt.Sprintf(`{"roleCredentials":{"accessKeyId":"AKIA-%s-%s","secretAccessKey":"S","sessionToken":"T","expiration":%d}}`, role, account, expiration)
}

type routedTransport struct {
	portal *portalFake
	other  http.RoundTripper
}

func (t *routedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.HasPrefix(req.URL.Host, "portal.sso.") {
		return t.portal.serve(req)
	}
	return t.other.RoundTrip(req)
}

type refusingTransport struct{}

func (refusingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("unexpected request to %s", req.URL.Host)
}
