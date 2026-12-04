package main

import (
	"encoding/json"
	"os"
	"sync"
	"time"
)

const (
	auditOpen        = "open"
	auditInputEnable = "input-enable"
	auditClose       = "close"
)

type AuditEntry struct {
	Time       time.Time `json:"time"`
	Event      string    `json:"event"`
	Credential string    `json:"credential"`
	Node       string    `json:"node"`
	Machine    string    `json:"machine"`
	Pane       string    `json:"pane"`
	Mode       string    `json:"mode"`
	DurationMs *int64    `json:"durationMs,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	Label      string    `json:"label,omitempty"`
	Cwd        string    `json:"cwd,omitempty"`
	Kind       string    `json:"kind,omitempty"`
	AlertID    string    `json:"alertId,omitempty"`
	PromptLen  *int      `json:"promptLength,omitempty"`
	Result     string    `json:"result,omitempty"`
	Lines      *int      `json:"lines,omitempty"`
	Bytes      *int      `json:"bytes,omitempty"`
}

type TerminalAudit struct {
	mu    sync.Mutex
	f     *os.File
	clock func() time.Time
}

func openTerminalAudit(path string, clock func() time.Time) (*TerminalAudit, error) {
	if info, err := os.Stat(path); err == nil {
		if err := refuseLooseFile(path, info); err != nil {
			return nil, err
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &TerminalAudit{f: f, clock: clock}, nil
}

func (a *TerminalAudit) Record(e AuditEntry) error {
	e.Time = a.clock().UTC()
	e.Reason = cleanLine(e.Reason)
	e.Label = cleanLine(e.Label)
	e.Cwd = cleanLine(e.Cwd)
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := a.f.Write(append(raw, '\n')); err != nil {
		return err
	}
	return a.f.Sync()
}

func (a *TerminalAudit) Close() error { return a.f.Close() }
