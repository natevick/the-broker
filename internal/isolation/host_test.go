package isolation

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	emptyDir   = "/srv/empty"
	runnerHome = "/home/runner"
	hostEtc    = "/etc/the-broker"
)

func credentialed(cmd string) Runner {
	return RunnerIsolation(cmd, emptyDir, Credentialed, runnerHome, hostEtc)
}

func varNames(env []string) []string {
	names := make([]string, len(env))
	for i, e := range env {
		names[i] = e[:strings.Index(e, "=")]
	}
	return names
}

func TestModeForTable(t *testing.T) {
	check := func(name string, got, want Mode) {
		t.Helper()
		if got != want {
			t.Errorf("%s: got %s", name, got)
		}
	}
	check("op refs make a run credentialed", ModeFor(1, 0, false), Credentialed)
	check("--aws STS env alone makes a run credentialed", ModeFor(0, 3, false), Credentialed)
	check("credentialed wins over isolatedHome", ModeFor(2, 0, true), Credentialed)
	check("an auto-read with no credentials is home mode", ModeFor(0, 0, true), Home)
	check("anything else is untouched", ModeFor(0, 0, false), None)
}

func TestHomeAndNoneModes(t *testing.T) {
	if got := RunnerIsolation("flyio", emptyDir, None, runnerHome, hostEtc); len(got.FreshDirs) != 0 || len(got.Env) != 0 {
		t.Errorf("mode none adds nothing: %+v", got)
	}
	home := RunnerIsolation("gh", emptyDir, Home, runnerHome, hostEtc)
	want := []string{}
	for _, v := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "GH_CONFIG_DIR"} {
		want = append(want, v+"="+emptyDir)
	}
	if !slices.Equal(home.Env, want) {
		t.Errorf("mode home points exactly the six home vars at the empty dir: %v", home.Env)
	}
	if len(RunnerIsolation("crunchy", emptyDir, Home, runnerHome, hostEtc).FreshDirs) != 0 {
		t.Error("mode home takes no fresh dirs, even for crunchy")
	}
}

func TestCredentialedEnvironment(t *testing.T) {
	rwx := credentialed("rwx")
	has := func(entry string) bool { return slices.Contains(rwx.Env, entry) }
	for _, v := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "GH_CONFIG_DIR", "DOCKER_CONFIG"} {
		if !has(v + "=" + emptyDir) {
			t.Errorf("credentialed: %s is the empty dir", v)
		}
	}
	if !has("CURL_HOME=" + hostEtc + "/curlhome") {
		t.Error("credentialed: CURL_HOME is the root-owned curlhome")
	}
	if !has("AWS_CONFIG_FILE=/dev/null") || !has("AWS_SHARED_CREDENTIALS_FILE=/dev/null") {
		t.Error("credentialed: aws config and credentials files are /dev/null")
	}
	if !has("GIT_CONFIG_GLOBAL=" + hostEtc + "/gitconfig") {
		t.Error("credentialed: git reads the root-owned gitconfig")
	}
	for _, e := range []string{"PSQLRC=/dev/null", "KUBECTL_KUBERC=false", "PYTHONNOUSERSITE=1", "NPM_CONFIG_USERCONFIG=/dev/null"} {
		if !has(e) {
			t.Errorf("credentialed: %s is neutralised", e)
		}
	}
	if !has("AGENT_GH_AUDIT=" + runnerHome + "/.local/state/agent-gh-audit.jsonl") {
		t.Error("credentialed: the wrapper audit log is pinned under the runner's home")
	}
	if !has("FLY_CONFIG_DIR="+runnerHome+"/.fly") || len(credentialed("flyio").FreshDirs) != 0 {
		t.Error("credentialed: FLY_CONFIG_DIR is the runner's existing .fly, not a fresh dir")
	}
	if len(rwx.FreshDirs) != 0 {
		t.Error("credentialed: a tool with no table entry gets no fresh dirs")
	}
	seen := map[string]bool{}
	for _, name := range varNames(rwx.Env) {
		if seen[name] {
			t.Errorf("credentialed: %s is set twice", name)
		}
		seen[name] = true
	}
}

func TestFreshDirTable(t *testing.T) {
	crunchy := credentialed("crunchy")
	if !slices.Equal(crunchy.FreshDirs, []string{"XDG_CONFIG_HOME"}) || slices.Contains(varNames(crunchy.Env), "XDG_CONFIG_HOME") || !slices.Contains(crunchy.Env, "XDG_CACHE_HOME="+emptyDir) {
		t.Errorf("crunchy gets a fresh XDG_CONFIG_HOME instead of the empty dir: %+v", crunchy)
	}
	gh := credentialed("gh")
	if !slices.Equal(gh.FreshDirs, []string{"XDG_CACHE_HOME"}) || slices.Contains(varNames(gh.Env), "XDG_CACHE_HOME") || !slices.Contains(gh.Env, "XDG_CONFIG_HOME="+emptyDir) {
		t.Errorf("gh gets a fresh XDG_CACHE_HOME instead of the empty dir: %+v", gh)
	}
	for _, cmd := range []string{"/usr/bin/gh", "/usr/local/bin/crunchy", "crunchy2", "flyio", "constructor", "toString", "__proto__"} {
		if len(credentialed(cmd).FreshDirs) != 0 {
			t.Errorf("the fresh-dir table matches exact argv0 only: %s", cmd)
		}
	}
}

func TestRunnerArgv(t *testing.T) {
	wrapper := []string{"/usr/local/bin/broker-umask-exec"}
	crunchy := credentialed("crunchy")
	rwx := credentialed("rwx")
	home := RunnerIsolation("gh", emptyDir, Home, runnerHome, hostEtc)
	setenvs := func(argv []string) []string {
		out := []string{}
		for i, a := range argv {
			if i > 0 && argv[i-1] == "--setenv" {
				out = append(out, a)
			}
		}
		return out
	}
	argv := RunnerArgv(wrapper, crunchy, "crunchy", []string{"list"})
	dashes := slices.Index(argv, "--")
	if argv[0] != wrapper[0] || argv[1] != "--setenv" || strings.Join(argv[dashes:], " ") != "-- crunchy list" || argv[dashes-2] != "--fresh-dir" || argv[dashes-1] != "XDG_CONFIG_HOME" {
		t.Errorf("a credentialed run is the front-end, --setenv pairs, --fresh-dir, a mandatory --, then the command: %v", argv)
	}
	if !slices.Equal(setenvs(argv), crunchy.Env) || slices.Contains(argv, "/usr/bin/env") {
		t.Error("every env entry rides --setenv, and /usr/bin/env is never used")
	}
	hostile := RunnerArgv(wrapper, rwx, "--fresh-dir", []string{"HOME=/home/agentrun", "--setenv", "x"})
	if strings.Join(hostile[slices.Index(hostile, "--")+1:], "|") != "--fresh-dir|HOME=/home/agentrun|--setenv|x" {
		t.Errorf("a hostile argv0 and args stay after the --, as the command: %v", hostile)
	}
	for i, a := range hostile[1:slices.Index(hostile, "--")] {
		if (i%2 == 0 && a != "--setenv") || (i%2 == 1 && !strings.Contains(a, "=")) {
			t.Errorf("only the runner's own flags precede the --: %v", hostile)
		}
	}
	wantHome := wrapper[0]
	for _, e := range home.Env {
		wantHome += " --setenv " + e
	}
	if got := strings.Join(RunnerArgv(wrapper, home, "gh", []string{"pr", "list"}), " "); got != wantHome+" -- gh pr list" {
		t.Errorf("an auto-read is the same shape with the six home vars only: %s", got)
	}
	if got := strings.Join(RunnerArgv(wrapper, RunnerIsolation("flyio", emptyDir, None, runnerHome, hostEtc), "flyio", []string{"status"}), " "); got != wrapper[0]+" flyio status" {
		t.Errorf("a plain run is front-end plus the command, untouched: %s", got)
	}
	verbatim := RunnerArgv(wrapper, rwx, "rwx", []string{"a b", "--x=;"})
	if got := strings.Join(verbatim[len(verbatim)-3:], "|"); got != "rwx|a b|--x=;" {
		t.Errorf("args are passed through verbatim after the command: %s", got)
	}
	if got := RunnerArgv(nil, RunnerIsolation("x", emptyDir, None, runnerHome, hostEtc), "x", nil); !slices.Equal(got, []string{"x"}) {
		t.Errorf("no wrapper and no isolation is the bare command: %v", got)
	}
}

func TestHostIsolationProblem(t *testing.T) {
	root := t.TempDir()
	uid := float64(os.Getuid())
	file := func(name string, mode os.FileMode) string {
		p := filepath.Join(root, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	problem := func(files []string, owner float64) string {
		p, _ := HostIsolationProblem(files, owner)
		return p
	}
	good := file("good", 0o755)
	if problem([]string{good}, uid) != "" {
		t.Error("a regular, owned, non-writable file passes")
	}
	if !strings.Contains(problem([]string{good}, uid+1), "owned by uid") {
		t.Error("a file owned by someone else is refused")
	}
	if !strings.Contains(problem([]string{file("gw", 0o775)}, uid), "writable") {
		t.Error("a group-writable file is refused")
	}
	if !strings.Contains(problem([]string{file("ow", 0o757)}, uid), "writable") {
		t.Error("a world-writable file is refused")
	}
	if !strings.Contains(problem([]string{filepath.Join(root, "nope")}, uid), "cannot be read (ENOENT)") {
		t.Error("a missing file is refused")
	}
	if err := os.Symlink(good, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(problem([]string{filepath.Join(root, "link")}, uid), "not a regular file") {
		t.Error("a symlink is refused even when its target is fine")
	}
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(problem([]string{filepath.Join(root, "dir")}, uid), "not a regular file") {
		t.Error("a directory is refused")
	}
	first := problem([]string{good, filepath.Join(root, "nope")}, uid)
	if !strings.HasPrefix(first, "host isolation not installed: run deploy/install-isolation.sh (") || !strings.Contains(first, "nope") {
		t.Errorf("the first problem wins and names the install script and the file: %s", first)
	}
	if got := problem([]string{good}, uid+1); !strings.Contains(got, "not "+strconv.Itoa(os.Getuid()+1)) {
		t.Errorf("the owner uid is named: %s", got)
	}
}

func TestHostFilesFor(t *testing.T) {
	if len(HostFilesFor(None, "/f", "/r", hostEtc)) != 0 {
		t.Error("mode none needs nothing")
	}
	if got := HostFilesFor(Home, "/f", "/r", hostEtc); !slices.Equal(got, []string{"/f", "/r"}) {
		t.Errorf("home mode needs the front-end and runner.py: %v", got)
	}
	if got := HostFilesFor(Credentialed, "/f", "/r", hostEtc); !slices.Equal(got, []string{"/f", "/r", hostEtc + "/curlhome/.curlrc", hostEtc + "/gitconfig"}) {
		t.Errorf("credentialed mode also needs the curlhome .curlrc and the gitconfig: %v", got)
	}
}
