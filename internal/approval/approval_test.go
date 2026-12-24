package approval

import (
	"path/filepath"
	"testing"

	"broker/internal/policy"
)

func previewer(t *testing.T) (AllowAlwaysCommit, *policy.Engine) {
	t.Helper()
	engine := policy.NewEngine(filepath.Join("..", "..", "policy.example.yaml"), nil)
	return func(argv []string) policy.Commit {
		return policy.CommitAllowAlways(argv, engine.PreviewAllowRule)
	}, engine
}

func TestAnnotateNamesTheRuleAnAllowAlwaysPressWouldInstallWithoutInstallingIt(t *testing.T) {
	preview, engine := previewer(t)
	status := AnnotateAllowAlways(Request{RequestID: 1, Action: "git status", Argv: []string{"git", "status"}}, preview)
	if status.AllowAlwaysRule != "git status **" || status.AllowAlwaysNote != "" {
		t.Errorf("got rule %q note %q", status.AllowAlwaysRule, status.AllowAlwaysNote)
	}
	if rules := engine.Dump().Keys(); len(rules) == 0 {
		t.Fatal("dump has no keys")
	}
	if runtime, _ := engine.Dump().Get("runtimeRules"); len(runtime.([]any)) != 0 {
		t.Errorf("the preview installed %v", runtime)
	}
	pr := AnnotateAllowAlways(Request{RequestID: 2, Action: "gh pr view 1", Argv: []string{"gh", "pr", "view", "1"}}, preview)
	if pr.AllowAlwaysRule != "gh pr view **" {
		t.Errorf("got %q", pr.AllowAlwaysRule)
	}
}

func TestAnnotateRefusals(t *testing.T) {
	preview, _ := previewer(t)
	cases := []struct {
		name string
		req  Request
		note string
	}{
		{"bash", Request{Argv: []string{"bash", "/tmp/x.sh"}}, "Allow Always isn't available for bash; approve once or create a grant"},
		{"root", Request{Argv: []string{"id"}, Root: true}, "a root command is not allowlisted"},
		{"credentials", Request{Argv: []string{"git", "status"}, Credentials: []string{"GH_TOKEN"}}, "Allow Always isn't available for a credentialed command; approve once or create a grant"},
		{"aws", Request{Argv: []string{"aws", "sts", "get-caller-identity"}, AWS: &AWSIdentity{Profile: "p"}}, "Allow Always isn't available for a credentialed command; approve once or create a grant"},
		{"no argv", Request{Action: "write file: /tmp/x"}, "Allow Always isn't available for this command; approve once or create a grant"},
		{"a note already set", Request{Argv: []string{"git", "status"}, AllowAlwaysNote: "already set"}, "already set"},
	}
	for _, c := range cases {
		got := AnnotateAllowAlways(c.req, preview)
		if got.AllowAlwaysNote != c.note || got.AllowAlwaysRule != "" {
			t.Errorf("%s: note %q rule %q", c.name, got.AllowAlwaysNote, got.AllowAlwaysRule)
		}
	}
}

func TestAnnotateLeavesARuleAlreadyOnTheRequest(t *testing.T) {
	preview, _ := previewer(t)
	got := AnnotateAllowAlways(Request{Argv: []string{"bash", "x"}, AllowAlwaysRule: "git status **"}, preview)
	if got.AllowAlwaysRule != "git status **" || got.AllowAlwaysNote != "" {
		t.Errorf("got %+v", got)
	}
}

func TestOffersAllowAlways(t *testing.T) {
	if OffersAllowAlways(Request{Root: true}) || OffersAllowAlways(Request{Credentials: []string{"K"}}) || OffersAllowAlways(Request{AWS: &AWSIdentity{}}) {
		t.Error("root, credentials and an AWS identity offer no Allow Always")
	}
	if !OffersAllowAlways(Request{}) {
		t.Error("an ordinary request does")
	}
}

func TestDecisionFor(t *testing.T) {
	cases := []struct {
		decision string
		root     bool
		want     Decision
		ok       bool
	}{
		{"approve", false, Approved, true},
		{"approve", true, Approved, true},
		{"deny", true, Denied, true},
		{"always", false, AllowAlways, true},
		{"always", true, Denied, true},
		{"maybe", true, "", false},
		{"", false, "", false},
	}
	for _, c := range cases {
		got, ok := DecisionFor(c.decision, c.root)
		if got != c.want || ok != c.ok {
			t.Errorf("%q root=%v: got %q %v", c.decision, c.root, got, ok)
		}
	}
}

func TestAllowAlwaysRefusedMessage(t *testing.T) {
	if got := AllowAlwaysRefusedMessage("nope"); got != "APPROVED once \u2014 Allow Always refused: nope" {
		t.Errorf("got %q", got)
	}
}

func TestAGcpRunIsNeverOfferedAllowAlwaysAndSaysWhy(t *testing.T) {
	gcp := &GCPIdentity{Profile: "prod-ro", ServiceAccount: "reader@my-project-1.iam.gserviceaccount.com", Project: "my-project-1"}
	if OffersAllowAlways(Request{GCP: gcp}) {
		t.Error("a GCP run is credentialed")
	}
	preview, _ := previewer(t)
	got := AnnotateAllowAlways(Request{RequestID: 1, Action: "gcloud config list", Argv: []string{"gcloud", "config", "list"}, GCP: gcp}, preview)
	if got.AllowAlwaysRule != "" || got.AllowAlwaysNote != "Allow Always isn't available for a credentialed command; approve once or create a grant" {
		t.Errorf("%+v", got)
	}
}
