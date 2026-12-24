package grants

import (
	"math"
	"sort"
	"strings"
	"unicode"

	"broker/internal/jscompat"
	"broker/internal/policy"
)

const (
	WriteRefused        = "Grants can only be created, edited, extended or revoked by a human on the approval socket."
	ApprovalTypeRefused = "Mode and activity operations are only accepted on the approval socket."
	DurationHelp        = "duration must be 15m, 1h, 8h, until-midnight, indefinite, or a positive integer of milliseconds"
	PendingPatternError = "pending argv is not a pattern (a token contains `*`, `\"`, whitespace, or is empty). Type the pattern explicitly."
	TombstoneCap        = 256
	minute              = 60_000
	maxSafeInteger      = 1<<53 - 1
)

var presets = map[string]float64{"15m": 15 * minute, "1h": 60 * minute, "8h": 480 * minute}

var (
	bootIDRE      = mustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	credNameRE    = mustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	sessionLabel  = mustCompile(`^(?:pid [1-9][0-9]{0,10}|[A-Za-z0-9][A-Za-z0-9._:-]{0,63})$`)
	lineBreakRE   = mustCompile(`[\r\n]`)
	quotedTokenRE = mustCompile(`[*"\\\s]`)
	whitespaceRE  = mustCompile(`\s`)
)

func mustCompile(source string) *jscompat.Regexp {
	re, err := jscompat.Compile(source, "")
	if err != nil {
		panic(err)
	}
	return re
}

func isSafeInteger(f float64) bool {
	return f == math.Trunc(f) && math.Abs(f) <= maxSafeInteger
}

type Expiry struct {
	Valid bool
	Never bool
	At    float64
}

func ExpiryFor(duration any, now float64) Expiry {
	switch d := duration.(type) {
	case string:
		switch d {
		case "indefinite":
			return Expiry{Valid: true, Never: true}
		case "until-midnight":
			return Expiry{Valid: true, At: jscompat.LocalMidnightAfter(now)}
		}
		if ms, ok := presets[d]; ok {
			return Expiry{Valid: true, At: now + ms}
		}
	case float64:
		if d > 0 && isSafeInteger(d) && isSafeInteger(now+d) {
			return Expiry{Valid: true, At: now + d}
		}
	}
	return Expiry{}
}

func ValidCredList(creds any) bool {
	list, ok := creds.([]any)
	if !ok {
		return false
	}
	for _, c := range list {
		name, isString := c.(string)
		if !isString || !credNameRE.Test(name) {
			return false
		}
	}
	return true
}

func strList(creds []string) []any {
	out := make([]any, len(creds))
	for i, c := range creds {
		out[i] = c
	}
	return out
}

func lessUnits(a, b string) bool {
	ua, ub := jscompat.Units(a), jscompat.Units(b)
	for i := 0; i < len(ua) && i < len(ub); i++ {
		if ua[i] != ub[i] {
			return ua[i] < ub[i]
		}
	}
	return len(ua) < len(ub)
}

func SortedUnique(creds []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, c := range creds {
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return lessUnits(out[i], out[j]) })
	return out
}

func credKey(creds []string) string {
	text, _ := jscompat.Marshal(SortedUnique(creds))
	return text
}

type Context struct {
	Profile      *string
	AwsProfile   *string
	AwsAccountID *string
	AwsRoleName  *string
	Creds        []string

	GcpProfile        *string
	GcpServiceAccount *string
	GcpProject        *string
}

func sameOptional(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func SameContext(a, b Context) bool {
	return sameOptional(a.Profile, b.Profile) && sameOptional(a.AwsProfile, b.AwsProfile) &&
		sameOptional(a.AwsAccountID, b.AwsAccountID) && sameOptional(a.AwsRoleName, b.AwsRoleName) &&
		sameOptional(a.GcpProfile, b.GcpProfile) && sameOptional(a.GcpServiceAccount, b.GcpServiceAccount) && sameOptional(a.GcpProject, b.GcpProject) &&
		credKey(a.Creds) == credKey(b.Creds)
}

func SkippedForAutonomous(g Context, autonomous bool) bool {
	return autonomous && (len(g.Creds) > 0 || g.AwsProfile != nil || g.GcpProfile != nil)
}

func IsGrantWrite(body any) bool {
	rec, ok := body.(*jscompat.Object)
	if !ok {
		return false
	}
	if t, has := rec.Get("type"); has {
		if s, isString := t.(string); isString && strings.HasPrefix(s, "grant") {
			return true
		}
	}
	for _, k := range rec.Keys() {
		if strings.HasPrefix(k, "grant") {
			return true
		}
	}
	return false
}

func ExecSocketBlock(body any) string {
	if IsGrantWrite(body) {
		return "grant"
	}
	rec, ok := body.(*jscompat.Object)
	if !ok {
		return ""
	}
	t, _ := rec.Get("type")
	s, isString := t.(string)
	if !isString {
		return ""
	}
	if strings.HasPrefix(s, "mode.") || strings.HasPrefix(s, "activity.") {
		return "approval"
	}
	return ""
}

func ExecSocketRefusal(body any) (string, bool) {
	switch ExecSocketBlock(body) {
	case "grant":
		return WriteRefused, true
	case "approval":
		return ApprovalTypeRefused, true
	}
	return "", false
}

func pendingArgvNeedsExplicitPattern(argv []string) bool {
	for _, token := range argv {
		if token == "" || whitespaceRE.Test(token) || strings.Contains(token, "*") || strings.Contains(token, `"`) {
			return true
		}
	}
	return false
}

func unwritable(r rune) bool {
	return r <= 0x1f || (r >= 0x7f && r <= 0x9f) || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r)
}

func hasUnwritable(token string) bool {
	for _, r := range token {
		if unwritable(r) {
			return true
		}
	}
	return false
}

func ExactPattern(argv []string) (string, bool) {
	if len(argv) == 0 {
		return "", false
	}
	parts := make([]string, 0, len(argv))
	for i, token := range argv {
		if hasUnwritable(token) {
			return "", false
		}
		quoted := token == "" || quotedTokenRE.Test(token)
		if i == 0 && quoted {
			return "", false
		}
		if quoted {
			token = `"` + strings.ReplaceAll(strings.ReplaceAll(token, `\`, `\\`), `"`, `\"`) + `"`
		}
		parts = append(parts, token)
	}
	return strings.Join(parts, " "), true
}

func textError(match any, note any) string {
	s, isString := match.(string)
	if !isString || jscompat.Trim(s) == "" || jscompat.Len(s) > 500 || lineBreakRE.Test(s) {
		return "match must be a single-line, non-empty string of at most 500 chars"
	}
	if star, bad := policy.StarStarError(s); bad {
		return star
	}
	if opened := policy.CanariesOpenedBy(s); len(opened) > 0 {
		return "pattern would allow-list bypass canaries: " + strings.Join(opened, ", ")
	}
	if n, ok := note.(string); ok && jscompat.Len(n) <= 200 {
		return ""
	}
	return "note must be a string of at most 200 chars"
}

func TextError(match, note any) string { return textError(match, note) }

func undefined(v any) bool {
	if v == nil {
		return false
	}
	_, ok := v.(jscompat.Undefined)
	return ok
}

func truthyString(v any) bool {
	s, ok := v.(string)
	return ok && s != ""
}

func contextError(profile, awsProfile, accountID, roleName, creds any) string {
	for _, v := range []any{profile, awsProfile} {
		if undefined(v) {
			continue
		}
		if !truthyString(v) {
			return "profile and awsProfile must be non-empty strings"
		}
	}
	if !ValidCredList(creds) {
		return "creds must be a list of names matching /^[A-Za-z_][A-Za-z0-9_]*$/"
	}
	hasProfile := truthyString(profile)
	if hasProfile != (len(creds.([]any)) > 0) {
		return "profile and creds must be given together"
	}
	if truthyString(awsProfile) {
		if !truthyString(accountID) || !truthyString(roleName) {
			return "AWS grant must record the account id and role name"
		}
	} else if !undefined(accountID) || !undefined(roleName) {
		return "account and role require an AWS profile"
	}
	return ""
}

func gcpContextError(awsProfile, gcpProfile, serviceAccount, project any) string {
	if undefined(gcpProfile) {
		if !undefined(serviceAccount) || !undefined(project) {
			return "service account and project require a GCP profile"
		}
		return ""
	}
	if !truthyString(gcpProfile) {
		return "gcpProfile must be a non-empty string"
	}
	if truthyString(awsProfile) {
		return "a grant cannot carry both an AWS profile and a GCP profile"
	}
	if !truthyString(serviceAccount) || !truthyString(project) {
		return "GCP grant must record the service account and project"
	}
	return ""
}

func ContextError(profile, awsProfile, accountID, roleName, creds any) string {
	return contextError(profile, awsProfile, accountID, roleName, creds)
}

func probeArgvs(match string) [][]string {
	parsed := policy.ParsePattern(match)
	tokens := parsed.Tokens
	if parsed.Failed() {
		tokens = nil
	}
	isRest := func(t policy.PatternToken) bool { return !t.Quoted && t.Text == "**" }
	build := func(oneStar bool) []string {
		out := []string{}
		for _, token := range tokens {
			if isRest(token) {
				if oneStar {
					out = append(out, "x")
				}
				continue
			}
			if !token.Quoted && strings.Contains(token.Text, "*") {
				out = append(out, strings.ReplaceAll(token.Text, "*", "x"))
			} else {
				out = append(out, token.Text)
			}
		}
		return out
	}
	forms := [][]string{build(true)}
	for _, t := range tokens {
		if isRest(t) {
			forms = append(forms, build(false))
			break
		}
	}
	return forms
}

func fileDenyError(match string, fileAction func([]string) policy.Action) string {
	for _, argv := range probeArgvs(match) {
		if fileAction(argv) == policy.Deny {
			shown := "(empty)"
			if len(argv) > 0 {
				shown = strings.Join(argv, " ")
			}
			return "pattern is denied by policy (" + shown + "). A grant cannot widen a file deny"
		}
	}
	return ""
}

func Refusal(argv []string, ctx Context, fileAction func([]string) policy.Action, awsAllowed func(string) bool) (string, bool) {
	match, ok := ExactPattern(argv)
	if !ok {
		return "this exact command cannot be written as a grant pattern", true
	}
	if e := textError(match, ""); e != "" {
		return e, true
	}
	if e := fileDenyError(match, fileAction); e != "" {
		return e, true
	}
	if e := contextError(optAny(ctx.Profile), optAny(ctx.AwsProfile), optAny(ctx.AwsAccountID), optAny(ctx.AwsRoleName), strList(ctx.Creds)); e != "" {
		return e, true
	}
	if e := gcpContextError(optAny(ctx.AwsProfile), optAny(ctx.GcpProfile), optAny(ctx.GcpServiceAccount), optAny(ctx.GcpProject)); e != "" {
		return e, true
	}
	if ctx.AwsProfile != nil && *ctx.AwsProfile != "" && !awsAllowed(*ctx.AwsProfile) {
		return "AWS profile '" + *ctx.AwsProfile + "' is not permitted by policy", true
	}
	if policy.StrictArgvMatches(argv, match, false) {
		return "", false
	}
	return "the exact pattern does not match its own command", true
}

func optAny(s *string) any {
	if s == nil {
		return jscompat.Undefined{}
	}
	return *s
}

func ScopePhrase(g *jscompat.Object) string {
	session, has := g.Get("session")
	if !has {
		return "all sessions"
	}
	if s, isString := session.(string); isString && s == "*" {
		return "all sessions"
	}
	pin, ok := session.(*jscompat.Object)
	if !ok {
		if truthy(session) {
			return "session"
		}
		return "all sessions"
	}
	if ended, _ := pin.Get("ended"); truthy(ended) {
		return "session ended"
	}
	label := ""
	if l, _ := pin.Get("label"); truthyString(l) {
		label = " " + l.(string)
	}
	mismatch := ""
	if m, _ := pin.Get("mismatch"); truthy(m) {
		mismatch = " ID mismatch"
	}
	return "session" + label + mismatch
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	}
	return true
}

func Canon(s string) string {
	return strings.ReplaceAll(jscompat.ToLower(s), "-", "_")
}
