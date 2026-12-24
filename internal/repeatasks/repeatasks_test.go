package repeatasks

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"broker/internal/config"
	"broker/internal/jscompat"
	"broker/internal/policy"
	"broker/internal/readclass"
)

var now = float64(1_797_768_000_000)

func TestDaysDefaultsToSevenAndClampsToOneThroughThirty(t *testing.T) {
	cases := []struct {
		in   any
		want float64
	}{{nil, 7}, {"7", 7}, {math.NaN(), 7}, {math.Inf(1), 7}, {0.0, 1}, {-5.0, 1}, {1.9, 1}, {30.0, 30}, {31.0, 30}, {1e9, 30}}
	for _, c := range cases {
		if got := Days(c.in); got != c.want {
			t.Errorf("Days(%v) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestShapeKeepsTheCommandAndItsFirstTwoPositionalWords(t *testing.T) {
	if got := Shape([]string{"git", "-C", "/x", "status", "--short", "extra"}); !strings.HasPrefix(got, "git") {
		t.Fatalf("shape %q", got)
	}
	if got := Shape([]string{strings.Repeat("a", 250)}); jscompat.Len(got) != 200 {
		t.Fatalf("shape is capped at 200 units, got %d", jscompat.Len(got))
	}
}

func TestClampArgvKeepsShortArgvWholeAndFlagsATruncatedOne(t *testing.T) {
	argv, truncated := ClampArgv([]string{"git", "status"})
	if truncated || len(argv) != 2 {
		t.Fatalf("%v %v", argv, truncated)
	}
	huge := make([]string, 100)
	for i := range huge {
		huge[i] = strings.Repeat("x", 200)
	}
	if _, truncated := ClampArgv(huge); !truncated {
		t.Fatal("an argv past the caps must be flagged truncated")
	}
}

func line(decision, reason, action string, at string) string {
	return `{"timestamp":"` + at + `","requestId":1,"action":"` + action + `","decision":"` + decision + `","decisionReason":"` + reason + `","mode":"normal"}`
}

func TestDecidedAskCountsHumanDecisionsInsideTheWindowOnly(t *testing.T) {
	since := float64(1_797_000_000_000)
	inside := "2026-12-20T10:00:00.000Z"
	if d := DecidedAsk(line("allow", "Approved by the operator", "git status", inside), since); d == nil || d.Kind != "approved" {
		t.Fatalf("approved: %+v", d)
	}
	if d := DecidedAsk(line("denied", "Denied by the operator", "git status", inside), since); d == nil || d.Kind != "denied" {
		t.Fatalf("denied: %+v", d)
	}
	if d := DecidedAsk(line("timeout", "No response within timeout", "git status", inside), since); d == nil || d.Kind != "timedOut" {
		t.Fatalf("timedOut: %+v", d)
	}
	for _, l := range []string{
		line("allow", "Allowed by policy rule", "git status", inside),
		line("allow", "Approved by the operator", "git status", "2026-01-01T00:00:00.000Z"),
		line("allow", "Approved by the operator", "git status", "not a date"),
		"", "{bad", "5", "null",
	} {
		if d := DecidedAsk(l, since); d != nil {
			t.Errorf("%q must not count: %+v", l, d)
		}
	}
}

func TestRunGroupsDecisionsByShapeAndCountsEachKind(t *testing.T) {
	dir := t.TempDir()
	policyFile := filepath.Join(dir, "policy.yaml")
	os.WriteFile(policyFile, []byte("default: ask\nrules:\n  - match: \"git status\"\n    action: allow\n"), 0o600)
	engine := policy.NewEngine(policyFile, &strings.Builder{})
	audit := filepath.Join(dir, "audit.jsonl")
	at := "2026-12-20T10:00:00.000Z"
	lines := []string{
		line("allow", "Approved by the operator", "git status", at),
		line("allow", "Approved by the operator", "git status", at),
		line("denied", "Denied by the operator", "git status", at),
		line("timeout", "No response within timeout", "ls -la", at),
		line("allow", "Allowed by policy rule", "ls -la", at),
	}
	os.WriteFile(audit, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
	site, err := config.LoadSite("../../test/fixtures/site.json")
	if err != nil {
		t.Fatal(err)
	}
	result, err := Run(audit, 7.0, engine, readclass.New(site), func() int64 { return int64(now) })
	if err != nil {
		t.Fatal(err)
	}
	if total, _ := result.Get("total"); total != float64(4) {
		t.Fatalf("total %v", total)
	}
	groups, _ := result.Get("groups")
	list := groups.([]any)
	first := list[0].(*jscompat.Object)
	if shape, _ := first.Get("shape"); shape != "git status" {
		t.Fatalf("most asked first, got %v", shape)
	}
	for key, want := range map[string]float64{"count": 3, "approved": 2, "denied": 1, "timedOut": 0} {
		if got, _ := first.Get(key); got != want {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}
}

func TestARunOverAMissingFileIsAnEmptyResult(t *testing.T) {
	result, err := Run(filepath.Join(t.TempDir(), "nope"), nil, nil, nil, func() int64 { return int64(now) })
	if err != nil {
		t.Fatal(err)
	}
	if total, _ := result.Get("total"); total != float64(0) {
		t.Fatalf("total %v", total)
	}
}
