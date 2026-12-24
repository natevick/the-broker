package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
)

func fakeHerdr(t *testing.T, body string) (log string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	log = filepath.Join(dir, "argv.log")
	bin := filepath.Join(dir, "herdr")
	script := "#!/bin/sh\necho \"$*|$HERDR_SOCKET_PATH\" >> " + log + "\n" + body + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_ENV", "1")
	t.Setenv("HERDR_PANE_ID", "w9:p1")
	t.Setenv("HERDR_BIN_PATH", bin)
	t.Setenv("HERDR_SOCKET_PATH", "/tmp/fake-herdr.sock")
	return log
}

func calls(t *testing.T, log string, want int) []string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		b, _ := os.ReadFile(log)
		out := strings.Split(strings.TrimSpace(string(b)), "\n")
		if string(b) == "" {
			out = nil
		}
		if len(out) >= want || time.Now().After(deadline) {
			return out
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func newModel() model {
	m := model{vp: viewport.New(60, 10), w: 60, h: 20, herdr: newHerdr(), runSess: nopSessions{}}
	m.rex, m.asked = inRex(), map[int]bool{}
	return m
}

func step(m model, msg tea.Msg) model {
	next, _ := m.Update(msg)
	return next.(model)
}

func add(id int, ctx, profile string) addMsg {
	return addMsg{RequestID: id, Context: ctx, Profile: profile, Details: "SECRET-CMD"}
}

func TestHerdrSignalsBlockedThenIdleThenRelease(t *testing.T) {
	log := fakeHerdr(t, "")
	m := newModel()

	m = step(m, add(1, "natevick/the-broker", "gh"))
	got := calls(t, log, 1)
	if len(got) != 1 || !strings.HasPrefix(got[0], "pane report-agent w9:p1 --seq ") || !strings.Contains(got[0], "--state blocked") ||
		!strings.Contains(got[0], "--message 1 pending · natevick/the-broker ⚷gh") ||
		!strings.Contains(got[0], "--source the-broker-approve --agent broker-approve") ||
		!strings.HasSuffix(got[0], "|/tmp/fake-herdr.sock") {
		t.Fatalf("add: %q", got)
	}

	m = step(m, add(2, "globex/admin", "ops"))
	got = calls(t, log, 2)
	if len(got) != 2 || !strings.Contains(got[1], "--state blocked") || !strings.Contains(got[1], "2 pending · globex/admin ⚷ops") {
		t.Fatalf("second add: %q", got)
	}

	m = step(m, removeMsg{id: 1, by: "pane"})
	m = step(m, removeMsg{id: 2, by: "pane"})
	got = calls(t, log, 4)
	if len(got) != 4 || !strings.Contains(got[2], "1 pending") || !strings.Contains(got[3], "--state idle") {
		t.Fatalf("drain: %q", got)
	}

	step(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	got = calls(t, log, 5)
	if len(got) != 5 || !strings.HasPrefix(got[4], "pane release-agent w9:p1 --seq ") {
		t.Fatalf("quit: %q", got)
	}

	seqs := map[string]bool{}
	for _, l := range got {
		seq := strings.Fields(l[strings.Index(l, "--seq")+6:])[0]
		if seqs[seq] {
			t.Fatalf("seq reused: %q", got)
		}
		seqs[seq] = true
	}
	for _, l := range got {
		if strings.Contains(l, "SECRET-CMD") {
			t.Fatalf("command text leaked: %q", l)
		}
	}
}

func TestHerdrDisabledWhenEnvIncomplete(t *testing.T) {
	for _, unset := range []string{"HERDR_ENV", "HERDR_PANE_ID", "HERDR_BIN_PATH"} {
		log := fakeHerdr(t, "")
		t.Setenv(unset, "")
		m := newModel()
		if m.herdr != nil {
			t.Fatalf("%s unset: herdr enabled", unset)
		}
		m = step(m, add(1, "a/b", "p"))
		m = step(m, removeMsg{id: 1, by: "pane"})
		step(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
		time.Sleep(100 * time.Millisecond)
		if b, _ := os.ReadFile(log); len(b) != 0 {
			t.Fatalf("%s unset: %q", unset, b)
		}
	}
}

func fakeRex(t *testing.T, body string) (log string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	log = filepath.Join(dir, "argv.log")
	bin := filepath.Join(dir, "broker-rex")
	script := "#!/bin/sh\necho \"$*\" >> " + log + "\n" + body + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERDR_ENV", "")
	t.Setenv("HERDR_BIN_PATH", "")
	t.Setenv("HERDR_PANE_ID", "")
	t.Setenv("REX_BLOCK", "block:0123abcd-4567-89ab-cdef-0123456789ab")
	t.Setenv("BROKER_REX_BIN", bin)
	return log
}

func TestRexSignalsThroughTheAdapterWithTheBlockAsPane(t *testing.T) {
	log := fakeRex(t, "")
	m := newModel()
	if m.herdr == nil {
		t.Fatal("REX_BLOCK set outside herdr should enable the adapter")
	}
	m = step(m, add(1, "natevick/the-broker", "gh"))
	m = step(m, removeMsg{id: 1, by: "pane"})
	m, _ = press(settled(m), "q")
	press(m, "enter")
	got := calls(t, log, 3)
	if len(got) != 3 ||
		!strings.HasPrefix(got[0], "pane report-agent block:0123abcd-4567-89ab-cdef-0123456789ab --seq ") ||
		!strings.Contains(got[0], "--state blocked") ||
		!strings.Contains(got[1], "--state idle") ||
		!strings.HasPrefix(got[2], "pane release-agent block:0123abcd-4567-89ab-cdef-0123456789ab --seq ") {
		t.Fatalf("calls: %q", got)
	}
}

func TestHerdrWinsOverRexWhenBothAreSet(t *testing.T) {
	rexLog := fakeRex(t, "")
	log := fakeHerdr(t, "")
	t.Setenv("REX_BLOCK", "block:0123abcd-4567-89ab-cdef-0123456789ab")
	t.Setenv("BROKER_REX_BIN", filepath.Join(filepath.Dir(rexLog), "broker-rex"))
	m := newModel()
	step(m, add(1, "a/b", "p"))
	if got := calls(t, log, 1); len(got) != 1 || !strings.HasPrefix(got[0], "pane report-agent w9:p1 ") {
		t.Fatalf("herdr calls: %q", got)
	}
	time.Sleep(100 * time.Millisecond)
	if b, _ := os.ReadFile(rexLog); len(b) != 0 {
		t.Fatalf("adapter called inside herdr: %q", b)
	}
	if sessionsBin() != os.Getenv("HERDR_BIN_PATH") {
		t.Fatalf("sessions bin %q inside herdr", sessionsBin())
	}
}

func TestIncompleteHerdrEnvDoesNotFallBackToRex(t *testing.T) {
	fakeRex(t, "")
	t.Setenv("HERDR_ENV", "1")
	if newHerdr() != nil {
		t.Fatal("HERDR_ENV=1 without a bin and pane must stay disabled, not switch to rex")
	}
}

func TestRexBinResolution(t *testing.T) {
	fakeRex(t, "")
	explicit := os.Getenv("BROKER_REX_BIN")
	if got := rexBin(); got != explicit || sessionsBin() != explicit {
		t.Fatalf("BROKER_REX_BIN not honoured: %q / %q", got, sessionsBin())
	}
	t.Setenv("BROKER_REX_BIN", "")
	t.Setenv("PATH", t.TempDir())
	if got := rexBin(); got != "" {
		t.Fatalf("nothing installed must resolve to nothing: %q", got)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		t.Fatal(err)
	}
	exeDir := filepath.Dir(exe)
	if info, err := os.Stat(exeDir); err == nil {
		if err := os.Chmod(exeDir, 0o755); err == nil {
			t.Cleanup(func() { os.Chmod(exeDir, info.Mode().Perm()) })
		}
	}
	beside := filepath.Join(exeDir, "broker-rex")
	if err := os.WriteFile(beside, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(beside) })
	if got := rexBin(); got != beside {
		t.Fatalf("adapter beside the executable not found: %q", got)
	}
	os.Remove(beside)
	onPath := t.TempDir()
	if err := os.Chmod(onPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(onPath, "broker-rex"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", onPath)
	if got := rexBin(); got != filepath.Join(onPath, "broker-rex") {
		t.Fatalf("PATH fallback: %q", got)
	}
}

func installAdapter(t *testing.T, fileMode, dirMode os.FileMode) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, dirMode); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "broker-rex")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bin, fileMode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	return bin
}

func TestAnAdapterSomeoneElseCouldHaveReplacedIsTreatedAsMissing(t *testing.T) {
	cases := []struct {
		name     string
		fileMode os.FileMode
		dirMode  os.FileMode
		want     bool
	}{
		{"private binary in a private directory", 0o755, 0o755, true},
		{"group writable binary", 0o775, 0o755, false},
		{"world writable binary", 0o757, 0o755, false},
		{"group writable directory", 0o755, 0o775, false},
		{"world writable directory", 0o755, 0o757, false},
		{"not executable", 0o644, 0o755, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bin := installAdapter(t, c.fileMode, c.dirMode)
			if _, got := safeAdapter(bin, os.Getuid()); got != c.want {
				t.Fatalf("safeAdapter = %v, want %v", got, c.want)
			}
			fakeRex(t, "")
			t.Setenv("BROKER_REX_BIN", bin)
			if got := rexBin() != ""; got != c.want {
				t.Fatalf("rexBin resolved %q, want usable=%v", rexBin(), c.want)
			}
			if got := newHerdr() != nil; got != c.want {
				t.Fatalf("the signal channel is enabled=%v, want %v", got, c.want)
			}
		})
	}
}

func TestAnAdapterOwnedBySomeoneElseIsTreatedAsMissing(t *testing.T) {
	bin := installAdapter(t, 0o755, 0o755)
	if _, ok := safeAdapter(bin, os.Getuid()); !ok {
		t.Fatal("the current user's own adapter must be accepted")
	}
	if _, ok := safeAdapter(bin, os.Getuid()+1); ok {
		t.Fatal("an adapter owned by neither root nor the current user must be refused")
	}
	if _, ok := safeAdapter("/usr/bin/true", os.Getuid()+1); !ok {
		t.Fatal("a root owned adapter in a root owned directory must be accepted")
	}
}

func TestASymlinkIsJudgedByItsTarget(t *testing.T) {
	loose := installAdapter(t, 0o755, 0o777)
	link := filepath.Join(t.TempDir(), "broker-rex")
	if err := os.Symlink(loose, link); err != nil {
		t.Fatal(err)
	}
	if _, ok := safeAdapter(link, os.Getuid()); ok {
		t.Fatal("a link into a world writable directory must be refused")
	}
}

func TestALinkInALooseDirectoryToASafeBinaryRunsTheResolvedPathNeverTheLink(t *testing.T) {
	safe := installAdapter(t, 0o755, 0o755)
	loose := t.TempDir()
	if err := os.Chmod(loose, 0o777); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(loose, "broker-rex")
	if err := os.Symlink(safe, link); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(safe)
	if err != nil {
		t.Fatal(err)
	}
	fakeRex(t, "")
	t.Setenv("BROKER_REX_BIN", link)
	if got := rexBin(); got != want {
		t.Fatalf("rexBin = %q, want the resolved %q, never the link", got, want)
	}
	if got := sessionsBin(); got != want {
		t.Fatalf("sessionsBin = %q, want %q", got, want)
	}
	h := newHerdr()
	if h == nil || h.bin != want {
		t.Fatalf("the signal channel would run %+v", h)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/bin/sh", link); err != nil {
		t.Fatal(err)
	}
	if h.bin != want {
		t.Fatalf("re-pointing the link changed what runs: %q", h.bin)
	}
	t.Setenv("PATH", loose)
	t.Setenv("BROKER_REX_BIN", "")
	if got := rexBin(); got == link {
		t.Fatalf("a PATH hit through a link must resolve, got %q", got)
	}
}

func TestSessionsAreDisabledNotSentToHerdrWhenNoSafeAdapterExists(t *testing.T) {
	fakeRex(t, "")
	t.Setenv("BROKER_REX_BIN", installAdapter(t, 0o777, 0o755))
	if _, err := newSessions().List(); err == nil || !strings.Contains(err.Error(), "broker-rex") {
		t.Fatalf("%v", err)
	}
}

func TestHerdrSlowBinaryDoesNotStallUpdate(t *testing.T) {
	log := fakeHerdr(t, "sleep 10")
	m := newModel()
	start := time.Now()
	m = step(m, add(1, "a/b", "p"))
	m = step(m, removeMsg{id: 1, by: "pane"})
	step(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("Update stalled for %s", d)
	}
	if got := calls(t, log, 1); len(got) != 1 {
		t.Fatalf("worker never ran: %q", got)
	}
	m.herdr.close()
	if !m.herdr.takeFailure() || m.herdr.takeFailure() {
		t.Fatal("timeout should surface exactly one failure")
	}
}
