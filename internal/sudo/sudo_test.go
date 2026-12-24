package sudo

import (
	"reflect"
	"strings"
	"testing"

	"broker/internal/jscompat"
)

func req(t *testing.T, text string) *jscompat.Object {
	t.Helper()
	v, err := jscompat.Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	return v.(*jscompat.Object)
}

func TestGateRefusesLockdownAutonomousDenyAndNoChannel(t *testing.T) {
	live := GateInput{Mode: "normal", PolicyAction: "allow", HasChannel: true}
	refused := map[string]GateInput{
		"lockdown beats an allow rule": {Mode: "lockdown", PolicyAction: "allow", HasChannel: true},
		"autonomous is never queued":   {Mode: "normal", Autonomous: true, PolicyAction: "allow", HasChannel: true},
		"the deny tier wins in bypass": {Mode: "bypass", PolicyAction: "deny", HasChannel: true},
		"no approval channel refuses":  {Mode: "normal", PolicyAction: "allow", HasChannel: false},
	}
	for name, in := range refused {
		got := Gate(in)
		if got.Next != "refuse" || got.Status != 403 {
			t.Errorf("%s: %+v", name, got)
		}
	}
	for _, mode := range []string{"normal", "bypass"} {
		for _, action := range []string{"allow", "ask"} {
			in := live
			in.Mode, in.PolicyAction = mode, action
			if got := Gate(in); got.Next != "ask" {
				t.Errorf("%s with policy %s must still ask a human: %+v", mode, action, got)
			}
		}
	}
}

func TestGateMessagesAndDecisions(t *testing.T) {
	cases := []struct {
		in       GateInput
		error    string
		decision string
	}{
		{GateInput{Mode: "lockdown", PolicyAction: "deny"}, "Proxy is in lockdown mode", "lockdown"},
		{GateInput{Mode: "normal", Autonomous: true, PolicyAction: "deny"}, "Root requests need a live approval; they are never queued.", "deny"},
		{GateInput{Mode: "normal", PolicyAction: "deny"}, "Action denied by policy", "deny"},
		{GateInput{Mode: "normal", PolicyAction: "allow"}, "Root requests need approval, but no approval channel is connected. NOT executed.", "deny"},
	}
	for _, c := range cases {
		got := Gate(c.in)
		if got.Error != c.error || got.Decision != c.decision || got.Status != 403 {
			t.Errorf("%+v: got %+v", c.in, got)
		}
	}
}

func TestRequestErrorRefusesWhatARootRequestMayNotCarry(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"a plain request passes", `{"sudo":true,"command":"apt-get","args":["install","-y","weston"]}`, ""},
		{"sudo must be literally true", `{"sudo":"true","command":"id"}`, "'sudo' must be true"},
		{"a missing command", `{"sudo":true}`, "Missing 'command'"},
		{"an empty command", `{"sudo":true,"command":""}`, "Missing 'command'"},
		{"a newline in an arg", `{"sudo":true,"command":"id","args":["x\nReason: routine"]}`, "control characters are not allowed in a command argument"},
		{"non-string args", `{"sudo":true,"command":"id","args":[1]}`, "'args' must be an array of strings"},
		{"args that are not a list", `{"sudo":true,"command":"id","args":"x"}`, "'args' must be an array of strings"},
		{"null args are an empty list", `{"sudo":true,"command":"id","args":null}`, ""},
		{"a homoglyph command", "{\"sudo\":true,\"command\":\"\u0430pt-get\"}", "a root command must be printable ASCII"},
		{"a right-to-left override", "{\"sudo\":true,\"command\":\"cp\",\"args\":[\"/x\",\"/usr/local/bin/x\u202e\"]}", "control characters are not allowed in a command argument"},
		{"a reason with a newline", `{"sudo":true,"command":"id","reason":"ok\nAction: ROOT"}`, "control or invisible characters are not allowed in the reason of a root request"},
		{"a zero-width space in the reason", "{\"sudo\":true,\"command\":\"id\",\"reason\":\"routine\u200b\"}", "control or invisible characters are not allowed in the reason of a root request"},
		{"a non-string reason", `{"sudo":true,"command":"id","reason":123}`, "'reason' must be a string"},
		{"a null reason", `{"sudo":true,"command":"id","reason":null}`, "'reason' must be a string"},
		{"an em dash in the reason is fine", "{\"sudo\":true,\"command\":\"id\",\"reason\":\"install weston \u2014 GPU UI\"}", ""},
		{"an oversized command", `{"sudo":true,"command":"echo","args":["` + strings.Repeat("x", 2001) + `"]}`, "a root command is limited to 2000 characters"},
		{"the limit itself passes", `{"sudo":true,"command":"echo","args":["` + strings.Repeat("x", 1995) + `"]}`, ""},
	}
	for _, c := range cases {
		got, refused := RequestError(req(t, c.body))
		if c.want == "" && refused || c.want != "" && got != c.want {
			t.Errorf("%s: got %q (refused %v), want %q", c.name, got, refused, c.want)
		}
	}
}

func TestRequestErrorRefusesEveryKeyThatCannotRideWithSudo(t *testing.T) {
	for _, key := range []string{"profile", "credentials", "awsProfile", "awsLogin", "writeFile", "policyWrite", "cwd"} {
		got, refused := RequestError(req(t, `{"sudo":true,"command":"id","`+key+`":"/"}`))
		if !refused || got != "--sudo cannot be combined with "+key {
			t.Errorf("%s: got %q", key, got)
		}
	}
	got, _ := RequestError(req(t, `{"sudo":true,"command":"id","cwd":null,"profile":"p"}`))
	if got != "--sudo cannot be combined with profile, cwd" {
		t.Errorf("a null value still counts as present, in the TypeScript key order: %q", got)
	}
}

func TestExecIntakeError(t *testing.T) {
	cases := []struct {
		body string
		want string
	}{
		{`{"command":"echo"}`, ""},
		{`{"command":"echo","reason":"because"}`, ""},
		{`{}`, ""},
		{`{"command":"echo","reason":123}`, "'reason' must be a string"},
		{`{"command":"echo","reason":null}`, "'reason' must be a string"},
		{`{"command":"echo","reason":["because"]}`, "'reason' must be a string"},
		{`{"command":"A=b"}`, "command must not contain '=' or start with '-'"},
		{`{"command":"-q"}`, "command must not contain '=' or start with '-'"},
		{`{"command":"rwx","args":["--output=/srv/x","-q","A=b"]}`, ""},
		{"{\"command\":\"echo\",\"args\":[\"a\u0085b\"]}", "control characters are not allowed in a command argument"},
		{"{\"command\":\"echo\",\"reason\":\"a\u2028b\"}", "control characters are not allowed in the reason"},
		{"{\"command\":\"echo\",\"cwd\":\"/a\u202eb\"}", "control characters are not allowed in the cwd"},
		{`{"command":"echo","cwd":5}`, ""},
		{"{\"command\":\"echo\",\"args\":[5,\"caf\u00e9\"]}", ""},
	}
	for _, c := range cases {
		got, refused := ExecIntakeError(req(t, c.body))
		if c.want == "" && refused || c.want != "" && got != c.want {
			t.Errorf("%s: got %q (refused %v), want %q", c.body, got, refused, c.want)
		}
	}
}

func TestControlCharsAreTheCcCfZlZpClass(t *testing.T) {
	for _, r := range []rune{0, 0x1f, 0x7f, 0x80, 0x85, 0x9b, 0x9f, 0xad, 0x200b, 0x200f, 0x2028, 0x2029, 0x202e, 0xfeff} {
		if !HasControlChars("a" + string(r) + "b") {
			t.Errorf("U+%04X must be refused", r)
		}
	}
	for _, s := range []string{"café", "plain", "\U0001f600", "\ufffd", "\u00a0", jscompat.FromUnits([]uint16{0xd800})} {
		if HasControlChars(s) {
			t.Errorf("%q must pass", s)
		}
	}
}

func TestResolvedPolicyFormsKeepEverySlot(t *testing.T) {
	got := ResolvedPolicyForms([]string{"/usr/bin/rm", "-rf", "/tmp/my file"})
	want := [][]string{{"/usr/bin/rm", "-rf", "/tmp/my file"}, {"rm", "-rf", "/tmp/my file"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	if got := ResolvedPolicyForms(nil); len(got) != 0 {
		t.Errorf("empty argv: %v", got)
	}
	if got := ResolvedPolicyForms([]string{"rm"}); !reflect.DeepEqual(got, [][]string{{"rm"}, {"rm"}}) {
		t.Errorf("bare name: %v", got)
	}
}

func TestParseResolvedArgv(t *testing.T) {
	if got := ParseResolvedArgv("[\"/usr/bin/id\",\"-u\"]\n"); !reflect.DeepEqual(got, []string{"/usr/bin/id", "-u"}) {
		t.Errorf("got %v", got)
	}
	for _, bad := range []string{"[]", "nope", "[1]", "", "{}", `["a",null]`} {
		if got := ParseResolvedArgv(bad); got != nil {
			t.Errorf("%q must be rejected, got %v", bad, got)
		}
	}
}
