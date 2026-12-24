package aws

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"broker/internal/config"
	"broker/internal/jscompat"
	"broker/internal/readclass"
)

type modelOp struct {
	service   string
	op        string
	missing   bool
	streaming bool
	outfile   bool
	custom    bool
	sensitive []string
	params    []string
}

func modelsRoot(t *testing.T) string {
	t.Helper()
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		bin := filepath.Join(dir, "aws")
		if _, err := os.Stat(bin); err != nil {
			continue
		}
		real, err := filepath.EvalSymlinks(bin)
		if err != nil {
			continue
		}
		root := filepath.Join(filepath.Dir(real), "awscli")
		if exists(filepath.Join(root, "botocore", "data")) && exists(filepath.Join(root, "data", "ac.index")) {
			return root
		}
	}
	t.Fatal("aws-cli is not installed or its botocore models and command index were not found next to the aws binary; the allowlist ratchet cannot run")
	return ""
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func truthyField(o *jscompat.Object, key string) bool {
	v, _ := o.Get(key)
	b, _ := v.(bool)
	return b
}

func parseModelRows(t *testing.T, text string) []modelOp {
	t.Helper()
	var rows []modelOp
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		parsed, err := jscompat.Parse(line)
		if err != nil {
			t.Fatal(err)
		}
		o := parsed.(*jscompat.Object)
		row := modelOp{
			missing:   truthyField(o, "missing"),
			streaming: truthyField(o, "streaming"),
			outfile:   truthyField(o, "outfile"),
			custom:    truthyField(o, "custom"),
		}
		row.service, _ = field(o, "service").(string)
		row.op, _ = field(o, "op").(string)
		if list, ok := field(o, "sensitive").([]any); ok {
			for _, item := range list {
				row.sensitive = append(row.sensitive, item.(string))
			}
		}
		if list, ok := field(o, "params").([]any); ok {
			for _, item := range list {
				row.params = append(row.params, item.(string))
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func modelRows(t *testing.T) (string, []modelOp) {
	t.Helper()
	root := modelsRoot(t)
	helper, err := filepath.Abs("../../test/helpers/aws_models.py")
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-I", helper, root}
	for _, v := range readclass.AWSAutoReadVerbs() {
		args = append(args, v.Service)
	}
	out, err := exec.Command("python3", args...).Output()
	if err != nil {
		t.Fatalf("the model helper failed: %v", err)
	}
	return root, parseModelRows(t, string(out))
}

const (
	identity = "contact or identity data about the account's own people, accounts or hosts; not a credential"
	label    = "a free-text label the account owner wrote; not a credential"
	keyID    = "an identifier of a KMS key or access key; the secret half is never returned"
)

var reviewedMembers = map[string]string{
	"ecr downloadUrl": "a presigned URL for one layer blob: the same bytes the image pull reads, and no broader credential (image pulls are reads, the operator 2026-10-23)",
	"rds MasterUserPassword(sensitive)": "PendingModifiedValues.MasterUserPassword is documented as the pending change. The aws-cli example for create-db-instance " +
		"(examples/rds/create-db-instance.rst, a create response, not a describe) shows it masked as \"****\". No describe example was found, and this is not proof " +
		"describe masks it. The command ran without asking before the reads were listed one by one, so keeping it adds no exposure",
	"rds MasterUserSecret":                            "SecretArn, SecretStatus and KmsKeyId: metadata about the managed secret, not its value",
	"guardduty AccessKeyDetails":                      "AccessKeyId, PrincipalId, UserName and UserType of the key a finding is about; no secret key",
	"guardduty AccessKey":                             "PrincipalId, UserName and UserType",
	"guardduty Email(sensitive)":                      identity,
	"guardduty IpAddressV4(sensitive)":                "the address a finding is about",
	"guardduty IpAddressV6(sensitive)":                "the address a finding is about",
	"guardduty PrivateIpAddress(sensitive)":           "the address a finding is about",
	"iam AccessKeyLastUsed":                           "a date, region and service",
	"iam AccessKeyMetadata":                           "access key id, status and creation date; IAM returns the secret key only at creation",
	"iam PasswordLastUsed":                            "a date",
	"iam Url":                                         "the issuer URL of an OIDC provider, public by definition",
	"iam PrivateKeyList":                              "SAMLPrivateKey is KeyId and Timestamp only",
	"secretsmanager ExternalSecretRotationMetadata":   "rotation settings; the value is only in get-secret-value",
	"secretsmanager SecretList":                       "the list of secret metadata entries; the value is only in get-secret-value",
	"secretsmanager SecretVersionsToStages":           "version ids mapped to stage labels",
	"cloudfront AccessControlAllowCredentials":        "a CORS boolean",
	"bedrock url":                                     "the legal-terms link of a foundation-model offer; offerToken in the same output is an offer identifier",
	"bedrock description(sensitive)":                  label,
	"bedrock name(sensitive)":                         label,
	"ec2 SelfServicePortalUrl":                        "the public address of the client VPN self-service portal",
	"ecr url":                                         "Recommendation.url, the link to CVE remediation advice",
	"ecs secretOptions":                               "LogConfiguration secretOptions are name and valueFrom, where valueFrom is the ARN of the secret, not its value",
	"wafv2 PasswordField":                             "the name of the request field that holds a customer's password, not a value",
	"ssm Description(sensitive)":                      label,
	"ssm OwnerInformation(sensitive)":                 label,
	"ssm IPAddress(sensitive)":                        identity,
	"ssm IpAddress(sensitive)":                        identity,
	"kms AccessKeyId(sensitive)":                      keyID,
	"s3api KeyId(sensitive)":                          keyID,
	"s3api KMSMasterKeyID(sensitive)":                 keyID,
	"organizations Email(sensitive)":                  identity,
	"organizations MasterAccountEmail(sensitive)":     identity,
	"organizations ManagementAccountEmail(sensitive)": identity,
	"organizations Name(sensitive)":                   identity,
	"organizations AccountName(sensitive)":            identity,
	"organizations Id(sensitive)":                     "the id of a handshake party: an account id or an email address",
	"organizations Value(sensitive)":                  "the value of a handshake party: an account id or an email address",
}

func (r modelOp) unreviewed() []string {
	var out []string
	for _, hit := range r.sensitive {
		if _, ok := reviewedMembers[r.service+" "+hit]; !ok {
			out = append(out, hit)
		}
	}
	return out
}

func (r modelOp) flagged() bool {
	return r.streaming || r.outfile || r.custom || len(r.unreviewed()) > 0
}

func (r modelOp) leakNote() string {
	note := r.op
	if r.streaming {
		note += " [streaming]"
	}
	if r.outfile {
		note += " [outfile]"
	}
	if r.custom {
		note += " [not in the model]"
	}
	if u := r.unreviewed(); len(u) > 0 {
		note += " [" + strings.Join(u, ",") + "]"
	}
	return note
}

func TestAllowlistRatchet(t *testing.T) {
	root, rows := modelRows(t)
	verbs := readclass.AWSAutoReadVerbs()
	c := &checks{t: t}

	var missing []string
	for _, r := range rows {
		if r.missing {
			missing = append(missing, r.service)
		}
	}
	c.ok("every allowlisted service has a model in the installed aws-cli", len(missing) == 0, strings.Join(missing, ","))

	classifier := readclass.New(config.Site{FlyApps: []string{}})
	request := readclass.Request{Credentials: []string{}, AwsProfile: "ratchet", PolicyTrustsBare: true}
	cleared := func(service, op string) bool {
		return classifier.ReadOnlyReason([]string{"aws", service, op, "--region", "us-east-1"}, request).Prefix != ""
	}

	totalCleared, totalRefused := 0, 0
	for _, v := range verbs {
		var ops, eligible, clearedOps, refusedOps, leaks []modelOp
		for _, r := range rows {
			if r.service == v.Service && r.op != "" {
				ops = append(ops, r)
			}
		}
		for _, r := range ops {
			for _, verb := range v.Verbs {
				if r.op == verb || strings.HasPrefix(r.op, verb+"-") {
					eligible = append(eligible, r)
					break
				}
			}
		}
		for _, r := range eligible {
			if cleared(v.Service, r.op) {
				clearedOps = append(clearedOps, r)
			} else {
				refusedOps = append(refusedOps, r)
			}
		}
		for _, r := range ops {
			if r.flagged() && cleared(v.Service, r.op) {
				leaks = append(leaks, r)
			}
		}
		totalCleared += len(clearedOps)
		totalRefused += len(refusedOps)
		notes := make([]string, len(leaks))
		for i, r := range leaks {
			notes[i] = r.leakNote()
		}
		c.ok(v.Service+": no cleared op streams a blob to an outfile or returns a credential-like member", len(leaks) == 0 && len(clearedOps) > 0, strings.Join(notes, " "))
	}

	hitAndCleared := func(key string) bool {
		service, member, _ := strings.Cut(key, " ")
		for _, r := range rows {
			if r.service != service || !cleared(service, r.op) {
				continue
			}
			for _, hit := range r.sensitive {
				if hit == member {
					return true
				}
			}
		}
		return false
	}
	var stale []string
	for key := range reviewedMembers {
		if !hitAndCleared(key) {
			stale = append(stale, key)
		}
	}
	sort.Strings(stale)
	c.ok("every reviewed member is still hit by a cleared op, so none is stale", len(stale) == 0, strings.Join(stale, ", "))
	t.Logf("models: %s; total: %d cleared, %d refused across %d services", root, totalCleared, totalRefused, len(verbs))
	c.done(2 + len(verbs))
}
