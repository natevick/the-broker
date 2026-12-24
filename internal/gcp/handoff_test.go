package gcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPrepareMakesAPrivateDirWithAPrivateTokenFileAndAnEmptyConfigDir(t *testing.T) {
	e := newEnv(t)
	h, err := e.m.Prepare(profile(), Token{Value: minted})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Remove()
	base := filepath.Join(e.dir, "shm")
	if filepath.Dir(h.Dir) != base || !strings.HasPrefix(filepath.Base(h.Dir), "broker-gcp-") || len(filepath.Base(h.Dir)) != len("broker-gcp-")+32 {
		t.Errorf("a random per-run name under the base: %s", h.Dir)
	}
	mode := func(path string) os.FileMode {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info.Mode().Perm()
	}
	if mode(h.Dir) != 0o700 || mode(h.Dir+"/config") != 0o700 || mode(h.Dir+"/token") != 0o600 {
		t.Errorf("modes: dir %o config %o token %o", mode(h.Dir), mode(h.Dir+"/config"), mode(h.Dir+"/token"))
	}
	if data, _ := os.ReadFile(h.Dir + "/token"); string(data) != minted {
		t.Errorf("the token file holds exactly the token: %q", data)
	}
	if entries, _ := os.ReadDir(h.Dir + "/config"); len(entries) != 0 {
		t.Errorf("the per-run config dir is empty: %v", entries)
	}
	want := map[string]string{
		"CLOUDSDK_AUTH_ACCESS_TOKEN_FILE": h.Dir + "/token",
		"CLOUDSDK_CONFIG":                 h.Dir + "/config",
		"CLOUDSDK_CORE_PROJECT":           "my-project-1",
		"GOOGLE_OAUTH_ACCESS_TOKEN":       minted,
	}
	if h.Env.Len() != len(want) {
		t.Errorf("exactly the four variables: %v", h.Env.Keys())
	}
	for k, v := range want {
		if got, _ := h.Env.Get(k); got != v {
			t.Errorf("%s = %v", k, got)
		}
	}
	for i, name := range CredentialNames {
		if _, ok := h.Env.Get(name); !ok {
			t.Errorf("CredentialNames[%d] %s is not in the env", i, name)
		}
	}
}

func TestPrepareRunsAsTheRunnerAndPutsTheTokenOnStdinNotInArgv(t *testing.T) {
	e := newEnv(t)
	h, err := e.m.Prepare(profile(), Token{Value: minted})
	if err != nil {
		t.Fatal(err)
	}
	h.Remove()
	log, _ := os.ReadFile(e.dir + "/sudo.log")
	lines := strings.Split(strings.TrimSpace(string(log)), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "-n -u runner -- /bin/sh -c ") || !strings.HasPrefix(lines[1], "-n -u runner -- /bin/rm -rf "+h.Dir) {
		t.Errorf("one sudo to prepare and one to remove, both as the runner: %q", lines)
	}
	mustNotContain(t, "sudo argv", string(log), minted, operatorToken)
}

func TestRemoveDeletesTheWholeDirAndAWrongPathIsNeverPassedToRm(t *testing.T) {
	e := newEnv(t)
	h, err := e.m.Prepare(profile(), Token{Value: minted})
	if err != nil {
		t.Fatal(err)
	}
	h.Remove()
	if _, err := os.Stat(h.Dir); !os.IsNotExist(err) {
		t.Errorf("the directory is gone: %v", err)
	}
	h.Remove()

	victim := filepath.Join(e.dir, "precious")
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{victim, "", "/", filepath.Join(e.dir, "shm")} {
		(&Handoff{Dir: dir, m: e.m}).Remove()
	}
	var nilHandoff *Handoff
	nilHandoff.Remove()
	if _, err := os.Stat(victim); err != nil {
		t.Errorf("a directory that is not a token directory is left alone: %v", err)
	}
}

func TestEachRunGetsItsOwnDirectory(t *testing.T) {
	e := newEnv(t)
	a, err := e.m.Prepare(profile(), Token{Value: minted})
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.m.Prepare(profile(), Token{Value: minted})
	if err != nil {
		t.Fatal(err)
	}
	if a.Dir == b.Dir {
		t.Error("two runs share a directory")
	}
	a.Remove()
	if _, err := os.Stat(b.Dir + "/token"); err != nil {
		t.Errorf("removing one run leaves the other: %v", err)
	}
	b.Remove()
}

func TestAFailedPrepareLeavesNothingBehindAndSaysNothingAboutTheToken(t *testing.T) {
	e := newEnv(t)
	e.m.opts.TokenBase = filepath.Join(e.dir, "no-such-base")
	h, err := e.m.Prepare(profile(), Token{Value: minted})
	if err == nil || h != nil {
		t.Fatalf("an unusable base is an error: %v", err)
	}
	mustNotContain(t, "the error", err.Error(), minted)
	if !strings.HasPrefix(err.Error(), "could not hand the GCP token for 'prod-ro' to the runner: ") {
		t.Errorf("%s", err)
	}
	e.m.opts.RunnerUser = ""
	if _, err := e.m.Prepare(profile(), Token{Value: minted}); err == nil {
		t.Error("no runner is an error")
	}
}

func TestSweepRemovesLeftoverTokenDirsAndNothingElse(t *testing.T) {
	e := newEnv(t)
	base := filepath.Join(e.dir, "shm")
	for _, name := range []string{"broker-gcp-aaaa", "broker-gcp-bbbb"} {
		if err := os.MkdirAll(filepath.Join(base, name, "config"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, name, "token"), []byte(minted), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keep := []string{"other-dir", "broker-gcp", "xbroker-gcp-aaaa"}
	for _, name := range keep {
		if err := os.MkdirAll(filepath.Join(base, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(base, "broker-gcp-file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(e.dir, "symlink-target")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(base, "broker-gcp-link")); err != nil {
		t.Fatal(err)
	}
	n, err := e.m.Sweep()
	if err != nil || n != 2 {
		t.Fatalf("two leftover dirs swept: %d %v", n, err)
	}
	entries, _ := os.ReadDir(base)
	names := []string{}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if strings.Join(names, ",") != "broker-gcp,broker-gcp-file,broker-gcp-link,other-dir,xbroker-gcp-aaaa" {
		t.Errorf("only the token dirs went: %v", names)
	}
	if _, err := os.Stat(target); err != nil {
		t.Errorf("a symlink is not followed: %v", err)
	}
	if n, err := e.m.Sweep(); err != nil || n != 0 {
		t.Errorf("a second sweep finds nothing: %d %v", n, err)
	}
}

func TestOnMacOSTheBaseIsTheRunnersTempDirAndFallsBackToTmp(t *testing.T) {
	e := newEnv(t)
	e.m.opts.TokenBase = ""
	e.m.opts.GOOS = "darwin"
	temp := filepath.Join(e.dir, "var-folders", "T")
	if err := os.MkdirAll(temp, 0o700); err != nil {
		t.Fatal(err)
	}
	e.write(filepath.Join(e.dir, "bin", "sudo"), "#!/bin/sh\necho \"$*\" >> \""+e.dir+"/sudo.log\"\ncase \"$5\" in\n  /usr/bin/getconf) echo \""+temp+"/\" ;;\n  *) shift 4; exec \"$@\" ;;\nesac\n", 0o755)
	if base := e.m.tokenBase(); base != temp {
		t.Errorf("the runner's temp dir without its trailing slash: %s", base)
	}
	h, err := e.m.Prepare(profile(), Token{Value: minted})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Remove()
	if filepath.Dir(h.Dir) != temp {
		t.Errorf("the dir is made there: %s", h.Dir)
	}
	e.m.tempBase = ""
	e.write(filepath.Join(e.dir, "bin", "sudo"), "#!/bin/sh\nexit 1\n", 0o755)
	if base := e.m.tokenBase(); base != "/tmp" {
		t.Errorf("fallback: %s", base)
	}
	e.m.tempBase = ""
	e.write(filepath.Join(e.dir, "bin", "sudo"), "#!/bin/sh\necho 'relative/path'\n", 0o755)
	if base := e.m.tokenBase(); base != "/tmp" {
		t.Errorf("a relative answer is not trusted: %s", base)
	}
}

func TestOnLinuxTheBaseIsDevShm(t *testing.T) {
	e := newEnv(t)
	e.m.opts.TokenBase = ""
	e.m.opts.GOOS = "linux"
	if base := e.m.tokenBase(); base != "/dev/shm" {
		t.Errorf("%s", base)
	}
}
