package main

import (
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

type watched struct {
	inner tea.Model
	view  *atomic.Value
}

func (w watched) Init() tea.Cmd { return w.inner.Init() }
func (w watched) View() string  { return w.inner.View() }
func (w watched) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := w.inner.Update(msg)
	w.inner = next
	w.view.Store(ansi.Strip(next.View()))
	return w, cmd
}

type realTUI struct {
	t    *testing.T
	keys *io.PipeWriter
	view atomic.Value
	done chan struct{}
}

func startRealTUI(t *testing.T, sock string) *realTUI {
	t.Helper()
	for _, name := range []string{"HERDR_ENV", "HERDR_BIN_PATH", "HERDR_PANE_ID"} {
		t.Setenv(name, "")
	}
	reader, writer := io.Pipe()
	r := &realTUI{t: t, keys: writer, done: make(chan struct{})}
	r.view.Store("")
	app := newApp(sock, false, nil)
	app.runSess = nil
	program := tea.NewProgram(watched{app, &r.view}, tea.WithInput(reader), tea.WithOutput(io.Discard), tea.WithoutSignals())
	go func() {
		defer close(r.done)
		if _, err := program.Run(); err != nil {
			t.Error(err)
		}
		_ = reader.Close()
	}()
	t.Cleanup(func() { program.Kill(); _ = writer.Close(); <-r.done })
	program.Send(tea.WindowSizeMsg{Width: 100, Height: 30})
	r.waitFor("● live")
	return r
}

func (r *realTUI) waitFor(want string) {
	r.t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for !strings.Contains(r.view.Load().(string), want) {
		if time.Now().After(deadline) {
			r.t.Fatalf("the TUI never showed %q:\n%s", want, r.view.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (r *realTUI) press(keys string) {
	r.t.Helper()
	time.Sleep(guardFor + 300*time.Millisecond)
	if _, err := r.keys.Write([]byte(keys)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *realTUI) quit() {
	r.t.Helper()
	r.press("\x03")
	select {
	case <-r.done:
	case <-time.After(5 * time.Second):
		r.t.Fatal("the TUI did not quit")
	}
}

func (r *realTUI) ready(path string) {
	r.t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func TestRealBrokerTUIApprovesACommand(t *testing.T) {
	sock := os.Getenv("REAL_APPROVE_SOCK")
	if sock == "" {
		t.Skip("needs a real broker: run test/client_approval_e2e_test.sh")
	}
	r := startRealTUI(t, sock)
	r.ready(os.Getenv("REAL_READY_FILE"))
	r.waitFor(os.Getenv("REAL_COMMAND_MARKER"))
	r.press("a")
	r.waitFor("✓ approved")
	r.quit()
}

func TestRealBrokerTUIFinishesAGcloudLogin(t *testing.T) {
	sock := os.Getenv("REAL_GCP_APPROVE_SOCK")
	if sock == "" {
		t.Skip("needs a real broker: run test/clients_gcp_e2e_test.sh")
	}
	code := os.Getenv("REAL_GCP_CODE")
	r := startRealTUI(t, sock)
	r.ready(os.Getenv("REAL_READY_FILE"))
	r.waitFor("Log in the operator's gcloud account?")
	r.press("a")
	r.waitFor("GCLOUD LOGIN · L")
	r.press("L")
	r.waitFor("paste the code here")
	r.press("\x1b[200~" + code + "\x1b[201~")
	r.waitFor("characters)")
	if strings.Contains(r.view.Load().(string), code) {
		t.Fatal("the code is on screen")
	}
	r.press("\r")
	r.waitFor("sign-in ended")
	r.quit()
}
