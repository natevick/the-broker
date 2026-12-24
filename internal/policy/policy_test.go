package policy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writePolicy(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "policy.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func rewrite(t *testing.T, path, text string, seconds int) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	stamp := time.Unix(int64(1700000000+seconds), 0)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
}

const mixedPolicy = `default: ask
rules:
  - match: "git* -c *"
    action: deny
  - match: "git* --config*"
    action: deny
  - match: "git* --receive-pack*"
    action: deny
  - match: "git* --upload-pack*"
    action: deny
  - match: "git* --exec*"
    action: deny
  - match: "git* clone* -u *"
    action: deny
  - match: "git push **"
    action: allow
  - match: "git fetch **"
    action: allow
  - match: "git status **"
    action: allow
  - match: "rm -rf*"
    action: deny
    message: "no"
  - match: "cat **"
    action: allow
  - match: "git config alias.*"
    action: deny
    nocase: true
  - match: "echo *"
    action: ask
  - match: "echo **"
    action: allow
`

func engineFor(t *testing.T, text string) *Engine {
	t.Helper()
	return NewEngine(writePolicy(t, text), nil)
}

func TestDenyBeatsAllow(t *testing.T) {
	e := engineFor(t, mixedPolicy)
	if errs := e.LintErrors(); len(errs) != 0 {
		t.Fatalf("fixture policy has lint errors: %v", errs)
	}
	cases := []struct {
		command Command
		want    Action
	}{
		{Line("git push origin feature"), Allow},
		{Line("git push -f origin feature"), Deny},
		{Line("git push --force-with-lease origin feature"), Deny},
		{Line("git push --del origin feature"), Deny},
		{Line("git push origin HEAD:main"), Deny},
		{Line("git push origin v1:refs/tags/v1"), Deny},
		{Line("git fetch ext::sh"), Deny},
		{Line("rm -rf /"), Deny},
		{Line("rm -rf /\n"), Deny},
		{Line("git config ALIAS.x !sh"), Deny},
		{Line("echo hi"), Ask},
		{Line("echo hi there"), Allow},
		{Argv([]string{"git", "push", "origin", "-f"}), Deny},
	}
	for _, c := range cases {
		if got := e.Evaluate(c.command, CredentialRequest{}); got != c.want {
			t.Errorf("%q: got %s, want %s", c.command.Joined(), got, c.want)
		}
	}
}

func TestRuntimeAllowNeverOverridesDeny(t *testing.T) {
	e := engineFor(t, mixedPolicy)
	if got := e.AddAllowRule("rm -rf /tmp/x"); !got.Installed {
		t.Fatalf("a literal rule should install: %+v", got)
	}
	if got := e.Evaluate(Line("rm -rf /tmp/x"), CredentialRequest{}); got != Deny {
		t.Fatalf("a runtime allow beat a file deny: %s", got)
	}
	e.AddAllowRule("echo *")
	if got := e.Evaluate(Line("echo hi"), CredentialRequest{}); got != Allow {
		t.Fatalf("a runtime allow should upgrade ask: %s", got)
	}
	if got := e.Evaluate(Line("echo hi"), CredentialRequest{Credentials: []string{"A"}}); got != Ask {
		t.Fatalf("a runtime allow must not grant credentials: %s", got)
	}
}

func TestCanariesRefuseAllowRules(t *testing.T) {
	for _, pattern := range []string{"bash **", "sh **", "env **", "sudo **", "docker run **", "git -c ** x", "curl **", "rm /home/operator/x"} {
		if _, refused := AllowRuleRefusal(pattern); !refused {
			t.Errorf("%q was not refused", pattern)
		}
	}
	if reason, refused := AllowRuleRefusal("git fetch **"); refused {
		t.Errorf("git fetch ** should be installable: %s", reason)
	}
	if len(CanaryCommands()) < 100 {
		t.Fatalf("canary battery shrank to %d", len(CanaryCommands()))
	}
	for _, canary := range CanaryCommands() {
		if len(CanariesOpenedBy(canary)) == 0 {
			t.Errorf("a pattern equal to the canary %q does not open it", canary)
		}
	}
}

func TestLintRefusesBypassHolesAndDefaultAllow(t *testing.T) {
	holes := map[string]string{
		"default allow":      "default: allow\nrules: []\n",
		"shell allow":        "default: ask\nrules:\n  - match: \"bash **\"\n    action: allow\n",
		"blanket allow":      "default: ask\nrules:\n  - match: \"** \"\n    action: allow\n",
		"star star mid":      "default: ask\nrules:\n  - match: \"x ** y\"\n    action: allow\n",
		"wildcard cred":      "default: ask\nrules:\n  - match: \"x\"\n    action: allow\n    creds: [\"A*\"]\n",
		"git without denies": "default: ask\nrules:\n  - match: \"git **\"\n    action: ask\n",
		"unknown default":    "default: maybe\nrules: []\n",
		"not a mapping":      "- a\n",
	}
	e := NewEngine("/nonexistent/policy.yaml", nil)
	for name, text := range holes {
		if lint := e.LintCandidate(text); lint.OK {
			t.Errorf("%s: lint accepted %q", name, text)
		}
	}
	if lint := e.LintCandidate("default: ask\nrules:\n  - match: \"echo *\"\n    action: allow\n"); !lint.OK {
		t.Errorf("a plain allow was refused: %v", lint.Errors)
	}
}

func TestAllowAlwaysNeverWidensPastTheApprovedCommand(t *testing.T) {
	approved := [][]string{
		{"git", "status", "x"}, {"git", "log"}, {"gh", "pr", "view", "1"}, {"flyio", "version"}, {"aws", "ec2", "describe-instances"},
		{"op", "read", "x"}, {"tailscale", "ip"},
	}
	for _, argv := range approved {
		pattern, ok := AllowAlwaysPattern(argv)
		if !ok {
			t.Fatalf("%v: no pattern", argv)
		}
		if reason, refused := AllowRuleRefusal(pattern); refused {
			t.Fatalf("%v: pattern %q refused: %s", argv, pattern, reason)
		}
		if !StrictArgvMatches(argv, pattern, true) {
			t.Errorf("%v: pattern %q does not cover the approved command", argv, pattern)
		}
		widened := append(append([]string{}, argv...), "--exec", "sh")
		if StrictArgvMatches(widened, pattern, true) {
			t.Errorf("%v: pattern %q covers an option the approval never saw", argv, pattern)
		}
		if StrictArgvMatches(append([]string{argv[0], "push", "x"}, argv[2:]...), pattern, true) {
			t.Errorf("%v: pattern %q covers another subcommand", argv, pattern)
		}
	}
	refused := [][]string{
		{"git", "push", "origin"}, {"git", "-c", "alias.x=!sh", "status"}, {"git", "-C", "d", "status"}, {"docker", "ps"}, {"bash", "x"}, {"rm", "x"}, {"./git", "status"}, {"git*", "status"},
		{"aws", "ssm", "get-parameter"}, {"aws", "s3", "get-object"}, {"aws", "ec2"}, {"flyio", "machine", "exec"}, {"flyio", "version", "x"}, {"gh", "pr", "create"}, {},
	}
	for _, argv := range refused {
		if pattern, ok := AllowAlwaysPattern(argv); ok {
			t.Errorf("%v: Allow Always installed %q", argv, pattern)
		}
		if _, refusedWithReason := AllowAlwaysRefusal(argv); !refusedWithReason {
			t.Errorf("%v: no refusal text", argv)
		}
	}
}

func TestCommitAllowAlwaysRelaysTheInstaller(t *testing.T) {
	installed := ""
	ok := CommitAllowAlways([]string{"git", "status", "x"}, func(p string) Install {
		installed = p
		return Install{Installed: true, Reason: p}
	})
	if !ok.Installed || ok.Detail != "git status **" || installed != "git status **" {
		t.Fatalf("got %+v, installed %q", ok, installed)
	}
	no := CommitAllowAlways([]string{"git", "status", "x"}, func(string) Install { return Install{Reason: "nope"} })
	if no.Installed || no.Detail != "nope" {
		t.Fatalf("got %+v", no)
	}
	skipped := CommitAllowAlways([]string{"bash", "x"}, func(string) Install { t.Fatal("installer called for a refused command"); return Install{} })
	if skipped.Installed || !strings.Contains(skipped.Detail, "isn't available for bash") {
		t.Fatalf("got %+v", skipped)
	}
}

func TestLintFailureBlocksAPolicyWrite(t *testing.T) {
	e := engineFor(t, "default: ask\nrules: []\n")
	old := "default: ask\nrules: []\n"
	cases := []struct {
		name    string
		content any
		status  int
		proceed bool
	}{
		{"default allow", "default: allow\nrules: []\n", 403, false},
		{"canary hole", "default: ask\nrules:\n  - match: \"bash **\"\n    action: allow\n", 403, false},
		{"yaml error", "a: [b", 403, false},
		{"empty", "  \n", 400, false},
		{"not text", 5.0, 400, false},
		{"unchanged", old, 200, false},
		{"fine", "default: ask\nrules:\n  - match: \"echo *\"\n    action: allow\n", 0, true},
	}
	for _, c := range cases {
		v := e.CheckWrite(c.content, &old)
		if v.Proceed != c.proceed || (!c.proceed && v.Status != c.status) {
			t.Errorf("%s: proceed=%v status=%d errors=%v", c.name, v.Proceed, v.Status, v.Errors)
		}
		if v.Status == 403 && (v.Error != LintRefusedMessage || len(v.Errors) == 0 || v.AuditReason == "") {
			t.Errorf("%s: a refusal must carry the message, the errors and an audit reason: %+v", c.name, v)
		}
	}
	big := "default: ask\nrules: []\n#" + strings.Repeat("x", MaxWriteBytes)
	if v := e.CheckWrite(big, nil); v.Status != 400 || v.Proceed {
		t.Errorf("an oversized candidate passed: %+v", v)
	}
	fine := e.CheckWrite("default: deny\nrules: []\n", &old)
	if !fine.Proceed || fine.SHA256 != SHA256Hex("default: deny\nrules: []\n") || !strings.Contains(fine.Diff, "-default: ask") || !strings.Contains(fine.Diff, "+default: deny") {
		t.Errorf("bad verdict for a passing candidate: %+v", fine)
	}
	if BackupPath("/x/policy.yaml") != "/x/policy.yaml.prev" || TempPath("/x/policy.yaml", 7, 9) != "/x/.policy-write.7.9.tmp" {
		t.Errorf("backup %q, temp %q", BackupPath("/x/policy.yaml"), TempPath("/x/policy.yaml", 7, 9))
	}
}

func TestReloadKeepsLastGoodAndFirstLoadFailsClosed(t *testing.T) {
	path := writePolicy(t, "default: allow\nrules: []\n")
	e := NewEngine(path, nil)
	if got := e.Evaluate(Line("echo hi"), CredentialRequest{}); got != Deny {
		t.Fatalf("an invalid first load must deny everything, got %s", got)
	}
	if status := e.LintStatus(); status.OK || len(status.Errors) == 0 {
		t.Fatalf("lint status of a bad first load: %+v", status)
	}
	rewrite(t, path, "default: ask\nrules:\n  - match: \"echo *\"\n    action: allow\n", 1)
	if got := e.Evaluate(Line("echo hi"), CredentialRequest{}); got != Allow {
		t.Fatalf("a valid reload should take effect, got %s", got)
	}
	rewrite(t, path, "default: allow\nrules: []\n", 2)
	if got := e.Evaluate(Line("echo hi"), CredentialRequest{}); got != Allow {
		t.Fatalf("a bad reload must keep the last good policy, got %s", got)
	}
	if status := e.LintStatus(); status.OK {
		t.Fatalf("the bad reload must show in the lint status: %+v", status)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := e.Evaluate(Line("echo hi"), CredentialRequest{}); got != Allow {
		t.Fatalf("an unreadable file keeps the last good policy, got %s", got)
	}
	missing := NewEngine(filepath.Join(t.TempDir(), "absent.yaml"), nil)
	if got := missing.Evaluate(Line("echo hi"), CredentialRequest{}); got != Deny {
		t.Fatalf("a missing file with no prior policy must deny, got %s", got)
	}
}

func TestCredentialsNeedAnExactListMatch(t *testing.T) {
	e := engineFor(t, "default: ask\nrules:\n  - match: \"run *\"\n    action: allow\n    creds: [A, B]\n    profiles: [work]\n  - match: \"plain *\"\n    action: allow\n")
	req := func(profile string, creds ...string) CredentialRequest {
		return CredentialRequest{Credentials: creds, Profile: profile, HasProfile: profile != ""}
	}
	cases := []struct {
		command string
		req     CredentialRequest
		want    Action
	}{
		{"run x", req("work", "A"), Allow},
		{"run x", req("work", "A", "B"), Allow},
		{"run x", req("work", "A", "C"), Ask},
		{"run x", req("other", "A"), Ask},
		{"run x", req("", "A"), Ask},
		{"run x", CredentialRequest{}, Allow},
		{"plain x", req("work", "A"), Ask},
		{"plain x", CredentialRequest{}, Allow},
	}
	for _, c := range cases {
		if got := e.Evaluate(Line(c.command), c.req); got != c.want {
			t.Errorf("%q %+v: got %s, want %s", c.command, c.req, got, c.want)
		}
	}
}

func TestGlobsTreatEveryMetacharacterLiterally(t *testing.T) {
	cases := []struct {
		pattern, token string
		want           bool
	}{
		{"a$&b", "a$&b", true},
		{"a$&b", "aXb", false},
		{"$1", "$1", true},
		{"a.b", "axb", false},
		{"a+b", "aab", false},
		{"a?b", "axb", false},
		{"a?b", "a?b", true},
		{"(a|b)", "a", false},
		{"[ab]", "a", false},
		{"a{2}", "aa", false},
		{"a*b", "a\nb", false},
		{"a*b", "a\u2028b", false},
		{"a*b", "axxb", true},
		{"a**b", "ab", true},
		{"a\\*b", "a\\xb", true},
		{"\\", "\\", true},
	}
	for _, c := range cases {
		if got := GlobToken(c.pattern, c.token); got != c.want {
			t.Errorf("GlobToken(%q, %q) = %v", c.pattern, c.token, got)
		}
	}
	deny := []struct {
		joined, pattern string
		want            bool
	}{
		{"rm -rf /\n", "rm -rf*", true},
		{"a*b", "a\\*b", true},
		{"axb", "a\\*b", false},
		{"a\\b", "a\\b", true},
		{"a?b", "a?b", true},
		{"axb", "a?b", false},
	}
	for _, c := range deny {
		if got := GlobDeny(c.joined, c.pattern); got != c.want {
			t.Errorf("GlobDeny(%q, %q) = %v", c.joined, c.pattern, got)
		}
	}
}

func TestLineSeparatorsAreRefusedBeforeYAMLSeesThem(t *testing.T) {
	e := NewEngine("/nonexistent/policy.yaml", nil)
	for _, sep := range []string{"\u0085", "\u2028", "\u2029"} {
		text := "default: ask\nrules:\n  - match: \"echo" + sep + "*\"\n    action: allow\n"
		lint := e.LintCandidate(text)
		if lint.OK || len(lint.Errors) != 1 || !strings.HasPrefix(lint.Errors[0], "YAML parse failed: ") {
			t.Errorf("%U: %+v", []rune(sep)[0], lint)
		}
	}
}

func TestBareBangTagIsRefused(t *testing.T) {
	for _, doc := range []string{
		"default: ask\nautoApproveReads: ! true\nrules: []\n",
		"default: ask\nrules:\n  - match: ! 5\n    action: allow\n",
		"default: ask\nautoApproveReads: &a ! true\nrules: []\n",
		"default: ask\nrules: [! x]\n",
	} {
		if _, err := loadYAML(doc); err == nil {
			t.Errorf("accepted %q", doc)
		}
	}
	for _, doc := range []string{
		"default: ask\nrules:\n  - match: \"git -c alias.x=!sh *\"\n    action: deny\n",
		"default: ask\nnote: \"wow!\"\nrules: []\n",
	} {
		if _, err := loadYAML(doc); err != nil {
			t.Errorf("refused %q: %v", doc, err)
		}
	}
}

func TestYAMLConstructsTheParsersDisagreeOnFailClosed(t *testing.T) {
	base := "default: ask\nrules:\n  - match: \"echo *\"\n    action: allow\n"
	docs := map[string]string{
		"next line":          base + "# a\u0085b\n",
		"line separator":     base + "note: x\u2028y\n",
		"paragraph":          base + "note: x\u2029y\n",
		"surrogate escape":   base + "note: \"\\ud83d\\ude00\"\n",
		"slash escape":       base + "note: \"a\\/b\"\n",
		"binary":             base + "note: !!binary aGk=\n",
		"set":                base + "note: !!set {a, b}\n",
		"bare bang":          base + "note: ! 5\n",
		"yaml directive":     "%YAML 1.2\n---\n" + base,
		"reserved directive": "%FOO bar\n---\n" + base,
		"long implicit key":  base + strings.Repeat("k", 1100) + ": 1\n",
		"depth 99":           base + "note: " + strings.Repeat("[", 99) + strings.Repeat("]", 99) + "\n",
	}
	for name, doc := range docs {
		engine := engineFor(t, doc)
		if engine.LintStatus().OK {
			t.Errorf("%s: policy was accepted", name)
		}
		if got := engine.Evaluate(Line("echo hi"), CredentialRequest{}); got != Deny {
			t.Errorf("%s: failing policy answered %v, want deny", name, got)
		}
	}
}
