package main

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/term"
)

const (
	fakeAgentEnv   = "BROKER_REX_FAKE_AGENT"
	fakeAgentLog   = "BROKER_REX_FAKE_LOG"
	fakeAgentDelay = "BROKER_REX_FAKE_DELAY_MS"
	fakeSetupEnv   = "BROKER_REX_FAKE_SETUP_HEX"
	fakeBannerEnv  = "BROKER_REX_FAKE_BANNER"
	fakeEmitEnv    = "BROKER_REX_FAKE_EMIT_HEX"
	cliEnv         = "BROKER_REX_TEST_CLI"

	unreachableSocket = "/nonexistent/broker-rex-tests.sock"
)

func TestMain(m *testing.M) {
	if os.Getenv(cliEnv) != "" {
		if fake := os.Getenv("BROKER_REX_TEST_SSH"); fake != "" {
			sshBin = fake
		}
		if ms, err := strconv.Atoi(os.Getenv("BROKER_REX_TEST_RUNE_FLUSH_MS")); err == nil {
			runeFlushDelay = time.Duration(ms) * time.Millisecond
		}
		main()
		return
	}
	if mode := os.Getenv(fakeAgentEnv); mode != "" {
		os.Exit(fakeAgent(mode))
	}
	os.Setenv("BROKER_REX_SOCKET", unreachableSocket)
	os.Setenv("XDG_RUNTIME_DIR", "/nonexistent")
	os.Unsetenv("REX_SERVER")
	os.Unsetenv("REX_BLOCK")
	os.Exit(m.Run())
}

func fakeEcho() int {
	state, err := term.MakeRaw(0)
	if err == nil {
		defer term.Restore(0, state)
	}
	if setup, err := hex.DecodeString(os.Getenv(fakeSetupEnv)); err == nil {
		os.Stdout.Write(setup)
	}
	fmt.Printf("%s\r\nECHO READY\r\n", os.Getenv(fakeBannerEnv))
	chunk := make([]byte, 4096)
	for {
		n, err := os.Stdin.Read(chunk)
		if err != nil {
			return 0
		}
		if emit, err := hex.DecodeString(os.Getenv(fakeEmitEnv)); err == nil && bytes.Contains(chunk[:n], []byte("G")) {
			os.Stdout.Write(emit)
			continue
		}
		fmt.Printf("rx:%x\r\n", chunk[:n])
		if bytes.Contains(chunk[:n], []byte("Q")) {
			return 0
		}
	}
}

func fakeAgent(mode string) int {
	if mode == "echo" {
		return fakeEcho()
	}
	osc := func(body string) { fmt.Printf("\x1b]7501;%s\x1b\\", body) }
	idle := func() { osc("state=idle:app=claude-code") }
	state, err := term.MakeRaw(0)
	if err == nil {
		defer term.Restore(0, state)
	}
	fmt.Print("\x1b[?2004h")
	switch mode {
	case "approve":
		return fakeApproveTUI()
	case "crash":
		return 1
	case "deaf":
		idle()
		for {
			if _, err := os.Stat(os.Getenv("BROKER_REX_FAKE_EXIT_FILE")); err == nil {
				return 0
			}
			time.Sleep(20 * time.Millisecond)
		}
	case "leave-record":
		osc("state=done:app=claude-code")
		time.Sleep(300 * time.Millisecond)
		return 0
	case "blocked":
		msg := base64.StdEncoding.EncodeToString([]byte("Do you trust the files in this folder?"))
		osc("state=blocked:kind=permission:app=claude-code:msg=" + msg)
		fmt.Print("Trust this folder? press Enter\r\n")
		awaitEnter()
		idle()
	case "slow":
		ms, _ := strconv.Atoi(os.Getenv(fakeAgentDelay))
		time.Sleep(time.Duration(ms) * time.Millisecond)
		idle()
	case "silent":
	case "error":
		osc("state=error:app=claude-code")
	case "trust":
		fmt.Print("Is this a project you created or one you trust?\r\n\r\n  1. Yes, I trust this folder\r\n  2. No, exit\r\n\r\nEnter to confirm \u00b7 Esc to cancel\r\n")
		awaitEnter()
		idle()
	default:
		idle()
	}
	fmt.Print("fake agent ready\r\n")
	return fakeAgentLoop(mode, osc, idle)
}

func reportThroughAdapter(state string) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	args := []string{"pane", "report-agent", os.Getenv("REX_BLOCK"), "--seq", "1", "--source", "the-broker-approve", "--agent", "broker-approve", "--state", state}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), cliEnv+"=1")
	_ = cmd.Run()
}

func fakeApproveTUI() int {
	reportThroughAdapter("blocked")
	awaitEnter()
	reportThroughAdapter("idle")
	awaitEnter()
	return 0
}

func awaitEnter() {
	buf := make([]byte, 1)
	for {
		if _, err := os.Stdin.Read(buf); err != nil || buf[0] == '\r' {
			return
		}
	}
}

func fakeAgentLoop(mode string, osc func(string), idle func()) int {
	const pasteStart, pasteEnd = "\x1b[200~", "\x1b[201~"
	var buf []byte
	chunk := make([]byte, 4096)
	for {
		n, err := os.Stdin.Read(chunk)
		if err != nil {
			return 0
		}
		for _, b := range chunk[:n] {
			buf = append(buf, b)
			inPaste := bytes.LastIndex(buf, []byte(pasteStart)) > bytes.LastIndex(buf, []byte(pasteEnd))
			if b != '\r' || inPaste {
				continue
			}
			submitted := buf[:len(buf)-1]
			buf = nil
			if path := os.Getenv(fakeAgentLog); path != "" {
				if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
					fmt.Fprintf(f, "%s\n", base64.StdEncoding.EncodeToString(submitted))
					f.Close()
				}
			}
			if string(submitted) == "/exit" {
				osc("state=clear")
				return 0
			}
			if mode != "silent" {
				osc("state=working:app=claude-code")
			}
			fmt.Printf("got:%d bytes\r\n", len(submitted))
			if mode != "silent" {
				idle()
			}
		}
	}
}

type fakeAgentInstall struct {
	dir string
	log string
}

func installFakeAgent(t *testing.T) fakeAgentInstall {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range []string{"claude", "codex", "broker-approve"} {
		if err := os.Symlink(exe, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	return fakeAgentInstall{dir: dir, log: filepath.Join(dir, "submitted.log")}
}

func (f fakeAgentInstall) command(mode string, extra ...string) string {
	return f.commandFor("claude", mode, extra...)
}

func (f fakeAgentInstall) commandFor(kind, mode string, extra ...string) string {
	parts := []string{fakeAgentEnv + "=" + mode, fakeAgentLog + "=" + f.log}
	parts = append(parts, extra...)
	return strings.Join(append(parts, filepath.Join(f.dir, kind)), " ")
}

func (f fakeAgentInstall) submitted(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(f.log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		dec, err := base64.StdEncoding.DecodeString(line)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(dec))
	}
	return out
}
