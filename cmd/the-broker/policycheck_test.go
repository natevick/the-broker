package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const goodPolicy = "default: ask\nrules:\n  - match: \"ls\"\n    action: ask\n"

type checkFixture struct {
	t       *testing.T
	dir     string
	env     map[string]string
	checker policyChecker
}

func newCheckFixture(t *testing.T) *checkFixture {
	t.Helper()
	f := &checkFixture{t: t, dir: t.TempDir(), env: map[string]string{}}
	f.write("policy.yaml", goodPolicy)
	f.write("site.json", `{"workProfile":"work","flyApps":[]}`)
	f.write("daemon", "a binary")
	f.checker = policyChecker{
		uid:     501,
		lookup:  func(key string) (string, bool) { v, ok := f.env[key]; return v, ok },
		cwd:     f.dir,
		binary:  filepath.Join(f.dir, "daemon"),
		inspect: inspectPolicy,
	}
	return f
}

func (f *checkFixture) write(name, content string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.dir, name), []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *checkFixture) expect(code int, text string, args ...string) string {
	f.t.Helper()
	var stdout, stderr bytes.Buffer
	got := f.checker.run(args, &stdout, &stderr)
	line, other := stderr.String(), stdout.String()
	if code == checkOK {
		line, other = other, line
	}
	if got != code || !strings.Contains(line, text) || other != "" || strings.Count(line, "\n") != 1 || !strings.HasPrefix(line, "policy-check: ") {
		f.t.Errorf("%v: code %d, want %d with %q\nline:  %q\nother: %q", args, got, code, text, line, other)
	}
	return line
}

func TestPolicyCheckPassesAGoodPolicy(t *testing.T) {
	f := newCheckFixture(t)
	line := f.expect(checkOK, "ok: "+f.dir+"/policy.yaml loads and passes lint", "policy.yaml", "site.json")
	for _, want := range []string{"work profile work", "no GCP profiles", f.dir + "/daemon sha256 "} {
		if !strings.Contains(line, want) {
			t.Errorf("the ok line does not say %q: %s", want, line)
		}
	}
	f.expect(checkOK, "no "+f.dir+"/absent.json", "policy.yaml", "absent.json")
	f.write("gcp.yaml", goodPolicy+"gcp_profiles:\n  ro:\n    service_account: reader@example-project-1.iam.gserviceaccount.com\n    project: example-project-1\n    tier: deny\n")
	f.expect(checkOK, "1 GCP profile(s): ro", "gcp.yaml", "site.json")
}

func TestPolicyCheckRefusesRootBeforeReadingAnything(t *testing.T) {
	f := newCheckFixture(t)
	f.checker.uid = 0
	f.checker.inspect = func(string, string, string) checkResult {
		t.Error("the policy was read as root")
		return checkResult{}
	}
	f.expect(checkNotRun, "refusing to run as root", "policy.yaml", "site.json")
}

func TestPolicyCheckReportsLintFailures(t *testing.T) {
	f := newCheckFixture(t)
	f.write("open.yaml", "default: allow\nrules: []\n")
	f.expect(checkLintFails, "`default: allow` is forbidden", "open.yaml", "site.json")
	f.write("broken.yaml", "default: ask\nrules: [\n")
	f.expect(checkLintFails, "YAML parse failed", "broken.yaml", "site.json")
}

func TestPolicyCheckStopsAtTheTimeLimit(t *testing.T) {
	f := newCheckFixture(t)
	release := make(chan struct{})
	defer close(release)
	f.checker.inspect = func(string, string, string) checkResult {
		<-release
		return checkResult{checkOK, "too late"}
	}
	f.env[policyCheckLimit] = "1"
	started := time.Now()
	f.expect(checkNotRun, "no answer within 1s", "policy.yaml", "site.json")
	if took := time.Since(started); took > 20*time.Second {
		t.Errorf("the limit of one second took %s", took)
	}
	for _, bad := range []string{"0", "-1", "1.5", "10000", "", "soon"} {
		f.env[policyCheckLimit] = bad
		f.expect(checkNotRun, policyCheckLimit+" must be a number of seconds", "policy.yaml", "site.json")
	}
}

func TestPolicyCheckSurvivesACrashInTheEngine(t *testing.T) {
	f := newCheckFixture(t)
	f.checker.inspect = func(string, string, string) checkResult { panic("seeded") }
	line := f.expect(checkNotRun, "the policy engine crashed", "policy.yaml", "site.json")
	if strings.Contains(line, "seeded") {
		t.Errorf("the panic text is printed: %s", line)
	}
}

func TestPolicyCheckPrintsOneLineWithoutControlCharacters(t *testing.T) {
	f := newCheckFixture(t)
	name := "a\nb\x1b[31m\u2028\u202e\u200bc.yaml"
	line := f.expect(checkNotRun, `a\u{a}b\u{1b}[31m\u{2028}\u{202e}\u{200b}c.yaml`, name, "site.json")
	if strings.ContainsAny(strings.TrimSuffix(line, "\n"), "\n\x1b\u2028\u202e\u200b") {
		t.Errorf("a control character is printed: %q", line)
	}
	if got := shorten(strings.Repeat("é", 500)); got != strings.Repeat("é", reasonWidth)+"..." {
		t.Errorf("shorten keeps %d bytes", len(got))
	}
}

func TestPolicyCheckAndTheEnvFile(t *testing.T) {
	for _, c := range []struct {
		name, content string
		env           map[string]string
		code          int
		text          string
	}{
		{"moves the policy", "  POLICY_PATH = /srv/policy.yaml\n", nil, checkNotRun, ".env sets POLICY_PATH to another file"},
		{"moves the site config behind a byte order mark", "\ufeffBROKER_SITE_CONFIG=/srv/site.json\n", nil, checkNotRun, ".env sets BROKER_SITE_CONFIG to another file"},
		{"names the same policy", "POLICY_PATH=\"policy.yaml\"\n", nil, checkOK, "loads and passes lint"},
		{"is overruled by the environment", "POLICY_PATH=/srv/policy.yaml\n", map[string]string{"POLICY_PATH": "policy.yaml"}, checkOK, "loads and passes lint"},
		{"has it in a comment", "# POLICY_PATH=/srv/policy.yaml\nOTHER=1\n", nil, checkOK, "loads and passes lint"},
		{"sets it to nothing", "POLICY_PATH=\n", nil, checkOK, "loads and passes lint"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newCheckFixture(t)
			for key, value := range c.env {
				f.env[key] = value
			}
			f.write(".env", c.content)
			line := f.expect(c.code, c.text, "policy.yaml", "site.json")
			if strings.Contains(line, "/srv/") {
				t.Errorf("a value from the env file is printed: %s", line)
			}
		})
	}
	f := newCheckFixture(t)
	f.write("other.env", "POLICY_PATH=/srv/policy.yaml\n")
	f.env["BROKER_ENV_FILE"] = filepath.Join(f.dir, "other.env")
	f.expect(checkNotRun, "other.env sets POLICY_PATH", "policy.yaml", "site.json")
	f.env["BROKER_ENV_FILE"] = f.dir
	f.expect(checkNotRun, "cannot read "+f.dir, "policy.yaml", "site.json")
}
