package main

import (
	"path"
	"slices"
	"strings"
	"unicode"
)

var agentKinds = []string{"pi", "claude", "codex", "gemini", "cursor", "devin", "agy", "cline", "omp", "mastracode", "opencode", "copilot", "kimi", "kiro", "droid", "amp", "grok", "hermes", "kilo", "qodercli", "qwen", "letta", "maki", "muse"}

const approveProcess = "broker-approve"

var shellNames = []string{"sh", "bash", "zsh", "fish", "dash", "ksh", "tcsh", "csh", "nu", "elvish", "xonsh"}

var stateUrgency = map[string]int{"idle": 1, "done": 2, "working": 3, "blocked": 4}

type processInfo struct {
	PID         int    `json:"pid"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	Argv0       string `json:"argv0"`
	Script      string `json:"script"`
	Cwd         string `json:"cwd"`
	InvokedPath string `json:"invoked_path"`
}

type recordOwner struct {
	PID  int    `json:"pid"`
	Name string `json:"name"`
}

type statusRecord struct {
	ID           string       `json:"id"`
	State        string       `json:"state"`
	Kind         string       `json:"kind"`
	App          string       `json:"app"`
	EffectiveApp string       `json:"effective_app"`
	Msg          string       `json:"msg"`
	Owner        *recordOwner `json:"owner"`
}

func (r statusRecord) app() string {
	if r.EffectiveApp != "" {
		return r.EffectiveApp
	}
	return r.App
}

func (p processInfo) label() string {
	for _, candidate := range []string{p.Script, p.Argv0, p.Name} {
		if candidate == "" {
			continue
		}
		base := strings.TrimLeft(path.Base(candidate), "-")
		if base != "" && base != "." && base != "/" {
			return base
		}
	}
	return ""
}

func paneCwd(child, foreground *processInfo) string {
	if child == nil {
		return ""
	}
	if child.Cwd == "" && foreground != nil {
		return foreground.Cwd
	}
	return child.Cwd
}

func isShell(name string) bool { return slices.Contains(shellNames, name) }

func normalizeApp(app string) string {
	if app == "claude-code" {
		return "claude"
	}
	return app
}

func kindFromProcess(p *processInfo) string {
	if p == nil {
		return ""
	}
	for _, candidate := range []string{p.label(), strings.TrimLeft(path.Base(p.Argv0), "-"), p.Name} {
		if slices.Contains(agentKinds, candidate) {
			return candidate
		}
	}
	return ""
}

type agentView struct {
	Kind   string
	Status string
}

func agentKind(fg *processInfo) string {
	if kind := kindFromProcess(fg); kind != "" {
		return kind
	}
	if fg != nil && fg.label() == approveProcess {
		return approveProcess
	}
	return ""
}

func ownedRecords(fg *processInfo, records []statusRecord) []statusRecord {
	if fg == nil {
		return nil
	}
	var out []statusRecord
	for _, r := range records {
		if r.Owner != nil && r.Owner.PID == fg.PID && (r.Owner.Name == "" || r.Owner.Name == fg.Name) {
			out = append(out, r)
		}
	}
	return out
}

func detectAgent(fg *processInfo, records []statusRecord) (agentView, bool) {
	kind := agentKind(fg)
	if kind == "" {
		return agentView{}, false
	}
	return agentView{Kind: kind, Status: aggregateStatus(ownedRecords(fg, records))}, true
}

func aggregateStatus(records []statusRecord) string {
	best, bestRank := "unknown", 0
	for _, r := range records {
		state := r.State
		if state == "error" {
			state = "done"
		}
		rank, known := stateUrgency[state]
		if !known {
			state, rank = "idle", stateUrgency["idle"]
		}
		if rank > bestRank {
			best, bestRank = state, rank
		}
	}
	return best
}

func stripTitleGlyph(raw string) string {
	title := []rune(strings.TrimSpace(cleanText(raw)))
	if len(title) > 1 && title[1] == ' ' && unicode.In(title[0], unicode.So, unicode.Braille) {
		title = title[1:]
	}
	return strings.TrimSpace(string(title))
}
