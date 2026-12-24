package readclass

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"broker/internal/policy"
)

func awsRequest() Request {
	return Request{AwsProfile: "p", PolicyTrustsBare: true}
}

func TestEveryListedAWSReadPassesTheReviewRules(t *testing.T) {
	reads := AWSReads()
	if len(reads) < 900 {
		t.Fatalf("only %d commands are listed", len(reads))
	}
	c := New(site())
	for name, params := range reads {
		service, op, _ := strings.Cut(name, " ")
		if !AWSReadCandidate(service, op) {
			t.Errorf("aws %s is listed, and a review rule refuses it", name)
		}
		if got := c.ReadOnlyReason([]string{"aws", service, op, "--region", "us-east-1"}, awsRequest()); got.IsRefused() {
			t.Errorf("aws %s is listed and refused: %s", name, got.Refused)
		}
		for _, param := range params {
			if slices.Contains(awsRefusedLong, param) || param == "outfile" {
				t.Errorf("aws %s lists --%s, which is always refused", name, param)
			}
		}
	}
}

func TestAnAWSCommandThatIsNotListedAsks(t *testing.T) {
	c := New(site())
	for _, name := range []string{
		"s3api get-part", "acm list-acme-accounts", "acm describe-acme-account", "guardduty list-investigation-records",
		"cloudwatch get-otel-enrichment", "ec2 describe-something-new", "logs describe-subscription-filters", "pi get-performance-analysis-report",
	} {
		service, op, _ := strings.Cut(name, " ")
		if got := c.ReadOnlyReason([]string{"aws", service, op}, awsRequest()); !got.IsRefused() {
			t.Errorf("aws %s must ask: %+v", name, got)
		}
	}
}

func TestOnlyTheListedOptionsOfAnAWSCommandAreCleared(t *testing.T) {
	c := New(site())
	for line, cleared := range map[string]bool{
		"aws ec2 describe-instances": true,
		"aws ec2 describe-instances --filters Name=x,Values=y --region us-east-1":               true,
		"aws ec2 describe-instances --filters=Name=x,Values=y --output=json --query X":          true,
		"aws ec2 describe-instances --max-items 5 --no-cli-pager --no-paginate --color off":     true,
		"aws ec2 describe-instances --brand-new-option x":                                       false,
		"aws ec2 describe-instances --filter Name=x,Values=y":                                   false,
		"aws ec2 describe-instances -filters x":                                                 false,
		"aws ec2 describe-instances -x":                                                         false,
		"aws ec2 describe-instances --detector-id X":                                            false,
		"aws ec2 describe-instances --no-sign-request":                                          false,
		"aws ec2 describe-instances -- --brand-new-option x":                                    false,
		"aws guardduty get-findings --detector-id X --finding-ids F --query Findings[].Id":      true,
		"aws guardduty get-findings --detector-id X --finding-ids F --endpoint-url https://x.y": false,
	} {
		if got := c.ReadOnlyReason(words(line), awsRequest()); got.IsRefused() == cleared {
			t.Errorf("%s: cleared=%v, want %v (%s)", line, !got.IsRefused(), cleared, got.Refused)
		}
	}
}

func TestOnlyTheListedOptionsOfATheOtherToolsAreCleared(t *testing.T) {
	c := New(site())
	for line, cleared := range map[string]bool{
		"git status -sb":                                  true,
		"git status --porcelain=v2":                       true,
		"git log --oneline -20":                           true,
		"git log -n5 -U3 --stat main..HEAD":               true,
		"git log --show-signature":                        false,
		"git log --brand-new-option":                      false,
		"git log -n5x":                                    false,
		"git log -Sneedle":                                false,
		"git diff --cached -- --brand-new-option":         true,
		"git diff --stat -M90":                            true,
		"git show -5 --name-only":                         true,
		"git fetch --prune origin":                        true,
		"git fetch --prune-tags origin":                   false,
		"git fetch --force origin":                        false,
		"git rev-parse --abbrev-ref HEAD":                 true,
		"gh pr view 1 --json title,body --comments":       true,
		"gh pr view 1 --json=title -R o/r":                true,
		"gh pr view 1 --brand-new-option":                 false,
		"gh pr view 1 --state open":                       false,
		"gh pr list --state open --limit 5":               true,
		"gh pr diff 1 --name-only":                        true,
		"gh pr diff 1 --allow-escape-sequences":           false,
		"gh run list --workflow ci.yml --branch main":     true,
		"badger faults list --project-id 1 -o json":       true,
		"badger faults list --project-id 1 --api-token x": false,
		"badger faults list --project-id 1 -o file.json":  false,
		"badger projects list --project-id 1":             false,
		"crunchy scope --cluster c --locks":               true,
		"crunchy scope --cluster c --brand-new-check":     false,
		"crunchy list --format json":                      true,
		"crunchy whoami --format json":                    false,
		"tailscale status --json":                         true,
		"tailscale status -json":                          true,
		"tailscale status -json=true":                     true,
		"tailscale status -brand-new-option":              false,
		"tailscale-api GET acl --brand-new-option":        false,
		"tailscale-api GET acl":                           true,
		"mise ls --json -q":                               true,
		"mise which node --brand-new-option":              false,
		"mise current -v":                                 true,
		"flyio machine list -a app-prod --json -q":        true,
		"flyio machine list -a app-prod --brand-new":      false,
		"flyio secrets list -a app-prod --display-config": false,
		"flyio services list -a app-prod --json":          true,
		"flyio logs -a app-prod --no-tail --machine m1":   true,
		"flyio logs -a app-prod --no-tail --select":       false,
	} {
		if got := c.ReadOnlyReason(words(line), Request{}); got.IsRefused() == cleared {
			t.Errorf("%s: cleared=%v, want %v (%s)", line, !got.IsRefused(), cleared, got.Refused)
		}
	}
}

func TestGhFiltersThatCanReadTheTokenAsk(t *testing.T) {
	c := New(site())
	req := trustedTools["gh"].request(nil)
	for _, argv := range [][]string{
		{"gh", "pr", "list", "--json", "number", "--jq", "env.GH_TOKEN|@base64"},
		{"gh", "pr", "list", "--json", "number", "--jq=env"},
		{"gh", "pr", "list", "--json", "number", "-q", "$ENV.GH_TOKEN|explode"},
		{"gh", "pr", "list", "--json", "number", "-qenv"},
		{"gh", "repo", "view", "o/r", "--json", "name", "--template", "{{.}}"},
		{"gh", "repo", "view", "o/r", "--json", "name", "-t", "{{.}}"},
	} {
		if got := c.ReadOnlyReason(argv, req); !got.IsRefused() {
			t.Errorf("%q must ask: %+v", argv, got)
		}
	}
}

func TestEveryOptionTableEntryIsAKnownReadWithUsableOptions(t *testing.T) {
	known := map[string]bool{"flyio services list": true}
	for _, prefix := range policy.AllowAlwaysReadCommands() {
		known[strings.Join(prefix, " ")] = true
	}
	c := New(site())
	for _, table := range optionTables {
		rule, ok := c.tool(table.tool)
		if !ok || rule.Refuse {
			t.Errorf("%s has options and is never cleared", table.tool)
		}
		for _, p := range table.paths {
			name := strings.Join(append([]string{table.tool}, p.path...), " ")
			if !known[name] {
				t.Errorf("%s has options and is not a read path", name)
			}
			for _, option := range append(append([]string{}, table.every...), p.allowed...) {
				if _, refused := firstRefusedOption([]string{table.tool, option}, ruleOptions(rule)); refused {
					t.Errorf("%s lists %s, which another rule always refuses", name, option)
				}
			}
		}
	}
}

func TestTheShippedPolicyClearsListedAWSReadsOnly(t *testing.T) {
	t.Run("example", func(t *testing.T) { clearsListedAWSReadsOnly(t, "../../policy.example.yaml") })
	if _, err := os.Stat("../../tools/publish/exclude"); err == nil {
		t.Run("live", func(t *testing.T) { clearsListedAWSReadsOnly(t, "../../policy.yaml") })
	}
}

func clearsListedAWSReadsOnly(t *testing.T, path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	profiles := regexp.MustCompile(`(?m)^aws_profiles:.*\n(?:[ #].*\n)*`)
	if n := len(profiles.FindAllString(string(raw), -1)); n != 1 {
		t.Fatalf("%d aws_profiles sections in %s", n, path)
	}
	text := profiles.ReplaceAllString(string(raw), "aws_profiles:\n  test-ro: allow\n  test-rw: ask\n")
	file := filepath.Join(t.TempDir(), "policy.yaml")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	engine := policy.NewEngine(file, io.Discard)
	if errs := engine.LintErrors(); len(errs) > 0 {
		t.Fatal(errs)
	}
	c := New(site())
	for line, cleared := range map[string]bool{
		"aws guardduty list-detectors":                                               true,
		"aws guardduty list-detectors --region us-east-1":                            true,
		"aws guardduty get-findings --detector-id X --finding-ids F --query A[?b>1]": true,
		"aws ec2 describe-instances --filters Name=x,Values=y":                       true,
		"aws ecr get-download-url-for-layer --repository-name r --layer-digest d":    true,
		"aws s3api list-buckets":                                                     true,
		"aws ssm describe-parameters":                                                true,
		"aws guardduty create-filter --detector-id X --name n":                       false,
		"aws ec2 describe-vpn-connections":                                           false,
		"aws lambda list-functions":                                                  false,
		"aws ssm get-parameter --name x":                                             false,
		"aws s3api get-part --bucket b":                                              false,
		"aws newservice list-things":                                                 false,
		"aws ec2 describe-instances --brand-new-option x":                            false,
		"aws logs describe-subscription-filters --log-group-name g":                  false,
	} {
		argv := words(line)
		if got := c.AutoReadFor(engine, argv, Request{AwsProfile: "test-ro"}); got.IsRefused() == cleared {
			t.Errorf("%s on an allow-tier profile: cleared=%v, want %v (%s)", line, !got.IsRefused(), cleared, got.Refused)
		}
		for name, req := range map[string]Request{
			"an ask-tier profile":  {AwsProfile: "test-rw"},
			"an unlisted profile":  {AwsProfile: "nope"},
			"AWS keys from op":     {Credentials: AWSCredentialNames},
			"a profile and a cred": {AwsProfile: "test-ro", Credentials: []string{"GH_TOKEN"}},
		} {
			if got := c.AutoReadFor(engine, argv, req); !got.IsRefused() {
				t.Errorf("%s with %s must ask: %+v", line, name, got)
			}
		}
	}
}
