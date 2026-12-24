package main

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"broker/internal/jscompat"
	"broker/internal/policy"
	"broker/internal/textdiff"
)

func stringSlice(v any) ([]string, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, errArgs
	}
	out := make([]string, len(list))
	for i, item := range list {
		s, ok := item.(string)
		if !ok {
			return nil, errArgs
		}
		out[i] = s
	}
	return out, nil
}

func argvArg(args []any, i int) ([]string, error) {
	if i >= len(args) || args[i] == nil {
		return nil, nil
	}
	return stringSlice(args[i])
}

func commandArg(args []any, i int) (policy.Command, error) {
	if i < len(args) {
		switch x := args[i].(type) {
		case string:
			return policy.Line(x), nil
		case []any:
			argv, err := stringSlice(x)
			return policy.Argv(argv), err
		}
	}
	return policy.Command{}, errArgs
}

func credentialArg(args []any, i int) (policy.CredentialRequest, error) {
	var req policy.CredentialRequest
	if i >= len(args) || args[i] == nil {
		return req, nil
	}
	obj, ok := args[i].(*jscompat.Object)
	if !ok {
		return req, errArgs
	}
	if raw, found := obj.Get("credentials"); found {
		creds, err := stringSlice(raw)
		if err != nil {
			return req, err
		}
		req.Credentials = creds
	}
	if raw, found := obj.Get("profile"); found {
		switch profile := raw.(type) {
		case string:
			req.Profile = profile
		case nil:
			req.Profile = "\x00null"
		default:
			return req, errArgs
		}
		req.HasProfile = true
	}
	return req, nil
}

func nullableString(s string, set bool) any {
	if !set {
		return nil
	}
	return s
}

func reasonOrNull(reason string, refused bool) any { return nullableString(reason, refused) }

func tokensOrNull(tokens []string) any {
	if tokens == nil {
		return nil
	}
	return stringList(tokens)
}

func parsedObject(p policy.ParsedPattern) *jscompat.Object {
	if p.Failed() {
		return object("error", p.Error)
	}
	tokens := []any{}
	for _, t := range p.Tokens {
		tokens = append(tokens, object("text", t.Text, "quoted", t.Quoted))
	}
	return object("tokens", tokens)
}

func actionArg(args []any, i int) string {
	if i < len(args) {
		if s, ok := args[i].(string); ok {
			return s
		}
	}
	return "\x00not-an-action"
}

func installerFor(mode string) func(string) policy.Install {
	if mode == "preview" {
		return func(pattern string) policy.Install {
			if reason, refused := policy.AllowRuleRefusal(pattern); refused {
				return policy.Install{Reason: reason}
			}
			return policy.Install{Installed: true, Reason: pattern}
		}
	}
	return func(string) policy.Install { return policy.Install{Reason: "installer said no"} }
}

func installResult(r policy.Install) *jscompat.Object {
	return object("installed", r.Installed, "reason", r.Reason)
}

func normalizeResult(v any, path string) any {
	switch x := v.(type) {
	case string:
		x = strings.ReplaceAll(x, path, "<policy>")
		const marker = "YAML parse failed: "
		if at := strings.Index(x, marker); at >= 0 {
			x = x[:at+len(marker)] + "<engine message>"
		}
		return x
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = normalizeResult(item, path)
		}
		return out
	case *jscompat.Object:
		out := jscompat.NewObject()
		for _, k := range x.Keys() {
			item, _ := x.Get(k)
			out.Set(k, normalizeResult(item, path))
		}
		return out
	}
	return v
}

type logCapture struct{ lines []any }

func (l *logCapture) Write(p []byte) (int, error) {
	for _, line := range strings.Split(strings.TrimSuffix(string(p), "\n"), "\n") {
		l.lines = append(l.lines, line)
	}
	return len(p), nil
}

func lintObject(l policy.Lint) *jscompat.Object {
	return object("ok", l.OK, "errors", stringList(l.Errors))
}

func scriptStep(engine *policy.Engine, file string, writes *int, step []any) (any, error) {
	if len(step) == 0 {
		return nil, errArgs
	}
	op, ok := step[0].(string)
	if !ok {
		return nil, errArgs
	}
	rest := step[1:]
	switch op {
	case "write":
		*writes++
		if len(rest) == 0 {
			return nil, errArgs
		}
		if rest[0] == nil {
			os.Remove(file)
			return nil, nil
		}
		os.RemoveAll(file)
		var data []byte
		switch content := rest[0].(type) {
		case string:
			data = jscompat.ToUTF8(content)
		case []byte:
			data = content
		default:
			return nil, errArgs
		}
		if err := os.WriteFile(file, data, 0o600); err != nil {
			return nil, err
		}
		stamp := time.Unix(int64(1700000000+*writes), 0)
		return nil, os.Chtimes(file, stamp, stamp)
	case "mkdir":
		os.Remove(file)
		return nil, os.Mkdir(file, 0o700)
	case "fileAction", "evaluate":
		c, err := commandArg(rest, 0)
		if err != nil {
			return nil, err
		}
		req, err := credentialArg(rest, 1)
		if err != nil {
			return nil, err
		}
		if op == "evaluate" {
			return engine.Evaluate(c, req), nil
		}
		return engine.FileAction(c, req), nil
	case "denyMessage":
		c, err := commandArg(rest, 0)
		if err != nil {
			return nil, err
		}
		message, found := engine.DenyMessage(c)
		return nullableString(message, found), nil
	case "askFromDefault":
		c, err := commandArg(rest, 0)
		if err != nil {
			return nil, err
		}
		return engine.AskFromDefault(c), nil
	case "autoApproveReads":
		return engine.AutoApproveReads(), nil
	case "evaluateAwsProfile":
		name, err := str(rest, 0)
		if err != nil {
			return nil, err
		}
		return engine.EvaluateAwsProfile(name), nil
	case "allowRuleRefusal":
		pattern, err := str(rest, 0)
		if err != nil {
			return nil, err
		}
		return reasonOrNull(policy.AllowRuleRefusal(pattern)), nil
	case "previewAllowRule", "addAllowRule":
		pattern, err := str(rest, 0)
		if err != nil {
			return nil, err
		}
		if op == "previewAllowRule" {
			return installResult(engine.PreviewAllowRule(pattern)), nil
		}
		return installResult(engine.AddAllowRule(pattern)), nil
	case "lintErrors":
		return stringList(engine.LintErrors()), nil
	case "lintStatus":
		return lintObject(engine.LintStatus()), nil
	case "lintCandidate":
		raw, err := str(rest, 0)
		if err != nil {
			return nil, err
		}
		return lintObject(engine.LintCandidate(raw)), nil
	case "reloadNow":
		return lintObject(engine.ReloadNow()), nil
	case "dump":
		return engine.Dump(), nil
	}
	return nil, errArgs
}

func policyScript(args []any) (any, error) {
	if len(args) == 0 {
		return nil, errArgs
	}
	steps, ok := args[0].([]any)
	if !ok {
		return nil, errArgs
	}
	dir, err := os.MkdirTemp("", "diff-policy-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "policy.yaml")
	logs := &logCapture{}
	engine := policy.NewEngine(file, logs)
	writes := 0
	results := []any{}
	for _, raw := range steps {
		step, ok := raw.([]any)
		if !ok {
			return nil, errArgs
		}
		result, err := scriptStep(engine, file, &writes, step)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	if logs.lines == nil {
		logs.lines = []any{}
	}
	return normalizeResult(object("results", results, "log", logs.lines), file), nil
}

func policyWriteCheck(args []any) (any, error) {
	var old *string
	if len(args) > 0 && args[0] != nil {
		s, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		old = &s
	}
	if len(args) < 2 {
		return nil, errArgs
	}
	engine := policy.NewEngine("/nonexistent/policy.yaml", nil)
	v := engine.CheckWrite(args[1], old)
	return normalizeResult(object(
		"proceed", v.Proceed,
		"status", float64(v.Status),
		"error", nullableString(v.Error, v.Error != ""),
		"errors", errorsOrNull(v.Errors),
		"unchanged", v.Unchanged,
		"diff", v.Diff,
		"bytes", float64(v.Bytes),
		"sha256", v.SHA256,
		"auditReason", v.AuditReason,
	), "\x00"), nil
}

func errorsOrNull(errs []string) any {
	if errs == nil {
		return nil
	}
	return stringList(errs)
}

func init() {
	registry["parsePattern"] = func(args []any) (any, error) {
		pattern, err := str(args, 0)
		return parsedObject(policy.ParsePattern(pattern)), err
	}
	registry["commandArgv"] = func(args []any) (any, error) {
		c, err := commandArg(args, 0)
		return stringList(c.Args()), err
	}
	registry["commandJoined"] = func(args []any) (any, error) {
		c, err := commandArg(args, 0)
		return c.Joined(), err
	}
	registry["denyQuoteError"] = func(args []any) (any, error) {
		pattern, err := str(args, 0)
		return reasonOrNull(policy.DenyQuoteError(pattern)), err
	}
	registry["starStarError"] = func(args []any) (any, error) {
		pattern, err := str(args, 0)
		return reasonOrNull(policy.StarStarError(pattern)), err
	}
	registry["runtimeArgv0Error"] = func(args []any) (any, error) {
		pattern, err := str(args, 0)
		return reasonOrNull(policy.RuntimeArgv0Error(pattern)), err
	}
	registry["allowRuleRefusal"] = func(args []any) (any, error) {
		pattern, err := str(args, 0)
		return reasonOrNull(policy.AllowRuleRefusal(pattern)), err
	}
	registry["allowAlwaysRefusal"] = func(args []any) (any, error) {
		argv, err := argvArg(args, 0)
		return reasonOrNull(policy.AllowAlwaysRefusal(argv)), err
	}
	registry["allowAlwaysTokens"] = func(args []any) (any, error) {
		argv, err := argvArg(args, 0)
		return tokensOrNull(policy.AllowAlwaysTokens(argv)), err
	}
	registry["allowAlwaysPattern"] = func(args []any) (any, error) {
		argv, err := argvArg(args, 0)
		if err != nil {
			return nil, err
		}
		pattern, ok := policy.AllowAlwaysPattern(argv)
		return nullableString(pattern, ok), nil
	}
	registry["commitAllowAlways"] = func(args []any) (any, error) {
		argv, err := argvArg(args, 0)
		if err != nil {
			return nil, err
		}
		mode, err := str(args, 1)
		if err != nil {
			return nil, err
		}
		c := policy.CommitAllowAlways(argv, installerFor(mode))
		return object("installed", c.Installed, "detail", c.Detail), nil
	}
	registry["allowAlwaysReadCommands"] = func(args []any) (any, error) {
		out := []any{}
		for _, c := range policy.AllowAlwaysReadCommands() {
			out = append(out, stringList(c))
		}
		return out, nil
	}
	registry["canaryCommands"] = func(args []any) (any, error) { return stringList(policy.CanaryCommands()), nil }
	registry["gitExecDenyCanaries"] = func(args []any) (any, error) { return stringList(policy.GitExecDenyCanaries()), nil }
	registry["strictArgvMatches"] = func(args []any) (any, error) {
		argv, err := argvArg(args, 0)
		if err != nil {
			return nil, err
		}
		pattern, err := str(args, 1)
		if err != nil {
			return nil, err
		}
		refuse := len(args) > 2 && args[2] == true
		return policy.StrictArgvMatches(argv, pattern, refuse), nil
	}
	registry["optionsArgvMatches"] = func(args []any) (any, error) {
		argv, err := argvArg(args, 0)
		if err != nil {
			return nil, err
		}
		pattern, err := str(args, 1)
		if err != nil {
			return nil, err
		}
		if len(args) < 3 {
			return nil, errArgs
		}
		options, ok := args[2].(*jscompat.Object)
		if !ok {
			return nil, errArgs
		}
		return policy.OptionsArgvMatches(argv, pattern, options), nil
	}
	registry["globMatches"] = func(args []any) (any, error) {
		command, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		pattern, err := str(args, 1)
		return policy.GlobMatches(command, pattern), err
	}
	registry["canariesOpenedBy"] = func(args []any) (any, error) {
		pattern, err := str(args, 0)
		return stringList(policy.CanariesOpenedBy(pattern)), err
	}
	registry["grantMayWiden"] = func(args []any) (any, error) { return policy.GrantMayWiden(actionArg(args, 0)), nil }
	registry["strictest"] = func(args []any) (any, error) {
		return policy.Strictest(actionArg(args, 0), actionArg(args, 1)), nil
	}
	registry["renderDiff"] = func(args []any) (any, error) {
		var old *string
		if len(args) > 0 && args[0] != nil {
			s, err := str(args, 0)
			if err != nil {
				return nil, err
			}
			old = &s
		}
		content, err := str(args, 1)
		return textdiff.RenderDiff(old, content), err
	}
	registry["jsToLower"] = func(args []any) (any, error) {
		s, err := str(args, 0)
		return jscompat.ToLower(s), err
	}
	registry["globToken"] = func(args []any) (any, error) {
		pattern, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		token, err := str(args, 1)
		return policy.GlobToken(pattern, token), err
	}
	registry["globDeny"] = func(args []any) (any, error) {
		joined, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		pattern, err := str(args, 1)
		return policy.GlobDeny(joined, pattern), err
	}
	registry["policyWritePaths"] = func(args []any) (any, error) {
		path, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		pid, err := num(args, 1)
		if err != nil {
			return nil, err
		}
		id, err := num(args, 2)
		if err != nil {
			return nil, err
		}
		return object("backup", policy.BackupPath(path), "tmp", policy.TempPath(path, int(pid), int(id))), nil
	}
	registry["policyWriteHash"] = func(args []any) (any, error) {
		content, err := str(args, 0)
		return object("bytes", float64(policy.ByteLength(content)), "sha256", policy.SHA256Hex(content)), err
	}
	registry["policyWriteCheck"] = policyWriteCheck
	registry["policyScript"] = policyScript
}
