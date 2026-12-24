package session

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"broker/internal/jscompat"
)

const brokerRunEnricher = `import json, os, sys
body = json.loads(sys.stdin.read())
sid = os.environ.get("SESSION_ID") or ""
pane = os.environ.get("HERDR_PANE") or ""
if sid:
    body["session"] = sid
if pane:
    body["herdrPane"] = pane
print(json.dumps(body))`

func brokerRun(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("../../client/broker-run")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func installedEnricher(t *testing.T) string {
	t.Helper()
	_, after, found := strings.Cut(brokerRun(t), "CLAUDE_CODE_SESSION_ID")
	_, body, opened := strings.Cut(after, "python3 -c '\n")
	program, _, closed := strings.Cut(body, "\n')")
	if !found || !opened || !closed {
		t.Fatal("broker-run has no session enricher")
	}
	return program
}

func enrich(t *testing.T, payload, session, pane string) *jscompat.Object {
	t.Helper()
	child := exec.Command("python3", "-I", "-c", installedEnricher(t))
	child.Env = append(os.Environ(), "SESSION_ID="+session, "HERDR_PANE="+pane)
	child.Stdin = strings.NewReader(payload)
	out, err := child.Output()
	if err != nil {
		t.Fatalf("enricher: %v", err)
	}
	parsed, err := jscompat.Parse(string(out))
	if err != nil {
		t.Fatalf("enricher printed %q: %v", out, err)
	}
	return parsed.(*jscompat.Object)
}

func TestBrokerRunLabelsTheExecPayloadAndNotNotify(t *testing.T) {
	script := brokerRun(t)
	notifyAt := strings.Index(script, "http://localhost/notify")
	enrichAt := strings.Index(script, "CLAUDE_CODE_SESSION_ID")
	execAt := strings.Index(script, "http://localhost/exec")
	if notifyAt < 0 || enrichAt <= notifyAt || execAt <= enrichAt {
		t.Errorf("broker-run labels the exec payload and not notify: notify %d enrich %d exec %d", notifyAt, enrichAt, execAt)
	}
}

func TestBrokerRunContainsTheEnricher(t *testing.T) {
	if !strings.Contains(brokerRun(t), brokerRunEnricher) {
		t.Error("broker-run contains that enricher")
	}
}

func TestTheBrokerRunEnricherAddsOnlyTheLabelsItWasGiven(t *testing.T) {
	cases := []struct {
		name, payload, session, pane, want string
	}{
		{"the enricher adds the two labels and leaves the command", `{"command":"id","args":["-u"]}`, "abcd1234-dead", "w9:p1", `{"command":"id","args":["-u"],"session":"abcd1234-dead","herdrPane":"w9:p1"}`},
		{"a quote in the session id stays inside JSON", `{"command":"id"}`, `ab"cd`, "", `{"command":"id","session":"ab\"cd"}`},
		{"empty labels are left off", `{"command":"id"}`, "", "", `{"command":"id"}`},
	}
	for _, c := range cases {
		got, err := jscompat.Marshal(enrich(t, c.payload, c.session, c.pane))
		if err != nil || got != c.want {
			t.Errorf("%s: got %s %v", c.name, got, err)
		}
	}
}

func TestObserveLowercasesABootIDThatHasLetters(t *testing.T) {
	const boot = "abcdef01-2345-4abc-8def-abcdef012345"
	got := observe(bootTracker(func() (string, error) { return strings.ToUpper(boot), nil }), 4, Claim{})
	if got.Match.Status != Verified || got.Match.Identity == nil || got.Match.Identity.BootID != boot || got.Label.Identity.BootID != boot {
		t.Errorf("observe stores the boot id lowercase: %+v", got.Match)
	}
}
