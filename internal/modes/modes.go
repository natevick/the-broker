package modes

import (
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

type Mode string

const (
	Normal   Mode = "normal"
	Bypass   Mode = "bypass"
	Lockdown Mode = "lockdown"
)

type Status struct {
	Mode      Mode
	ExpiresAt *int64
}

type Manager struct {
	Clock func() int64
	Log   io.Writer

	mu     sync.Mutex
	mode   Mode
	expiry *int64
	hooks  []func()
}

func New() *Manager {
	return &Manager{Clock: func() int64 { return time.Now().UnixMilli() }, Log: os.Stderr, mode: Normal}
}

func (m *Manager) currentLocked() Mode {
	if m.mode == Bypass && m.expiry != nil && *m.expiry != 0 && m.Clock() > *m.expiry {
		m.mode = Normal
		m.expiry = nil
	}
	return m.mode
}

func (m *Manager) Current() Mode {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.currentLocked()
}

func (m *Manager) Bypass(ms int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mode = Bypass
	expiry := m.Clock() + ms
	m.expiry = &expiry
}

func (m *Manager) Lockdown() {
	m.mu.Lock()
	m.mode = Lockdown
	m.expiry = nil
	hooks := append([]func(){}, m.hooks...)
	m.mu.Unlock()
	for _, fn := range hooks {
		m.runHook(fn)
	}
}

func (m *Manager) runHook(fn func()) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintln(m.Log, "[modes] lockdown hook failed:", r)
		}
	}()
	fn()
}

func (m *Manager) OnEnterLockdown(fn func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hooks = append(m.hooks, fn)
}

func (m *Manager) Revert() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.mode = Normal
	m.expiry = nil
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	mode := m.currentLocked()
	var expiresAt *int64
	if m.expiry != nil {
		v := *m.expiry
		expiresAt = &v
	}
	return Status{Mode: mode, ExpiresAt: expiresAt}
}
