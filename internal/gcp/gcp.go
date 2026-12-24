package gcp

import (
	"io"
	"net/http"
	"os"
	"os/user"
	"runtime"
	"strings"
	"sync"
	"time"

	"broker/internal/aws"
	"broker/internal/config"
	"broker/internal/jscompat"
)

const (
	expiryBufferMs   = 60_000
	maxLifetimeMs    = 3_600_000
	defaultPath      = "/usr/local/bin:/usr/bin:/bin"
	defaultIAMBase   = "https://iamcredentials.googleapis.com"
	cloudPlatform    = "https://www.googleapis.com/auth/cloud-platform"
	lifetimeSeconds  = "3600s"
	maxFailureText   = 300
	maxTimerDelayMs  = 2147483647
	tokenDirPrefix   = "broker-gcp-"
	defaultSudo      = "sudo"
	helperTimeout    = 15 * time.Second
	sweepTimeout     = 30 * time.Second
	maxOperatorToken = 4096
)

var CredentialNames = []string{"CLOUDSDK_AUTH_ACCESS_TOKEN_FILE", "CLOUDSDK_CONFIG", "CLOUDSDK_CORE_PROJECT", "GOOGLE_OAUTH_ACCESS_TOKEN"}

type Profile struct {
	Name           string
	ServiceAccount string
	Project        string
}

type Error struct {
	Profile *string
	Message string
}

func (e *Error) Error() string { return e.Message }

type Options struct {
	Bin            string
	ConfigDir      string
	IAMURL         string
	TokenBase      string
	RunnerUser     string
	Sudo           string
	TimeoutMs      float64
	LoginTimeoutMs float64
	Getenv         func(string) string
	Home           func() string
	Now            func() float64
	Stderr         io.Writer
	HTTP           *http.Client
	GOOS           string
}

type Manager struct {
	opts Options

	mu         sync.Mutex
	cache      map[string]cacheEntry
	minting    map[string]*flight
	generation uint64
	login      *loginState
	tempBase   string
	logMu      sync.Mutex
}

type cacheEntry struct {
	token     string
	expiresAt float64
}

type flight struct {
	done  chan struct{}
	token Token
	err   error
}

type Token struct {
	Value     string
	ExpiresAt float64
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
		Bin:            cfg.GcpBin,
		ConfigDir:      cfg.GcpConfigDir,
		TokenBase:      cfg.GcpTokenBase,
		RunnerUser:     cfg.RunnerUser,
		TimeoutMs:      cfg.GcpTimeoutMs,
		LoginTimeoutMs: cfg.GcpLoginTimeout,
		Stderr:         stderr,
	}
	if cfg.GcpIAMURL != "" {
		if base, ok := aws.LoopbackURL(cfg.GcpIAMURL); ok {
			opts.IAMURL = base
		} else {
			_, _ = io.WriteString(stderr, "[gcp] GCP_IAM_CREDENTIALS_URL ignored: it must be an http(s) URL on a loopback address\n")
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
		opts.HTTP = aws.NewHTTPClient()
	}
	if opts.IAMURL == "" {
		opts.IAMURL = defaultIAMBase
	}
	opts.IAMURL = strings.TrimRight(opts.IAMURL, "/")
	if opts.Sudo == "" {
		opts.Sudo = defaultSudo
	}
	if opts.Bin == "" {
		opts.Bin = "gcloud"
	}
	if opts.GOOS == "" {
		opts.GOOS = runtime.GOOS
	}
	return &Manager{opts: opts, cache: map[string]cacheEntry{}, minting: map[string]*flight{}}
}

func (m *Manager) logf(line string) {
	m.logMu.Lock()
	defer m.logMu.Unlock()
	_, _ = io.WriteString(m.opts.Stderr, line+"\n")
}

func (m *Manager) path() string {
	if path := m.opts.Getenv("PATH"); path != "" {
		return path
	}
	return defaultPath
}

func (m *Manager) operatorEnv() []string {
	return []string{
		"PATH=" + m.path(),
		"HOME=" + m.opts.Home(),
		"CLOUDSDK_CONFIG=" + m.opts.ConfigDir,
		"CLOUDSDK_CORE_DISABLE_PROMPTS=1",
		"CLOUDSDK_CORE_DISABLE_USAGE_REPORTING=true",
	}
}

func (m *Manager) FlushCache() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.cache)
	m.cache = map[string]cacheEntry{}
	m.generation++
	return n
}

func Describe(p Profile) string {
	return p.Name + " → " + p.ServiceAccount + " " + p.Project
}

func mustCompile(source, flags string) *jscompat.Regexp {
	re, err := jscompat.Compile(source, flags)
	if err != nil {
		panic(err)
	}
	return re
}
