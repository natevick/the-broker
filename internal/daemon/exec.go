package daemon

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"broker/internal/approval"
	"broker/internal/audit"
	"broker/internal/aws"
	"broker/internal/config"
	"broker/internal/execdecision"
	"broker/internal/gcp"
	"broker/internal/grants"
	"broker/internal/hostexec"
	"broker/internal/jscompat"
	"broker/internal/op"
	"broker/internal/policy"
	"broker/internal/queue"
	"broker/internal/readclass"
	"broker/internal/session"
	"broker/internal/sudo"
	"broker/internal/writeguard"
)

type execResult = hostexec.Result

const (
	callerCwdRefused = "Refused: brokered commands no longer accept a cwd. Every command runs in the broker's empty pinned directory. Pass the target directory as an absolute-path argument instead, e.g. `fly deploy /abs/dir`, `terraform -chdir=/abs/dir plan`, `git -C /abs/dir status`, `rwx ... --output /abs/path`."
	credentialNames  = "credential names must match /^[A-Za-z_][A-Za-z0-9_]*$/"
	deniedByNate     = "Denied by the operator. Do NOT retry or work around it."
	approvalTimedOut = "Approval timed out — the operator did not approve. Do NOT retry; tell the operator it wasn't approved."
	timeoutReason    = "No response within timeout"

	lockdownWhileWaiting = "Proxy entered lockdown while this waited for approval"
	controlCharsInPath   = "control characters are not allowed in a write path"

	maxTimerMs = 2147483647
)

var (
	sharedRepoRE = mustCompile(`\/srv\/agent\/([\w.-]+)\/([\w.-]+)`)
	homeRepoRE   = mustCompile(`\/home\/\w+\/([\w.-]+)`)
)

type call struct {
	s       *Server
	logCtx  context.Context
	sess    session.Resolved
	resolve func(req request) session.Resolved
}

func (c *call) useFull(req request) session.Resolved {
	if c.resolve != nil {
		c.sess = c.resolve(req)
	}
	return c.sess
}

func (c *call) log(entry *audit.Entry) { c.s.stores.Audit.Log(c.logCtx, entry) }

func (c *call) mode() string { return string(c.s.modes.Current()) }

func (s *Server) head(id int64, action string, reason, profile any, decision, why, mode string) *audit.Entry {
	return audit.Head(isoNow(), id, action, reason, profile, decision, why, mode)
}

func deriveContext(haystack string) string {
	if m := sharedRepoRE.Exec(haystack); m != nil && m.Groups[1] != nil && m.Groups[2] != nil {
		return *m.Groups[1] + "/" + *m.Groups[2]
	}
	if m := homeRepoRE.Exec(haystack); m != nil && m.Groups[1] != nil {
		return *m.Groups[1]
	}
	return ""
}

func approvalAuditReason(result approval.Result) (string, bool) {
	switch result.Decision {
	case approval.Approved:
		return "Approved by the operator", true
	case approval.AllowAlways:
		if result.Installed {
			return "Approved by the operator + allowlisted " + result.Detail, true
		}
		return approval.AllowAlwaysRefusedMessage(result.Detail), true
	}
	return "", false
}

func (s *Server) requestApproval(req approvalReq, timeoutMs float64) approval.Result {
	req.Request = approval.AnnotateAllowAlways(req.Request, func(argv []string) policy.Commit {
		return policy.CommitAllowAlways(argv, s.policy.PreviewAllowRule)
	})
	if !s.pane.connected() {
		return approval.Result{Decision: approval.Denied}
	}
	answer := s.pane.requestApproval(req, timeoutMs)
	wait := time.Duration(1) * time.Millisecond
	if timeoutMs >= 1 && timeoutMs <= maxTimerMs {
		wait = time.Duration(timeoutMs * float64(time.Millisecond))
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var result approval.Result
	by := "terminal"
	select {
	case result = <-answer:
	case <-timer.C:
		result, by = approval.Result{Decision: approval.Timeout}, "timeout"
	}
	s.pane.cancel(int64(req.RequestID), by)
	return result
}

func (s *Server) intakeAction(req request) string {
	parts := []string{}
	if command, ok := req.text("command"); ok {
		parts = append(parts, command)
	}
	if args, ok := req.get("args"); ok {
		if list, isList := args.([]any); isList {
			for _, a := range list {
				if text, isString := a.(string); isString {
					parts = append(parts, text)
				}
			}
		}
	}
	return strings.Join(parts, " ")
}

func requestAudit(awsProfile *aws.Profile, gcpProfile *policy.GcpProfile, credentials []string, grantID string, argv []string) *audit.Entry {
	entry := audit.NewEntry()
	if awsProfile != nil {
		entry.Set("awsProfile", awsProfile.Name).Set("awsAccountId", awsProfile.AccountID).Set("awsRoleName", awsProfile.RoleName)
	}
	if gcpProfile != nil {
		entry.Set("gcpProfile", gcpProfile.Name).Set("gcpServiceAccount", gcpProfile.ServiceAccount).Set("gcpProject", gcpProfile.Project)
	}
	if len(credentials) > 0 {
		entry.Set("credentials", credentials)
	}
	if grantID != "" {
		entry.Set("grantId", grantID)
	}
	return entry.Spread(audit.ArgvAudit(argv))
}

func optionalName(profile *op.Profile) any {
	if profile == nil {
		return audit.Unset
	}
	return profile.Name
}

func (s *Server) handleExec(c *call, req request, nullBody bool) (reply, error) {
	id, err := s.requestIDs.Next()
	if err != nil {
		return reply{}, err
	}
	mode := c.mode()
	if nullBody {
		return reply{}, errors.New("Cannot read properties of null (reading 'command')")
	}

	if message, bad := sudo.ExecIntakeError(req.o); bad {
		entry := s.head(id, s.intakeAction(req), req.reason(), audit.Unset, "deny", message, mode)
		c.log(entry)
		return errReply(400, message, id), nil
	}

	if credentials, has := req.get("credentials"); has && !grants.ValidCredList(credentials) {
		action, _ := req.text("command")
		c.log(s.head(id, action, req.reason(), audit.Unset, "deny", "invalid credential name", mode))
		return errReply(400, credentialNames, id), nil
	}

	if req.has("sudo") && (req.truthy("gcpProfile") || req.truthy("gcpLogin")) {
		c.log(s.head(id, s.intakeAction(req), req.reason(), audit.Unset, "deny", gcpSudoRefusal, mode))
		return errReply(400, gcpSudoRefusal, id), nil
	}

	if req.has("sudo") {
		c.useFull(req)
		return s.handleSudo(c, req, id, mode)
	}

	if req.has("cwd") {
		entry := s.head(id, "", req.reason(), audit.Unset, "deny", "caller cwd refused", mode)
		if command, has := req.get("command"); has && command != nil {
			entry.Set("action", command)
		}
		c.log(entry)
		return errReply(400, callerCwdRefused, id), nil
	}

	if req.truthy("writeFile") {
		c.useFull(req)
		return s.handleWrite(c, req, id, mode)
	}
	if req.truthy("policyWrite") {
		c.useFull(req)
		return s.handlePolicyWrite(c, req, id, mode)
	}
	if req.truthy("awsLogin") {
		c.useFull(req)
		return s.handleAwsLogin(c, req, id, mode)
	}
	if req.truthy("gcpLogin") {
		c.useFull(req)
		return s.handleGcpLogin(c, req, id, mode)
	}

	command, isString := req.text("command")
	if !truthy(req.value("command")) || !isString {
		return errReply(400, "Missing 'command'", id), nil
	}
	argsValue, hasArgs := req.get("args")
	args, err := spreadArgs(argsValue, hasArgs)
	if err != nil {
		return reply{}, err
	}
	argv := append([]string{command}, args...)
	fullCommand := joinArgv(argv)
	if message, bad := sudo.ExecControlCharError(argv); bad {
		c.log(s.head(id, fullCommand, req.reason(), audit.Unset, "deny", message, mode))
		return errReply(400, message, id), nil
	}
	credentialsValue, _ := req.get("credentials")
	credentials := stringList(credentialsValue)
	wantsCreds := len(credentials) > 0

	var profile *op.Profile
	if wantsCreds {
		profileValue, _ := req.get("profile")
		if !truthy(profileValue) {
			names := s.ops.ListProfiles()
			return errReply(400, "Missing 'profile' (required when credentials are requested). Available: "+profileList(names), id), nil
		}
		profileName, isText := profileValue.(string)
		if !isText {
			return reply{}, errors.New("profile.toLowerCase is not a function")
		}
		found, ok := s.ops.GetProfile(profileName)
		if !ok {
			available := strings.Join(s.ops.ListProfiles(), ", ")
			if available == "" {
				available = "(none)"
			}
			return errReply(400, "Unknown profile '"+profileName+"'. Available: "+available, id), nil
		}
		profile = &found
	}

	var awsProfile *aws.Profile
	if awsValue, _ := req.get("awsProfile"); truthy(awsValue) {
		name, isText := awsValue.(string)
		if isText {
			awsProfile = s.aws.ResolveProfile(name)
		} else {
			name = jscompat.ToString(awsValue)
		}
		if awsProfile == nil {
			names := []string{}
			for _, p := range s.aws.ListProfiles() {
				names = append(names, p.Name)
			}
			available := strings.Join(names, ", ")
			if available == "" {
				available = "(none configured)"
			}
			entry := s.head(id, fullCommand, req.reason(), optionalName(profile), "deny", "Unknown AWS profile '"+name+"'", mode)
			entry.Set("awsProfile", awsValue)
			c.log(entry)
			return errReply(400, "Unknown AWS profile '"+name+"'. Available: "+available, id), nil
		}
	}
	gcpProfile, refusal := s.resolveGcpProfile(c, req, id, fullCommand, mode, awsProfile, wantsCreds, optionalName(profile))
	if refusal != nil {
		return *refusal, nil
	}
	audited := requestAudit(awsProfile, gcpProfile, credentials, "", argv)

	requested := append([]string{}, credentials...)
	if awsProfile != nil {
		requested = append(requested, aws.CredentialNames...)
	}
	if gcpProfile != nil {
		requested = append(requested, gcp.CredentialNames...)
	}
	credReq := policy.CredentialRequest{Credentials: requested}
	if profile != nil {
		credReq.Profile, credReq.HasProfile = profile.Name, true
	}
	command0 := policy.Argv(argv)
	fileCommand := s.policy.FileAction(command0, credReq)
	credentialsNeedApproval := fileCommand == policy.Ask && len(requested) > 0 && s.policy.Evaluate(command0, policy.CredentialRequest{}) == policy.Allow
	credentialsNote := ""
	if credentialsNeedApproval {
		credentialsNote = "Policy allows this command, but not with these credentials/profile"
	}
	cloudAction := policy.Allow
	if awsProfile != nil {
		cloudAction = s.policy.EvaluateAwsProfile(awsProfile.Name)
	}
	if gcpProfile != nil {
		cloudAction = s.policy.EvaluateGcpProfile(gcpProfile.Name)
	}
	bypass := mode == "bypass"
	earlyDeny := fileCommand == policy.Deny || cloudAction == policy.Deny
	gate := execdecision.GateOpen
	boundaryHit := ""
	if !earlyDeny && mode == "lockdown" {
		gate = execdecision.GateLockdown
	} else if !earlyDeny {
		if hit, touched := writeguard.CommandTouchesBoundary(argv, s.cfg.PinnedCwd, config.Dirname(s.cfg.PolicyPath)); touched {
			gate, boundaryHit = execdecision.GateBoundary, hit
		}
	}
	autonomous := req.truthy("autonomous")
	consult := execdecision.ConsultsGrant(execdecision.Input{
		FileAction: fileCommand, AwsAction: cloudAction, Gate: gate, Bypass: bypass, CredentialsNeedApproval: credentialsNeedApproval,
	})
	var grant *jscompat.Object
	if consult {
		resolved := c.useFull(req)
		ctx := grants.Context{Creds: append([]string{}, credentials...)}
		if profile != nil {
			ctx.Profile = &profile.Name
		}
		if awsProfile != nil {
			ctx.AwsProfile, ctx.AwsAccountID, ctx.AwsRoleName = &awsProfile.Name, &awsProfile.AccountID, &awsProfile.RoleName
		}
		if gcpProfile != nil {
			ctx.GcpProfile, ctx.GcpServiceAccount, ctx.GcpProject = &gcpProfile.Name, &gcpProfile.ServiceAccount, &gcpProfile.Project
		}
		grant = s.stores.Grants.Find(argv, ctx, autonomous, grantMatch(resolved.Match))
	}
	readReq := readclass.Request{Credentials: credentials}
	if profile != nil {
		readReq.Profile = &profile.Name
	}
	if awsProfile != nil {
		readReq.AwsProfile = awsProfile.Name
	}
	readClass := s.classifier.AutoReadFor(s.policy, argv, readReq)
	decision := execdecision.Decide(execdecision.Input{
		FileAction:              fileCommand,
		AwsAction:               cloudAction,
		Gate:                    gate,
		GrantMatch:              grant != nil,
		RuntimeAction:           s.policy.Evaluate(command0, credReq),
		Autonomous:              autonomous,
		Bypass:                  bypass,
		CredentialsNeedApproval: credentialsNeedApproval,
		HasApprovalChannel:      s.pane.connected(),
		AutoRead:                !readClass.IsRefused() && gcpProfile == nil,
	})

	profileName := optionalName(profile)
	logDeny := func(decisionName, why string) {
		c.log(s.head(id, fullCommand, req.reason(), profileName, decisionName, why, mode).Spread(audited))
	}

	if decision.Outcome == execdecision.OutcomeDeny && (decision.Via == "file" || decision.Via == "aws") {
		why, awsNote := "Denied by policy rule", ""
		if decision.Via == "aws" && awsProfile != nil {
			why = "AWS profile '" + awsProfile.Name + "' is not permitted by policy"
			awsNote = " (AWS profile '" + awsProfile.Name + "')"
		}
		if decision.Via == "aws" && gcpProfile != nil {
			why = "GCP profile '" + gcpProfile.Name + "' is not permitted by policy"
			awsNote = " (GCP profile '" + gcpProfile.Name + "')"
		}
		logDeny("deny", why)
		message := ""
		if decision.Via == "file" {
			if m, ok := s.policy.DenyMessage(command0); ok {
				message = m
			}
		}
		suffix := ""
		if message != "" {
			suffix = ": " + message
		}
		return errReply(403, "Action denied by policy"+awsNote+suffix, id), nil
	}

	if decision.Outcome == execdecision.OutcomeLockdown {
		logDeny("lockdown", "Proxy in lockdown mode")
		return errReply(403, "Proxy is in lockdown mode", id), nil
	}

	if decision.Outcome == execdecision.OutcomeDeny && decision.Via == "boundary" {
		logDeny("deny", "boundary path referenced: "+boundaryHit)
		return errReply(403, "Refused: command references a boundary path ("+boundaryHit+"). Commands run as the broker user, so touching the broker's own dir or secret files (.env, .ssh, .config/op, .config/gh, …) is blocked to prevent credential exfiltration.", id), nil
	}

	params := execParams{argv: argv, credentials: credentials, reason: req.reason(), gcp: gcpProfile}

	if decision.Outcome == execdecision.OutcomeGrant {
		grantID, _ := grant.Get("id")
		text, _ := grantID.(string)
		return s.executeCommand(c, id, fullCommand, params, profile, mode, "Allowed by grant "+text, awsProfile, text, true, false)
	}

	if decision.Outcome == execdecision.OutcomeDeny {
		logDeny("deny", "Denied by policy rule")
		return errReply(403, "Action denied by policy", id), nil
	}

	if decision.Outcome == execdecision.OutcomeQueued {
		return s.queueCommand(c, req, id, fullCommand, command, profile, awsProfile, gcpProfile, mode, credentialsNote, audited)
	}
	if decision.Outcome == execdecision.OutcomeNoChannel {
		logDeny("deny", "ask: no approval channel configured")
		return errReply(403, "This action requires approval, but no approval channel is configured. NOT executed.", id), nil
	}
	if decision.Outcome == execdecision.OutcomeAsk {
		resolved := c.sess
		areq := approvalReq{
			Request: approval.Request{
				RequestID: int(id), Action: fullCommand, Argv: argv, Credentials: credentialsOrNil(credentialsValue, credentials),
				Grantable: true, Context: deriveContext(fullCommand), Profile: profileText(profile), Cwd: s.cfg.PinnedCwd,
				Details: credentialsNote, AWS: awsIdentity(awsProfile), GCP: gcpIdentity(gcpProfile), Session: &resolved.Label,
			},
			hasReason: req.has("reason"), order: orderExec,
		}
		areq.Reason, _ = req.text("reason")
		result := s.requestApproval(areq, s.cfg.ApprovalTimeoutMs)
		why, approved := approvalAuditReason(result)
		if approved && c.mode() == "lockdown" {
			c.log(s.head(id, fullCommand, req.reason(), profileName, "lockdown", lockdownWhileWaiting, "lockdown").Spread(audited))
			return errReply(403, lockdownWhileWaiting+". NOT executed.", id), nil
		}
		if approved {
			grantID, _ := s.pane.takeGrantID(id)
			return s.executeCommand(c, id, fullCommand, params, profile, mode, why, awsProfile, grantID, false, false)
		}
		answered, message, reasonText := "denied", deniedByNate, "Denied by the operator"
		if result.Decision == approval.Timeout {
			answered, message, reasonText = "timeout", approvalTimedOut, timeoutReason
		}
		logDeny(answered, reasonText)
		return errReply(403, message, id), nil
	}

	runReason := "Bypass mode active"
	switch {
	case decision.Via == "allow":
		runReason = "Allowed by policy rule"
	case decision.Via == "auto-read" && !readClass.IsRefused():
		runReason = "auto-approved read: " + readClass.Prefix
	}
	return s.executeCommand(c, id, fullCommand, params, profile, mode, runReason, awsProfile, "", false, decision.Via == "auto-read")
}

func credentialsOrNil(value any, credentials []string) []string {
	if value == nil {
		return nil
	}
	if _, isList := value.([]any); !isList {
		return nil
	}
	return append([]string{}, credentials...)
}

func profileText(profile *op.Profile) string {
	if profile == nil {
		return ""
	}
	return profile.Name
}

func awsIdentity(p *aws.Profile) *approval.AWSIdentity {
	if p == nil {
		return nil
	}
	return &approval.AWSIdentity{Profile: p.Name, AccountID: p.AccountID, RoleName: p.RoleName}
}

func (s *Server) queueCommand(c *call, req request, id int64, fullCommand, command string, profile *op.Profile, awsProfile *aws.Profile, gcpProfile *policy.GcpProfile, mode, credentialsNote string, audited *audit.Entry) (reply, error) {
	entry := queue.CommandEntry(id, command, req.value("args"), optionalName(profile), awsName(awsProfile), req.value("credentials"), s.cfg.PinnedCwd, fullCommand, req.reason(), isoNow())
	if gcpProfile != nil {
		entry.Set("gcpProfile", gcpProfile.Name)
	}
	added, err := s.stores.Queue.Add(entry)
	if err != nil {
		return reply{}, err
	}
	line := func(decision, why string) {
		c.log(s.head(id, fullCommand, req.reason(), optionalName(profile), decision, why, mode).Spread(audited))
	}
	switch added.Status {
	case "full":
		full := s.stores.Queue.FullText()
		line("deny", "approval queue full ("+full+")")
		return errReply(429, "The approval queue is full ("+full+"). NOT queued.", id), nil
	case "duplicate":
		existing, _ := added.Entry.Get("id")
		n, _ := existing.(float64)
		text := jscompat.FormatNumber(n)
		line("queue-duplicate", "already queued as #"+text)
		return reply{202, object("queued", true, "duplicate", true, "requestId", n, "message", "Already queued as #"+text+"; not queued again.")}, nil
	}
	why := "Autonomous posture — write queued for review"
	if credentialsNote != "" {
		why = credentialsNote
	}
	line("queued", why)
	return reply{202, object("queued", true, "requestId", id, "message", "Autonomous mode: this write was QUEUED for your review, not executed.")}, nil
}

func awsName(p *aws.Profile) any {
	if p == nil {
		return audit.Unset
	}
	return p.Name
}

type execParams struct {
	argv        []string
	credentials []string
	reason      any
	gcp         *policy.GcpProfile
}

func (s *Server) getCredentials(profile op.Profile, requested []string) (*jscompat.Object, error) {
	env, err := s.ops.ReadEnvironment(profile)
	if err != nil {
		return nil, err
	}
	out := jscompat.NewObject()
	missing := []string{}
	for _, k := range requested {
		if v, ok := env.Get(k); ok {
			out.Set(k, v)
		} else {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		key := missing[0]
		return nil, &op.Error{Key: &key, Message: "keys missing from profile '" + profile.Name + "' Environment: " + strings.Join(missing, ", ")}
	}
	return out, nil
}

func (s *Server) executeCommand(c *call, id int64, fullCommand string, p execParams, profile *op.Profile, mode, decisionReason string, awsProfile *aws.Profile, grantID string, countGrantUse, isolatedHome bool) (reply, error) {
	audited := requestAudit(awsProfile, p.gcp, p.credentials, grantID, p.argv)
	line := func(decision, why string) *audit.Entry {
		return s.head(id, fullCommand, p.reason, optionalName(profile), decision, why, mode).Spread(audited)
	}
	refs := jscompat.NewObject()
	if len(p.credentials) > 0 && profile != nil {
		got, err := s.getCredentials(*profile, p.credentials)
		if err != nil {
			c.log(line("deny", "Credential fetch failed: "+err.Error()))
			return detailReply(502, "Credential fetch from 1Password failed. Command NOT executed.", err.Error(), id), nil
		}
		refs = got
	}

	var awsEnv *jscompat.Object
	if awsProfile != nil {
		minted, err := s.aws.MintFor(awsProfile)
		if err != nil {
			c.log(line("deny", "AWS mint failed: "+err.Error()))
			return detailReply(502, "AWS credential mint failed for '"+awsProfile.Name+"'. Command NOT executed.", err.Error(), id), nil
		}
		awsEnv = minted.Clone()
	}

	options := hostexec.Options{Refs: refs, Env: awsEnv, IsolatedHome: isolatedHome}
	if p.gcp != nil {
		handoff, failure := s.handOffGcp(c, id, p.gcp, line)
		if failure != nil {
			return *failure, nil
		}
		defer handoff.Remove()
		options.Env = handoff.Env
		options.NoInput = true
		options.Timeout = time.Duration(math.Min(s.cfg.GcpExecTimeout, maxTimerMs) * float64(time.Millisecond))
	}
	if profile != nil {
		options.OpToken, options.OpAccount = profile.Token, profile.Account
	}
	started := performanceNow()
	result, err := s.host.Exec(p.argv, options)
	if err != nil {
		return reply{}, err
	}
	if countGrantUse && grantID != "" {
		s.stores.Grants.Use(grantID, id)
	}
	entry := line("allow", decisionReason)
	entry.Set("result", commandResult(result, started))
	c.log(entry)
	return execReply(result, id), nil
}

func execReply(result execResult, id int64) reply {
	status := 200
	if result.ExitCode != 0 {
		status = 422
	}
	return reply{status, object("requestId", id, "exitCode", float64(result.ExitCode), "stdout", result.Stdout, "stderr", result.Stderr)}
}
