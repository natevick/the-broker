package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

type e2e struct {
	conn net.Conn
	pw   *io.PipeWriter
	mu   sync.Mutex
	got  []string
	done chan struct{}
	log  string
}

func startE2E(t *testing.T, body string) *e2e {
	t.Helper()
	log := fakeRex(t, body)
	sock := filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	e := &e2e{pw: pw, done: make(chan struct{}), log: log}
	p := tea.NewProgram(newApp(sock, false, newHerdr()), tea.WithInput(pr), tea.WithOutput(io.Discard), tea.WithReportFocus(), tea.WithoutSignals())
	go func() { p.Run(); pr.Close(); close(e.done) }()
	e.conn, err = ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		sc := bufio.NewScanner(e.conn)
		for sc.Scan() {
			if strings.Contains(sc.Text(), "decision") || strings.Contains(sc.Text(), "mode.set") {
				e.mu.Lock()
				e.got = append(e.got, sc.Text())
				e.mu.Unlock()
			}
		}
	}()
	t.Cleanup(func() { pr.Close(); p.Kill(); e.conn.Close(); ln.Close() })
	time.Sleep(1200 * time.Millisecond)
	return e
}

func (e *e2e) frame(v map[string]any) {
	b, _ := json.Marshal(v)
	fmt.Fprintf(e.conn, "%s\n", b)
}
func (e *e2e) add(id int) {
	e.frame(map[string]any{"type": "add", "requestId": id, "action": "ROOT", "root": true, "argv": []string{"rm"}, "context": "a/b", "expiresAt": time.Now().Add(time.Hour).UnixMilli(), "timeoutMs": 3600000})
}
func (e *e2e) typ(s string, gap time.Duration) {
	for _, c := range []byte(s) {
		e.pw.Write([]byte{c})
		time.Sleep(gap)
	}
}
func (e *e2e) sent() []string {
	time.Sleep(600 * time.Millisecond)
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string{}, e.got...)
}
func (e *e2e) quit() bool {
	select {
	case <-e.done:
		return true
	case <-time.After(300 * time.Millisecond):
		return false
	}
}

const slowBack = `case "$1 $2" in "agent focus") echo '{"result":{"apps":["client:a"]}}';; "agent back") sleep 0.3; echo backdone >> "$(dirname "$0")/argv.log";; esac`

func TestTakeoverE2EEscThenA(t *testing.T) {
	e := startE2E(t, slowBack)
	e.add(7)
	time.Sleep(200 * time.Millisecond)
	e.pw.Write([]byte("\x1b[I"))
	time.Sleep(1300 * time.Millisecond)
	e.pw.Write([]byte("\x1b"))
	time.Sleep(80 * time.Millisecond)
	e.typ("add", 80*time.Millisecond)
	if s := e.sent(); len(s) != 0 {
		t.Errorf("vim <Esc>add: %q", s)
	}
}

func TestTakeoverE2EMovementThenADecisionKey(t *testing.T) {
	e := startE2E(t, slowBack)
	e.add(7)
	time.Sleep(200 * time.Millisecond)
	e.pw.Write([]byte("\x1b[I"))
	e.typ("hello worl", 80*time.Millisecond)
	time.Sleep(1100 * time.Millisecond)
	e.typ("jja", 80*time.Millisecond)
	if s := e.sent(); len(s) != 0 {
		t.Errorf("vim jja + thinking: %q", s)
	}
}

func TestTakeoverE2EExpiryMidTyping(t *testing.T) {
	e := startE2E(t, slowBack)
	e.add(7)
	time.Sleep(200 * time.Millisecond)
	e.pw.Write([]byte("\x1b[I"))
	e.typ("git commit -m fix", 80*time.Millisecond)
	e.frame(map[string]any{"type": "remove", "id": 7, "by": "web"})
	e.typ(" quick", 80*time.Millisecond)
	if e.quit() {
		t.Error("continuous typing across the give-back quit the TUI")
	}
}

func TestTakeoverE2ELockdownMidTyping(t *testing.T) {
	e := startE2E(t, slowBack)
	e.add(7)
	time.Sleep(200 * time.Millisecond)
	e.pw.Write([]byte("\x1b[I"))
	e.typ("git", 80*time.Millisecond)
	e.frame(map[string]any{"type": "remove", "id": 7, "by": "web"})
	time.Sleep(30 * time.Millisecond)
	e.typ("ml", 100*time.Millisecond)
	if s := e.sent(); len(s) != 0 {
		t.Errorf("%q", s)
	}
}

func TestTakeoverE2EABackNeverLandsAfterALaterSwitch(t *testing.T) {
	e := startE2E(t, strings.Replace(slowBack, `"agent focus") echo`, `"agent focus") echo focusdone >> "$(dirname "$0")/argv.log"; echo`, 1))
	e.add(7)
	time.Sleep(200 * time.Millisecond)
	e.pw.Write([]byte("\x1b[O\x1b[I"))
	time.Sleep(1300 * time.Millisecond)
	e.pw.Write([]byte("\x1b"))
	time.Sleep(600 * time.Millisecond)
	e.add(8)
	time.Sleep(900 * time.Millisecond)
	var order []string
	for _, c := range calls(t, e.log, 1) {
		if f := strings.Fields(c); f[0] == "agent" && f[1] != "list" {
			order = append(order, f[1])
		} else if strings.HasSuffix(c, "done") {
			order = append(order, c)
		}
	}
	if got := strings.Join(order, " "); got != "focus focusdone back backdone focus focusdone" {
		t.Fatalf("order %q", got)
	}
}

// Ctrl-tab away for 2s and back.
func TestTakeoverE2ELeaveAndReturn(t *testing.T) {
	e := startE2E(t, slowBack)
	e.add(7)
	time.Sleep(200 * time.Millisecond)
	e.pw.Write([]byte("\x1b[I"))
	e.typ("git", 80*time.Millisecond)
	e.pw.Write([]byte("\x1b[O"))
	time.Sleep(2 * time.Second)
	e.pw.Write([]byte("\x1b[I"))
	time.Sleep(50 * time.Millisecond)
	e.typ("add", 80*time.Millisecond)
	if s := e.sent(); len(s) != 0 {
		t.Errorf("%q", s)
	}
}

// Focus-in coalesced with a typed key.
func TestTakeoverE2ECoalescedFocus(t *testing.T) {
	e := startE2E(t, slowBack)
	e.add(7)
	time.Sleep(200 * time.Millisecond)
	e.pw.Write([]byte("\x1b[Ix"))
	time.Sleep(1300 * time.Millisecond)
	e.frame(map[string]any{"type": "remove", "id": 7, "by": "web"})
	time.Sleep(500 * time.Millisecond)
	e.typ("q", 0)
	if e.quit() {
		t.Error("then q quit")
	}
}
