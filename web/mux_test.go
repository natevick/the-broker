package main

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func muxEnv(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

func TestMuxDefaultsToHerdrWithEveryExistingDefaultUnchanged(t *testing.T) {
	c, err := loadConfig(muxEnv(nil), "/home/x")
	if err != nil || c.Mux != "herdr" || c.AttachRemoteBin != "herdr" || c.HerdrBin != "herdr" {
		t.Fatalf("%+v %v", c, err)
	}
	c, err = loadConfig(muxEnv(map[string]string{"BROKER_WEB_MUX": " herdr ", "BROKER_WEB_HERDR_BIN": "/opt/herdr"}), "/home/x")
	if err != nil || c.Mux != "herdr" || c.HerdrBin != "/opt/herdr" || c.AttachRemoteBin != "herdr" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestMuxRexTakesTheAdapterFromRexBinAndKeepsTheOtherHerdrVariablesWorking(t *testing.T) {
	c, err := loadConfig(muxEnv(map[string]string{"BROKER_WEB_MUX": "rex"}), "/home/x")
	if err != nil || c.Mux != "rex" || c.HerdrBin != "/usr/local/bin/broker-rex" || c.AttachRemoteBin != "broker-rex" || c.HerdrBinIgnored != "" {
		t.Fatalf("%+v %v", c, err)
	}
	c, err = loadConfig(muxEnv(map[string]string{
		"BROKER_WEB_MUX": "rex", "BROKER_WEB_REX_BIN": "/opt/broker-rex", "BROKER_WEB_ATTACH_REMOTE_BIN": "/usr/local/bin/broker-rex",
		"BROKER_WEB_HERDR_MACHINES": "agent", "BROKER_WEB_HERDR_ATTACH_SSH": "agent=agent-local",
	}), "/home/x")
	if err != nil || c.HerdrBin != "/opt/broker-rex" || c.AttachRemoteBin != "/usr/local/bin/broker-rex" ||
		!slices.Equal(c.HerdrMachines, []string{"agent"}) || c.AttachSSH["agent"] != "agent-local" {
		t.Fatalf("%+v %v", c, err)
	}
	c, err = loadConfig(muxEnv(map[string]string{"BROKER_WEB_HERDR_BIN": "/opt/herdr", "BROKER_WEB_ATTACH_REMOTE_BIN": "herdr-wrapper"}), "/home/x")
	if err != nil || c.Mux != "herdr" || c.AttachRemoteBin != "herdr-wrapper" {
		t.Fatalf("the remote bin override applies to herdr too: %+v %v", c, err)
	}
}

func TestMuxRexIgnoresTheHerdrBinaryTheEnvFileAlreadyPins(t *testing.T) {
	pinned := map[string]string{"BROKER_WEB_HERDR_BIN": "/opt/herdr-shim"}
	c, err := loadConfig(muxEnv(map[string]string{"BROKER_WEB_MUX": "rex", "BROKER_WEB_HERDR_BIN": "/opt/herdr-shim"}), "/home/x")
	if err != nil || c.HerdrBin != "/usr/local/bin/broker-rex" || c.HerdrBinIgnored != "/opt/herdr-shim" {
		t.Fatalf("one line (BROKER_WEB_MUX=rex) must be enough to cut over: %+v %v", c, err)
	}
	c, err = loadConfig(muxEnv(map[string]string{"BROKER_WEB_MUX": "rex", "BROKER_WEB_HERDR_BIN": "/opt/herdr-shim", "BROKER_WEB_REX_BIN": "/opt/broker-rex"}), "/home/x")
	if err != nil || c.HerdrBin != "/opt/broker-rex" || c.HerdrBinIgnored != "/opt/herdr-shim" {
		t.Fatalf("%+v %v", c, err)
	}
	c, err = loadConfig(muxEnv(pinned), "/home/x")
	if err != nil || c.Mux != "herdr" || c.HerdrBin != "/opt/herdr-shim" || c.HerdrBinIgnored != "" {
		t.Fatalf("one line (dropping BROKER_WEB_MUX) must be enough to roll back: %+v %v", c, err)
	}
	c, err = loadConfig(muxEnv(map[string]string{"BROKER_WEB_HERDR_BIN": "/opt/herdr-shim", "BROKER_WEB_REX_BIN": "/opt/broker-rex"}), "/home/x")
	if err != nil || c.HerdrBin != "/opt/herdr-shim" || c.RexBin != "" {
		t.Fatalf("BROKER_WEB_REX_BIN must not touch herdr mode: %+v %v", c, err)
	}
	c, err = loadConfig(muxEnv(map[string]string{"BROKER_WEB_REX_BIN": "relative"}), "/home/x")
	if err != nil || c.Mux != "herdr" {
		t.Fatalf("herdr mode never looks at BROKER_WEB_REX_BIN: %+v %v", c, err)
	}
}

func TestMuxAndRemoteBinMisconfigurationIsAStartupError(t *testing.T) {
	for name, kv := range map[string]map[string]string{
		"unknown mux":             {"BROKER_WEB_MUX": "tmux"},
		"wrong case":              {"BROKER_WEB_MUX": "Rex"},
		"a list":                  {"BROKER_WEB_MUX": "herdr,rex"},
		"relative rex bin":        {"BROKER_WEB_MUX": "rex", "BROKER_WEB_REX_BIN": "broker-rex"},
		"relative herdr bin":      {"BROKER_WEB_HERDR_BIN": "herdr"},
		"remote bin flag":         {"BROKER_WEB_ATTACH_REMOTE_BIN": "-oProxyCommand=x"},
		"remote bin with space":   {"BROKER_WEB_ATTACH_REMOTE_BIN": "broker-rex --evil"},
		"remote bin with shell":   {"BROKER_WEB_ATTACH_REMOTE_BIN": "broker-rex;id"},
		"remote bin assignment":   {"BROKER_WEB_ATTACH_REMOTE_BIN": "X=1"},
		"remote bin newline":      {"BROKER_WEB_ATTACH_REMOTE_BIN": "a\nb"},
		"remote bin too long":     {"BROKER_WEB_ATTACH_REMOTE_BIN": strings.Repeat("a", 129)},
		"remote bin with mux set": {"BROKER_WEB_MUX": "rex", "BROKER_WEB_ATTACH_REMOTE_BIN": "$(id)"},
	} {
		if _, err := loadConfig(muxEnv(kv), "/home/x"); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := loadConfig(muxEnv(map[string]string{"BROKER_WEB_ATTACH_REMOTE_BIN": strings.Repeat("a", 128)}), "/home/x"); err != nil {
		t.Errorf("a 128 character command word was refused: %v", err)
	}
}

func TestRemoteAttachRunsTheConfiguredCommandWord(t *testing.T) {
	h := newHerdr("/usr/local/bin/broker-rex", []string{"agent"}).WithAttachSSH(map[string]string{"agent": "agent-local"}).WithMux("rex", "broker-rex")
	cmd, err := h.AttachCmd("agent", "block:0123abcd-4567-89ab-cdef-0123456789ab")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/usr/bin/ssh", "-tt", "-o", "BatchMode=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no",
		"-o", "ClearAllForwardings=yes", "-o", "PermitLocalCommand=no", "agent-local", "--", "env", "COLORTERM=truecolor", "broker-rex",
		"agent", "attach", "block:0123abcd-4567-89ab-cdef-0123456789ab", "--takeover"}
	if !slices.Equal(cmd.Args, want) {
		t.Fatalf("argv %q", cmd.Args)
	}
}

func TestFailuresNameTheActiveMultiplexer(t *testing.T) {
	h := newHerdr("/nonexistent/broker-rex", nil).WithMux("rex", "broker-rex")
	if _, err := h.Version(t.Context()); err == nil || err.Error() != "rex could not be run" {
		t.Fatalf("%v", err)
	}
	if _, err := newHerdr("/nonexistent/herdr", nil).Version(t.Context()); err == nil || err.Error() != "herdr could not be run" {
		t.Fatalf("%v", err)
	}
	if (*Herdr)(nil).Mux() != "herdr" {
		t.Fatal("a missing multiplexer reads as herdr")
	}
}

func TestAboutNamesTheActiveMultiplexer(t *testing.T) {
	fx := newFixture(t)
	got := decodeBody(t, fx.get("/api/about", fx.phoneCookie()))
	if got["mux"] != "herdr" {
		t.Fatalf("default: %v", got)
	}
	fx.app.herdr = newHerdr("/usr/local/bin/broker-rex", nil).WithMux("rex", "broker-rex")
	got = decodeBody(t, fx.get("/api/about", fx.phoneCookie()))
	if got["mux"] != "rex" {
		t.Fatalf("rex: %v", got)
	}
}

func TestSettingsAndAttachFailureTextTakeTheMultiplexerNameFromAbout(t *testing.T) {
	files := staticFiles(t, ".js")
	containsAll(t, files["screens.js"], `text: muxName(about && about.mux)`)
	if strings.Contains(files["screens.js"], `text: "herdr"`) || strings.Contains(files["termlib.js"], `"herdr could not`) {
		t.Fatal("a hard-coded multiplexer name came back")
	}
	containsAll(t, files["terminal.js"], `closeText(event.reason, deps.mux())`)
	containsAll(t, files["app.js"], `mux: () => muxName(state.about && state.about.mux)`)
}

func TestRexAdapterSeesItsSocketVariablesAndHerdrNeverDoes(t *testing.T) {
	t.Setenv("BROKER_REX_SOCKET", "/run/user/1/rex/s.sock")
	t.Setenv("BROKER_REX_CONFIG", "/etc/broker-rex.json")
	t.Setenv("REX_SERVER", "unix:///run/user/1/rex/server.sock")
	t.Setenv("REX_BLOCK", "block:x")
	t.Setenv("BROKER_WEB_OWNER", "secret-owner")
	rex := newHerdr("/usr/local/bin/broker-rex", nil).WithMux("rex", "broker-rex").env()
	for _, want := range []string{"BROKER_REX_SOCKET=/run/user/1/rex/s.sock", "BROKER_REX_CONFIG=/etc/broker-rex.json", "REX_SERVER=unix:///run/user/1/rex/server.sock"} {
		if !slices.Contains(rex, want) {
			t.Errorf("the adapter lost %s", want)
		}
	}
	for _, leaked := range []string{"REX_BLOCK=block:x", "BROKER_WEB_OWNER=secret-owner"} {
		if slices.Contains(rex, leaked) {
			t.Errorf("the adapter inherited %s", leaked)
		}
	}
	for _, kv := range newHerdr("herdr", nil).env() {
		if strings.HasPrefix(kv, "BROKER_REX_") || strings.HasPrefix(kv, "REX_") {
			t.Errorf("herdr inherited %s", kv)
		}
	}
}

func fakeVersionBin(t *testing.T, line string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "mux")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho '"+line+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestStartupRefusesAHalfSwitchedBinaryInEitherDirection(t *testing.T) {
	cases := []struct {
		name    string
		mux     string
		version string
		usable  bool
	}{
		{"rex with the adapter", "rex", "broker-rex 0.1.0 (rex 0.9, api 16)", true},
		{"rex with a herdr binary", "rex", "herdr 0.5.0", false},
		{"herdr with herdr", "herdr", "herdr 0.5.0", true},
		{"herdr with the adapter", "herdr", "broker-rex 0.1.0 (rex 0.9, api 16)", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHerdr(fakeVersionBin(t, c.version), nil).WithMux(c.mux, "x")
			var logs bytes.Buffer
			log := slog.New(slog.NewTextHandler(&logs, nil))
			verifyMux(t.Context(), h, Config{Mux: c.mux, HerdrBin: h.bin}, log)
			_, err := h.Version(t.Context())
			if c.usable && err != nil {
				t.Fatalf("the matching binary was refused: %v\n%s", err, logs.String())
			}
			if !c.usable {
				if err == nil {
					t.Fatalf("a half switched binary stayed usable\n%s", logs.String())
				}
				if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "Sessions tab is disabled") {
					t.Fatalf("no clear startup warning:\n%s", logs.String())
				}
				if _, err := h.AttachCmd("", "block:0123abcd-4567-89ab-cdef-0123456789ab"); err == nil {
					t.Fatal("a refused multiplexer must not start attaches either")
				}
			}
		})
	}
}

func TestStartupLogsWhichHerdrBinaryWasIgnored(t *testing.T) {
	h := newHerdr(fakeVersionBin(t, "broker-rex 0.1.0 (rex 0.9, api 16)"), nil).WithMux("rex", "broker-rex")
	var logs bytes.Buffer
	verifyMux(t.Context(), h, Config{Mux: "rex", HerdrBin: h.bin, HerdrBinIgnored: "/opt/herdr-shim"}, slog.New(slog.NewTextHandler(&logs, nil)))
	if !strings.Contains(logs.String(), "BROKER_WEB_HERDR_BIN is ignored") || !strings.Contains(logs.String(), "/opt/herdr-shim") {
		t.Fatalf("the ignored variable was not logged:\n%s", logs.String())
	}
}

func TestSessionStartFailuresNameTheActiveMultiplexer(t *testing.T) {
	cases := []struct {
		name  string
		reply string
		want  string
	}{
		{"another directory", `{"result":{"root_pane":{"pane_id":"block:a","cwd":"/elsewhere"}}}`, "%s opened /elsewhere instead"},
		{"no pane", `{}`, "%s's reply named no pane"},
	}
	for _, mux := range []string{"herdr", "rex"} {
		for _, c := range cases {
			t.Run(mux+" "+c.name, func(t *testing.T) {
				bin := filepath.Join(t.TempDir(), "mux")
				if err := os.WriteFile(bin, []byte("#!/bin/sh\necho '"+c.reply+"'\n"), 0o700); err != nil {
					t.Fatal(err)
				}
				h := newHerdr(bin, nil).WithMux(mux, mux)
				_, err := h.StartSession(t.Context(), SessionSpec{Cwd: "/home/x", Label: "l", Kind: "claude"})
				var step *stepError
				if !errors.As(err, &step) || !strings.Contains(step.Detail, fmt.Sprintf(c.want, mux)) {
					t.Fatalf("%v", err)
				}
			})
		}
	}
}
