package policy

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"

	"broker/internal/jscompat"
)

type CredentialRequest struct {
	Credentials []string
	Profile     string
	HasProfile  bool
}

type validated struct {
	def              any
	rules            []any
	awsProfiles      *jscompat.Object
	gcpProfiles      any
	autoApproveReads any
}

type Engine struct {
	path         string
	log          io.Writer
	mu           sync.Mutex
	runtimeRules []any
	validated    *validated
	signature    string
	hasSignature bool
	errors       []string
}

func NewEngine(path string, log io.Writer) *Engine {
	if log == nil {
		log = io.Discard
	}
	return &Engine{path: path, log: log}
}

func (e *Engine) logln(msg string) { fmt.Fprintln(e.log, msg) }

func (e *Engine) readRaw() (string, string, error) {
	st, err := os.Stat(e.path)
	if err != nil {
		return "", "", err
	}
	data, err := os.ReadFile(e.path)
	if err != nil {
		return "", "", err
	}
	mtimeMs := float64(st.ModTime().Unix())*1000 + float64(st.ModTime().Nanosecond())/1e6
	return jscompat.DecodeUTF8(data), strconv.FormatInt(st.Size(), 10) + ":" + jscompat.FormatNumber(mtimeMs), nil
}

func (e *Engine) refresh() {
	raw, signature, err := e.readRaw()
	if err != nil {
		msg := "[policy] FATAL: cannot read policy at " + e.path + ": " + NodeFSMessage(err)
		e.errors = []string{msg}
		e.logln(msg)
		if e.validated == nil {
			e.logln("[policy] No previously-validated policy — FAILING CLOSED (deny all).")
		}
		return
	}
	if e.validated != nil && e.hasSignature && e.signature == signature {
		return
	}
	config, err := loadYAML(raw)
	if err != nil {
		e.adoptOrReject(signature, []string{"[policy] INVALID: YAML parse failed: " + err.Error()})
		return
	}
	candidate := buildCandidate(config)
	if errs := lint(candidate); len(errs) > 0 {
		e.adoptOrReject(signature, errs)
		return
	}
	e.validated = candidate
	e.signature, e.hasSignature = signature, true
	e.errors = nil
}

func (e *Engine) adoptOrReject(signature string, errs []string) {
	e.errors = errs
	for _, msg := range errs {
		e.logln(msg)
	}
	if e.validated != nil {
		e.logln("[policy] Candidate policy REJECTED — keeping the previously-validated policy in effect.")
	} else {
		e.logln("[policy] No previously-validated policy — FAILING CLOSED (deny all) until a valid policy loads.")
	}
	e.signature, e.hasSignature = signature, true
}

func buildCandidate(config any) *validated {
	rules := []any{}
	if arr, ok := prop(config, "rules").([]any); ok {
		rules = arr
	}
	aws := jscompat.NewObject()
	switch x := prop(config, "aws_profiles").(type) {
	case *jscompat.Object:
		aws = x
	case []any:
		for i, v := range x {
			aws.Set(strconv.Itoa(i), v)
		}
	}
	return &validated{def: prop(config, "default"), rules: rules, awsProfiles: aws, gcpProfiles: prop(config, "gcp_profiles"), autoApproveReads: prop(config, "autoApproveReads")}
}

func lint(p *validated) []string {
	errs := []string{}
	if p.def == "allow" {
		errs = append(errs, "[policy] INVALID: `default: allow` is forbidden — default must be `ask` or `deny`.")
	} else if p.def != "ask" && p.def != "deny" {
		errs = append(errs, "[policy] INVALID: `default` must be `ask` or `deny` (got "+jsonOf(p.def)+").")
	}
	if _, isBool := p.autoApproveReads.(bool); !isUndefined(p.autoApproveReads) && !isBool {
		errs = append(errs, "[policy] INVALID: `autoApproveReads` must be true or false (got "+jsonOf(p.autoApproveReads)+").")
	}
	for _, canary := range canaryCommands {
		if resolve(p, Line(canary)) == "allow" {
			errs = append(errs, `[policy] INVALID: canary "`+canary+`" resolves to ALLOW — this policy has a bypass hole. Fix the rule that allow-lists it.`)
		}
	}
	grantsGit := false
	for _, rule := range p.rules {
		if match, ok := prop(rule, "match").(string); ok && strings.HasPrefix(match, "git") {
			grantsGit = true
			break
		}
	}
	if grantsGit {
		for _, canary := range gitExecDenyCanaries {
			if got := resolve(p, Line(canary)); got != "deny" {
				errs = append(errs, `[policy] INVALID: canary "`+canary+`" must resolve to DENY (got `+strOf(got)+`) — git -c/--config/--exec/--exec-path/--upload-pack/--receive-pack run code.`)
			}
		}
	}
	for i, rule := range p.rules {
		errs = append(errs, lintRule(rule, i)...)
	}
	for _, name := range p.awsProfiles.Keys() {
		action, _ := p.awsProfiles.Get(name)
		if !isAction(action) {
			errs = append(errs, `[policy] INVALID: aws_profiles["`+name+`"] must be allow|ask|deny (got `+jsonOf(action)+`).`)
		}
		if strings.ContainsAny(name, "*?") {
			errs = append(errs, `[policy] INVALID: aws_profiles["`+name+`"] contains a wildcard — AWS profiles are matched exactly, never globbed.`)
		}
		if jscompat.Trim(name) == "" {
			errs = append(errs, "[policy] INVALID: aws_profiles has an empty profile name.")
		}
	}
	errs = append(errs, lintGcpProfiles(p.gcpProfiles)...)
	return errs
}

func lintRule(rule any, i int) []string {
	idx := strconv.Itoa(i)
	if !isObjectLike(rule) {
		return []string{"[policy] INVALID: rule[" + idx + "] must be { match: <string>, action: allow|ask|deny }."}
	}
	errs := []string{}
	action := prop(rule, "action")
	if !isAction(action) {
		errs = append(errs, "[policy] INVALID: rule["+idx+"] action must be allow|ask|deny (got "+jsonOf(action)+").")
	}
	if match, ok := prop(rule, "match").(string); ok {
		var star string
		var bad bool
		if action == "deny" {
			if star, bad = DenyQuoteError(match); !bad {
				star, bad = StarStarError(match)
			}
		} else {
			star, bad = StarStarError(match)
		}
		if bad {
			errs = append(errs, "[policy] INVALID: rule["+idx+"] ("+jsonOf(match)+"): "+star+".")
		}
		if open, isOpen := OpenAllowError(match); isOpen && action == "allow" {
			errs = append(errs, "[policy] INVALID: rule["+idx+"] ("+jsonOf(match)+"): "+open+".")
		}
	} else {
		errs = append(errs, "[policy] INVALID: rule["+idx+"] match must be a string.")
	}
	errs = append(errs, exactNameListErrors(rule, i, "creds")...)
	errs = append(errs, exactNameListErrors(rule, i, "profiles")...)
	errs = append(errs, optionsErrors(rule, i)...)
	if has(rule, "nocase") {
		if _, isBool := prop(rule, "nocase").(bool); !isBool || action != "deny" {
			errs = append(errs, "[policy] INVALID: rule["+idx+"] nocase is only allowed as a boolean on deny rules.")
		}
	}
	if has(rule, "argv") {
		if _, isBool := prop(rule, "argv").(bool); !isBool || action != "deny" {
			errs = append(errs, "[policy] INVALID: rule["+idx+"] argv is only allowed as a boolean on deny rules.")
		}
	}
	if has(rule, "message") {
		message, isText := prop(rule, "message").(string)
		if !isText || message == "" || unprintable.Test(message) || action != "deny" {
			errs = append(errs, "[policy] INVALID: rule["+idx+"] message is only allowed as a printable string on deny rules.")
		}
	}
	if has(rule, "cwd_prefixes") {
		errs = append(errs, "[policy] INVALID: rule["+idx+"] ("+jsonOf(prop(rule, "match"))+") has cwd_prefixes, which is no longer supported. Brokered commands always run in the broker's empty pinned directory and never accept a caller cwd. Delete the key and pass directories as absolute-path arguments (terraform -chdir=/abs/dir, fly deploy /abs/dir, git -C /abs/dir).")
	}
	return errs
}

func exactNameListErrors(rule any, i int, field string) []string {
	value := prop(rule, field)
	if isUndefined(value) {
		return nil
	}
	where := "rule[" + strconv.Itoa(i) + "] (" + jsonOf(prop(rule, "match")) + ") " + field
	if action := prop(rule, "action"); action != "allow" {
		return []string{"[policy] INVALID: " + where + " is only allowed on allow rules (this rule is " + strOf(action) + ")."}
	}
	list, ok := value.([]any)
	if !ok {
		return []string{"[policy] INVALID: " + where + " must be a list of exact names."}
	}
	errs := []string{}
	for _, entry := range list {
		name, isText := entry.(string)
		switch {
		case !isText || jscompat.Trim(name) == "":
			errs = append(errs, "[policy] INVALID: "+where+" has an empty or non-string entry.")
		case strings.ContainsAny(name, "*?"):
			errs = append(errs, "[policy] INVALID: "+where+` entry "`+name+`" contains a wildcard; names are matched exactly.`)
		}
	}
	return errs
}

func optionsErrors(rule any, i int) []string {
	if !has(rule, "options") {
		return nil
	}
	where := "rule[" + strconv.Itoa(i) + "] (" + jsonOf(prop(rule, "match")) + ") options"
	if prop(rule, "action") != "allow" {
		return []string{"[policy] INVALID: " + where + " is only allowed on allow rules."}
	}
	options := prop(rule, "options")
	_, isList := options.([]any)
	entries, isObj := props(options)
	if !isObj || isList {
		return []string{"[policy] INVALID: " + where + " must be a map of --option to switch or a value pattern."}
	}
	errs := []string{}
	if match, ok := prop(rule, "match").(string); ok {
		parsed := ParsePattern(match)
		if !parsed.Failed() {
			for _, t := range parsed.Tokens {
				if strings.HasPrefix(t.Text, "-") {
					errs = append(errs, "[policy] INVALID: "+where+": with options, match names positionals only; list options under options.")
					break
				}
			}
		}
	}
	for _, name := range entries.Keys() {
		spec, _ := entries.Get(name)
		if !optionName.Test(name) {
			errs = append(errs, "[policy] INVALID: "+where+` key "`+name+`" must be a long option like --repo.`)
			continue
		}
		if spec == "switch" {
			continue
		}
		ok := false
		if text, isText := spec.(string); isText && text != "" {
			parsed := ParsePattern(text)
			ok = !parsed.Failed() && len(parsed.Tokens) == 1 && (parsed.Tokens[0].Quoted || parsed.Tokens[0].Text != "**")
		}
		if !ok {
			errs = append(errs, "[policy] INVALID: "+where+" "+name+" must be switch or one value pattern token (not **).")
		}
	}
	return errs
}

func matches(c Command, rule any) bool {
	obj, ok := rule.(*jscompat.Object)
	if !ok {
		return false
	}
	match, ok := obj.Get("match")
	pattern, isText := match.(string)
	if !ok || !isText {
		return false
	}
	action := prop(obj, "action")
	if action == "deny" && prop(obj, "argv") == true {
		return StrictArgvMatches(c.Args(), pattern, false)
	}
	if action == "deny" {
		nocase := prop(obj, "nocase") == true
		if nocase && strings.Contains(jscompat.ToLower(pattern), "config") && isGitConfigRead(c.Args()) {
			return false
		}
		joined := c.Joined()
		if nocase {
			joined = jscompat.ToLower(joined)
			pattern = jscompat.ToLower(pattern)
		}
		return broadMatches(joined, pattern)
	}
	if action != "allow" && action != "ask" {
		return false
	}
	if action == "allow" {
		if _, isObj := props(prop(obj, "options")); isObj {
			named, _ := prop(obj, "options").(*jscompat.Object)
			return OptionsArgvMatches(c.Args(), pattern, named)
		}
	}
	return StrictArgvMatches(c.Args(), pattern, action == "allow")
}

func resolve(p *validated, c Command) any {
	if builtinDeny(c) {
		return "deny"
	}
	rc := forRuleMatching(c)
	for _, rule := range p.rules {
		if matches(rc, rule) {
			return prop(rule, "action")
		}
	}
	return p.def
}

func grantsCredentials(rule any, req CredentialRequest) bool {
	if len(req.Credentials) == 0 {
		return true
	}
	creds, _ := prop(rule, "creds").([]any)
	for _, requested := range req.Credentials {
		if !listHas(creds, requested) {
			return false
		}
	}
	switch profiles := prop(rule, "profiles").(type) {
	case jscompat.Undefined:
		return true
	case []any:
		return req.HasProfile && listHas(profiles, req.Profile)
	}
	return false
}

func listHas(list []any, want string) bool {
	for _, item := range list {
		if s, ok := item.(string); ok && s == want {
			return true
		}
	}
	return false
}

func (e *Engine) fileAction(c Command, req CredentialRequest) Action {
	e.refresh()
	if e.validated == nil {
		return Deny
	}
	if builtinDeny(c) {
		return Deny
	}
	rc := forRuleMatching(c)
	var fileRule any
	for _, r := range e.validated.rules {
		if matches(rc, r) {
			fileRule = r
			break
		}
	}
	raw := e.validated.def
	if fileRule != nil {
		raw = prop(fileRule, "action")
	}
	if !isAction(raw) {
		return Deny
	}
	if raw == "allow" && fileRule != nil && !grantsCredentials(fileRule, req) {
		return Ask
	}
	return raw.(string)
}

func (e *Engine) FileAction(c Command, req CredentialRequest) Action {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.fileAction(c, req)
}

func (e *Engine) DenyMessage(c Command) (string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.refresh()
	if e.validated == nil {
		return "", false
	}
	rc := forRuleMatching(c)
	for _, r := range e.validated.rules {
		if matches(rc, r) {
			if prop(r, "action") == "deny" {
				if message, ok := prop(r, "message").(string); ok {
					return message, true
				}
			}
			return "", false
		}
	}
	return "", false
}

func (e *Engine) AskFromDefault(c Command) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.refresh()
	if e.validated == nil || builtinDeny(c) {
		return false
	}
	rc := forRuleMatching(c)
	for _, r := range e.validated.rules {
		if matches(rc, r) {
			return false
		}
	}
	return e.validated.def == "ask"
}

func (e *Engine) Evaluate(c Command, req CredentialRequest) Action {
	e.mu.Lock()
	defer e.mu.Unlock()
	action := e.fileAction(c, req)
	if action == Deny || e.validated == nil {
		return Deny
	}
	rc := forRuleMatching(c)
	for _, r := range e.runtimeRules {
		if matches(rc, r) && grantsCredentials(r, req) {
			return Allow
		}
	}
	return action
}

func (e *Engine) AutoApproveReads() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.refresh()
	return e.validated != nil && e.validated.autoApproveReads == true
}

func (e *Engine) EvaluateAwsProfile(name string) Action {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.refresh()
	if e.validated == nil {
		return Deny
	}
	if action, ok := e.validated.awsProfiles.Get(name); ok && isAction(action) {
		return action.(string)
	}
	return Deny
}

func (e *Engine) PreviewAllowRule(pattern string) Install {
	if reason, refused := AllowRuleRefusal(pattern); refused {
		return Install{Installed: false, Reason: reason}
	}
	return Install{Installed: true, Reason: pattern}
}

func (e *Engine) AddAllowRule(pattern string) Install {
	reason, refused := AllowRuleRefusal(pattern)
	if refused {
		e.mu.Lock()
		e.logln("[policy] REFUSED runtime allow-rule " + jsonOf(pattern) + " — " + reason + ".")
		e.mu.Unlock()
		return Install{Installed: false, Reason: reason}
	}
	rule := jscompat.NewObject()
	rule.Set("match", pattern)
	rule.Set("action", "allow")
	e.mu.Lock()
	e.runtimeRules = append([]any{rule}, e.runtimeRules...)
	e.mu.Unlock()
	return Install{Installed: true, Reason: pattern}
}

type Lint struct {
	OK     bool
	Errors []string
}

func (e *Engine) lintErrors() []string {
	e.refresh()
	return append([]string{}, e.errors...)
}

func (e *Engine) LintErrors() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lintErrors()
}

func (e *Engine) LintStatus() Lint {
	errs := e.LintErrors()
	return Lint{OK: len(errs) == 0, Errors: errs}
}

func (e *Engine) ReloadNow() Lint {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hasSignature = false
	e.signature = ""
	e.refresh()
	return Lint{OK: len(e.errors) == 0, Errors: append([]string{}, e.errors...)}
}

func (e *Engine) LintCandidate(rawYAML string) Lint {
	config, err := loadYAML(rawYAML)
	if err != nil {
		return Lint{Errors: []string{"YAML parse failed: " + err.Error()}}
	}
	if !isObjectLike(config) {
		return Lint{Errors: []string{"policy must be a YAML mapping with `default` and `rules`"}}
	}
	candidate := buildCandidate(config)
	structErrs := []string{}
	if rules, isList := prop(config, "rules").([]any); !isList {
		structErrs = append(structErrs, "`rules` must be a list")
	} else {
		for i, r := range rules {
			_, textMatch := prop(r, "match").(string)
			if !textMatch || !isAction(prop(r, "action")) {
				structErrs = append(structErrs, "rule["+strconv.Itoa(i)+"] must be { match: <string>, action: allow|ask|deny }")
			}
		}
	}
	errs := append(structErrs, lint(candidate)...)
	return Lint{OK: len(errs) == 0, Errors: errs}
}

func (e *Engine) Dump() *jscompat.Object {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.refresh()
	var raw any
	if data, err := os.ReadFile(e.path); err == nil {
		raw = jscompat.DecodeUTF8(data)
	}
	var signature any
	if e.hasSignature {
		signature = e.signature
	}
	errs := make([]any, len(e.errors))
	for i, msg := range e.errors {
		errs[i] = msg
	}
	lintObj := jscompat.NewObject()
	lintObj.Set("ok", len(e.errors) == 0)
	lintObj.Set("errors", errs)
	var enforced any
	if e.validated != nil {
		o := jscompat.NewObject()
		o.Set("default", e.validated.def)
		o.Set("rules", append([]any{}, e.validated.rules...))
		enforced = o
	}
	out := jscompat.NewObject()
	out.Set("path", e.path)
	out.Set("signature", signature)
	out.Set("lint", lintObj)
	out.Set("enforced", enforced)
	out.Set("runtimeRules", append([]any{}, e.runtimeRules...))
	out.Set("raw", raw)
	return out
}
