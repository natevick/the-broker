package daemon

import (
	"broker/internal/jscompat"
	"broker/internal/modes"
	"broker/internal/op"
	"broker/internal/policy"
	"broker/internal/requestid"
	"broker/internal/session"
)

func object(pairs ...any) *jscompat.Object {
	o := jscompat.NewObject()
	for i := 0; i < len(pairs); i += 2 {
		o.Set(pairs[i].(string), pairs[i+1])
	}
	return o
}

func lintObject(l policy.Lint) *jscompat.Object {
	errs := make([]any, len(l.Errors))
	for i, msg := range l.Errors {
		errs[i] = msg
	}
	return object("ok", l.OK, "errors", errs)
}

func statusBody(ops *op.Manager, engine *policy.Engine, mode *modes.Manager, ids *requestid.IDs, sessions *session.Tracker) *jscompat.Object {
	status := mode.Status()
	return object(
		"mode", string(status.Mode),
		"expiresAt", status.ExpiresAt,
		"requestCount", ids.Issued(),
		"op", ops.Status(),
		"policyLint", lintObject(engine.LintStatus()),
		"idMismatches", float64(sessions.IDMismatches()),
	)
}
