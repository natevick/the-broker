package aws

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"broker/internal/jscompat"
	"broker/internal/policy"
)

const readonlyBlock = `[profile corp-prd-ro]
sso_session = ops
sso_account_id = 111111111111
sso_role_name = CorpEngineeringReadOnly
region = us-east-1`

const gateConfig = `[sso-session ops]
sso_start_url = https://example.awsapps.com/start
sso_region = us-east-1

` + readonlyBlock + `

[profile corp-prd-rw]
sso_session = ops
sso_account_id = 111111111111
sso_role_name = CorpEngineeringAccess
region = us-east-1
`

const goodPolicy = `default: ask
rules:
  - match: "aws sts get-caller-identity"
    action: allow
  - match: "aws s3 cp*"
    action: ask
  - match: "aws s3 rm*"
    action: deny
aws_profiles:
  corp-prd-ro: allow
  corp-prd-rw: ask
`

func writePolicy(t *testing.T, dir, name, body string) *policy.Engine {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return policy.NewEngine(path, &bytes.Buffer{})
}

func contains(list []string, part string) bool {
	for _, item := range list {
		if strings.Contains(item, part) {
			return true
		}
	}
	return false
}

func TestGate(t *testing.T) {
	r := newRig(t, "", nil)
	r.writeConfig(gateConfig)
	r.writeToken("ops", obj(
		"accessToken", "sso-token",
		"expiresAt", isoIn(3_600_000),
		"region", "us-east-1",
		"startUrl", "https://example.awsapps.com/start",
		"sessionName", "ops",
	))
	c := &checks{t: t}

	{
		engine := writePolicy(t, r.root, "policy-0.yaml", goodPolicy)
		c.ok("FP3: the good policy loads clean (a rejected policy would deny everything)", len(engine.LintErrors()) == 0, engine.LintErrors())
		eff := func(command, profile string) policy.Action {
			tier := policy.Allow
			if profile != "" {
				tier = engine.EvaluateAwsProfile(profile)
			}
			return policy.Strictest(engine.Evaluate(policy.Line(command), policy.CredentialRequest{}), tier)
		}
		c.ok("P1: an unlisted profile denies", engine.EvaluateAwsProfile("oldcorp-prd-rw") == policy.Deny)
		c.ok("P2: allow profile + allow command -> allow", eff("aws sts get-caller-identity", "corp-prd-ro") == policy.Allow)
		c.ok("P3: ask profile + allow command -> ask", eff("aws sts get-caller-identity", "corp-prd-rw") == policy.Ask)
		c.ok("P4: allow profile + ask command -> ask", eff("aws s3 cp a b", "corp-prd-ro") == policy.Ask)
		c.ok("P5: allow profile + deny command -> deny", eff("aws s3 rm s3://x", "corp-prd-ro") == policy.Deny)
		engine.AddAllowRule("aws sts*")
		c.ok("P6a: allow-always took effect on the command", engine.Evaluate(policy.Line("aws sts get-caller-identity"), policy.CredentialRequest{}) == policy.Allow)
		c.ok("P6b: allow-always does NOT widen the write profile", eff("aws sts get-caller-identity", "corp-prd-rw") == policy.Ask)
		c.ok("P6c: allow-always does NOT reach an unlisted profile", eff("aws sts get-caller-identity", "nope") == policy.Deny)
	}
	{
		engine := writePolicy(t, r.root, "policy-1.yaml", strings.Replace(goodPolicy, "corp-prd-ro: allow", `"corp-*": allow`, 1))
		errs := engine.LintErrors()
		c.ok("P7a: a wildcard profile key is rejected", contains(errs, "wildcard"), errs)
		c.ok("P7b: the rejected policy fails closed", engine.EvaluateAwsProfile("corp-prd-ro") == policy.Deny)
	}
	{
		engine := writePolicy(t, r.root, "policy-2.yaml", strings.Replace(goodPolicy, "corp-prd-rw: ask", "corp-prd-rw: sometimes", 1))
		errs := engine.LintErrors()
		c.ok("P8: an invalid action value is rejected", contains(errs, "allow|ask|deny"), errs)
	}

	ro := r.m.ResolveProfile("corp-prd-ro")
	c.ok("R1: resolves to the configured account + role", ro != nil && ro.AccountID == "111111111111" && ro.RoleName == "CorpEngineeringReadOnly", ro)
	for _, miss := range []string{"corp-prd", "corp/prd-ro", "corp prd ro", "CORP-PRD-RO", "../../etc/passwd", ""} {
		c.ok("R2: near-miss "+jscompat.JSONStringify(miss)+" resolves to null, never a neighbour", r.m.ResolveProfile(miss) == nil)
	}
	if ro == nil {
		t.Fatal("the read-only profile did not resolve")
	}

	c1, err := r.m.MintFor(ro)
	key1, _ := c1.Get("AWS_ACCESS_KEY_ID")
	c.ok("M1: minted with the resolved role", err == nil && key1 == "AKIA-CorpEngineeringReadOnly-111111111111", key1, err)
	c.ok("FP1: the portal-call counter is live", len(r.mintLines()) == 1, len(r.mintLines()))

	beforeSecond := len(r.mintLines())
	c2, _ := r.m.MintFor(ro)
	key2, _ := c2.Get("AWS_ACCESS_KEY_ID")
	c.ok("M2: a second mint is served from memory", key2 == key1 && len(r.mintLines()) == beforeSecond, beforeSecond, len(r.mintLines()))

	r.writeConfig(strings.Replace(gateConfig, readonlyBlock, strings.Replace(readonlyBlock, "CorpEngineeringReadOnly", "CorpEngineeringAccess", 1), 1))
	repointed := r.m.ResolveProfile("corp-prd-ro")
	c.ok("M3a: a config change is picked up", repointed != nil && repointed.RoleName == "CorpEngineeringAccess", repointed)
	c3, _ := r.m.MintFor(repointed)
	key3, _ := c3.Get("AWS_ACCESS_KEY_ID")
	c.ok("M3b: re-pointing the alias re-mints, never serves the old role's creds", key3 == "AKIA-CorpEngineeringAccess-111111111111" && len(r.mintLines()) == beforeSecond+1, key3, len(r.mintLines()))

	beforeFlush := len(r.mintLines())
	c.ok("M4a: FlushCache reports what it dropped", r.m.FlushCache() > 0)
	_, _ = r.m.MintFor(repointed)
	c.ok("M4b: a post-flush mint calls the portal again (what lockdown relies on)", len(r.mintLines()) == beforeFlush+1, beforeFlush, len(r.mintLines()))

	c.done(26)
}
