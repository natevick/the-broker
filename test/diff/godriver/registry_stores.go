package main

import (
	"math"
	"os"
	"path/filepath"
	"strings"

	"broker/internal/asks"
	"broker/internal/audit"
	"broker/internal/grants"
	"broker/internal/jscompat"
	"broker/internal/modes"
	"broker/internal/policy"
	"broker/internal/repeatasks"
	"broker/internal/requestid"
)

type tokens struct {
	prefix string
	ids    []string
	tokens map[string]string
}

func newTokens(prefix string) *tokens { return &tokens{prefix: prefix, tokens: map[string]string{}} }

func (t *tokens) track(id string) {
	if _, ok := t.tokens[id]; ok {
		return
	}
	t.ids = append(t.ids, id)
	t.tokens[id] = t.prefix + itoa(len(t.ids))
}

func (t *tokens) has(id string) bool {
	_, ok := t.tokens[id]
	return ok
}

func itoa(n int) string {
	text, _ := jscompat.Marshal(float64(n))
	return text
}

func (t *tokens) actual(v any) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	for id, token := range t.tokens {
		if token == s {
			return id
		}
	}
	return v
}

func isAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func replaceWhole(text, id, token string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if strings.HasPrefix(text[i:], id) && (i == 0 || !isAlnum(text[i-1])) && (i+len(id) == len(text) || !isAlnum(text[i+len(id)])) {
			b.WriteString(token)
			i += len(id)
			continue
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

func (t *tokens) apply(text string) string {
	for _, id := range t.ids {
		text = replaceWhole(text, id, t.tokens[id])
	}
	return text
}

func normalizeAll(text string, sets ...*tokens) (any, error) {
	for _, t := range sets {
		text = t.apply(text)
	}
	return jscompat.Parse(text)
}

func marshalNormalize(v any, sets ...*tokens) (any, error) {
	text, err := jscompat.Marshal(v)
	if err != nil {
		return nil, err
	}
	return normalizeAll(text, sets...)
}

func fieldOf(o *jscompat.Object, key string) (any, bool) {
	if o == nil {
		return nil, false
	}
	return o.Get(key)
}

func optString(o *jscompat.Object, key string) *string {
	v, ok := fieldOf(o, key)
	if !ok {
		return nil
	}
	if s, isString := v.(string); isString {
		return &s
	}
	bad := "\x00not-a-string"
	return &bad
}

func stringsOf(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func groundContext(v any) grants.Context {
	o, _ := v.(*jscompat.Object)
	creds, _ := fieldOf(o, "creds")
	return grants.Context{
		Profile: optString(o, "profile"), AwsProfile: optString(o, "awsProfile"),
		AwsAccountID: optString(o, "awsAccountId"), AwsRoleName: optString(o, "awsRoleName"),
		Creds: stringsOf(creds),
	}
}

func identityOf(v any) *grants.Identity {
	o, ok := v.(*jscompat.Object)
	if !ok {
		return nil
	}
	pid, _ := fieldOf(o, "pid")
	start, _ := fieldOf(o, "starttime")
	id := &grants.Identity{}
	id.Pid, _ = pid.(float64)
	id.Starttime, _ = start.(float64)
	if boot, ok := fieldOf(o, "bootId"); ok {
		if s, isString := boot.(string); isString {
			id.BootID = &s
		}
	}
	return id
}

func sourceOf(v any) *grants.Source {
	o, ok := v.(*jscompat.Object)
	if !ok {
		return nil
	}
	action, _ := fieldOf(o, "action")
	src := &grants.Source{
		Profile: optString(o, "profile"), AwsProfile: optString(o, "awsProfile"),
		AwsAccountID: optString(o, "awsAccountId"), AwsRoleName: optString(o, "awsRoleName"),
	}
	src.Action, _ = action.(string)
	if argv, has := fieldOf(o, "argv"); has && argv != nil {
		src.Argv = stringsOf(argv)
	}
	creds, _ := fieldOf(o, "creds")
	src.Creds = stringsOf(creds)
	if s, has := fieldOf(o, "session"); has {
		so, _ := s.(*jscompat.Object)
		status, _ := fieldOf(so, "status")
		short, _ := fieldOf(so, "shortId")
		rs := &grants.RequestSession{}
		rs.Status, _ = status.(string)
		rs.ShortID, _ = short.(string)
		if ident, has := fieldOf(so, "identity"); has {
			rs.Identity = identityOf(ident)
		}
		src.Session = rs
	}
	return src
}

func requestOf(v any) *grants.SessionMatch {
	o, ok := v.(*jscompat.Object)
	if !ok {
		return nil
	}
	status, _ := fieldOf(o, "status")
	m := &grants.SessionMatch{}
	m.Status, _ = status.(string)
	if ident, has := fieldOf(o, "identity"); has {
		m.Identity = identityOf(ident)
	}
	return m
}

func replyObject(r grants.Reply) *jscompat.Object {
	if !r.OK {
		return object("ok", false, "error", r.Error)
	}
	if r.Grant != nil {
		return object("ok", true, "grant", r.Grant)
	}
	list := make([]any, len(r.Grants))
	for i, g := range r.Grants {
		list[i] = g
	}
	return object("ok", true, "grants", list)
}

func objectList(items []*jscompat.Object) []any {
	out := make([]any, len(items))
	for i, item := range items {
		out[i] = item
	}
	return out
}

func withDir(fn func(dir string) (any, error)) (any, error) {
	dir, err := os.MkdirTemp("", "diff-store-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	return fn(dir)
}

func seedFile(file string, content any, mode os.FileMode) error {
	text, ok := content.(string)
	if !ok {
		return nil
	}
	if err := os.WriteFile(file, jscompat.ToUTF8(text), mode); err != nil {
		return err
	}
	return os.Chmod(file, mode)
}

func readText(file string) any {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	return jscompat.DecodeUTF8(raw)
}

func policyEngineFor(dir string, steps any) (*policy.Engine, error) {
	file := filepath.Join(dir, "policy.yaml")
	engine := policy.NewEngine(file, nil)
	writes := 0
	list, _ := steps.([]any)
	for _, raw := range list {
		step, ok := raw.([]any)
		if !ok {
			return nil, errArgs
		}
		if _, err := scriptStep(engine, file, &writes, step); err != nil {
			return nil, err
		}
	}
	return engine, nil
}

func modeOf(setup *jscompat.Object, key string, fallback os.FileMode) os.FileMode {
	if v, ok := fieldOf(setup, key); ok {
		if f, isNumber := v.(float64); isNumber {
			return os.FileMode(int(f))
		}
	}
	return fallback
}

func asInt64(v any) int64 {
	f, _ := v.(float64)
	return int64(f)
}

func requestIdsFn(args []any) (any, error) {
	seed, err := num(args, 0)
	if err != nil {
		return nil, err
	}
	count, err := num(args, 1)
	if err != nil {
		return nil, err
	}
	if seed != math.Trunc(seed) || seed < 0 || seed > 1<<53-1 {
		return object("ctor", false), nil
	}
	r, err := requestid.New(int64(seed))
	if err != nil {
		return object("ctor", false), nil
	}
	ids := []any{}
	threw := false
	for i := 0; i < int(count); i++ {
		id, err := r.Next()
		if err != nil {
			threw = true
			break
		}
		ids = append(ids, id)
	}
	return object("ctor", true, "ids", ids, "threw", threw, "issued", r.Issued()), nil
}

func modeScriptFn(args []any) (any, error) {
	steps, ok := args[0].([]any)
	if !ok {
		return nil, errArgs
	}
	now := int64(1_000_000)
	m := modes.New()
	m.Clock = func() int64 { return now }
	m.Log = &discard{}
	hooks := 0
	out := []any{}
	for _, raw := range steps {
		step, _ := raw.([]any)
		op, _ := step[0].(string)
		var arg any
		if len(step) > 1 {
			arg = step[1]
		}
		switch op {
		case "tick":
			now += asInt64(arg)
			out = append(out, nil)
		case "bypass":
			m.Bypass(asInt64(arg))
			out = append(out, nil)
		case "lockdown":
			m.Lockdown()
			out = append(out, float64(hooks))
		case "revert":
			m.Revert()
			out = append(out, nil)
		case "current":
			out = append(out, string(m.Current()))
		case "status":
			s := m.Status()
			out = append(out, object("mode", string(s.Mode), "expiresAt", s.ExpiresAt))
		case "hook":
			m.OnEnterLockdown(func() { hooks++ })
			out = append(out, nil)
		case "badHook":
			m.OnEnterLockdown(func() { panic("boom") })
			out = append(out, nil)
		default:
			return nil, errArgs
		}
	}
	return out, nil
}

type discard struct{}

func (*discard) Write(p []byte) (int, error) { return len(p), nil }

func entryOf(o *jscompat.Object) *audit.Entry {
	e := audit.NewEntry()
	for _, k := range o.Keys() {
		v, _ := o.Get(k)
		e.Set(k, v)
	}
	return e
}

func sweep(args []any, unsafe func(cp rune) bool) (any, error) {
	start, err := num(args, 0)
	if err != nil {
		return nil, err
	}
	end, err := num(args, 1)
	if err != nil {
		return nil, err
	}
	ranges := []any{}
	for cp := rune(start); cp < rune(end); cp++ {
		if cp >= 0xd800 && cp <= 0xdfff {
			continue
		}
		if !unsafe(cp) {
			continue
		}
		if n := len(ranges); n > 0 {
			last := ranges[n-1].([]any)
			if last[1].(float64) == float64(cp-1) {
				last[1] = float64(cp)
				continue
			}
		}
		ranges = append(ranges, []any{float64(cp), float64(cp)})
	}
	return ranges, nil
}

func validateObject(title, body string) *jscompat.Object {
	return object("subject", "nr:0123456789abcdef", "source", "nr", "title", title, "body", body)
}

func validateResult(input any) any {
	parsed, bad := asks.Validate(input)
	if bad != "" {
		return object("error", bad)
	}
	return object("ok", parsed)
}

func numOrNull(args []any, i int) (float64, error) {
	if i < len(args) && args[i] == nil {
		return 0, nil
	}
	return num(args, i)
}

func padded(fn func(args []any) (any, error)) func(args []any) (any, error) {
	return func(args []any) (any, error) {
		full := make([]any, 6)
		copy(full, args)
		return fn(full)
	}
}

func init() {
	defer func() {
		for _, name := range []string{"validCredList", "sameContext", "grantSkippedForAutonomous", "isGrantWrite", "execSocketBlock", "execSocketRefusal", "exactGrantPattern", "grantScopePhrase", "grantRefusal", "askValidate", "repeatDays", "shapeOf", "clampArgv", "decidedAsk", "repeatAsks", "expiryFor"} {
			registry[name] = padded(registry[name])
		}
	}()
	registry["requestIds"] = requestIdsFn
	registry["modeScript"] = modeScriptFn
	registry["encodeAuditLine"] = func(args []any) (any, error) {
		o, err := objectArg(args, 0)
		if err != nil {
			return nil, err
		}
		return audit.Encode(entryOf(o))
	}
	registry["argvAudit"] = func(args []any) (any, error) {
		argv, err := stringSlice(args[0])
		if err != nil {
			return nil, err
		}
		e := audit.ArgvAudit(argv)
		out := jscompat.NewObject()
		if v, ok := e.Get("argv"); ok {
			out.Set("argv", v)
		}
		return out, nil
	}
	registry["commandAuditResult"] = func(args []any) (any, error) {
		o, err := objectArg(args, 0)
		if err != nil {
			return nil, err
		}
		startedAt, err := numOrNull(args, 1)
		if err != nil {
			return nil, err
		}
		nowMs, err := numOrNull(args, 2)
		if err != nil {
			return nil, err
		}
		var stdout, stderr *string
		exit, _ := o.Get("exitCode")
		if v, ok := o.Get("stdout"); ok {
			s, isString := v.(string)
			if !isString {
				return nil, errArgs
			}
			stdout = &s
		}
		if v, ok := o.Get("stderr"); ok {
			s, isString := v.(string)
			if !isString {
				return nil, errArgs
			}
			stderr = &s
		}
		return audit.CommandResult(exit, stdout, stderr, startedAt, nowMs), nil
	}
	registry["expiryFor"] = func(args []any) (any, error) {
		now, err := num(args, 1)
		if err != nil {
			return nil, err
		}
		var duration any
		if len(args) > 0 {
			duration = args[0]
		}
		e := grants.ExpiryFor(duration, now)
		switch {
		case !e.Valid:
			return jscompat.Undefined{}, nil
		case e.Never:
			return nil, nil
		}
		return e.At, nil
	}
	registry["validCredList"] = func(args []any) (any, error) { return grants.ValidCredList(args[0]), nil }
	registry["sameContext"] = func(args []any) (any, error) {
		return grants.SameContext(groundContext(args[0]), groundContext(args[1])), nil
	}
	registry["grantSkippedForAutonomous"] = func(args []any) (any, error) {
		autonomous, _ := args[1].(bool)
		return grants.SkippedForAutonomous(groundContext(args[0]), autonomous), nil
	}
	registry["isGrantWrite"] = func(args []any) (any, error) { return grants.IsGrantWrite(args[0]), nil }
	registry["execSocketBlock"] = func(args []any) (any, error) {
		if b := grants.ExecSocketBlock(args[0]); b != "" {
			return b, nil
		}
		return nil, nil
	}
	registry["execSocketRefusal"] = func(args []any) (any, error) {
		if r, ok := grants.ExecSocketRefusal(args[0]); ok {
			return r, nil
		}
		return nil, nil
	}
	registry["exactGrantPattern"] = func(args []any) (any, error) {
		argv, err := stringSlice(args[0])
		if err != nil {
			return nil, err
		}
		pattern, ok := grants.ExactPattern(argv)
		return nullableString(pattern, ok), nil
	}
	registry["grantScopePhrase"] = func(args []any) (any, error) {
		o, err := objectArg(args, 0)
		if err != nil {
			return nil, err
		}
		return grants.ScopePhrase(o), nil
	}
	registry["grantRefusal"] = func(args []any) (any, error) {
		return withDir(func(dir string) (any, error) {
			engine, err := policyEngineFor(dir, args[0])
			if err != nil {
				return nil, err
			}
			argv, err := stringSlice(args[1])
			if err != nil {
				return nil, err
			}
			refusal, refused := grants.Refusal(argv, groundContext(args[2]),
				func(a []string) policy.Action { return engine.FileAction(policy.Argv(a), policy.CredentialRequest{}) },
				func(name string) bool { return engine.EvaluateAwsProfile(name) != policy.Deny })
			return nullableString(refusal, refused), nil
		})
	}
	registry["grantScript"] = grantScriptFn
	registry["queueScript"] = queueScriptFn
	registry["alertScript"] = alertScriptFn
	registry["askScript"] = askScriptFn
	registry["askValidate"] = func(args []any) (any, error) { return validateResult(args[0]), nil }
	registry["askUnsafeSweep"] = func(args []any) (any, error) {
		return sweep(args, func(cp rune) bool {
			_, bad := asks.Validate(validateObject("t", string(cp)))
			return bad != ""
		})
	}
	registry["askTitleSweep"] = func(args []any) (any, error) {
		return sweep(args, func(cp rune) bool {
			_, bad := asks.Validate(validateObject(string(cp), ""))
			return bad != ""
		})
	}
	registry["auditEscapeSweep"] = func(args []any) (any, error) {
		return sweep(args, func(cp rune) bool {
			e := object("timestamp", "t", "requestId", float64(1), "action", string(cp), "decision", "allow", "decisionReason", "r", "mode", "normal")
			plain, _ := jscompat.Marshal(e)
			encoded, _ := audit.Encode(entryOf(e))
			return plain != encoded
		})
	}
	registry["repeatDays"] = func(args []any) (any, error) { return repeatasks.Days(args[0]), nil }
	registry["shapeOf"] = func(args []any) (any, error) {
		argv, err := stringSlice(args[0])
		if err != nil || len(argv) == 0 {
			return nil, errArgs
		}
		return repeatasks.Shape(argv), nil
	}
	registry["clampArgv"] = func(args []any) (any, error) {
		argv, err := stringSlice(args[0])
		if err != nil {
			return nil, err
		}
		clamped, truncated := repeatasks.ClampArgv(argv)
		return object("argv", stringList(clamped), "truncated", truncated), nil
	}
	registry["decidedAsk"] = func(args []any) (any, error) {
		line, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		since, err := num(args, 1)
		if err != nil {
			return nil, err
		}
		d := repeatasks.DecidedAsk(line, since)
		if d == nil {
			return nil, nil
		}
		o := object("at", d.At, "stamp", d.Stamp, "kind", d.Kind, "argv", stringList(d.Argv), "truncated", d.Truncated, "command", d.Command, "creds", stringList(d.Creds))
		for _, kv := range [][2]string{{"profile", d.Profile}, {"awsProfile", d.AwsProfile}, {"awsAccountId", d.AwsAccountID}, {"awsRoleName", d.AwsRoleName}} {
			if kv[1] != "" {
				o.Set(kv[0], kv[1])
			}
		}
		if d.Session != nil {
			s := object("status", d.Session.Status)
			if d.Session.ID != "" {
				s.Set("id", d.Session.ID)
			}
			if d.Session.HerdrPane != "" {
				s.Set("herdrPane", d.Session.HerdrPane)
			}
			if d.Session.Claims != "" {
				s.Set("claims", d.Session.Claims)
			}
			o.Set("session", s)
		}
		return o, nil
	}
	registry["repeatAsks"] = func(args []any) (any, error) {
		return withDir(func(dir string) (any, error) {
			engine, err := policyEngineFor(dir, args[0])
			if err != nil {
				return nil, err
			}
			file := filepath.Join(dir, "audit.jsonl")
			if text, ok := args[1].(string); ok {
				if err := os.WriteFile(file, jscompat.ToUTF8(text), 0o600); err != nil {
					return nil, err
				}
			}
			now, err := num(args, 3)
			if err != nil {
				return nil, err
			}
			return repeatasks.Run(file, args[2], engine, classifier, func() int64 { return int64(now) })
		})
	}
	registry["dateParse"] = func(args []any) (any, error) {
		s, err := str(args, 0)
		return jscompat.ParseDate(s), err
	}
	registry["isoString"] = func(args []any) (any, error) {
		ms, err := num(args, 0)
		if err != nil {
			return nil, err
		}
		text, ok := jscompat.ISOString(ms)
		if !ok {
			return nil, errArgs
		}
		return text, nil
	}
	registry["jsonIndent2"] = func(args []any) (any, error) { return jscompat.MarshalIndent2(args[0]) }
}
