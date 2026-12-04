package main

import "testing"

func rec(state, app string, pid int) statusRecord {
	return recNamed(state, app, pid, "")
}

func recNamed(state, app string, pid int, ownerName string) statusRecord {
	r := statusRecord{State: state, App: app, EffectiveApp: app}
	if pid != 0 {
		r.Owner = &recordOwner{PID: pid, Name: ownerName}
	}
	return r
}

func TestAggregateStatusPicksTheMostUrgentRecord(t *testing.T) {
	cases := []struct {
		name    string
		records []statusRecord
		want    string
	}{
		{"none", nil, "unknown"},
		{"idle", []statusRecord{rec("idle", "claude-code", 0)}, "idle"},
		{"done beats idle", []statusRecord{rec("idle", "claude-code", 0), rec("done", "claude-code", 0)}, "done"},
		{"working beats done", []statusRecord{rec("done", "claude-code", 0), rec("working", "claude-code", 0)}, "working"},
		{"blocked beats working", []statusRecord{rec("working", "claude-code", 0), rec("blocked", "claude-code", 0), rec("idle", "claude-code", 0)}, "blocked"},
		{"error maps to done", []statusRecord{rec("error", "claude-code", 0)}, "done"},
		{"error does not beat blocked", []statusRecord{rec("error", "claude-code", 0), rec("blocked", "claude-code", 0)}, "blocked"},
		{"unknown state is idle", []statusRecord{rec("mystery", "claude-code", 0)}, "idle"},
	}
	for _, c := range cases {
		if got := aggregateStatus(c.records); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestDetectAgent(t *testing.T) {
	claude := &processInfo{PID: 7, Name: "2.1.325", Argv0: "claude"}
	zsh := &processInfo{PID: 3, Name: "zsh", Argv0: "-zsh"}
	approve := &processInfo{PID: 11, Name: "broker-approve", Argv0: "broker-approve"}
	cases := []struct {
		name       string
		fg         *processInfo
		records    []statusRecord
		wantKind   string
		wantStatus string
		wantOK     bool
	}{
		{"claude with its own record", claude, []statusRecord{recNamed("working", "claude-code", 7, "2.1.325")}, "claude", "working", true},
		{"claude by process alone is unknown", claude, nil, "claude", "unknown", true},
		{"stale record of an exited writer is ignored", claude, []statusRecord{rec("done", "claude-code", 99)}, "claude", "unknown", true},
		{"a record without an owner is ignored", claude, []statusRecord{rec("blocked", "claude-code", 0)}, "claude", "unknown", true},
		{"a recycled pid under another name is ignored", claude, []statusRecord{recNamed("blocked", "claude-code", 7, "sleep")}, "claude", "unknown", true},
		{"the kind comes from the process, never the app", claude, []statusRecord{rec("idle", "codex", 7)}, "claude", "idle", true},
		{"spoofed record at a shell prompt", zsh, []statusRecord{rec("done", "claude-code", 3)}, "", "", false},
		{"stale record at a shell prompt", zsh, []statusRecord{rec("idle", "claude-code", 99)}, "", "", false},
		{"shell with no record", zsh, nil, "", "", false},
		{"approval tui by process name", approve, []statusRecord{recNamed("blocked", "broker-approve", 11, "broker-approve")}, "broker-approve", "blocked", true},
		{"approval tui without a record", approve, nil, "broker-approve", "unknown", true},
		{"record naming broker-approve on a shell is not enough", zsh, []statusRecord{rec("blocked", "broker-approve", 3)}, "", "", false},
		{"no foreground", nil, []statusRecord{rec("idle", "claude-code", 7)}, "", "", false},
		{"node script agent", &processInfo{PID: 9, Name: "node", Argv0: "node", Script: "/usr/lib/node_modules/@openai/codex"}, nil, "codex", "unknown", true},
	}
	for _, c := range cases {
		got, ok := detectAgent(c.fg, c.records)
		if ok != c.wantOK || got.Kind != c.wantKind || got.Status != c.wantStatus {
			t.Errorf("%s: got %+v %v, want %s/%s %v", c.name, got, ok, c.wantKind, c.wantStatus, c.wantOK)
		}
	}
}

func TestProcessLabelPrefersScriptThenArgv0AndStripsLoginDash(t *testing.T) {
	cases := map[string]processInfo{
		"claude": {Name: "2.1.325", Argv0: "claude"},
		"zsh":    {Name: "zsh", Argv0: "-zsh"},
		"codex":  {Name: "node", Argv0: "node", Script: "/x/bin/codex"},
		"bash":   {Name: "bash"},
		"tool":   {Name: "x", Argv0: "/opt/tool/bin/tool"},
	}
	for want, p := range cases {
		if got := p.label(); got != want {
			t.Errorf("%+v: got %q, want %q", p, got, want)
		}
	}
}

func TestStripTitleGlyphMatchesHerdr(t *testing.T) {
	cases := map[string]string{
		"✳ Claude Code":     "Claude Code",
		"⠂ working on it":   "working on it",
		"claude · resume":   "claude · resume",
		"plain title":       "plain title",
		"  spaced  ":        "spaced",
		"a b":               "a b",
		"✳":                 "✳",
		"bad\x1b[31m title": "bad [31m title",
	}
	for in, want := range cases {
		if got := stripTitleGlyph(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
