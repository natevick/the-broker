package daemon

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"broker/internal/config"
	"broker/internal/jscompat"
)

func execServer(t *testing.T, env map[string]string) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	policyPath := filepath.Join(dir, "policy.yaml")
	if err := os.WriteFile(policyPath, []byte("default: ask\nrules: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeOp := filepath.Join(dir, "op")
	if err := os.WriteFile(fakeOp, []byte("#!/bin/sh\necho \"$@\" >> \""+dir+"/calls.log\"\necho KEY=v\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	base := map[string]string{"BROKER_SITE_CONFIG": "/nonexistent/site.json", "POLICY_PATH": policyPath, "OP_PATH": fakeOp, "OP_READ_STATE_PATH": filepath.Join(dir, "op-reads.json")}
	for k, v := range env {
		base[k] = v
	}
	cfg, err := config.Load(func(k string) (string, bool) { v, ok := base[k]; return v, ok }, dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg)
	s.attach(io.Discard, io.Discard)
	return s, dir
}

func fakeProfiles(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{
		"OP_ACCOUNT_FAKE_TOKEN": "tok", "OP_PROFILE_B_ACCOUNT": "fake", "OP_PROFILE_B_ENV": "env-b",
		"OP_PROFILE_A_ACCOUNT": "fake", "OP_PROFILE_A_ENV": "env-a", "OP_PROFILE_BROKEN_ENV": "env-x",
	} {
		t.Setenv(k, v)
	}
}

func TestStatusReportsTheProfilesTheWarningsAndTheReadCounts(t *testing.T) {
	fakeProfiles(t)
	dir := t.TempDir()
	statePath := filepath.Join(dir, "op-reads.json")
	now := jscompat.ParseDate("2026-12-20T00:00:00Z")
	if err := os.WriteFile(statePath, []byte(`{"fake":[`+jscompat.FormatNumber(now-1000)+`,1000],"other":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, _ := execServer(t, map[string]string{"OP_READ_STATE_PATH": statePath})
	s.ops.Now = func() float64 { return now }
	_, body, _ := do(t, s, "GET", "/status", "")
	want := `"op":{"profiles":[{"name":"a","account":"fake","environmentId":"env-a"},{"name":"b","account":"fake","environmentId":"env-b"}],"warnings":["profile 'broken': missing OP_PROFILE_BROKEN_ACCOUNT — excluded"],"secretHold":{"ttlMs":600000,"held":0,"hits":0,"misses":0,"fallbacks":0,"readsLast10m":{"fake":1,"other":0}}}`
	if !strings.Contains(body, want) {
		t.Errorf("got %s", body)
	}
}

func TestEnteringLockdownDropsHeldReadsAndSaysSoOnlyWhenItDroppedSome(t *testing.T) {
	fakeProfiles(t)
	s, dir := execServer(t, nil)
	var out bytes.Buffer
	s.Out = &out
	s.modes.Lockdown()
	if out.Len() != 0 {
		t.Errorf("nothing held, nothing logged: %q", out.String())
	}
	s.modes.Revert()
	profile, _ := s.ops.GetProfile("a")
	if _, err := s.ops.ReadEnvironment(profile); err != nil {
		t.Fatal(err)
	}
	s.modes.Lockdown()
	if out.String() != "[op] lockdown — dropped 1 held environment read(s)\n" {
		t.Errorf("got %q", out.String())
	}
	if _, err := s.ops.ReadEnvironment(profile); err != nil {
		t.Fatal(err)
	}
	calls, _ := os.ReadFile(filepath.Join(dir, "calls.log"))
	if n := strings.Count(string(calls), "\n"); n != 2 {
		t.Errorf("the read after lockdown ran op again, so %d calls: %q", n, calls)
	}
}

func TestProfileListLine(t *testing.T) {
	if got := profileList(nil); got != "(none configured)" {
		t.Errorf("got %q", got)
	}
	if got := profileList([]string{"a", "b"}); got != "a, b" {
		t.Errorf("got %q", got)
	}
}

func TestTheUmaskWrapperIsCheckedOnceWhenTheServerIsBuilt(t *testing.T) {
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "umask-exec")
	s, _ := execServer(t, map[string]string{"BROKER_UMASK_WRAPPER": wrapper})
	if len(s.host.Prefix()) != 0 {
		t.Errorf("a missing wrapper means no front-end: %v", s.host.Prefix())
	}
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if len(s.host.Prefix()) != 0 {
		t.Error("the check is made at start, not per command")
	}
	s, _ = execServer(t, map[string]string{"BROKER_UMASK_WRAPPER": wrapper})
	if got := s.host.Prefix(); len(got) != 1 || got[0] != wrapper {
		t.Errorf("an installed wrapper is the front-end: %v", got)
	}
}

func isolationEnv(t *testing.T, dir string) map[string]string {
	t.Helper()
	etc := filepath.Join(dir, "etc")
	for _, d := range []string{etc, filepath.Join(etc, "curlhome")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{filepath.Join(etc, "curlhome", ".curlrc"), filepath.Join(etc, "gitconfig"), filepath.Join(dir, "runner.py"), filepath.Join(dir, "umask-exec")} {
		if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return map[string]string{
		"BROKER_HOST_ETC":       etc,
		"BROKER_RUNNER_PY":      filepath.Join(dir, "runner.py"),
		"BROKER_UMASK_WRAPPER":  filepath.Join(dir, "umask-exec"),
		"BROKER_HOST_OWNER_UID": strconv.Itoa(os.Getuid()),
	}
}

func credentialedPolicy(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "conf", "policy.yaml")
	text := "default: ask\nrules:\n  - match: \"echo *\"\n    action: allow\n    creds: [KEY]\n    profiles: [b]\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func repoTempDir(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(filepath.Join(wd, "..", ".."), ".daemon-test.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	dir, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestACredentialedExecOverTheOpBudgetIsRefusedForTheProfilesAccount(t *testing.T) {
	fakeProfiles(t)
	dir := repoTempDir(t)
	env := isolationEnv(t, dir)
	for k, v := range map[string]string{
		"POLICY_PATH":           credentialedPolicy(t, dir),
		"OP_READ_BUDGET":        "2",
		"OP_READ_STATE_PATH":    filepath.Join(dir, "state.json"),
		"BROKER_SOCKET":         filepath.Join(dir, "exec.sock"),
		"AUDIT_PATH":            filepath.Join(dir, "audit.jsonl"),
		"QUEUE_PATH":            filepath.Join(dir, "queue.jsonl"),
		"GRANTS_PATH":           filepath.Join(dir, "grants.json"),
		"OP_SECRET_HOLD_TTL_MS": "0",
	} {
		env[k] = v
	}
	s, _ := execServer(t, env)
	if err := os.MkdirAll(s.cfg.PinnedCwd, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"command":"echo","args":["x"],"profile":"b","credentials":["KEY"]}`
	_, first, _ := do(t, s, "POST", "/exec", body)
	if strings.Contains(first, "budget exhausted") {
		t.Fatalf("the first run is inside the budget: %s", first)
	}
	_, last, _ := do(t, s, "POST", "/exec", body)
	if !strings.Contains(last, "budget exhausted for account 'fake'") {
		t.Errorf("got %s", last)
	}
}

func TestAnObjectPrototypeNameIsNotACredentialTheProfileHas(t *testing.T) {
	fakeProfiles(t)
	s, _ := execServer(t, nil)
	profile, _ := s.ops.GetProfile("b")
	if _, err := s.getCredentials(profile, []string{"KEY"}); err != nil {
		t.Fatalf("a key the profile has resolves: %v", err)
	}
	_, err := s.getCredentials(profile, []string{"toString"})
	if err == nil || !strings.Contains(err.Error(), "keys missing from profile 'b' Environment: toString") {
		t.Errorf("got %v", err)
	}
}
