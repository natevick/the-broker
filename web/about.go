package main

import (
	"net/http"
	"runtime/debug"
	"slices"
)

func buildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	rev, dirty := "", ""
	for _, kv := range info.Settings {
		switch kv.Key {
		case "vcs.revision":
			rev = clip(cleanLine(kv.Value), 7)
		case "vcs.modified":
			if kv.Value == "true" {
				dirty = "+dirty"
			}
		}
	}
	if rev == "" {
		return "dev"
	}
	return rev + dirty
}

func (b *Broker) Connected() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.connected
}

func (a *App) handleAbout(w http.ResponseWriter, r *http.Request, s Session) {
	machines := []string{}
	if a.herdr != nil {
		machines = slices.Clone(a.herdr.machines)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"version":          buildVersion(),
		"brokerConnected":  a.broker.Connected(),
		"machines":         machines,
		"mux":              a.herdr.Mux(),
		"approvalMachines": append([]string{}, a.approvalSrc...),
	})
}
