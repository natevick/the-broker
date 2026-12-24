package daemon

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"broker/internal/alerts"
	"broker/internal/approval"
	"broker/internal/audit"
	"broker/internal/aws"
	"broker/internal/config"
	"broker/internal/jscompat"
	"broker/internal/policy"
	"broker/internal/queue"
	"broker/internal/sudo"
	"broker/internal/textdiff"
	"broker/internal/writeguard"
)

func sudoArgv(req request) []string {
	command, isString := req.text("command")
	if !isString {
		return []string{}
	}
	argv := []string{command}
	if args, _ := req.get("args"); args != nil {
		if list, isList := args.([]any); isList {
			for _, a := range list {
				argv = append(argv, joinText(a))
			}
		}
	}
	return argv
}

func (s *Server) handleSudo(c *call, req request, id int64, mode string) (reply, error) {
	resolved := c.sess
	argv := sudoArgv(req)
	fullCommand := joinArgv(argv)
	log := func(decision, why, action string, result *jscompat.Object) {
		entry := audit.NewEntry().Set("timestamp", isoNow()).Set("requestId", id).Set("action", action).Set("reason", req.reason()).
			Set("decision", decision).Set("decisionReason", why).Set("mode", mode).Set("sudo", true)
		if result != nil {
			entry.Set("result", result)
		}
		c.log(entry)
	}
	refuse := func(status int, decision, message, detail string) reply {
		log(decision, message, fullCommand, nil)
		if detail != "" {
			return detailReply(status, message, detail, id)
		}
		return errReply(status, message, id)
	}

	if message, bad := sudo.RequestError(req.o); bad {
		return refuse(400, "deny", message, ""), nil
	}

	gate := sudo.Gate(sudo.GateInput{
		Mode: mode, Autonomous: req.truthy("autonomous"), PolicyAction: s.policy.Evaluate(policy.Argv(argv), policy.CredentialRequest{}), HasChannel: s.pane.connected(),
	})
	if gate.Next == "refuse" {
		return refuse(gate.Status, gate.Decision, gate.Error, ""), nil
	}

	if _, err := os.Stat(s.cfg.SudoWrapper); err != nil {
		return refuse(503, "deny", "Root access is not installed on this host ("+s.cfg.SudoWrapper+" missing).", ""), nil
	}

	check := s.host.ExecRoot(s.cfg.SudoWrapper, []string{"--check"}, argv)
	if check.ExitCode == 3 {
		message := jscompat.Trim(check.Stderr)
		if message == "" {
			message = "Refused by the root wrapper"
		}
		return refuse(403, "deny", message, ""), nil
	}
	var resolvedArgv []string
	if check.ExitCode == 0 {
		resolvedArgv = sudo.ParseResolvedArgv(check.Stdout)
	}
	if resolvedArgv == nil {
		return refuse(502, "deny", fmt.Sprintf("Root pre-check failed (exit %d). NOT executed.", check.ExitCode), jscompat.Trim(check.Stderr)), nil
	}
	for _, form := range sudo.ResolvedPolicyForms(resolvedArgv) {
		if s.policy.Evaluate(policy.Argv(form), policy.CredentialRequest{}) == policy.Deny {
			return refuse(403, "deny", "Action denied by policy", ""), nil
		}
	}

	encoded, err := jscompat.Marshal(resolvedArgv)
	if err != nil {
		return reply{}, err
	}
	action := "ROOT " + encoded
	areq := approvalReq{
		Request:   approval.Request{RequestID: int(id), Action: action, Root: true, Session: &resolved.Label},
		hasReason: req.has("reason"), order: orderRoot,
	}
	areq.Reason, _ = req.text("reason")
	result := s.requestApproval(areq, s.cfg.ApprovalTimeoutMs)
	if result.Decision != approval.Approved {
		if result.Decision == approval.Timeout {
			log("timeout", timeoutReason, action, nil)
			return errReply(403, approvalTimedOut, id), nil
		}
		log("denied", "Denied by the operator", action, nil)
		return errReply(403, deniedByNate, id), nil
	}
	if mode = c.mode(); mode == "lockdown" {
		log("lockdown", lockdownWhileWaiting, action, nil)
		return errReply(403, lockdownWhileWaiting+". NOT executed.", id), nil
	}

	started := performanceNow()
	run := s.host.ExecRoot(s.cfg.SudoWrapper, nil, resolvedArgv)
	log("allow", "Approved by the operator", action, commandResult(run, started))
	return execReply(run, id), nil
}

func (s *Server) handleAwsLogin(c *call, req request, id int64, mode string) (reply, error) {
	resolved := c.sess
	value, _ := req.get("awsLogin")
	name, isString := value.(string)
	if !isString {
		return errReply(400, "awsLogin requires an sso-session name (string)", id), nil
	}
	action := "aws-login " + name
	log := func(decision, why string, exitCode *int, startedAt float64) {
		entry := audit.NewEntry().Set("timestamp", isoNow()).Set("requestId", id).Set("action", action).Set("reason", req.reason()).
			Set("decision", decision).Set("decisionReason", action+" "+why).Set("mode", mode)
		if exitCode != nil {
			if startedAt < 0 {
				entry.Set("result", object("exitCode", float64(*exitCode)))
			} else {
				entry.Set("result", audit.CommandResult(float64(*exitCode), nil, nil, startedAt, performanceNow()))
			}
		}
		c.log(entry)
	}

	sso := s.aws.ResolveSSOSession(name)
	if sso == nil {
		log("deny", "failed: unknown sso-session", nil, -1)
		available := strings.Join(s.aws.ListSSOSessions(), ", ")
		if available == "" {
			available = "(none configured)"
		}
		return errReply(400, "Unknown sso-session '"+name+"'. Available: "+available, id), nil
	}
	if mode == "lockdown" {
		log("lockdown", "failed: lockdown", nil, -1)
		return errReply(403, "Proxy is in lockdown mode", id), nil
	}
	if s.pane.alertSubscribers() == 0 {
		log("deny", "failed: no broker-web connected to show the device code", nil, -1)
		return errReply(503, "broker-web is not connected, so the device code could not reach you. NOT started.", id), nil
	}

	log("ask", "requested", nil, -1)
	if mode != "bypass" {
		areq := approvalReq{
			Request: approval.Request{
				RequestID: int(id), Action: "Refresh AWS SSO session '" + name + "'?",
				Details: "Sends you a device-code link to complete in a browser.", Session: &resolved.Label,
			},
			hasReason: req.has("reason"), order: orderLogin,
		}
		areq.Reason, _ = req.text("reason")
		result := s.requestApproval(areq, s.cfg.ApprovalTimeoutMs)
		if result.Decision != approval.Approved && result.Decision != approval.AllowAlways {
			if result.Decision == approval.Timeout {
				log("timeout", "failed: no response within timeout", nil, -1)
				return errReply(403, "Approval timed out — the operator did not approve. Do NOT retry; tell the operator the AWS SSO session was not refreshed.", id), nil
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
	codeID := fmt.Sprintf("dc%d", id)
	outcome := s.aws.SSOLogin(sso, func(code aws.DeviceCode) error {
		if s.pane.alertSubscribers() == 0 {
			return fmt.Errorf("broker-web is not connected")
		}
		s.stores.DeviceCodes.Add(codeID, name, alerts.DeviceCode{VerificationURL: code.VerificationURL, UserCode: code.UserCode})
		return nil
	})
	s.stores.DeviceCodes.Remove(codeID)
	final := "failed"
	if outcome.Refreshed {
		final = "refreshed"
	}
	log("allow", final, &outcome.ExitCode, started)
	status, exitCode := 422, 1.0
	if outcome.Refreshed {
		status, exitCode = 200, 0.0
	}
	body := object("requestId", id, "refreshed", outcome.Refreshed)
	if outcome.ExpiresAt != nil {
		body.Set("expiresAt", *outcome.ExpiresAt)
	}
	body.Set("exitCode", exitCode)
	body.Set("stdout", outcome.Message+"\n")
	return reply{status, body}, nil
}

func (s *Server) brokerDir() string { return config.Dirname(s.cfg.PolicyPath) }

func writeFileFields(req request) (path, content any) {
	value, _ := req.get("writeFile")
	wf, ok := value.(*jscompat.Object)
	if !ok {
		return nil, nil
	}
	path, _ = wf.Get("path")
	content, _ = wf.Get("content")
	return path, content
}

func readOld(path string) *string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	text := jscompat.DecodeUTF8(raw)
	return &text
}

func writeDiff(dest writeguard.Dest, content string) (string, error) {
	if !dest.Exists {
		return textdiff.RenderDiff(nil, content), nil
	}
	raw, err := writeguard.ReadRegular(dest.RealPath, maxDiffedFile)
	var tooLarge *writeguard.TooLargeError
	switch {
	case errors.Is(err, writeguard.ErrNotRegular):
		return "", err
	case errors.As(err, &tooLarge):
		return textdiff.RenderReplacement(fmt.Sprintf("(replaces a file of %d bytes, too large to compare)", tooLarge.Size), content), nil
	case err != nil:
		return textdiff.RenderReplacement("(replaces a file the broker cannot read)", content), nil
	}
	old := jscompat.DecodeUTF8(raw)
	return textdiff.RenderDiff(&old, content), nil
}

func (s *Server) writeLine(c *call, id int64, action string, req request, decision, why, mode string, bytes int, sha string) {
	entry := s.head(id, action, req.reason(), audit.Unset, decision, why, mode)
	if sha != "" {
		entry.Set("bytes", float64(bytes)).Set("sha256", sha)
	}
	c.log(entry)
}

func (s *Server) handleWrite(c *call, req request, id int64, mode string) (reply, error) {
	return s.write(c, req, id, mode, "")
}

func (s *Server) write(c *call, req request, id int64, mode, approvedPath string) (reply, error) {
	resolved := c.sess
	pathValue, contentValue := writeFileFields(req)
	path, pathOK := pathValue.(string)
	content, contentOK := contentValue.(string)
	if !pathOK || path == "" || !contentOK {
		return errReply(400, "writeFile requires { path: string, content: string }", id), nil
	}
	action := "write " + path

	if mode == "lockdown" {
		s.writeLine(c, id, action, req, "lockdown", "Proxy in lockdown mode", mode, 0, "")
		return errReply(403, "Proxy is in lockdown mode", id), nil
	}

	dest, err := writeguard.ResolveDest(path)
	if err != nil {
		message := policy.NodeFSMessage(err)
		s.writeLine(c, id, action, req, "deny", "Path resolution failed: "+message, mode, 0, "")
		return errReply(400, "Cannot resolve write path (does the parent directory exist?): "+message, id), nil
	}

	verdict := writeguard.CheckWritePath(dest.RealPath, s.brokerDir(), s.cfg.WriteRoots)
	realAction := "write " + dest.RealPath
	if !verdict.OK {
		s.writeLine(c, id, realAction, req, "deny", verdict.Error, mode, 0, "")
		return errReply(verdict.Status, verdict.Error, id), nil
	}

	if sudo.HasControlChars(path) || sudo.HasControlChars(dest.RealPath) {
		s.writeLine(c, id, realAction, req, "deny", controlCharsInPath, mode, 0, "")
		return errReply(400, controlCharsInPath+". NOT written.", id), nil
	}

	if approvedPath == "" {
		approvedPath = dest.RealPath
	}
	diff, err := writeDiff(dest, content)
	if err != nil {
		message := "The write path leads to something that is not a regular file"
		s.writeLine(c, id, realAction, req, "deny", message, mode, 0, "")
		return errReply(400, message+". NOT written.", id), nil
	}
	bytes := policy.ByteLength(content)
	sha := policy.SHA256Hex(content)

	if mode == "bypass" {
		return s.commitWrite(c, id, path, approvedPath, content, req, mode, "Bypass mode active", bytes, sha), nil
	}
	if req.truthy("autonomous") {
		entry := queue.WriteEntry(id, realAction, req.reason(), isoNow(), dest.RealPath, content)
		added, err := s.stores.Queue.Add(entry)
		if err != nil {
			return reply{}, err
		}
		if added.Status == "full" {
			full := s.stores.Queue.FullText()
			s.writeLine(c, id, realAction, req, "deny", "approval queue full ("+full+")", mode, bytes, sha)
			return errReply(429, "The approval queue is full ("+full+"). NOT queued.", id), nil
		}
		s.writeLine(c, id, realAction, req, "queued", "Autonomous posture — write queued for review", mode, bytes, sha)
		return reply{202, object("queued", true, "requestId", id, "message", "Autonomous mode: this write was QUEUED for your review, not executed.")}, nil
	}
	if !s.pane.connected() {
		s.writeLine(c, id, realAction, req, "deny", "ask: no approval channel configured", mode, 0, "")
		return errReply(403, "This write requires approval, but no approval channel is configured. NOT written.", id), nil
	}

	newFile := " (new file)"
	if dest.Exists {
		newFile = ""
	}
	areq := approvalReq{
		Request: approval.Request{
			RequestID: int(id), Action: "\U0001F4DD write file: " + dest.RealPath, Context: deriveContext(dest.RealPath),
			Details: fmt.Sprintf("%d bytes%s\n--- diff ---\n%s", bytes, newFile, diff), Session: &resolved.Label,
		},
		hasReason: req.has("reason"), order: orderText,
	}
	areq.Reason, _ = req.text("reason")
	result := s.requestApproval(areq, s.cfg.ApprovalTimeoutMs)
	why, approved := approvalAuditReason(result)
	if approved && c.mode() == "lockdown" {
		s.writeLine(c, id, realAction, req, "lockdown", lockdownWhileWaiting, "lockdown", bytes, sha)
		return errReply(403, lockdownWhileWaiting+". NOT written.", id), nil
	}
	if approved {
		return s.commitWrite(c, id, path, approvedPath, content, req, mode, why, bytes, sha), nil
	}
	decisionName, message, reasonText := "denied", deniedByNate, "Denied by the operator"
	if result.Decision == approval.Timeout {
		decisionName, message, reasonText = "timeout", approvalTimedOut, timeoutReason
	}
	s.writeLine(c, id, realAction, req, decisionName, reasonText, mode, bytes, sha)
	return errReply(403, message, id), nil
}

func (s *Server) commitWrite(c *call, id int64, originalPath, approvedPath, content string, req request, mode, why string, bytes int, sha string) reply {
	dest, err := writeguard.ResolveDest(originalPath)
	if err != nil {
		message := policy.NodeFSMessage(err)
		s.writeLine(c, id, "write "+originalPath, req, "deny", "Path resolution failed at commit: "+message, mode, bytes, sha)
		return errReply(400, "Cannot resolve write path at commit: "+message, id)
	}
	realAction := "write " + dest.RealPath
	verdict := writeguard.CheckWritePath(dest.RealPath, s.brokerDir(), s.cfg.WriteRoots)
	if !verdict.OK {
		s.writeLine(c, id, realAction, req, "deny", verdict.Error+" (re-checked at commit)", mode, bytes, sha)
		return errReply(verdict.Status, verdict.Error, id)
	}
	if dest.RealPath != approvedPath {
		s.writeLine(c, id, realAction, req, "deny", "path changed since the approval of "+approvedPath, mode, bytes, sha)
		return errReply(403, "The path now leads to "+dest.RealPath+", not to "+approvedPath+", which was approved. NOT written.", id)
	}

	dir := config.Dirname(dest.RealPath)
	fileMode := os.FileMode(0o644)
	if dest.Exists {
		if info, err := os.Stat(dest.RealPath); err == nil {
			fileMode = info.Mode().Perm()
		}
	}
	tmp := filepath.Join(dir, fmt.Sprintf(".broker-write.%d.%d.%s.tmp", os.Getpid(), id, rand.Text()))
	if err := writeAtomically(tmp, dest.RealPath, content, fileMode); err != nil {
		message := policy.NodeFSMessage(err)
		s.writeLine(c, id, realAction, req, "deny", "Write failed: "+message, mode, bytes, sha)
		return errReply(500, "Write failed: "+message, id)
	}
	s.writeLine(c, id, realAction, req, "allow", why, mode, bytes, sha)
	return reply{200, object("written", true, "path", dest.RealPath, "bytes", float64(bytes), "requestId", id)}
}

func writeAtomically(tmp, target, content string, mode os.FileMode) error {
	return writeguard.Replace(tmp, target, jscompat.ToUTF8(content), mode)
}

func (s *Server) policyLine(c *call, id int64, req request, decision, why, mode string, bytes int, sha string) {
	entry := s.head(id, "policy-write", req.reason(), audit.Unset, decision, why, mode)
	if sha != "" {
		entry.Set("bytes", float64(bytes)).Set("sha256", sha)
	}
	c.log(entry)
}

func (s *Server) handlePolicyWrite(c *call, req request, id int64, mode string) (reply, error) {
	resolved := c.sess
	value, _ := req.get("policyWrite")
	var contentValue any
	if pw, ok := value.(*jscompat.Object); ok {
		contentValue, _ = pw.Get("content")
	}
	content, isText := contentValue.(string)
	if !isText || jscompat.Trim(content) == "" {
		return errReply(400, "policyWrite requires { content: <non-empty string> }", id), nil
	}
	bytes := policy.ByteLength(content)
	if bytes > policy.MaxWriteBytes {
		return errReply(400, fmt.Sprintf("Candidate policy too large (%d > %d bytes). NOT written.", bytes, policy.MaxWriteBytes), id), nil
	}

	if mode == "lockdown" {
		s.policyLine(c, id, req, "lockdown", "Proxy in lockdown mode", mode, 0, "")
		return errReply(403, "Proxy is in lockdown mode", id), nil
	}

	oldContent := readOld(s.cfg.PolicyPath)
	verdict := s.policy.CheckWrite(content, oldContent)
	if verdict.Status == 403 {
		s.policyLine(c, id, req, "deny", verdict.AuditReason, mode, 0, "")
		errs := make([]any, len(verdict.Errors))
		for i, e := range verdict.Errors {
			errs[i] = e
		}
		return reply{403, object("error", verdict.Error, "errors", errs, "requestId", id)}, nil
	}
	if verdict.Unchanged {
		return reply{200, object("policyWritten", false, "unchanged", true, "message", verdict.Error, "requestId", id)}, nil
	}
	sha := verdict.SHA256

	if req.truthy("autonomous") {
		s.policyLine(c, id, req, "deny", "autonomous posture — policy changes require live approval", mode, bytes, sha)
		return errReply(403, "Policy changes require live approval and are NOT queued in autonomous mode. NOT written.", id), nil
	}
	if mode == "bypass" {
		return s.commitPolicyWrite(c, id, content, req, mode, "Bypass mode active", bytes, sha), nil
	}
	if !s.pane.connected() {
		s.policyLine(c, id, req, "deny", "ask: no approval channel configured", mode, bytes, sha)
		return errReply(403, "Policy write requires approval, but no approval channel is configured. NOT written.", id), nil
	}

	areq := approvalReq{
		Request: approval.Request{
			RequestID: int(id), Action: "\U0001F6E1\uFE0F POLICY CHANGE — policy.yaml", Context: "the-broker",
			Details: fmt.Sprintf("%d bytes · lint OK\n--- diff ---\n%s", bytes, verdict.Diff), Session: &resolved.Label,
		},
		hasReason: req.has("reason"), order: orderText,
	}
	areq.Reason, _ = req.text("reason")
	result := s.requestApproval(areq, s.cfg.ApprovalTimeoutMs)
	why, approved := approvalAuditReason(result)
	if approved && c.mode() == "lockdown" {
		s.policyLine(c, id, req, "lockdown", lockdownWhileWaiting, "lockdown", bytes, sha)
		return errReply(403, lockdownWhileWaiting+". NOT written.", id), nil
	}
	if approved {
		return s.commitPolicyWrite(c, id, content, req, mode, why, bytes, sha), nil
	}
	decisionName, message, reasonText := "denied", "Policy change denied by the operator. Do NOT retry or work around it.", "Denied by the operator"
	if result.Decision == approval.Timeout {
		decisionName, message, reasonText = "timeout", "Policy approval timed out — the operator did not approve. Do NOT retry; tell the operator it wasn't approved.", timeoutReason
	}
	s.policyLine(c, id, req, decisionName, reasonText, mode, bytes, sha)
	return errReply(403, message, id), nil
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o666)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

func (s *Server) commitPolicyWrite(c *call, id int64, content string, req request, mode, why string, bytes int, sha string) reply {
	path := s.cfg.PolicyPath
	backup := policy.BackupPath(path)
	fileMode := os.FileMode(0o600)
	_, statErr := os.Stat(path)
	exists := statErr == nil
	if exists {
		if info, err := os.Stat(path); err == nil {
			fileMode = info.Mode().Perm()
		}
		if err := copyFile(path, backup); err != nil {
			fmt.Fprintln(s.stderr(), "[policy] backup failed (proceeding):", policy.NodeFSMessage(err))
		}
	}
	place := path
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		place = filepath.Join(dir, filepath.Base(path))
	}
	if err := writeAtomically(policy.TempPath(place, os.Getpid(), int(id)), place, content, fileMode); err != nil {
		message := policy.NodeFSMessage(err)
		s.policyLine(c, id, req, "deny", "write failed: "+message, mode, bytes, sha)
		return errReply(500, "Policy write failed: "+message, id)
	}
	if reload := s.policy.ReloadNow(); !reload.OK {
		if _, err := os.Stat(backup); err == nil {
			_ = copyFile(backup, path)
		}
		s.policy.ReloadNow()
		joined := jscompat.Slice(policy.JoinErrors(reload.Errors), 0, 300)
		s.policyLine(c, id, req, "deny", "post-write lint failed, rolled back: "+joined, mode, bytes, sha)
		errs := make([]any, len(reload.Errors))
		for i, e := range reload.Errors {
			errs[i] = e
		}
		return reply{500, object("error", policy.RollbackMessage, "errors", errs, "requestId", id)}
	}
	s.policyLine(c, id, req, "allow", why, mode, bytes, sha)
	return reply{200, object("policyWritten", true, "path", path, "bytes", float64(bytes), "sha256", sha, "backup", backup, "requestId", id)}
}
