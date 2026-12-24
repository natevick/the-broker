package daemon

import (
	"broker/internal/approval"
	"broker/internal/grants"
	"broker/internal/jscompat"
	"broker/internal/policy"
	"broker/internal/session"
)

type approvalReq struct {
	approval.Request
	hasReason bool
	order     []string
}

var (
	orderExec  = []string{"requestId", "action", "argv", "reason", "credentials", "grantable", "context", "profile", "cwd", "details", "aws", "gcp"}
	orderRoot  = []string{"requestId", "action", "reason", "root"}
	orderText  = []string{"requestId", "action", "reason", "context", "details"}
	orderLogin = []string{"requestId", "action", "reason", "details"}
)

func (r approvalReq) frame(expiresAt, timeoutMs *float64) *jscompat.Object {
	o := jscompat.NewObject()
	o.Set("type", "add")
	for _, key := range r.order {
		switch key {
		case "requestId":
			o.Set(key, int64(r.RequestID))
		case "action":
			o.Set(key, r.Action)
		case "argv":
			if r.Argv != nil {
				o.Set(key, r.Argv)
			}
		case "reason":
			if r.hasReason {
				o.Set(key, r.Reason)
			}
		case "credentials":
			if r.Credentials != nil {
				o.Set(key, r.Credentials)
			}
		case "grantable":
			if r.Grantable {
				o.Set(key, true)
			}
		case "context":
			if r.Context != "" {
				o.Set(key, r.Context)
			}
		case "profile":
			if r.Profile != "" {
				o.Set(key, r.Profile)
			}
		case "cwd":
			if r.Cwd != "" {
				o.Set(key, r.Cwd)
			}
		case "details":
			if r.Details != "" {
				o.Set(key, r.Details)
			}
		case "aws":
			if r.AWS != nil {
				o.Set(key, object("profile", r.AWS.Profile, "accountId", r.AWS.AccountID, "roleName", r.AWS.RoleName, "stsMinted", false))
			}
		case "gcp":
			if r.GCP != nil {
				o.Set(key, object("profile", r.GCP.Profile, "serviceAccount", r.GCP.ServiceAccount, "project", r.GCP.Project, "tokenMinted", false))
			}
		case "root":
			if r.Root {
				o.Set(key, true)
			}
		}
	}
	if r.AllowAlwaysNote != "" {
		o.Set("allowAlwaysNote", r.AllowAlwaysNote)
	}
	if r.AllowAlwaysRule != "" {
		o.Set("allowAlwaysRule", r.AllowAlwaysRule)
	}
	if wire := session.WireLabel(r.Session); wire != nil {
		o.Set("session", wire)
	}
	if expiresAt != nil {
		o.Set("expiresAt", *expiresAt)
	}
	if timeoutMs != nil {
		o.Set("timeoutMs", *timeoutMs)
	}
	return o
}

func grantSource(req approvalReq) *grants.Source {
	from := &grants.Source{
		Action:  req.Action,
		Argv:    req.Argv,
		Creds:   req.Credentials,
		Session: grantSession(req.Session),
	}
	if from.Argv == nil {
		from.Argv = policy.CommandArgv(policy.Line(req.Action))
	}
	if from.Creds == nil {
		from.Creds = []string{}
	}
	if req.Profile != "" {
		from.Profile = &req.Profile
	}
	if req.AWS != nil {
		profile, account, role := req.AWS.Profile, req.AWS.AccountID, req.AWS.RoleName
		from.AwsProfile, from.AwsAccountID, from.AwsRoleName = &profile, &account, &role
	}
	if req.GCP != nil {
		profile, serviceAccount, project := req.GCP.Profile, req.GCP.ServiceAccount, req.GCP.Project
		from.GcpProfile, from.GcpServiceAccount, from.GcpProject = &profile, &serviceAccount, &project
	}
	return from
}

func grantSession(label *session.Label) *grants.RequestSession {
	if label == nil {
		return nil
	}
	status := "unverified"
	if label.Status == session.Verified || label.Status == session.Mismatch {
		status = string(label.Status)
	}
	out := &grants.RequestSession{Status: status, ShortID: label.ID}
	if id := label.Identity; id != nil && id.Pid > 1 && id.Starttime >= 0 {
		out.Identity = grantIdentity(id)
	}
	return out
}

func grantIdentity(id *session.Identity) *grants.Identity {
	out := &grants.Identity{Pid: float64(id.Pid), Starttime: float64(id.Starttime)}
	if id.BootID != "" {
		boot := id.BootID
		out.BootID = &boot
	}
	return out
}

func grantMatch(m session.Match) *grants.SessionMatch {
	out := &grants.SessionMatch{Status: string(m.Status)}
	if m.Identity != nil {
		out.Identity = grantIdentity(m.Identity)
	}
	return out
}
