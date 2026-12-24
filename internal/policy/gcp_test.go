package policy

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

const gcpBase = "default: ask\nrules:\n  - match: \"echo *\"\n    action: allow\n"

const gcpProfiles = gcpBase + `gcp_profiles:
  prod-ro:
    service_account: reader@my-project-1.iam.gserviceaccount.com
    project: my-project-1
    tier: allow
  prod-rw:
    service_account: writer@my-project-1.iam.gserviceaccount.com
    project: my-project-1
    tier: ask
  frozen:
    service_account: frozen@my-project-1.iam.gserviceaccount.com
    project: my-project-1
    tier: deny
`

func lintErrors(t *testing.T, text string) []string {
	t.Helper()
	return engineFor(t, text).LintStatus().Errors
}

func TestGcpProfilesAreListedByNameWithTheirServiceAccountProjectAndTier(t *testing.T) {
	e := engineFor(t, gcpProfiles)
	got := e.GcpProfiles()
	if len(got) != 3 || got[0].Name != "frozen" || got[1].Name != "prod-ro" || got[2].Name != "prod-rw" {
		t.Fatalf("profiles sorted by name: %+v", got)
	}
	if got[1].ServiceAccount != "reader@my-project-1.iam.gserviceaccount.com" || got[1].Project != "my-project-1" || got[1].Tier != Allow {
		t.Errorf("prod-ro: %+v", got[1])
	}
	if !e.LintStatus().OK {
		t.Errorf("a clean policy lints ok: %v", e.LintStatus().Errors)
	}
}

func TestAnUnknownOrUnlistedGcpProfileIsDeniedAndDoesNotResolve(t *testing.T) {
	e := engineFor(t, gcpProfiles)
	for _, name := range []string{"", "nope", "PROD-RO", "prod-ro ", "prod-*", "__proto__", "constructor", "toString"} {
		if _, ok := e.ResolveGcpProfile(name); ok {
			t.Errorf("%q must not resolve", name)
		}
		if got := e.EvaluateGcpProfile(name); got != Deny {
			t.Errorf("%q: %s", name, got)
		}
	}
	if e.EvaluateGcpProfile("prod-ro") != Allow || e.EvaluateGcpProfile("prod-rw") != Ask || e.EvaluateGcpProfile("frozen") != Deny {
		t.Error("the three tiers read back")
	}
	if got := engineFor(t, gcpBase).EvaluateGcpProfile("prod-ro"); got != Deny {
		t.Errorf("a policy with no gcp_profiles denies every name: %s", got)
	}
}

func TestGcpProfilesLintRefusesEverythingMalformed(t *testing.T) {
	entry := func(body string) string { return gcpBase + "gcp_profiles:\n" + body }
	good := "    service_account: reader@my-project-1.iam.gserviceaccount.com\n    project: my-project-1\n    tier: allow\n"
	cases := []struct{ name, policy, want string }{
		{"not a mapping", gcpBase + "gcp_profiles: [a, b]\n", "gcp_profiles must be a mapping"},
		{"a scalar", gcpBase + "gcp_profiles: allow\n", "gcp_profiles must be a mapping"},
		{"an entry that is a string", entry("  prod: allow\n"), `gcp_profiles["prod"] must be { service_account, project, tier }`},
		{"a wildcard name", entry("  \"prod-*\":\n" + good), `gcp_profiles["prod-*"] is not a valid profile name`},
		{"a name with a slash", entry("  \"a/b\":\n" + good), "is not a valid profile name"},
		{"a name with a space", entry("  \"a b\":\n" + good), "is not a valid profile name"},
		{"a name with a newline", entry("  \"a\\nb\":\n" + good), "is not a valid profile name"},
		{"an empty name", entry("  \"\":\n" + good), "is not a valid profile name"},
		{"an unknown key", entry("  p1:\n" + good + "    scopes: x\n"), `has an unknown key "scopes"`},
		{"a missing service account", entry("  p1:\n    project: my-project-1\n    tier: allow\n"), ".service_account must be a service account email"},
		{"a foreign service account domain", entry("  p1:\n    service_account: a@evil.example\n    project: my-project-1\n    tier: allow\n"), ".service_account must be a service account email"},
		{"a service account with a path in it", entry("  p1:\n    service_account: \"reader@my-project-1.iam.gserviceaccount.com/../x\"\n    project: my-project-1\n    tier: allow\n"), ".service_account must be a service account email"},
		{"a service account that is a number", entry("  p1:\n    service_account: 5\n    project: my-project-1\n    tier: allow\n"), ".service_account must be a service account email (got 5)"},
		{"a missing project", entry("  p1:\n    service_account: reader@my-project-1.iam.gserviceaccount.com\n    tier: allow\n"), ".project must be a project id"},
		{"an upper case project", entry("  p1:\n    service_account: reader@my-project-1.iam.gserviceaccount.com\n    project: My-Project\n    tier: allow\n"), ".project must be a project id"},
		{"a project with a newline", entry("  p1:\n    service_account: reader@my-project-1.iam.gserviceaccount.com\n    project: \"my-project\\n\"\n    tier: allow\n"), ".project must be a project id"},
		{"a missing tier", entry("  p1:\n    service_account: reader@my-project-1.iam.gserviceaccount.com\n    project: my-project-1\n"), ".tier must be allow|ask|deny"},
		{"a tier that is not one", entry("  p1:\n    service_account: reader@my-project-1.iam.gserviceaccount.com\n    project: my-project-1\n    tier: yes\n"), ".tier must be allow|ask|deny"},
	}
	for _, c := range cases {
		errs := lintErrors(t, c.policy)
		found := false
		for _, e := range errs {
			found = found || strings.Contains(e, c.want)
		}
		if !found {
			t.Errorf("%s: want an error containing %q, got %v", c.name, c.want, errs)
		}
	}
}

func TestAMalformedGcpProfileKeepsTheLastGoodPolicyAndNeverResolves(t *testing.T) {
	path := writePolicy(t, gcpProfiles)
	e := NewEngine(path, nil)
	if _, ok := e.ResolveGcpProfile("prod-ro"); !ok {
		t.Fatal("the good policy resolves")
	}
	rewrite(t, path, gcpBase+"gcp_profiles:\n  prod-ro:\n    service_account: x\n    project: y\n    tier: allow\n", 10)
	if e.LintStatus().OK {
		t.Fatal("the bad candidate is rejected")
	}
	if profile, ok := e.ResolveGcpProfile("prod-ro"); !ok || profile.ServiceAccount != "reader@my-project-1.iam.gserviceaccount.com" {
		t.Errorf("the previous policy stays in force: %+v", profile)
	}
}

func TestAPolicyThatNeverNamesGcpProfilesLintsAsBefore(t *testing.T) {
	if errs := lintErrors(t, gcpBase+"gcp_profiles:\n"); len(errs) != 0 {
		t.Errorf("an empty gcp_profiles is not an error: %v", errs)
	}
	if errs := lintErrors(t, gcpBase); len(errs) != 0 {
		t.Errorf("no gcp_profiles is not an error: %v", errs)
	}
}

func TestDeclaresGcpProfilesReadsThePolicyWithoutLoggingOrAdoptingIt(t *testing.T) {
	invalid := strings.Replace(gcpProfiles, "default: ask", "default: allow", 1)
	var log bytes.Buffer
	e := NewEngine(writePolicy(t, invalid), &log)
	if !e.DeclaresGcpProfiles() {
		t.Fatal("a policy that lists gcp_profiles declares them even when it fails lint")
	}
	if log.Len() != 0 {
		t.Fatalf("the check must not log: %q", log.String())
	}
	e.GcpProfiles()
	first := log.String()
	if !strings.Contains(first, "[policy] INVALID") || strings.Count(first, "FAILING CLOSED") != 1 {
		t.Fatalf("the first real load logs the block once: %q", first)
	}
	for _, text := range []string{gcpBase, gcpBase + "gcp_profiles: {}\n", "default: [unclosed\n"} {
		var quiet bytes.Buffer
		if NewEngine(writePolicy(t, text), &quiet).DeclaresGcpProfiles() || quiet.Len() != 0 {
			t.Errorf("%q declares no profiles and logs nothing: %q", text, quiet.String())
		}
	}
	var missing bytes.Buffer
	if NewEngine(filepath.Join(t.TempDir(), "absent.yaml"), &missing).DeclaresGcpProfiles() || missing.Len() != 0 {
		t.Errorf("an unreadable policy declares nothing and logs nothing: %q", missing.String())
	}
}
