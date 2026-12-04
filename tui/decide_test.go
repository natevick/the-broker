package main

import (
	"net"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestAlwaysOfferedMirrorsTheBrokersRule(t *testing.T) {
	cases := []struct {
		name string
		ev   event
		want bool
	}{
		{"plain command with a rule", event{AllowAlwaysRule: "git fetch **"}, true},
		{"root", event{Root: true, AllowAlwaysRule: "x **"}, false},
		{"credentials", event{Credentials: []string{"GH_TOKEN"}, AllowAlwaysRule: "x **"}, false},
		{"aws", event{AWS: &awsID{Profile: "p"}, AllowAlwaysRule: "x **"}, false},
		{"no rule", event{}, false},
		{"rule that cleans to nothing", event{AllowAlwaysRule: "‮"}, false},
		{"note set", event{AllowAlwaysNote: "nope", AllowAlwaysRule: "x **"}, false},
	}
	for _, tc := range cases {
		if got := alwaysOffered(&tc.ev); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
		if !tc.want && alwaysRefusal(&tc.ev) == "" {
			t.Errorf("%s: no reason given", tc.name)
		}
	}
}

func TestAlwaysIsRefusedWhenBrokerFlagsAreMissingButFactsSayNo(t *testing.T) {
	for name, ev := range map[string]event{
		"credentials without a note": {RequestID: 7, Action: "npm publish", Credentials: []string{"NPM_TOKEN"}, AllowAlwaysRule: "npm publish **"},
		"aws without a note":         {RequestID: 7, Action: "aws s3 ls", AWS: &awsID{Profile: "p"}, AllowAlwaysRule: "aws s3 **"},
		"no rule and no note":        {RequestID: 7, Action: "ls"},
	} {
		m, sent := windowClient(t)
		m = step(m, addMsg(ev))
		m, _ = press(m, "A")
		if m.armDecision != "" || len(decisions(sent())) != 0 || m.flash == "" {
			t.Fatalf("%s: A armed or decided (flash %q)", name, m.flash)
		}
		m.armID, m.armDecision, m.armedAt = 7, "always", time.Now().Add(-time.Second)
		m, _ = press(m, "enter")
		if len(decisions(sent())) != 0 || len(m.reqs) != 1 {
			t.Fatalf("%s: a forced armed state still decided", name)
		}
	}
}

func TestDecideKeepsTheRequestWhenTheWriteFails(t *testing.T) {
	srv, cli := net.Pipe()
	srv.Close()
	t.Cleanup(func() { cli.Close() })
	m := quietModel(t)
	m.conn = cli
	m = step(m, addMsg{RequestID: 7, Action: "ls", Context: "a/b"})
	m, _ = press(m, "a")
	if len(m.reqs) != 1 || m.selID != 7 || m.flash != offlineNote || m.flashKind != flashErr {
		t.Fatalf("reqs %d flash %q", len(m.reqs), m.flash)
	}
	if strings.Contains(strings.Join(m.log, "\n"), "approved") || strings.Contains(m.flash, "approved") {
		t.Fatalf("a failed write was reported as a decision: %q %q", m.log, m.flash)
	}
	m, _ = press(m, "d")
	if len(m.reqs) != 1 || m.flash != offlineNote {
		t.Fatalf("deny dropped the request: reqs %d flash %q", len(m.reqs), m.flash)
	}
}

func TestAnyFlashDisarmsAlways(t *testing.T) {
	for name, flash := range map[string]tea.Msg{
		"activity error":     flashMsg{text: "audit unavailable"},
		"focus result":       focusDoneMsg{pane: "p1"},
		"grant result error": grantResultMsg{Ref: 99, OK: false, Error: "nope"},
	} {
		m, sent := windowClient(t)
		m = step(m, addMsg{RequestID: 7, Action: "ls", AllowAlwaysRule: "ls **"})
		m, _ = press(m, "A")
		if m.armDecision != "always" {
			t.Fatalf("%s: not armed", name)
		}
		m = step(m, flash)
		m.armedAt = time.Now().Add(-time.Second)
		m, _ = press(m, "enter")
		if m.armDecision != "" || len(decisions(sent())) != 0 || len(m.reqs) != 1 {
			t.Fatalf("%s: Always survived a flash: %q", name, sent())
		}
	}
}
