package daemon

import (
	"fmt"
	"net/http"
	"strings"

	"broker/internal/approval"
	"broker/internal/audit"
	"broker/internal/aws"
	"broker/internal/gcp"
	"broker/internal/jscompat"
	"broker/internal/policy"
)

const (
	gcpSudoRefusal    = "gcpProfile and gcpLogin cannot be combined with sudo"
	maxShownName      = 64
	gcpLoginAction    = "gcp-login"
	gcpLoginDetails   = "Sends you a Google sign-in link. Paste the verification code back to finish."
	gcpLoginTimedOut  = "Approval timed out — the operator did not approve. Do NOT retry; tell the operator the gcloud login was not refreshed."
	gcpLoginNoChannel = "broker-web is not connected, so the sign-in link could not reach you. NOT started."
)

func gcpIdentity(p *policy.GcpProfile) *approval.GCPIdentity {
	if p == nil {
		return nil
	}
	return &approval.GCPIdentity{Profile: p.Name, ServiceAccount: p.ServiceAccount, Project: p.Project}
}

func (s *Server) gcpProfiles(w http.ResponseWriter) {
	profiles := []any{}
	for _, p := range s.policy.GcpProfiles() {
		profiles = append(profiles, object("name", p.Name, "serviceAccount", p.ServiceAccount, "project", p.Project, "policy", string(p.Tier)))
	}
	sendJSON(w, http.StatusOK, object("profiles", profiles))
}

func (s *Server) gcpProfileNames() string {
	names := []string{}
	for _, p := range s.policy.GcpProfiles() {
		names = append(names, p.Name)
	}
	if len(names) == 0 {
		return "(none configured)"
	}
	return strings.Join(names, ", ")
}

func (s *Server) resolveGcpProfile(c *call, req request, id int64, fullCommand, mode string, awsProfile *aws.Profile, wantsCreds bool, opProfile any) (*policy.GcpProfile, *reply) {
	value, _ := req.get("gcpProfile")
	if !truthy(value) {
		return nil, nil
	}
	refuse := func(status int, why, message string) *reply {
		entry := s.head(id, fullCommand, req.reason(), opProfile, "deny", why, mode)
		entry.Set("gcpProfile", value)
		c.log(entry)
		r := errReply(status, message, id)
		return &r
	}
	if awsProfile != nil {
		return nil, refuse(400, "gcpProfile combined with awsProfile", "gcpProfile cannot be combined with awsProfile")
	}
	if wantsCreds {
		return nil, refuse(400, "gcpProfile combined with credentials", "gcpProfile cannot be combined with credentials")
	}
	name, isText := value.(string)
	if !isText {
		name = jscompat.ToString(value)
	}
	if isText {
		if found, ok := s.policy.ResolveGcpProfile(name); ok {
			return &found, nil
		}
	}
	shown := jscompat.Slice(name, 0, maxShownName)
	return nil, refuse(400, "Unknown GCP profile '"+shown+"'", "Unknown GCP profile '"+shown+"'. Available: "+s.gcpProfileNames())
}

func (s *Server) handOffGcp(c *call, id int64, p *policy.GcpProfile, line func(decision, why string) *audit.Entry) (*gcp.Handoff, *reply) {
	profile := gcp.Profile{Name: p.Name, ServiceAccount: p.ServiceAccount, Project: p.Project}
	failed := func(status int, why, message string, err error) (*gcp.Handoff, *reply) {
		c.log(line("deny", why+": "+err.Error()))
		r := detailReply(status, message, err.Error(), id)
		return nil, &r
	}
	token, err := s.gcp.Mint(profile)
	if err != nil {
		return failed(502, "GCP mint failed", "GCP token mint failed for '"+p.Name+"'. Command NOT executed.", err)
	}
	handoff, err := s.gcp.Prepare(profile, token)
	if err != nil {
		return failed(502, "GCP handoff failed", "GCP token handoff failed for '"+p.Name+"'. Command NOT executed.", err)
	}
	if c.mode() == "lockdown" {
		handoff.Remove()
		c.log(line("lockdown", "Proxy entered lockdown while the GCP token was prepared"))
		r := errReply(403, "Proxy entered lockdown while the GCP token was prepared. NOT executed.", id)
		return nil, &r
	}
	return handoff, nil
}

func (s *Server) sweepGcp() {
	if !s.policy.DeclaresGcpProfiles() {
		return
	}
	removed, err := s.gcp.Sweep()
	switch {
	case err != nil:
		fmt.Fprintln(s.Err, "[gcp] the startup sweep of leftover token directories did not run:", err)
	case removed > 0:
		fmt.Fprintf(s.Out, "[gcp] startup — removed %d leftover token director(ies)\n", removed)
	}
}

func (s *Server) handleGcpLogin(c *call, req request, id int64, mode string) (reply, error) {
	resolved := c.sess
	log := func(decision, why string, exitCode *int, startedAt float64) {
		entry := audit.NewEntry().Set("timestamp", isoNow()).Set("requestId", id).Set("action", gcpLoginAction).Set("reason", req.reason()).
			Set("decision", decision).Set("decisionReason", gcpLoginAction+" "+why).Set("mode", mode)
		if exitCode != nil {
			if startedAt < 0 {
				entry.Set("result", object("exitCode", float64(*exitCode)))
			} else {
				entry.Set("result", audit.CommandResult(float64(*exitCode), nil, nil, startedAt, performanceNow()))
			}
		}
		c.log(entry)
	}

	if mode == "lockdown" {
		log("lockdown", "failed: lockdown", nil, -1)
		return errReply(403, "Proxy is in lockdown mode", id), nil
	}
	if s.pane.signInListeners() == 0 {
		log("deny", "failed: no broker-web connected to show the sign-in link", nil, -1)
		return errReply(503, gcpLoginNoChannel, id), nil
	}
	if s.gcp.LoginActive() {
		log("deny", "failed: a login is already in progress", nil, -1)
		return errReply(409, "A gcloud login is already in progress. NOT started.", id), nil
	}

	log("ask", "requested", nil, -1)
	if mode != "bypass" {
		areq := approvalReq{
			Request: approval.Request{
				RequestID: int(id), Action: "Log in the operator's gcloud account?",
				Details: gcpLoginDetails, Session: &resolved.Label,
			},
			hasReason: req.has("reason"), order: orderLogin,
		}
		areq.Reason, _ = req.text("reason")
		result := s.requestApproval(areq, s.cfg.ApprovalTimeoutMs)
		if result.Decision != approval.Approved && result.Decision != approval.AllowAlways {
			if result.Decision == approval.Timeout {
				log("timeout", "failed: no response within timeout", nil, -1)
				return errReply(403, gcpLoginTimedOut, id), nil
			}
			log("denied", "failed: denied by the operator", nil, -1)
			return errReply(403, deniedByNate, id), nil
		}
		if c.mode() == "lockdown" {
			mode = "lockdown"
			log("lockdown", "failed: lockdown", nil, -1)
			return errReply(403, lockdownWhileWaiting+". NOT started.", id), nil
		}
	}
	if mode == "bypass" {
		log("allow", "approved: bypass mode", nil, -1)
	} else {
		log("allow", "approved", nil, -1)
	}

	started := performanceNow()
	codeID := fmt.Sprintf("gl%d", id)
	outcome := s.gcp.Login(func(url string) error {
		if s.pane.signInListeners() == 0 {
			return fmt.Errorf("broker-web is not connected")
		}
		s.stores.DeviceCodes.AddLogin(codeID, "gcp", url)
		return nil
	})
	s.stores.DeviceCodes.Remove(codeID)
	final := "failed"
	if outcome.OK {
		final = "refreshed"
	}
	log("allow", final, &outcome.ExitCode, started)
	status, exitCode := 422, 1.0
	if outcome.OK {
		status, exitCode = 200, 0.0
	}
	body := object("requestId", id, "refreshed", outcome.OK, "exitCode", exitCode, "stdout", outcome.Message+"\n")
	return reply{status, body}, nil
}
