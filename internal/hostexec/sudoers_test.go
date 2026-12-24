package hostexec

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"broker/internal/config"
)

const (
	execInstaller = "../../deploy/install-root-access.sh"
	daemonPlist   = "../../deploy/macos/dev.the-broker.daemon.plist"
)

const passthroughOpScript = `#!/bin/sh
[ "$1" = "run" ] || exit 9
envfile="${2#--env-file=}"
if [ "$3" = "--no-masking" ]; then
  while IFS='=' read -r k v; do
    [ -n "$k" ] && printf '%s=resolved\0' "$k"
  done < "$envfile"
  exit 0
fi
shift 3
exec "$@"
`

const recordingSudoScript = `#!/bin/sh
echo "$*" >> "%SUDOLOG%"
`

func printedSudoers(t *testing.T, which, system string) []string {
	t.Helper()
	cmd := exec.Command("/bin/bash", execInstaller, "--print-"+which+"-sudoers", system)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	fragment := filepath.Join(t.TempDir(), which)
	if err := os.WriteFile(fragment, out, 0o440); err != nil {
		t.Fatal(err)
	}
	visudo, err := exec.LookPath("visudo")
	if err != nil {
		visudo = "/usr/sbin/visudo"
	}
	if refusal, err := exec.Command(visudo, "-c", "-f", fragment).CombinedOutput(); err != nil {
		t.Fatalf("visudo refused %q: %v %s", out, err, refusal)
	}
	var rules []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if !strings.HasPrefix(line, "#") {
			rules = append(rules, line)
		}
	}
	return rules
}

func plistValue(t *testing.T, key string) string {
	t.Helper()
	text, err := os.ReadFile(daemonPlist)
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`<key>` + key + `</key>\s*<string>([^<]*)</string>`).FindSubmatch(text)
	if found == nil {
		t.Fatalf("the plist does not set %s", key)
	}
	return string(found[1])
}

func TestExecSudoersRuleAllowsExactlyWhatARunUsesAsTheRunner(t *testing.T) {
	defaults, err := config.Load(func(key string) (string, bool) {
		if key == "BROKER_SITE_CONFIG" {
			return "/nonexistent/site.json", true
		}
		return "", false
	}, "/", "/")
	if err != nil {
		t.Fatal(err)
	}

	rules := printedSudoers(t, "exec", "Darwin")
	want := []string{
		"operator ALL=(agentrun) NOPASSWD:SETENV: " + defaults.UmaskWrapper,
		"Defaults>agentrun always_set_home",
		"Defaults!" + defaults.UmaskWrapper + " !log_allowed, !log_denied",
	}
	if !slices.Equal(rules, want) {
		t.Fatalf("exec fragment = %q, want %q", rules, want)
	}
	rootRules := printedSudoers(t, "broker", "Darwin")
	if !slices.Equal(rootRules, []string{"operator ALL=(root) NOPASSWD: " + defaults.SudoWrapper}) {
		t.Errorf("root fragment = %q", rootRules)
	}
	if got := plistValue(t, "BROKER_UMASK_WRAPPER"); got != defaults.UmaskWrapper {
		t.Errorf("the plist runs %q and the rule allows %q", got, defaults.UmaskWrapper)
	}
	if got := plistValue(t, "BROKER_SUDO_WRAPPER"); got != defaults.SudoWrapper {
		t.Errorf("the plist runs %q as root and the rule allows %q", got, defaults.SudoWrapper)
	}

	f := newFixture(t, ".sudoers-test.", passthroughOpScript, recordingSudoScript, map[string]string{"BROKER_RUNNER_USER": "agentrun"})
	wrapper, _ := f.lookup("BROKER_UMASK_WRAPPER")
	run := func(argv []string, opts Options) {
		t.Helper()
		res, err := f.host.Exec(argv, opts)
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("%v: %v %+v", argv, err, res)
		}
	}
	injected := refs("AWS_ACCESS_KEY_ID", "a", "AWS_SESSION_TOKEN", "b")
	run([]string{"git", "status"}, Options{})
	run([]string{"gh", "pr", "list"}, Options{IsolatedHome: true})
	run([]string{"aws", "sts", "get-caller-identity"}, Options{Env: injected})
	run([]string{"gh", "pr", "view"}, Options{Refs: refs("GH_TOKEN", ref), OpToken: "t", OpAccount: "a"})
	f.set("OP_SECRET_HOLD_TTL_MS", "0")
	run([]string{"gh", "pr", "checks"}, Options{Refs: refs("GH_TOKEN", ref), OpToken: "t", OpAccount: "a"})

	calls := lines(f.sudoLog)
	if len(calls) != 5 {
		t.Fatalf("expected five sudo calls, got %q", calls)
	}
	preserved := 0
	for _, call := range calls {
		words := strings.Fields(call)
		if len(words) > 1 && strings.HasPrefix(words[1], "--preserve-env=") {
			preserved++
			words = slices.Delete(words, 1, 2)
		}
		if len(words) < 6 || !slices.Equal(words[:4], []string{"-n", "-u", "agentrun", "--"}) || words[4] != wrapper {
			t.Errorf("a run as the runner must start with the wrapper the rule names, got %q", call)
		}
	}
	if preserved != 3 {
		t.Errorf("three runs pass variables through sudo, which is why the rule carries SETENV: %q", calls)
	}

	f.host.ExecRoot(defaults.SudoWrapper, []string{"--check"}, []string{"id"})
	all := lines(f.sudoLog)
	if got, want := all[len(all)-1], "-n -- "+defaults.SudoWrapper+" --check -- id"; got != want {
		t.Errorf("root call = %q, want %q", got, want)
	}
}
