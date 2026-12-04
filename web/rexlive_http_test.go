//go:build rexlive

package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func newRexTermFixture(t *testing.T, h *Herdr, notify func(context.Context, string)) *termFixture {
	t.Helper()
	tf := &termFixture{herdr: h}
	tf.auditPath = filepath.Join(shortTempDir(t), "terminal-audit.jsonl")
	tf.fixture = newFixtureWith(t, func(fx *fixture, d *AppDeps) {
		var err error
		tf.audit, err = openTerminalAudit(tf.auditPath, fx.clock.Now)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { tf.audit.Close() })
		d.Herdr = h
		d.Panes = newPanes(h, fx.clock.Now, slog.New(slog.NewTextHandler(&syncBuffer{}, nil)), notify)
		d.Audit = tf.audit
	})
	tf.auth = tf.enrolled(phoneAddr)
	_, finish := tf.unlock(tf.auth, phoneAddr, flagUV)
	tf.cookie = cookieNamed(finish, sessionCookie).Value
	tf.cred = credID(tf.auth.credID)
	t.Cleanup(tf.app.Close)
	tf.app.wheelEvery = 100 * time.Millisecond
	return tf
}

type wsCollector struct {
	mu   sync.Mutex
	text strings.Builder
	conn *websocket.Conn
	done chan websocket.CloseError
}

func collect(t *testing.T, conn *websocket.Conn) *wsCollector {
	t.Helper()
	c := &wsCollector{conn: conn, done: make(chan websocket.CloseError, 1)}
	go func() {
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				var ce websocket.CloseError
				if errors.As(err, &ce) {
					c.done <- ce
				} else {
					c.done <- websocket.CloseError{Code: -1, Reason: err.Error()}
				}
				return
			}
			c.mu.Lock()
			c.text.Write(data)
			c.mu.Unlock()
		}
	}()
	return c
}

func (c *wsCollector) all() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text.String()
}

func (c *wsCollector) wait(t *testing.T, want string) {
	t.Helper()
	waitRex(t, "the terminal socket to carry "+want, func() bool { return strings.Contains(c.all(), want) })
}

func (c *wsCollector) closed(t *testing.T) websocket.CloseError {
	t.Helper()
	select {
	case ce := <-c.done:
		return ce
	case <-time.After(15 * time.Second):
		t.Fatalf("the terminal socket stayed open; output %q", c.all())
		return websocket.CloseError{}
	}
}

func TestRexLiveTerminalSocketRelaysPaintTypingResizeWheelAndEndsWithTheProgram(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	pane := r.newAgent(h, "web-term", t.TempDir())
	tf := newRexTermFixture(t, h, nil)

	conn := tf.mustDial(tf.ticket("", pane, termModeInput, false))
	c := collect(t, conn)
	c.wait(t, "fake agent ready")

	typed := "héllo 日本 🙂"
	send(t, conn, websocket.MessageBinary, typed+"\r")
	c.wait(t, fmt.Sprintf("got:%d bytes", len(typed)))
	if got := r.submitted(); len(got) != 1 || got[0] != typed {
		t.Fatalf("the agent received %q, want %q", got, typed)
	}

	send(t, conn, websocket.MessageText, `{"t":"resize","cols":120,"rows":40}`)
	waitRex(t, "the block to follow the browser's size", func() bool {
		send(t, conn, websocket.MessageBinary, "/size\r")
		time.Sleep(200 * time.Millisecond)
		return strings.Contains(c.all(), "size:40 120")
	})

	send(t, conn, websocket.MessageBinary, "/mouse\r")
	c.wait(t, "mouse:on")
	send(t, conn, websocket.MessageText, `{"t":"wheel","dir":"up","n":1}`)
	c.wait(t, "mouse:"+hex.EncodeToString([]byte("\x1b[<64;1;1M")))
	send(t, conn, websocket.MessageText, `{"t":"wheel","dir":"down","n":1}`)
	c.wait(t, "mouse:"+hex.EncodeToString([]byte("\x1b[<65;1;1M")))

	send(t, conn, websocket.MessageBinary, "/exit\r")
	c.wait(t, "state=clear")
	send(t, conn, websocket.MessageBinary, "exit\r")
	if ce := c.closed(t); ce.Code != websocket.StatusNormalClosure || ce.Reason != errTermEnded.Error() {
		t.Fatalf("close %d %q, want a normal 'session ended' once the block's program exits", ce.Code, ce.Reason)
	}
	var events string
	waitRex(t, "the close audit line", func() bool {
		events = ""
		for _, line := range tf.auditLines() {
			events += fmt.Sprint(line["event"]) + ","
		}
		return strings.HasSuffix(events, "close,")
	})
	if events != "open,input-enable,close," {
		t.Fatalf("audit events %s", events)
	}
}

func TestRexLiveViewTicketsEnableTheWheelOnlyForAClaudeForegroundAndIgnoreTyping(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	claude := r.newAgent(h, "view-claude", t.TempDir())
	codex, err := h.StartSession(context.Background(), SessionSpec{Label: "view-codex", Cwd: t.TempDir(), Kind: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	tf := newRexTermFixture(t, h, nil)

	for pane, want := range map[string]bool{claude: true, codex: false} {
		body := decodeBody(t, tf.requestTicket("", pane, termModeView, false))
		if body["wheel"] != want {
			t.Fatalf("pane %s: ticket says wheel=%v, want %v", pane, body["wheel"], want)
		}
	}

	r.send(claude, "/mouse\r")
	waitRex(t, "the agent to enable the mouse", func() bool { return strings.Contains(r.capture(claude), "mouse:on") })
	conn := tf.mustDial(tf.ticket("", claude, termModeView, true))
	c := collect(t, conn)
	c.wait(t, "mouse:on")
	send(t, conn, websocket.MessageBinary, "must-not-arrive\r")
	send(t, conn, websocket.MessageText, `{"t":"wheel","dir":"up","n":2}`)
	notch := hex.EncodeToString([]byte("\x1b[<64;1;1M"))
	waitRex(t, "both wheel notches", func() bool { return strings.Count(c.all(), notch) >= 2 })
	time.Sleep(300 * time.Millisecond)
	if got := r.submitted(); strings.Contains(strings.Join(got, "|"), "must-not-arrive") {
		t.Fatalf("a view-only socket delivered input: %q", got)
	}
}

func TestRexLiveHistoryEndpointServesTheAgentsScrollbackWithoutRexEscapes(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	pane := r.newAgent(h, "web-history", t.TempDir())
	r.send(pane, "a typed line\r")
	waitRex(t, "the agent to answer", func() bool { return strings.Contains(r.capture(pane), "got:") })
	tf := newRexTermFixture(t, h, nil)

	code, body := tf.history("machine=&pane=" + pane + "&lines=300")
	if code != http.StatusOK || !strings.Contains(body, "fake agent ready") || !strings.Contains(body, "got:") {
		t.Fatalf("%d %q", code, body)
	}
	if strings.Contains(body, "7501") || strings.Contains(body, "\x1b]") || strings.Contains(body, "\x1b_") {
		t.Fatalf("a rex status or string escape reached the browser: %q", body)
	}
	if code, _ := tf.history("machine=&pane=block:00000000-0000-0000-0000-000000000000"); code != http.StatusNotFound {
		t.Fatalf("an unlisted block id returned %d", code)
	}
}

func TestRexLiveNewSessionEndpointStartsTheAgentDeliversThePromptAndExplainsFailures(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	tf := newRexTermFixture(t, h, nil)
	tf.grantInput()
	work := t.TempDir()

	code, body := tf.createSession(map[string]any{"cwd": work, "label": "From phone", "prompt": "first\nsecond"})
	pane, _ := body["pane"].(string)
	if code != http.StatusOK || body["ok"] != true || !strings.HasPrefix(pane, "block:") {
		t.Fatalf("%d %v", code, body)
	}
	waitRex(t, "the prompt to arrive", func() bool { return len(r.submitted()) == 1 })
	if got := r.submitted()[0]; got != "first\nsecond" {
		t.Fatalf("prompt %q", got)
	}
	if !tf.app.panes.Has(context.Background(), "", pane) {
		t.Fatal("the new pane is not visible straight away")
	}

	code, body = tf.createSession(map[string]any{"cwd": filepath.Join(work, "missing"), "label": "Ghost"})
	if code != http.StatusBadGateway || body["step"] != stepWorkspace || body["pane"] == "" || !strings.Contains(fmt.Sprint(body["error"]), "instead") {
		t.Fatalf("missing directory: %d %v", code, body)
	}

	r.setAgent("blocked")
	code, body = tf.createSession(map[string]any{"cwd": work, "label": "Trusty", "prompt": "go"})
	if code != http.StatusBadGateway || body["step"] != stepAgent || body["code"] != "agent_blocked" || body["pane"] == "" {
		t.Fatalf("blocked agent: %d %v", code, body)
	}
}

func TestRexLivePanesNotifyWhenAnAgentBecomesBlocked(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	pane := r.newAgent(h, "notify-me", t.TempDir())
	woke := &wakeLog{}
	tf := newRexTermFixture(t, h, woke.add)

	tf.app.panes.Get(context.Background())
	r.send(pane, "/state blocked\r")
	waitState(t, h, pane, "blocked")
	tf.clock.Advance(panesFreshFor + time.Second)
	snap := tf.app.panes.Get(context.Background())
	if len(snap.Panes) != 1 || snap.Panes[0].State != "blocked" {
		t.Fatalf("snapshot %+v", snap)
	}
	waitRex(t, "the wake-up", func() bool {
		woke.mu.Lock()
		defer woke.mu.Unlock()
		return len(woke.ids) == 1 && woke.ids[0] == waitingID(pane)
	})
	tf.clock.Advance(panesFreshFor + time.Second)
	tf.app.panes.Get(context.Background())
	time.Sleep(100 * time.Millisecond)
	woke.mu.Lock()
	defer woke.mu.Unlock()
	if len(woke.ids) != 1 {
		t.Fatalf("a pane that stays blocked woke the user again: %v", woke.ids)
	}
}

func TestRexLiveWheelGateClosesWhenTheForegroundStopsBeingClaude(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	pane := r.newAgent(h, "gate", t.TempDir())
	tf := newRexTermFixture(t, h, nil)

	conn := tf.mustDial(tf.ticket("", pane, termModeView, false))
	c := collect(t, conn)
	c.wait(t, "fake agent ready")
	r.send(pane, "/exit\r")
	c.wait(t, `{"t":"wheel","ok":false}`)
}

func TestRexLiveAClaimedBlockResolvesToItsWorkspaceLabelForTheApprovalCard(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	pane := r.newAgent(h, "Claimed work", t.TempDir())
	tf := newRexTermFixture(t, h, nil)
	tf.app.panes.Get(context.Background())
	if got := tf.app.panes.ClaimedWorkspace([]string{""}, pane); got != "Claimed work" {
		t.Fatalf("workspace label %q for the claimed block", got)
	}
}

func TestRexLivePromptSessionEndpointDeliversToARunningAgentAndRefusesAShellOrABlockedAgent(t *testing.T) {
	r := startRexLive(t)
	h := r.herdr()
	tf := newRexTermFixture(t, h, nil)
	tf.grantInput()
	agent := r.newAgent(h, "alert-target", t.TempDir())
	shell := r.newShell(h, "plain-shell", t.TempDir())
	message := "agent alert ab12cd34ef:\n\nDeploy failed — $(id) é"

	code, body := tf.promptSession(map[string]any{"pane": agent, "prompt": message})
	if code != http.StatusOK || body["ok"] != true || body["pane"] != agent {
		t.Fatalf("running agent: %d %v", code, body)
	}
	waitRex(t, "the message to arrive", func() bool { return len(r.submitted()) == 1 })
	if got := r.submitted()[0]; got != message {
		t.Fatalf("message %q", got)
	}

	if code, body := tf.promptSession(map[string]any{"pane": shell}); code != http.StatusNotFound || body["error"] != "no such session" {
		t.Fatalf("plain shell: %d %v", code, body)
	}

	r.send(agent, "/state blocked\r")
	waitState(t, h, agent, "blocked")
	if code, body := tf.promptSession(map[string]any{"pane": agent}); code != http.StatusUnprocessableEntity || !strings.Contains(fmt.Sprint(body["error"]), "waiting for you") {
		t.Fatalf("blocked agent: %d %v", code, body)
	}
	time.Sleep(300 * time.Millisecond)
	if got := r.submitted(); strings.Count(strings.Join(got, "\x00"), "agent alert") != 1 {
		t.Fatalf("a refused message reached a block: %q", got)
	}
	if out := r.capture(shell); strings.Contains(out, "agent alert") {
		t.Fatalf("the message was typed into the shell:\n%s", out)
	}
}
