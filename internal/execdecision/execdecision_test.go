package execdecision

import "testing"

var open = Input{
	FileAction:         "ask",
	AwsAction:          "allow",
	Gate:               GateOpen,
	RuntimeAction:      "ask",
	HasApprovalChannel: true,
}

func shown(d Decision) string {
	if d.Via != "" {
		return d.Outcome + ":" + d.Via
	}
	return d.Outcome
}

type row struct {
	name string
	set  func(*Input)
	want string
}

var rows = []row{
	{"file deny beats lockdown, a grant and Allow Always", func(i *Input) {
		i.FileAction, i.Gate, i.GrantMatch, i.RuntimeAction = "deny", GateLockdown, true, "allow"
	}, "deny:file"},
	{"an AWS profile deny beats an allow rule and a grant", func(i *Input) {
		i.FileAction, i.AwsAction, i.GrantMatch, i.RuntimeAction = "allow", "deny", true, "allow"
	}, "deny:aws"},
	{"AWS deny wins the message when the command is also denied", func(i *Input) { i.FileAction, i.AwsAction = "deny", "deny" }, "deny:aws"},
	{"lockdown beats a matching grant", func(i *Input) { i.Gate, i.GrantMatch, i.RuntimeAction = GateLockdown, true, "allow" }, "lockdown"},
	{"a boundary path beats a matching grant", func(i *Input) { i.Gate, i.GrantMatch = GateBoundary, true }, "deny:boundary"},
	{"a grant runs only when the tier is ask", func(i *Input) { i.GrantMatch = true }, "grant"},
	{"a grant does not fire when the command and the profile are both allow", func(i *Input) {
		i.FileAction, i.RuntimeAction, i.GrantMatch = "allow", "allow", true
	}, "run:allow"},
	{"a grant fires when an allow command is paired with an ask-tier profile", func(i *Input) {
		i.FileAction, i.AwsAction, i.RuntimeAction, i.GrantMatch = "allow", "ask", "allow", true
	}, "grant"},
	{"Allow Always upgrades ask when nothing else is stricter", func(i *Input) { i.RuntimeAction = "allow" }, "run:allow"},
	{"Allow Always does not outrank an ask-tier profile", func(i *Input) { i.FileAction, i.AwsAction, i.RuntimeAction = "allow", "ask", "allow" }, "ask"},
	{"that same profile queues for an autonomous run", func(i *Input) {
		i.FileAction, i.AwsAction, i.RuntimeAction, i.Autonomous = "allow", "ask", "allow", true
	}, "queued"},
	{"an ask with no approval channel is denied", func(i *Input) { i.HasApprovalChannel = false }, "no-channel"},
	{"an ask-tier command queues when the run is autonomous", func(i *Input) { i.Autonomous = true }, "queued"},
	{"bypass runs an ask that does not need a credential approval", func(i *Input) { i.Bypass = true }, "run:bypass"},
	{"bypass still asks when the credentials are what made it ask", func(i *Input) { i.Bypass, i.CredentialsNeedApproval = true, true }, "ask"},
	{"bypass queues that credential ask when the run is autonomous", func(i *Input) {
		i.Bypass, i.CredentialsNeedApproval, i.Autonomous = true, true, true
	}, "queued"},
	{"a grant still covers a credential ask in bypass", func(i *Input) {
		i.Bypass, i.CredentialsNeedApproval, i.GrantMatch = true, true, true
	}, "grant"},
	{"a runtime deny is deny", func(i *Input) { i.RuntimeAction = "deny" }, "deny:policy"},
	{"an auto-read runs where the answer would be ask", func(i *Input) { i.AutoRead = true }, "run:auto-read"},
	{"without an auto-read the same request asks", func(i *Input) {}, "ask"},
	{"an auto-read does not lift a file deny", func(i *Input) { i.FileAction, i.AutoRead = "deny", true }, "deny:file"},
	{"an auto-read does not lift an AWS profile deny", func(i *Input) { i.AwsAction, i.AutoRead = "deny", true }, "deny:aws"},
	{"an auto-read does not lift a runtime deny", func(i *Input) { i.RuntimeAction, i.AutoRead = "deny", true }, "deny:policy"},
	{"an auto-read does not lift lockdown", func(i *Input) { i.Gate, i.AutoRead = GateLockdown, true }, "lockdown"},
	{"an auto-read does not lift a boundary path", func(i *Input) { i.Gate, i.AutoRead = GateBoundary, true }, "deny:boundary"},
	{"a grant beats an auto-read", func(i *Input) { i.GrantMatch, i.AutoRead = true, true }, "grant"},
	{"a policy allow is reported as allow, not auto-read", func(i *Input) { i.FileAction, i.RuntimeAction, i.AutoRead = "allow", "allow", true }, "run:allow"},
	{"Allow Always is reported as allow, not auto-read", func(i *Input) { i.RuntimeAction, i.AutoRead = "allow", true }, "run:allow"},
	{"an auto-read does not lift an ask-tier AWS profile", func(i *Input) {
		i.FileAction, i.AwsAction, i.RuntimeAction, i.AutoRead = "allow", "ask", "allow", true
	}, "ask"},
	{"an autonomous run still queues, auto-read or not", func(i *Input) { i.Autonomous, i.AutoRead = true, true }, "queued"},
	{"no approval channel still refuses, auto-read or not", func(i *Input) { i.HasApprovalChannel, i.AutoRead = false, true }, "no-channel"},
	{"bypass stays bypass", func(i *Input) { i.Bypass, i.AutoRead = true, true }, "run:bypass"},
	{"a credential ask the policy raised on an allowed command stays an ask", func(i *Input) {
		i.Bypass, i.CredentialsNeedApproval, i.AutoRead = true, true, true
	}, "ask"},
	{"lockdown before the boundary walk", func(i *Input) { i.Gate = GateLockdown }, "lockdown"},
	{"an unknown action is treated as deny", func(i *Input) { i.FileAction = "maybe" }, "deny:file"},
}

func TestDecideMatchesTheWireTableRowForRow(t *testing.T) {
	for _, r := range rows {
		in := open
		r.set(&in)
		if got := shown(Decide(in)); got != r.want {
			t.Errorf("%s: got %s, want %s", r.name, got, r.want)
		}
	}
}

func TestConsultsGrant(t *testing.T) {
	cases := []struct {
		name string
		in   Input
		want bool
	}{
		{"not on file deny", Input{FileAction: "deny", AwsAction: "allow", Gate: GateOpen}, false},
		{"allow command on an ask-tier profile", Input{FileAction: "allow", AwsAction: "ask", Gate: GateOpen}, true},
		{"not in lockdown", Input{FileAction: "ask", AwsAction: "allow", Gate: GateLockdown}, false},
		{"not when both tiers are allow", Input{FileAction: "allow", AwsAction: "allow", Gate: GateOpen}, false},
		{"bypass skips the grant", Input{FileAction: "ask", AwsAction: "allow", Gate: GateOpen, Bypass: true}, false},
		{"bypass with credentials needing approval consults it", Input{FileAction: "ask", AwsAction: "allow", Gate: GateOpen, Bypass: true, CredentialsNeedApproval: true}, true},
	}
	for _, c := range cases {
		if got := ConsultsGrant(c.in); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}
