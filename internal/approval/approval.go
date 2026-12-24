package approval

import (
	"broker/internal/policy"
	"broker/internal/session"
)

type AWSIdentity struct {
	Profile   string
	AccountID string
	RoleName  string
}

type GCPIdentity struct {
	Profile        string
	ServiceAccount string
	Project        string
}

type Request struct {
	RequestID       int
	Action          string
	Reason          string
	Details         string
	Credentials     []string
	Context         string
	Profile         string
	Cwd             string
	Argv            []string
	AWS             *AWSIdentity
	GCP             *GCPIdentity
	Root            bool
	Grantable       bool
	AllowAlwaysNote string
	AllowAlwaysRule string
	Session         *session.Label
}

type Decision string

const (
	Approved    Decision = "approved"
	Denied      Decision = "denied"
	AllowAlways Decision = "allow_always"
	Timeout     Decision = "timeout"
)

type Result struct {
	Decision  Decision
	Installed bool
	Detail    string
}

type AllowAlwaysCommit func(argv []string) policy.Commit

func AllowAlwaysRefusedMessage(detail string) string {
	return "APPROVED once \u2014 Allow Always refused: " + detail
}

func OffersAllowAlways(req Request) bool {
	return !req.Root && len(req.Credentials) == 0 && req.AWS == nil && req.GCP == nil
}

func AnnotateAllowAlways(req Request, preview AllowAlwaysCommit) Request {
	if req.AllowAlwaysNote != "" || req.AllowAlwaysRule != "" {
		return req
	}
	if req.Root {
		req.AllowAlwaysNote = "a root command is not allowlisted"
		return req
	}
	if len(req.Credentials) > 0 || req.AWS != nil || req.GCP != nil {
		req.AllowAlwaysNote = "Allow Always isn't available for a credentialed command; approve once or create a grant"
		return req
	}
	if len(req.Argv) == 0 {
		req.AllowAlwaysNote = "Allow Always isn't available for this command; approve once or create a grant"
		return req
	}
	result := preview(req.Argv)
	if result.Installed {
		req.AllowAlwaysRule = result.Detail
		return req
	}
	req.AllowAlwaysNote = result.Detail
	return req
}

func DecisionFor(decision string, root bool) (Decision, bool) {
	switch decision {
	case "approve":
		return Approved, true
	case "deny":
		return Denied, true
	case "always":
		if root {
			return Denied, true
		}
		return AllowAlways, true
	}
	return "", false
}
