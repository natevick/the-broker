package readclass

import (
	"reflect"
	"strings"
	"testing"

	"broker/internal/config"
	"broker/internal/jscompat"
	"broker/internal/policy"
)

func site() config.Site {
	work := "workco"
	return config.Site{WorkProfile: &work, FlyApps: []string{"app-prod", "app-staging"}}
}

func profile(name string) *string { return &name }

func words(line string) []string { return strings.Fields(line) }

type trusted struct {
	argv, prefix, profile string
	creds                 []string
}

var trustedTools = map[string]trusted{
	"gh":            {"gh pr list", "gh pr list", "workco", []string{"GH_TOKEN"}},
	"crunchy":       {"crunchy info", "crunchy info", "workco", []string{"CB_API_KEY"}},
	"badger":        {"badger faults list", "badger faults list", "workco", []string{"HONEYBADGER_AUTH_TOKEN"}},
	"flyio":         {"flyio status -a app-prod", "flyio status", "workco", []string{"FLY_TOKEN"}},
	"tailscale-api": {"tailscale-api GET acl", "tailscale-api GET", "personal", []string{"TS_OAUTH_CLIENT_ID", "TS_OAUTH_SECRET"}},
}

func (tr trusted) request(over func(*Request)) Request {
	req := Request{Credentials: tr.creds, Profile: profile(tr.profile), PolicyTrustsBare: true}
	if over != nil {
		over(&req)
	}
	return req
}

func TestEveryReadPrefixIsClassified(t *testing.T) {
	c := New(site())
	neverAuto := map[string]bool{"op": true, "rwx": true, "gog": true, "himalaya": true, "spark": true}
	needsMore := map[string]bool{"flyio logs": true, "flyio dig": true, "flyio ping": true, "flyio services": true, "flyio certs check": true}
	unpinned := map[string]bool{"flyio version": true, "flyio apps list": true, "flyio orgs list": true, "flyio auth whoami": true, "flyio incidents list": true}
	for _, prefix := range policy.AllowAlwaysReadCommands() {
		line := strings.Join(prefix, " ")
		argv := append([]string{}, prefix...)
		if prefix[0] == "flyio" && !unpinned[line] {
			argv = append(argv, "-a", "app-prod")
		}
		got := c.ReadOnlyReason(argv, Request{})
		switch {
		case neverAuto[prefix[0]] || needsMore[line]:
			if !got.IsRefused() {
				t.Errorf("%s must be refused: %+v", line, got)
			}
		case got.Prefix != line:
			t.Errorf("%s must be auto-approved with no credentials: %+v", line, got)
		}
	}
}

func TestCredentialedToolsAcceptOnlyTheirOwnCredentialsAndProfiles(t *testing.T) {
	c := New(site())
	for name, tr := range trustedTools {
		argv := words(tr.argv)
		if got := c.ReadOnlyReason(argv, tr.request(nil)); got.Prefix != tr.prefix {
			t.Errorf("%s with its own credentials: %+v", name, got)
		}
		refusals := map[string]Request{
			"untrusted bare command": tr.request(func(r *Request) { r.PolicyTrustsBare = false }),
			"an extra credential":    tr.request(func(r *Request) { r.Credentials = append(append([]string{}, tr.creds...), "STRIPE_SECRET_KEY") }),
			"another tool's token":   tr.request(func(r *Request) { r.Credentials = []string{"SOME_TOKEN"} }),
			"an AWS profile":         tr.request(func(r *Request) { r.AwsProfile = "corp-prd-ro" }),
			"AWS credentials":        tr.request(func(r *Request) { r.Credentials = append(append([]string{}, tr.creds...), AWSCredentialNames...) }),
		}
		for why, req := range refusals {
			if got := c.ReadOnlyReason(argv, req); !got.IsRefused() {
				t.Errorf("%s must be refused with %s: %+v", name, why, got)
			}
		}
		if got := c.ReadOnlyReason(argv, tr.request(func(r *Request) { r.Profile = profile("elsewhere") })); !got.IsRefused() {
			t.Errorf("%s must be refused under a profile the policy does not grant: %+v", name, got)
		}
		if got := c.ReadOnlyReason(argv, tr.request(func(r *Request) { r.Profile = nil })); !got.IsRefused() {
			t.Errorf("%s must be refused with no profile: %+v", name, got)
		}
	}
}

func TestCredentialFreeToolsRefuseAnyCredential(t *testing.T) {
	c := New(site())
	req := Request{Credentials: []string{"GH_TOKEN"}, Profile: profile("workco"), PolicyTrustsBare: true}
	for _, line := range []string{"git status", "git ls-remote origin", "git fetch origin", "tailscale status", "mise ls", "aws ec2 describe-instances"} {
		if got := c.ReadOnlyReason(words(line), req); !got.IsRefused() {
			t.Errorf("%s must refuse a credential: %+v", line, got)
		}
	}
	if got := c.ReadOnlyReason(words("git status"), Request{Credentials: []string{}}); got.Prefix != "git status" {
		t.Errorf("an empty credential list is credential-free: %+v", got)
	}
	if got := c.ReadOnlyReason(words("git status"), Request{AwsProfile: "corp-prd-ro"}); !got.IsRefused() {
		t.Errorf("an AWS profile alone refuses git: %+v", got)
	}
}

func TestSecretRevealingReadsAreRefused(t *testing.T) {
	c := New(site())
	for _, line := range []string{
		"op read op://v/i/f", "op whoami", "aws secretsmanager get-secret-value --secret-id x", "aws ssm get-parameter --name x", "aws ssm get-parameters-by-path --path /",
		"aws kms decrypt --ciphertext-blob x", "aws sts get-session-token", "aws sts assume-role --role-arn x", "aws ecr get-login-password", "aws eks get-token --cluster-name x",
		"aws apigateway get-api-keys", "aws lambda list-functions", "aws ec2 get-console-output", "aws quicksight get-dashboard-embed-url", "aws ec2 get-launch-template-data",
		"flyio ssh console", "flyio tokens create", "flyio auth token", "flyio config env", "crunchy config env", "git config env",
	} {
		if got := c.ReadOnlyReason(words(line), Request{}); !got.IsRefused() {
			t.Errorf("%s must be refused: %+v", line, got)
		}
	}
	if got := c.ReadOnlyReason(words("aws sts get-caller-identity"), Request{}); got.Prefix != "aws sts get-caller-identity" {
		t.Errorf("get-caller-identity stays a read: %+v", got)
	}
}

func TestOptionsThatWriteOrRedirectAreRefused(t *testing.T) {
	c := New(site())
	for _, line := range []string{
		"git diff --output=/tmp/x", "git diff --outp /tmp/x", "git diff --ext-diff", "git show --textconv HEAD", "git fetch --upload-pack /tmp/x origin",
		"git log -c", "git branch -d x", "git branch --del x", "git fetch origin main:main", "tailscale status -web", "mise ls -C x",
		"gh pr view 1 --web", "gh pr view 1 -R h/o/r", "badger faults list --endpoint x", "tailscale-api GET acl --data x", "aws ec2 describe-instances --profile x",
		"aws ec2 describe-instances --endpoint-url http://x", "aws s3api list-buckets --cli-input-json x",
	} {
		if got := c.ReadOnlyReason(words(line), Request{}); !got.IsRefused() {
			t.Errorf("%s must be refused: %+v", line, got)
		}
	}
}

func TestFlyReadsNeedAnAppFromTheSiteConfig(t *testing.T) {
	req := trustedTools["flyio"].request(nil)
	c := New(site())
	for line, ok := range map[string]bool{
		"flyio status -a app-prod":           true,
		"flyio status --app=app-staging":     true,
		"flyio status -a other":              false,
		"flyio status":                       false,
		"flyio status -a":                    false,
		"flyio status -a app-prod -x":        false,
		"flyio status -a app-prod -j":        true,
		"flyio version":                      true,
		"flyio version upgrade":              false,
		"flyio status -a app-prod -ct":       false,
		"flyio status -a app-prod --org x":   false,
		"flyio status -a app-prod --verbose": false,
	} {
		if got := !c.ReadOnlyReason(words(line), req).IsRefused(); got != ok {
			t.Errorf("%s: accepted=%v, want %v", line, got, ok)
		}
	}
}

func TestShortOptionClustersAreMeasuredInUTF16Units(t *testing.T) {
	c := New(site())
	req := trustedTools["flyio"].request(nil)
	cases := map[string]bool{
		"-\U0001F600": true,
		"-" + jscompat.FromUnits([]uint16{0xd800}): false,
		"-x\u2028":              false,
		"-\n\n":                 false,
		"-\u2028x":              true,
		"-ab":                   true,
		"-a":                    false,
		"--ab":                  false,
		"-":                     false,
		"-\U0001F600\U0001F600": true,
	}
	for token, cluster := range cases {
		if got := isShortOptionCluster(token); got != cluster {
			t.Errorf("%q: cluster=%v, want %v", token, got, cluster)
		}
	}
	if got := c.ReadOnlyReason([]string{"flyio", "status", "-a", "app-prod", "-\U0001F600"}, req); !got.IsRefused() {
		t.Errorf("an emoji is two UTF-16 units, so -emoji is a cluster, as the TypeScript regular expression /^-[^-]./ sees it: %+v", got)
	}
}

func TestWithoutASiteConfigNothingCredentialedIsAutoApproved(t *testing.T) {
	c := New(config.Site{})
	if got := c.ReadOnlyReason(words("flyio status -a app-prod"), Request{}); !got.IsRefused() {
		t.Errorf("no fly app is known: %+v", got)
	}
	gh := trustedTools["gh"].request(func(r *Request) { r.Profile = profile("workco") })
	if got := c.ReadOnlyReason(words("gh pr list"), gh); !got.IsRefused() {
		t.Errorf("no work profile is known: %+v", got)
	}
	if got := c.ReadOnlyReason(words("gh pr list"), trustedTools["gh"].request(func(r *Request) { r.Profile = profile("personal") })); got.Prefix != "gh pr list" {
		t.Errorf("personal still works: %+v", got)
	}
}

type fakePolicy struct {
	reads, ask bool
	file       policy.Action
	aws        policy.Action
	askRule    string
}

func (f fakePolicy) AutoApproveReads() bool { return f.reads }
func (f fakePolicy) AskFromDefault(c policy.Command) bool {
	return f.ask && (f.askRule == "" || !reflect.DeepEqual(c, policy.Argv(words(f.askRule))))
}
func (f fakePolicy) FileAction(policy.Command, policy.CredentialRequest) policy.Action { return f.file }
func (f fakePolicy) EvaluateAwsProfile(string) policy.Action                           { return f.aws }

func TestAutoReadForRequiresThePolicyToLeaveTheDecisionToTheDefault(t *testing.T) {
	c := New(site())
	argv := words("git status")
	ok := fakePolicy{reads: true, ask: true, file: policy.Allow, aws: policy.Allow}
	if got := c.AutoReadFor(ok, argv, Request{}); got.Prefix != "git status" {
		t.Errorf("got %+v", got)
	}
	for name, p := range map[string]fakePolicy{
		"autoApproveReads off":    {reads: false, ask: true, file: policy.Allow, aws: policy.Allow},
		"an explicit policy rule": {reads: true, ask: false, file: policy.Allow, aws: policy.Allow},
	} {
		if got := c.AutoReadFor(p, argv, Request{}); !got.IsRefused() {
			t.Errorf("%s: %+v", name, got)
		}
	}
	awsRead := words("aws sts get-caller-identity")
	if got := c.AutoReadFor(fakePolicy{reads: true, ask: true, file: policy.Allow, aws: policy.Ask}, awsRead, Request{AwsProfile: "p"}); !got.IsRefused() {
		t.Errorf("an AWS profile that is not allow-tier: %+v", got)
	}
	byDefault := fakePolicy{reads: true, ask: true, file: policy.Ask, aws: policy.Allow}
	if got := c.AutoReadFor(byDefault, awsRead, Request{AwsProfile: "p"}); got.IsRefused() {
		t.Errorf("a listed read that no rule names is cleared for an allow-tier profile: %+v", got)
	}
	if got := c.AutoReadFor(byDefault, words("gh pr list --state open"), Request{Credentials: []string{"GH_TOKEN"}, Profile: profile("personal")}); !got.IsRefused() {
		t.Errorf("a tool that takes its own credential still needs a policy allow for the bare command: %+v", got)
	}
	bareAsks := byDefault
	bareAsks.askRule = "aws sts get-caller-identity us-east-1"
	if got := c.AutoReadFor(bareAsks, words("aws sts get-caller-identity --region us-east-1"), Request{AwsProfile: "p"}); !got.IsRefused() {
		t.Errorf("an explicit ask rule on the bare command wins: %+v", got)
	}
	if got := c.AutoReadFor(ok, awsRead, Request{AwsProfile: "p"}); got.Prefix != "aws sts get-caller-identity" {
		t.Errorf("got %+v", got)
	}
}
