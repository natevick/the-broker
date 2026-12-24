package op

import (
	"io"
	"os"
	"strings"
	"sync"

	"broker/internal/config"
	"broker/internal/grants"
	"broker/internal/jscompat"
)

const (
	Concealed = "<concealed by 1Password>"
	dayMs     = 86_400_000
)

type Error struct {
	Key     *string
	Message string
}

func (e *Error) Error() string { return e.Message }

type SecretResolveError struct{ Message string }

func (e *SecretResolveError) Error() string { return e.Message }

type Profile struct {
	Name    string
	Account string
	Token   string
	EnvID   string
}

type Registry struct {
	Profiles map[string]Profile
	Warnings []string
}

type heldEnv struct {
	env       *jscompat.Object
	expiresAt float64
}

type heldSecret struct {
	value     string
	expiresAt float64
}

type flight struct {
	done chan struct{}
	env  *jscompat.Object
	err  error
}

type SecretStats struct{ Hits, Misses, Fallbacks int }

type Manager struct {
	Now    func() float64
	Stderr io.Writer

	cfg      *config.Config
	lookup   config.Lookup
	registry Registry

	logMu sync.Mutex
	mu    sync.Mutex

	held           map[string]heldEnv
	inflight       map[string]*flight
	cooldowns      map[string]float64
	readLog        *readLog
	generation     int
	heldSecrets    map[string]heldSecret
	secretInflight map[string]*flight
	stats          SecretStats
}

func Canon(s string) string { return grants.Canon(s) }

func asciiLower(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			return strings.Map(func(r rune) rune {
				if r >= 'A' && r <= 'Z' {
					return r + ('a' - 'A')
				}
				return r
			}, s)
		}
	}
	return s
}

func mustCompile(source string) *jscompat.Regexp {
	re, err := jscompat.Compile(source, "")
	if err != nil {
		panic(err)
	}
	return re
}

var (
	tokenKey   = mustCompile(`^OP_ACCOUNT_(.+)_TOKEN$`)
	accountKey = mustCompile(`^OP_PROFILE_(.+)_ACCOUNT$`)
	envKey     = mustCompile(`^OP_PROFILE_(.+)_ENV$`)
)

type rawProfile struct {
	account string
	envID   string
}

func LoadProfiles(environ []string) Registry {
	tokens := map[string]string{}
	var order []string
	raw := map[string]*rawProfile{}
	entry := func(name string) *rawProfile {
		if e, ok := raw[name]; ok {
			return e
		}
		e := &rawProfile{}
		raw[name] = e
		order = append(order, name)
		return e
	}
	seen := map[string]bool{}
	for _, pair := range environ {
		eq := strings.IndexByte(pair, '=')
		if eq <= 0 {
			continue
		}
		key, value := pair[:eq], pair[eq+1:]
		if seen[key] {
			continue
		}
		seen[key] = true
		if value == "" {
			continue
		}
		if m := tokenKey.Exec(key); m != nil {
			tokens[Canon(*m.Groups[1])] = value
		} else if m := accountKey.Exec(key); m != nil {
			entry(Canon(*m.Groups[1])).account = Canon(value)
		} else if m := envKey.Exec(key); m != nil {
			entry(Canon(*m.Groups[1])).envID = value
		}
	}

	registry := Registry{Profiles: map[string]Profile{}, Warnings: []string{}}
	for _, name := range order {
		p := raw[name]
		upper := jscompat.ToUpper(name)
		if p.account == "" {
			registry.Warnings = append(registry.Warnings, "profile '"+name+"': missing OP_PROFILE_"+upper+"_ACCOUNT — excluded")
			continue
		}
		if p.envID == "" {
			registry.Warnings = append(registry.Warnings, "profile '"+name+"': missing OP_PROFILE_"+upper+"_ENV — excluded")
			continue
		}
		token, ok := tokens[p.account]
		if !ok || token == "" {
			registry.Warnings = append(registry.Warnings, "profile '"+name+"': references account '"+p.account+"' but OP_ACCOUNT_"+jscompat.ToUpper(p.account)+"_TOKEN is not set — excluded")
			continue
		}
		registry.Profiles[name] = Profile{Name: name, Account: p.account, Token: token, EnvID: p.envID}
	}
	return registry
}

func New(cfg *config.Config, environ []string, stderr io.Writer) *Manager {
	if stderr == nil {
		stderr = os.Stderr
	}
	m := &Manager{
		Now:            func() float64 { return float64(nowMillis()) },
		Stderr:         stderr,
		cfg:            cfg,
		lookup:         cfg.Lookup,
		registry:       LoadProfiles(environ),
		held:           map[string]heldEnv{},
		inflight:       map[string]*flight{},
		cooldowns:      map[string]float64{},
		heldSecrets:    map[string]heldSecret{},
		secretInflight: map[string]*flight{},
	}
	for _, w := range m.registry.Warnings {
		m.Warn("[op] " + w)
	}
	return m
}

func (m *Manager) Warn(line string) {
	m.logMu.Lock()
	defer m.logMu.Unlock()
	_, _ = io.WriteString(m.Stderr, line+"\n")
}

func (m *Manager) ListProfiles() []string {
	names := make([]string, 0, len(m.registry.Profiles))
	for name := range m.registry.Profiles {
		names = append(names, name)
	}
	jscompat.SortUnits(names)
	return names
}

func (m *Manager) Warnings() []string { return m.registry.Warnings }

func (m *Manager) GetProfile(name string) (Profile, bool) {
	p, ok := m.registry.Profiles[Canon(name)]
	return p, ok
}

func (m *Manager) intEnv(name string, fallback float64) float64 {
	return config.IntEnv(m.lookup, name, fallback)
}

func (m *Manager) holdTTL() float64 { return m.intEnv("OP_READ_HOLD_TTL_MS", 300_000) }

func (m *Manager) SecretHoldTTL() float64 { return m.intEnv("OP_SECRET_HOLD_TTL_MS", 600_000) }

func (m *Manager) budgetMax() float64 { return m.intEnv("OP_READ_BUDGET", 60) }

func (m *Manager) budgetWindow() float64 { return m.intEnv("OP_READ_BUDGET_WINDOW_MS", 600_000) }

func (m *Manager) cooldown() float64 { return m.intEnv("OP_RATE_LIMIT_COOLDOWN_MS", 900_000) }

func (m *Manager) dailyMax(account string) float64 {
	return m.intEnv("OP_ACCOUNT_"+jscompat.ToUpper(account)+"_DAILY_READS", m.intEnv("OP_READ_DAILY_BUDGET", 800))
}

func (m *Manager) now() float64 { return m.Now() }

func (m *Manager) Status() *jscompat.Object {
	profiles := []any{}
	for _, name := range m.ListProfiles() {
		p := m.registry.Profiles[name]
		o := jscompat.NewObject()
		o.Set("name", name)
		o.Set("account", p.Account)
		o.Set("environmentId", p.EnvID)
		profiles = append(profiles, o)
	}
	warnings := make([]any, len(m.registry.Warnings))
	for i, w := range m.registry.Warnings {
		warnings[i] = w
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	reads := jscompat.NewObject()
	now := m.now()
	for _, account := range m.loadReadLogLocked().accounts() {
		count := 0
		for _, t := range m.readLog.times[account] {
			if now-t < 600_000 {
				count++
			}
		}
		reads.Set(account, float64(count))
	}
	hold := jscompat.NewObject()
	hold.Set("ttlMs", m.SecretHoldTTL())
	hold.Set("held", float64(len(m.heldSecrets)))
	hold.Set("hits", float64(m.stats.Hits))
	hold.Set("misses", float64(m.stats.Misses))
	hold.Set("fallbacks", float64(m.stats.Fallbacks))
	hold.Set("readsLast10m", reads)
	status := jscompat.NewObject()
	status.Set("profiles", profiles)
	status.Set("warnings", warnings)
	status.Set("secretHold", hold)
	return status
}
