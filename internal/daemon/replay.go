package daemon

import (
	"context"

	"broker/internal/aws"
	"broker/internal/jscompat"
	"broker/internal/op"
	"broker/internal/policy"
	"broker/internal/session"
)

type queueAdapter struct{ s *Server }

func (q queueAdapter) list() ([]*jscompat.Object, error) { return q.s.stores.Queue.List() }

func (q queueAdapter) approve(id int64) reply { return q.s.replayQueued(id) }

func (q queueAdapter) deny(id int64) bool {
	removed, _ := q.s.stores.Queue.Remove(float64(id))
	return removed
}

func (q queueAdapter) approving(id int64) bool {
	q.s.replayMu.Lock()
	defer q.s.replayMu.Unlock()
	return q.s.replaying[id]
}

func failure(status int, message string, id int64) reply {
	return reply{status, object("error", message, "id", id)}
}

func (s *Server) replayQueued(id int64) reply {
	s.replayMu.Lock()
	if s.replaying[id] {
		s.replayMu.Unlock()
		return failure(409, "queued item is already being replayed", id)
	}
	s.replaying[id] = true
	s.replayMu.Unlock()
	defer func() {
		s.replayMu.Lock()
		delete(s.replaying, id)
		s.replayMu.Unlock()
	}()
	res, err := s.replayQueuedOnce(id)
	if err != nil {
		return reply{500, object("error", err.Error())}
	}
	return res
}

func queuedReason(e *jscompat.Object) string {
	v, _ := e.Get("reason")
	text := ""
	if v != nil {
		text = jscompat.ToString(v)
	}
	id, _ := e.Get("id")
	n, _ := id.(float64)
	return "[queued #" + jscompat.FormatNumber(n) + "] " + text
}

func (s *Server) replayQueuedOnce(qid int64) (reply, error) {
	if s.modes.Current() == "lockdown" {
		return failure(403, "Proxy is in lockdown mode", qid), nil
	}
	e, err := s.stores.Queue.Get(float64(qid))
	if err != nil {
		return reply{}, err
	}
	if e == nil {
		return failure(404, "queued item not found", qid), nil
	}
	idValue, _ := e.Get("id")
	entryID, _ := idValue.(float64)
	id := int64(entryID)
	idText := jscompat.FormatNumber(entryID)
	c := &call{s: s, logCtx: context.Background(), sess: session.UnverifiedSession("")}

	if writeFile, _ := e.Get("writeFile"); truthy(writeFile) {
		wreq := newRequest(object("writeFile", writeFile, "reason", queuedReason(e)))
		path, _ := writeFileFields(wreq)
		approved, _ := path.(string)
		res, err := s.write(c, wreq, id, "bypass", approved)
		if err != nil {
			return reply{}, err
		}
		_, _ = s.stores.Queue.Remove(float64(qid))
		return res, nil
	}

	cwd, _ := e.Get("cwd")
	if cwd != s.cfg.PinnedCwd {
		shown := "an unrecorded cwd"
		if text, ok := cwd.(string); ok && cwd != nil {
			shown = text
		} else if cwd != nil {
			shown = jscompat.ToString(cwd)
		}
		return failure(409, "Refused: queued #"+idText+" was recorded to run in "+shown+", but commands now run only in "+s.cfg.PinnedCwd+". Discard it and re-run the command.", qid), nil
	}

	commandValue, _ := e.Get("command")
	command, _ := commandValue.(string)
	argsValue, hasArgs := e.Get("args")
	args, err := spreadArgs(argsValue, hasArgs)
	if err != nil {
		return reply{}, err
	}
	argv := append([]string{command}, args...)
	credentialsValue, _ := e.Get("credentials")
	params := execParams{argv: argv, credentials: stringList(credentialsValue), reason: queuedReason(e)}

	var profile *op.Profile
	if name, _ := e.Get("profile"); truthy(name) {
		if text, ok := name.(string); ok {
			if found, ok := s.ops.GetProfile(text); ok {
				profile = &found
			}
		}
	}
	awsValue, _ := e.Get("awsProfile")
	var awsProfile *aws.Profile
	if truthy(awsValue) {
		if text, ok := awsValue.(string); ok {
			awsProfile = s.aws.ResolveProfile(text)
		}
	}
	if truthy(awsValue) && (awsProfile == nil || s.policy.EvaluateAwsProfile(awsProfile.Name) == policy.Deny) {
		return failure(409, "Refused: queued #"+idText+" names AWS profile "+jscompat.ToString(awsValue)+", which is no longer usable. Discard it and re-run the command.", qid), nil
	}
	if gcpValue, _ := e.Get("gcpProfile"); truthy(gcpValue) {
		var found policy.GcpProfile
		var ok bool
		if text, isText := gcpValue.(string); isText {
			found, ok = s.policy.ResolveGcpProfile(text)
		}
		if !ok || found.Tier == policy.Deny {
			return failure(409, "Refused: queued #"+idText+" names GCP profile "+jscompat.ToString(gcpValue)+", which is no longer usable. Discard it and re-run the command.", qid), nil
		}
		params.gcp = &found
	}
	fullValue, _ := e.Get("fullCommand")
	fullCommand, _ := fullValue.(string)
	res, err := s.executeCommand(c, id, fullCommand, params, profile, string(s.modes.Current()), "Queued #"+idText+", approved by the operator", awsProfile, "", false, false)
	if err != nil {
		return reply{}, err
	}
	_, _ = s.stores.Queue.Remove(float64(qid))
	return res, nil
}
