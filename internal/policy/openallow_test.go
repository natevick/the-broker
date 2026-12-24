package policy

import (
	"io"
	"os"
	"strings"
	"testing"
)

func TestAllowRulesNameTheirCommand(t *testing.T) {
	for match, open := range map[string]bool{
		"aws **":                             true,
		"aws * describe-* **":                true,
		"aws ec2 **":                         true,
		"aws ec2 describe-* **":              true,
		"aws ec2 --region *":                 true,
		"aws ec2 --region * **":              true,
		"aws --region us-east-1 **":          true,
		"aws --version":                      false,
		"/usr/local/bin/aws * list-* **":     true,
		"\"aws\" * list-* **":                true,
		"a* list-* **":                       true,
		"* **":                               true,
		"g* pr **":                           true,
		"/srv/x* ec2 **":                     false,
		"/srv/a* ec2 **":                     true,
		"mkfs* **":                           false,
		"aws s3api list-* **":                true,
		"aws ec2 describe-instances **":      false,
		"aws s3 ls * --recursive":            false,
		"flyio services * **":                true,
		"flyio services list **":             false,
		"flyio **":                           true,
		"flyio logs * **":                    false,
		"gh pr * **":                         true,
		"gh pr view * --json *":              false,
		"git **":                             true,
		"git log **":                         false,
		"git -C * **":                        true,
		"git -C /repo **":                    true,
		"git -C /repo --no-pager * **":       true,
		"git -C * log **":                    false,
		"git --no-pager log **":              false,
		"git -C * push -u origin agent/fix-*": false,
		"git push origin agent/fix-*":         false,
		"crunchy team info * **":             false,
		"crunchy network list-peerings * **": false,
		"bin/server **":                      false,
		"tailscale-api GET **":               false,
		"":                                   false,
	} {
		if reason, got := OpenAllowError(match); got != open {
			t.Errorf("%q: open=%v, want %v (%s)", match, got, open, reason)
		}
	}
}

func TestThePolicyCheckRefusesAnOpenAllowRuleOnly(t *testing.T) {
	e := NewEngine("unused", io.Discard)
	for action, bad := range map[string]bool{"allow": true, "ask": false, "deny": false} {
		lint := e.LintCandidate("default: ask\nrules:\n  - match: \"aws * list-* **\"\n    action: " + action + "\n")
		if lint.OK == bad {
			t.Errorf("%s: %+v", action, lint)
		}
		if bad && !strings.Contains(strings.Join(lint.Errors, " "), "must name one service and one command") {
			t.Errorf("the error does not say what to do: %v", lint.Errors)
		}
	}
}

func TestTheShippedPoliciesHoldNoOpenAllowRule(t *testing.T) {
	paths := []string{"../../policy.example.yaml"}
	if _, err := os.Stat("../../tools/publish/exclude"); err == nil {
		paths = append(paths, "../../policy.yaml")
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		e := NewEngine(path, io.Discard)
		if lint := e.LintCandidate(string(raw)); !lint.OK {
			t.Errorf("%s: %v", path, lint.Errors)
		}
		creds := CredentialRequest{Credentials: []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"}}
		for _, line := range []string{"aws newservice get-anything", "aws ec2 describe-anything", "aws bedrock-agentcore get-resource-api-key", "aws s3api list-anything"} {
			if got := e.FileAction(Line(line), creds); got == Allow {
				t.Errorf("%s allows %q", path, line)
			}
		}
	}
}
