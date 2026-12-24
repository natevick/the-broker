package aws

import (
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"sync"
	"time"

	"broker/internal/config"
	"broker/internal/jscompat"
)

const (
	expiryBufferMs   = 60_000
	defaultStsLifeMs = 3_600_000
	defaultPath      = "/usr/local/bin:/usr/bin:/bin"
	maxTimerDelayMs  = 2147483647
)

var CredentialNames = []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"}

type Error struct {
	Profile *string
	Message string
}

func (e *Error) Error() string { return e.Message }

type Options struct {
	ConfigFile     string
	SSOCacheDir    string
	Bin            string
	TimeoutMs      float64
	LoginTimeoutMs float64
	Getenv         func(string) string
	Home           func() string
	Now            func() float64
	Stderr         io.Writer
	HTTP           *http.Client
	OIDCURL        func(region string) (string, bool)
	PortalURL      func(region string) (string, bool)
}

type Manager struct {
	opts Options

	mu      sync.Mutex
	cache   map[string]cacheEntry
	minting map[string]*flight
	refresh map[string]*flight
	logins  map[string]*loginFlight
	logMu   sync.Mutex
}

type cacheEntry struct {
	creds     *jscompat.Object
	expiresAt float64
}

type flight struct {
	waiters int
	done    chan struct{}
	creds   *jscompat.Object
	token   *jscompat.Object
	err     error
}

func homeDir() string {
	if h := os.Getenv("HOME"); h != "" {
		return h
	}
	if u, err := user.Current(); err == nil {
		return u.HomeDir
	}
	return ""
}

func FromConfig(cfg *config.Config, stderr io.Writer) *Manager {
	opts := Options{
		ConfigFile:     cfg.AwsConfigFile,
		SSOCacheDir:    cfg.AwsSSOCacheDir,
		Bin:            cfg.AwsBin,
		TimeoutMs:      cfg.AwsTimeoutMs,
		LoginTimeoutMs: cfg.AwsLoginTimeout,
		Stderr:         stderr,
	}
	if cfg.AwsPortalURL != "" {
		if base, ok := loopbackURL(cfg.AwsPortalURL); ok {
			opts.PortalURL = portalURLAt(base)
		} else {
			_, _ = io.WriteString(stderr, "[aws] AWS_SSO_PORTAL_URL ignored: it must be an http(s) URL on a loopback address\n")
		}
	}
	return New(opts)
}

func New(opts Options) *Manager {
	if opts.Getenv == nil {
		opts.Getenv = os.Getenv
	}
	if opts.Home == nil {
		opts.Home = homeDir
	}
	if opts.Now == nil {
		opts.Now = func() float64 { return float64(time.Now().UnixMilli()) }
	}
	if opts.Stderr == nil {
		opts.Stderr = io.Discard
	}
	if opts.HTTP == nil {
		opts.HTTP = newHTTPClient()
	}
	if opts.OIDCURL == nil {
		opts.OIDCURL = oidcURL
	}
	if opts.PortalURL == nil {
		opts.PortalURL = portalURL
	}
	return &Manager{
		opts:    opts,
		cache:   map[string]cacheEntry{},
		minting: map[string]*flight{},
		refresh: map[string]*flight{},
		logins:  map[string]*loginFlight{},
	}
}

func (m *Manager) logf(line string) {
	m.logMu.Lock()
	defer m.logMu.Unlock()
	_, _ = io.WriteString(m.opts.Stderr, line+"\n")
}

func (m *Manager) childEnv() []string {
	path := m.opts.Getenv("PATH")
	if path == "" {
		path = defaultPath
	}
	return []string{"PATH=" + path, "HOME=" + m.opts.Home()}
}

func (m *Manager) ListProfiles() []*Profile { return ListProfilesFile(m.opts.ConfigFile) }

func (m *Manager) ResolveProfile(name string) *Profile {
	return ResolveProfileFile(m.opts.ConfigFile, name)
}

func (m *Manager) ResolveSSOSession(name string) *SSOSession {
	return ResolveSSOSessionFile(m.opts.ConfigFile, name)
}

func (m *Manager) ListSSOSessions() []string { return ListSSOSessionsFile(m.opts.ConfigFile) }

func (m *Manager) FlushCache() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.cache)
	m.cache = map[string]cacheEntry{}
	return n
}

func Describe(p *Profile) string {
	return p.Name + " → " + p.AccountID + " " + p.RoleName
}

func truthyValue(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case float64:
		return t != 0 && !math.IsNaN(t)
	case string:
		return t != ""
	}
	return true
}

func timeClip(t float64) float64 {
	if math.IsNaN(t) || math.Abs(t) > 8.64e15 {
		return math.NaN()
	}
	return math.Trunc(t) + 0
}

func dateOf(v any) float64 {
	switch t := v.(type) {
	case string:
		return jscompat.ParseDate(t)
	case float64:
		return timeClip(t)
	case bool:
		if t {
			return 1
		}
		return 0
	}
	return math.NaN()
}

func numberOf(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case string:
		return jscompat.ToNumber(t)
	case bool:
		if t {
			return 1
		}
		return 0
	case nil:
		return 0
	}
	return math.NaN()
}

func stringOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return jscompat.ToString(v)
}

func timerDelay(ms float64) time.Duration {
	if math.IsNaN(ms) || ms < 1 || ms > maxTimerDelayMs {
		ms = 1
	}
	return time.Duration(math.Trunc(ms)) * time.Millisecond
}

func mustCompile(source, flags string) *jscompat.Regexp {
	re, err := jscompat.Compile(source, flags)
	if err != nil {
		panic(err)
	}
	return re
}

var regionName = mustCompile(`^[a-z0-9-]+$`, "")

func oidcURL(region string) (string, bool) {
	if !regionName.Test(region) {
		return "", false
	}
	return "https://oidc." + region + ".amazonaws.com/token", true
}

func portalURL(region string) (string, bool) {
	return portalURLAt("https://portal.sso." + region + ".amazonaws.com/federation/credentials")(region)
}

func portalURLAt(base string) func(region string) (string, bool) {
	return func(region string) (string, bool) {
		if !regionName.Test(region) {
			return "", false
		}
		return base, true
	}
}

func loopbackURL(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	host := u.Hostname()
	if ip := net.ParseIP(host); (ip == nil || !ip.IsLoopback()) && host != "localhost" {
		return "", false
	}
	return raw, true
}
