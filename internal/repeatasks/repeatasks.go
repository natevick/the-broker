package repeatasks

import (
	"bufio"
	"errors"
	"io"
	"math"
	"os"
	"sort"
	"strings"

	"broker/internal/grants"
	"broker/internal/jscompat"
	"broker/internal/policy"
	"broker/internal/readclass"
)

const (
	DefaultDays       = 7
	MaxDays           = 30
	MaxGroups         = 50
	maxShapes         = 2000
	maxCommandsShape  = 2000
	examples          = 5
	dayMs             = 86_400_000
	maxTokenBytes     = 2000
	maxArgvBytes      = 8000
	maxActionChars    = 64_000
	maxExampleChars   = 500
	maxCommandChars   = 2000
	maxLabelChars     = 128
	maxCreds          = 32
	TruncatedRefusal  = "command too long to grant exactly"
	approvedPrefixOne = "Approved by the operator"
	approvedPrefixTwo = "APPROVED once — Allow Always refused"
)

type Policy interface {
	readclass.Policy
}

type Session struct {
	ID        string
	Status    string
	HerdrPane string
	Claims    string
}

func (s *Session) object() *jscompat.Object {
	o := jscompat.NewObject()
	o.Set("status", s.Status)
	if s.ID != "" {
		o.Set("id", s.ID)
	}
	if s.HerdrPane != "" {
		o.Set("herdrPane", s.HerdrPane)
	}
	if s.Claims != "" {
		o.Set("claims", s.Claims)
	}
	return o
}

type Decided struct {
	At           float64
	Stamp        string
	Kind         string
	Argv         []string
	Truncated    bool
	Command      string
	Creds        []string
	Profile      string
	AwsProfile   string
	AwsAccountID string
	AwsRoleName  string
	Session      *Session
}

type commandEntry struct {
	command string
	count   int
	latest  *Decided
}

type acc struct {
	shape      string
	count      int
	approved   int
	denied     int
	timedOut   int
	first      float64
	firstStamp string
	commands   []*commandEntry
	byCommand  map[string]*commandEntry
	latest     *Decided
}

func Days(value any) float64 {
	f, ok := value.(float64)
	if !ok {
		return DefaultDays
	}
	n := math.Floor(f)
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return DefaultDays
	}
	return math.Min(MaxDays, math.Max(1, n))
}

func Shape(argv []string) string {
	tokens := policy.AllowAlwaysTokens(argv)
	if tokens == nil {
		tokens = []string{argv[0]}
		taken := 0
		for _, token := range argv[1:] {
			if !strings.HasPrefix(token, "-") && taken < 2 {
				tokens = append(tokens, token)
				taken++
			}
		}
	}
	return jscompat.Slice(strings.Join(tokens, " "), 0, 200)
}

func Kind(e *jscompat.Object) string {
	if v, _ := e.Get("sudo"); v == true {
		return ""
	}
	if _, has := e.Get("bytes"); has {
		return ""
	}
	if _, has := e.Get("sha256"); has {
		return ""
	}
	rv, _ := e.Get("decisionReason")
	reason, ok := rv.(string)
	if !ok {
		return ""
	}
	decision, _ := e.Get("decision")
	switch {
	case decision == "allow" && (strings.HasPrefix(reason, approvedPrefixOne) || strings.HasPrefix(reason, approvedPrefixTwo)):
		return "approved"
	case decision == "denied" && reason == "Denied by the operator":
		return "denied"
	case decision == "timeout" && reason == "No response within timeout":
		return "timedOut"
	}
	return ""
}

func strings_(v any) ([]string, bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(list))
	for i, item := range list {
		s, isString := item.(string)
		if !isString {
			return nil, false
		}
		out[i] = s
	}
	return out, true
}

func text(v any) string {
	s, ok := v.(string)
	if !ok || s == "" {
		return ""
	}
	return jscompat.Slice(s, 0, maxLabelChars)
}

func ClampArgv(raw []string) ([]string, bool) {
	argv := []string{}
	bytes := 0
	truncated := false
	for _, token := range raw {
		piece := token
		encoded := jscompat.ToUTF8(piece)
		if len(encoded) > maxTokenBytes {
			piece = jscompat.DecodeUTF8(encoded[:maxTokenBytes])
			truncated = true
		}
		size := len(jscompat.ToUTF8(piece)) + 1
		if bytes+size > maxArgvBytes {
			truncated = true
			break
		}
		bytes += size
		argv = append(argv, piece)
	}
	return argv, truncated
}

func clampText(value string, max int) string {
	if jscompat.Len(value) > max {
		return jscompat.Slice(value, 0, max-1) + "…"
	}
	return value
}

func sessionOf(v any) *Session {
	raw, ok := v.(*jscompat.Object)
	if !ok {
		return nil
	}
	get := func(k string) any { x, _ := raw.Get(k); return x }
	status := text(get("status"))
	if status == "" {
		return nil
	}
	return &Session{Status: status, ID: text(get("id")), HerdrPane: text(get("herdrPane")), Claims: text(get("claims"))}
}

func DecidedAsk(line string, since float64) *Decided {
	parsed, err := jscompat.Parse(line)
	if err != nil {
		return nil
	}
	e, ok := parsed.(*jscompat.Object)
	if !ok {
		return nil
	}
	get := func(k string) any { x, _ := e.Get(k); return x }
	kind := Kind(e)
	stamp := text(get("timestamp"))
	action, _ := get("action").(string)
	if kind == "" || stamp == "" || action == "" {
		return nil
	}
	at := jscompat.ParseDate(stamp)
	if math.IsNaN(at) || at < since {
		return nil
	}
	oversized := jscompat.Len(action) > maxActionChars
	raw, hasArgv := strings_(get("argv"))
	if !hasArgv {
		source := action
		if oversized {
			source = jscompat.Slice(action, 0, maxActionChars)
		}
		raw = policy.CommandArgv(policy.Line(source))
	}
	argv, cut := ClampArgv(raw)
	if len(argv) == 0 || argv[0] == "" {
		return nil
	}
	truncated := cut || oversized
	command := strings.Join(argv, " ")
	if truncated {
		command += " …"
	}
	stampISO, valid := jscompat.ISOString(at)
	if !valid {
		return nil
	}
	creds := []string{}
	if list, ok := strings_(get("credentials")); ok {
		for i, name := range list {
			if i >= maxCreds {
				break
			}
			creds = append(creds, jscompat.Slice(name, 0, maxLabelChars))
		}
	}
	return &Decided{
		At: at, Stamp: stampISO, Kind: kind, Argv: argv, Truncated: truncated, Command: command, Creds: creds,
		Profile: text(get("profile")), AwsProfile: text(get("awsProfile")), AwsAccountID: text(get("awsAccountId")), AwsRoleName: text(get("awsRoleName")),
		Session: sessionOf(get("session")),
	}
}

type groups struct {
	order []*acc
	byKey map[string]*acc
}

func (g *groups) add(d *Decided) bool {
	shape := Shape(d.Argv)
	a := g.byKey[shape]
	if a == nil {
		if len(g.order) >= maxShapes {
			return false
		}
		a = &acc{shape: shape, first: d.At, firstStamp: d.Stamp, byCommand: map[string]*commandEntry{}, latest: d}
		g.byKey[shape] = a
		g.order = append(g.order, a)
	}
	a.count++
	switch d.Kind {
	case "approved":
		a.approved++
	case "denied":
		a.denied++
	case "timedOut":
		a.timedOut++
	}
	if d.At < a.first {
		a.first = d.At
		a.firstStamp = d.Stamp
	}
	if d.At >= a.latest.At {
		a.latest = d
	}
	if seen := a.byCommand[d.Command]; seen != nil {
		seen.count++
		if d.At >= seen.latest.At {
			seen.latest = d
		}
	} else if len(a.commands) < maxCommandsShape {
		entry := &commandEntry{command: d.Command, count: 1, latest: d}
		a.commands = append(a.commands, entry)
		a.byCommand[d.Command] = entry
	}
	return true
}

func mostAsked(a *acc) (int, *Decided) {
	var best *commandEntry
	for _, entry := range a.commands {
		if best == nil || entry.count > best.count || (entry.count == best.count && entry.latest.At > best.latest.At) {
			best = entry
		}
	}
	if best == nil {
		return 1, a.latest
	}
	return best.count, best.latest
}

func basename(p string) string {
	end := len(p)
	for end > 0 && p[end-1] == '/' {
		end--
	}
	p = p[:end]
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}

func optionalString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func present(a *acc, pol Policy, classifier *readclass.Classifier) *jscompat.Object {
	argvCount, d := mostAsked(a)
	read := classifier.AutoReadFor(pol, d.Argv, readclass.Request{Credentials: d.Creds, Profile: optionalString(d.Profile), AwsProfile: d.AwsProfile})
	refusal, refused := "", false
	if d.Truncated {
		refusal, refused = TruncatedRefusal, true
	} else {
		ctx := grants.Context{Profile: optionalString(d.Profile), AwsProfile: optionalString(d.AwsProfile), AwsAccountID: optionalString(d.AwsAccountID), AwsRoleName: optionalString(d.AwsRoleName), Creds: d.Creds}
		refusal, refused = grants.Refusal(d.Argv, ctx,
			func(argv []string) policy.Action {
				return pol.FileAction(policy.Argv(argv), policy.CredentialRequest{})
			},
			func(name string) bool { return pol.EvaluateAwsProfile(name) != policy.Deny })
	}
	ranked := append([]*commandEntry{}, a.commands...)
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].count > ranked[j].count })
	if len(ranked) > examples {
		ranked = ranked[:examples]
	}
	exampleList := make([]any, len(ranked))
	for i, entry := range ranked {
		o := jscompat.NewObject()
		o.Set("command", clampText(entry.command, maxExampleChars))
		o.Set("count", float64(entry.count))
		exampleList[i] = o
	}
	argv := make([]any, len(d.Argv))
	for i, t := range d.Argv {
		argv[i] = t
	}
	creds := make([]any, len(d.Creds))
	for i, c := range d.Creds {
		creds[i] = c
	}
	out := jscompat.NewObject()
	out.Set("shape", a.shape)
	out.Set("tool", basename(d.Argv[0]))
	out.Set("count", float64(a.count))
	out.Set("approved", float64(a.approved))
	out.Set("denied", float64(a.denied))
	out.Set("timedOut", float64(a.timedOut))
	out.Set("firstAt", a.firstStamp)
	out.Set("lastAt", a.latest.Stamp)
	out.Set("distinctCommands", float64(len(a.commands)))
	out.Set("examples", exampleList)
	out.Set("argv", argv)
	out.Set("argvCount", float64(argvCount))
	out.Set("truncated", d.Truncated)
	out.Set("latestCommand", clampText(a.latest.Command, maxCommandChars))
	out.Set("creds", creds)
	if d.Profile != "" {
		out.Set("profile", d.Profile)
	}
	if d.AwsProfile != "" {
		out.Set("awsProfile", d.AwsProfile)
	}
	if d.Session != nil {
		out.Set("session", d.Session.object())
	}
	out.Set("autoNow", !read.IsRefused())
	if read.IsRefused() {
		out.Set("autoRefusal", read.Refused)
	}
	out.Set("grantable", !refused)
	if refused && refusal != "" {
		out.Set("grantRefusal", refusal)
	}
	return out
}

func Run(auditPath string, daysIn any, pol Policy, classifier *readclass.Classifier, nowMs func() int64) (*jscompat.Object, error) {
	days := Days(daysIn)
	since := float64(nowMs()) - days*dayMs
	g := &groups{byKey: map[string]*acc{}}
	total := 0
	file, err := os.Open(auditPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return result(days, total, nil), nil
		}
		return nil, err
	}
	defer file.Close()
	if err := eachLine(file, func(line string) {
		if !strings.Contains(line, "by the operator") && !strings.Contains(line, "No response within timeout") && !strings.Contains(line, "APPROVED once") {
			return
		}
		if d := DecidedAsk(line, since); d != nil && g.add(d) {
			total++
		}
	}); err != nil {
		return nil, err
	}
	ranked := append([]*acc{}, g.order...)
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].count != ranked[j].count {
			return ranked[i].count > ranked[j].count
		}
		return ranked[i].latest.At > ranked[j].latest.At
	})
	if len(ranked) > MaxGroups {
		ranked = ranked[:MaxGroups]
	}
	presented := make([]any, len(ranked))
	for i, a := range ranked {
		presented[i] = present(a, pol, classifier)
	}
	return result(days, total, presented), nil
}

func result(days float64, total int, groups []any) *jscompat.Object {
	if groups == nil {
		groups = []any{}
	}
	o := jscompat.NewObject()
	o.Set("days", days)
	o.Set("total", float64(total))
	o.Set("groups", groups)
	return o
}

func eachLine(r io.Reader, fn func(string)) error {
	reader := bufio.NewReaderSize(r, 1<<16)
	var pending []byte
	flush := func() {
		fn(jscompat.DecodeUTF8(pending))
		pending = pending[:0]
	}
	for {
		b, err := reader.ReadByte()
		if err != nil {
			if err == io.EOF {
				if len(pending) > 0 {
					flush()
				}
				return nil
			}
			return err
		}
		switch b {
		case '\n':
			flush()
		case '\r':
			if next, err := reader.Peek(1); err == nil && next[0] == '\n' {
				_, _ = reader.ReadByte()
			}
			flush()
		default:
			pending = append(pending, b)
		}
	}
}
