package grants

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"broker/internal/jscompat"
	"broker/internal/platform"
	"broker/internal/policy"
)

type Hooks struct {
	OnEvent      func(op string, grant *jscompat.Object, requestID *int64)
	AwsAllowed   func(profile string) bool
	AwsIdentity  func(profile string) (accountID, roleName string, ok bool)
	GcpAllowed   func(profile string) bool
	GcpIdentity  func(profile string) (serviceAccount, project string, ok bool)
	FileAction   func(argv []string) policy.Action
	SessionAlive func(pid, starttime int64) bool
}

type Identity struct {
	Pid       float64
	Starttime float64
	BootID    *string
}

type SessionMatch struct {
	Status   string
	Identity *Identity
}

type RequestSession struct {
	Status   string
	Identity *Identity
	ShortID  string
}

type Source struct {
	Action       string
	Argv         []string
	Profile      *string
	AwsProfile   *string
	AwsAccountID *string
	AwsRoleName  *string
	Creds        []string
	Session      *RequestSession

	GcpProfile        *string
	GcpServiceAccount *string
	GcpProject        *string
}

type Reply struct {
	OK     bool
	Grant  *jscompat.Object
	Grants []*jscompat.Object
	Error  string
}

type RevokeResult struct {
	Grant     *jscompat.Object
	Persisted bool
}

func fail(msg string) Reply { return Reply{Error: msg} }

type event struct {
	op        string
	grant     *jscompat.Object
	requestID *int64
}

type Store struct {
	Clock  func() int64
	BootID func() string
	Rand   io.Reader
	Log    io.Writer

	file        string
	hooks       Hooks
	mu          sync.Mutex
	grants      []*jscompat.Object
	tombstones  []string
	unpersisted map[string]bool
	dirty       bool
}

func New(file string, hooks Hooks) *Store {
	return &Store{
		Clock: func() int64 { return time.Now().UnixMilli() },
		BootID: func() string {
			id, err := platform.Current().BootID()
			if err != nil {
				return ""
			}
			return id
		},
		Rand:        rand.Reader,
		Log:         os.Stderr,
		file:        file,
		hooks:       hooks,
		unpersisted: map[string]bool{},
	}
}

func (s *Store) logf(format string, a ...any) { fmt.Fprintf(s.Log, format+"\n", a...) }

func (s *Store) emit(events []event) {
	if s.hooks.OnEvent == nil {
		return
	}
	for _, e := range events {
		s.hooks.OnEvent(e.op, e.grant, e.requestID)
	}
}

func str(o *jscompat.Object, key string) string {
	v, _ := o.Get(key)
	s, _ := v.(string)
	return s
}

func num(o *jscompat.Object, key string) (float64, bool) {
	v, ok := o.Get(key)
	f, isNumber := v.(float64)
	return f, ok && isNumber
}

func (s *Store) hasTombstone(id string) bool {
	for _, t := range s.tombstones {
		if t == id {
			return true
		}
	}
	return false
}

func sound(v any) bool {
	g, ok := v.(*jscompat.Object)
	if !ok {
		return false
	}
	id, _ := g.Get("id")
	if _, isString := id.(string); !isString {
		return false
	}
	match, _ := g.Get("match")
	matchText, isString := match.(string)
	if !isString || len(policy.CanariesOpenedBy(matchText)) > 0 {
		return false
	}
	creds, _ := g.Get("creds")
	if !ValidCredList(creds) {
		return false
	}
	expires, hasExpires := g.Get("expiresAt")
	if _, isNumber := expires.(float64); !hasExpires || (expires != nil && !isNumber) {
		return false
	}
	if _, ok := num(g, "uses"); !ok {
		return false
	}
	if _, ok := num(g, "createdAt"); !ok {
		return false
	}
	note, _ := g.Get("note")
	if _, isString := note.(string); !isString {
		return false
	}
	profile, awsProfile := field(g, "profile"), field(g, "awsProfile")
	for _, v := range []any{profile, awsProfile} {
		if _, isString := v.(string); !undefined(v) && !isString {
			return false
		}
	}
	if textError(match, note) != "" {
		return false
	}
	if contextError(profile, awsProfile, field(g, "awsAccountId"), field(g, "awsRoleName"), creds) != "" {
		return false
	}
	if gcpContextError(awsProfile, field(g, "gcpProfile"), field(g, "gcpServiceAccount"), field(g, "gcpProject")) != "" {
		return false
	}
	session, has := g.Get("session")
	return !has || sessionShape(session)
}

func field(o *jscompat.Object, key string) any {
	v, ok := o.Get(key)
	if !ok {
		return jscompat.Undefined{}
	}
	return v
}

func sessionShape(session any) bool {
	if s, ok := session.(string); ok {
		return s == "*"
	}
	s, ok := session.(*jscompat.Object)
	if !ok {
		return false
	}
	for _, k := range s.Keys() {
		switch k {
		case "pid", "starttime", "bootId", "label", "mismatch", "ended":
		default:
			return false
		}
	}
	pid, ok := num(s, "pid")
	if !ok || !isSafeInteger(pid) || pid <= 1 {
		return false
	}
	start, ok := num(s, "starttime")
	if !ok || !isSafeInteger(start) || start < 0 {
		return false
	}
	if v, has := s.Get("bootId"); has {
		text, isString := v.(string)
		if !isString || !bootIDRE.Test(jscompat.ToLower(text)) {
			return false
		}
	}
	if v, has := s.Get("label"); has {
		text, isString := v.(string)
		if !isString || !sessionLabel.Test(text) {
			return false
		}
	}
	for _, k := range []string{"mismatch", "ended"} {
		if v, has := s.Get(k); has {
			if _, isBool := v.(bool); !isBool {
				return false
			}
		}
	}
	return true
}

func withoutEnded(g *jscompat.Object) *jscompat.Object {
	session, _ := g.Get("session")
	old, ok := session.(*jscompat.Object)
	if !ok {
		return g
	}
	pin := jscompat.NewObject()
	pid, _ := old.Get("pid")
	start, _ := old.Get("starttime")
	pin.Set("pid", pid)
	pin.Set("starttime", start)
	if v, has := old.Get("bootId"); has {
		if text, isString := v.(string); isString {
			pin.Set("bootId", jscompat.ToLower(text))
		}
	}
	if l, _ := old.Get("label"); truthyString(l) {
		pin.Set("label", l)
	}
	if m, _ := old.Get("mismatch"); truthy(m) {
		pin.Set("mismatch", true)
	}
	out := g.Clone()
	out.Set("session", pin)
	return out
}

func (s *Store) Load() {
	s.mu.Lock()
	events := s.loadLocked()
	s.mu.Unlock()
	s.emit(events)
}

func (s *Store) loadLocked() []event {
	info, err := os.Stat(s.file)
	if err != nil {
		if !os.IsNotExist(err) {
			s.logf("[grants] cannot read grants file: %v", err)
		}
		return nil
	}
	uid := os.Getuid()
	owner := -1
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		owner = int(st.Uid)
	}
	if info.Mode().Perm() != 0o600 || owner != uid {
		s.logf("[grants] refusing %s: must be mode 0600 and owned by uid %d (mode %o, owner %d)", s.file, uid, info.Mode().Perm(), owner)
		return nil
	}
	raw, err := os.ReadFile(s.file)
	if err != nil {
		s.logf("[grants] cannot read grants file: %v", err)
		return nil
	}
	if !s.adopt(jscompat.DecodeUTF8(raw)) {
		s.logf("[grants] grants file is corrupt, quarantining it and starting empty: %s", s.file)
		if err := os.Rename(s.file, s.file+".corrupt"); err != nil {
			panic(err)
		}
	}
	return s.pruneLocked()
}

func (s *Store) adopt(raw string) bool {
	parsed, err := jscompat.Parse(raw)
	if err != nil {
		return false
	}
	doc, ok := parsed.(*jscompat.Object)
	if !ok {
		return false
	}
	gv, _ := doc.Get("grants")
	loaded, ok := gv.([]any)
	if !ok {
		return false
	}
	var revoked []string
	if rv, has := doc.Get("revoked"); has {
		if list, isList := rv.([]any); isList {
			for _, id := range list {
				if text, isString := id.(string); isString {
					revoked = append(revoked, text)
				}
			}
		}
	}
	s.tombstones = nil
	for _, id := range revoked {
		if !s.hasTombstone(id) {
			s.tombstones = append(s.tombstones, id)
		}
	}
	var soundGrants []*jscompat.Object
	for _, v := range loaded {
		if sound(v) {
			soundGrants = append(soundGrants, withoutEnded(v.(*jscompat.Object)))
		}
	}
	resident := make([]string, len(soundGrants))
	for i, g := range soundGrants {
		resident[i] = str(g, "id")
	}
	s.trimTombstones(resident)
	s.grants = nil
	for _, g := range soundGrants {
		if !s.hasTombstone(str(g, "id")) {
			s.grants = append(s.grants, g)
		}
	}
	if len(s.grants) < len(loaded) {
		s.logf("[grants] dropped %d malformed, canary-opening, or revoked grant(s) on load", len(loaded)-len(s.grants))
	}
	return true
}

func (s *Store) trimTombstones(resident []string) {
	protect := map[string]bool{}
	for _, id := range resident {
		protect[id] = true
	}
	for _, g := range s.grants {
		protect[str(g, "id")] = true
	}
	for id := range s.unpersisted {
		protect[id] = true
	}
	var pinned, rest []string
	for _, id := range s.tombstones {
		if protect[id] {
			pinned = append(pinned, id)
		} else {
			rest = append(rest, id)
		}
	}
	room := TombstoneCap - len(pinned)
	if room < 0 {
		room = 0
	}
	keepRest := rest
	if room > 0 && len(rest) > room {
		keepRest = rest[len(rest)-room:]
	}
	keep := map[string]bool{}
	for _, id := range pinned {
		keep[id] = true
	}
	for _, id := range keepRest {
		keep[id] = true
	}
	if len(keep) == len(s.tombstones) {
		return
	}
	var next []string
	for _, id := range s.tombstones {
		if keep[id] {
			next = append(next, id)
		}
	}
	s.tombstones = next
	s.dirty = true
}

func (s *Store) persistLocked() bool {
	tmp := fmt.Sprintf("%s.%d.tmp", s.file, os.Getpid())
	doc := jscompat.NewObject()
	doc.Set("version", float64(1))
	grants := make([]any, len(s.grants))
	for i, g := range s.grants {
		grants[i] = g
	}
	doc.Set("grants", grants)
	revoked := make([]any, len(s.tombstones))
	for i, t := range s.tombstones {
		revoked[i] = t
	}
	doc.Set("revoked", revoked)
	text, err := jscompat.MarshalIndent2(doc)
	if err == nil {
		_ = os.Remove(tmp)
		err = writeExclusive(tmp, text)
	}
	if err == nil {
		err = os.Rename(tmp, s.file)
	}
	if err != nil {
		s.logf("[grants] persist failed: %v", err)
		s.dirty = true
		return false
	}
	s.dirty = false
	s.unpersisted = map[string]bool{}
	return true
}

func writeExclusive(path, text string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func (s *Store) pruneLocked() []event {
	now := float64(s.Clock())
	var kept []*jscompat.Object
	var events []event
	for _, g := range s.grants {
		if v, _ := g.Get("expiresAt"); v != nil {
			if at, ok := v.(float64); ok && at <= now {
				events = append(events, event{op: "expire", grant: g})
				continue
			}
		}
		kept = append(kept, g)
	}
	if len(events) > 0 {
		s.grants = kept
		s.dirty = true
	}
	if s.dirty {
		s.persistLocked()
	}
	return events
}

func (s *Store) Prune() {
	s.mu.Lock()
	events := s.pruneLocked()
	s.mu.Unlock()
	s.emit(events)
}

func (s *Store) bootID() string {
	if s.BootID == nil {
		return ""
	}
	return s.BootID()
}

func PinAlive(pid, starttime float64, pinBootID *string, alive func(pid, starttime int64) bool, bootID string) (result bool) {
	defer func() {
		if recover() != nil {
			result = false
		}
	}()
	if bootID == "" || pinBootID == nil || *pinBootID == "" {
		return false
	}
	current, pinned := jscompat.ToLower(bootID), jscompat.ToLower(*pinBootID)
	if !bootIDRE.Test(current) || !bootIDRE.Test(pinned) || pinned != current {
		return false
	}
	return alive(int64(pid), int64(starttime))
}

func pinFields(pin *jscompat.Object) (pid, start float64, boot *string) {
	pid, _ = num(pin, "pid")
	start, _ = num(pin, "starttime")
	if v, has := pin.Get("bootId"); has {
		if text, ok := v.(string); ok {
			boot = &text
		}
	}
	return
}

func (s *Store) sessionLive(pin *jscompat.Object) bool {
	if s.hooks.SessionAlive == nil {
		return false
	}
	pid, start, boot := pinFields(pin)
	return PinAlive(pid, start, boot, s.hooks.SessionAlive, s.bootID())
}

func (s *Store) sessionMatches(g *jscompat.Object, request *SessionMatch) bool {
	session, has := g.Get("session")
	if !has {
		return true
	}
	if text, isString := session.(string); isString && text == "*" {
		return true
	}
	pin, ok := session.(*jscompat.Object)
	if !ok {
		return true
	}
	if request == nil || request.Identity == nil {
		return false
	}
	pid, start, boot := pinFields(pin)
	id := request.Identity
	if id.Pid != pid || id.Starttime != start {
		return false
	}
	if boot == nil || *boot == "" || id.BootID == nil || *id.BootID == "" || jscompat.ToLower(*boot) != jscompat.ToLower(*id.BootID) {
		return false
	}
	return s.sessionLive(pin)
}

func (s *Store) present(g *jscompat.Object) *jscompat.Object {
	session, has := g.Get("session")
	if !has {
		return g
	}
	pin, ok := session.(*jscompat.Object)
	if !ok {
		return g
	}
	shown := pin.Clone()
	shown.Set("ended", !s.sessionLive(pin))
	out := g.Clone()
	out.Set("session", shown)
	return out
}

func (s *Store) listLocked() []*jscompat.Object {
	out := []*jscompat.Object{}
	for _, g := range s.grants {
		if !s.hasTombstone(str(g, "id")) {
			out = append(out, s.present(g))
		}
	}
	return out
}

func (s *Store) List() []*jscompat.Object {
	s.mu.Lock()
	events := s.pruneLocked()
	out := s.listLocked()
	s.mu.Unlock()
	s.emit(events)
	return out
}

func (s *Store) Find(argv []string, ctx Context, autonomous bool, request *SessionMatch) *jscompat.Object {
	s.mu.Lock()
	events := s.pruneLocked()
	var found *jscompat.Object
	for _, g := range s.grants {
		if s.hasTombstone(str(g, "id")) {
			continue
		}
		gc := contextOf(g)
		if SkippedForAutonomous(gc, autonomous) {
			continue
		}
		match := str(g, "match")
		if policy.StrictArgvMatches(argv, match, false) && SameContext(gc, ctx) && s.sessionMatches(g, request) {
			found = g
			break
		}
	}
	s.mu.Unlock()
	s.emit(events)
	return found
}

func contextOf(g *jscompat.Object) Context {
	opt := func(k string) *string {
		if v, ok := g.Get(k); ok {
			if text, isString := v.(string); isString {
				return &text
			}
		}
		return nil
	}
	var creds []string
	if v, _ := g.Get("creds"); v != nil {
		if list, ok := v.([]any); ok {
			for _, c := range list {
				if text, isString := c.(string); isString {
					creds = append(creds, text)
				}
			}
		}
	}
	return Context{Profile: opt("profile"), AwsProfile: opt("awsProfile"), AwsAccountID: opt("awsAccountId"), AwsRoleName: opt("awsRoleName"), Creds: creds,
		GcpProfile: opt("gcpProfile"), GcpServiceAccount: opt("gcpServiceAccount"), GcpProject: opt("gcpProject")}
}

func (s *Store) Use(id string, requestID int64) {
	s.mu.Lock()
	var next *jscompat.Object
	for i, g := range s.grants {
		if str(g, "id") == id && !s.hasTombstone(id) {
			uses, _ := num(g, "uses")
			next = g.Clone()
			next.Set("uses", uses+1)
			s.grants[i] = next
			break
		}
	}
	if next == nil {
		s.mu.Unlock()
		return
	}
	s.persistLocked()
	s.mu.Unlock()
	s.emit([]event{{op: "use", grant: next, requestID: &requestID}})
}

func (s *Store) Revoke(id string) (*RevokeResult, bool) {
	s.mu.Lock()
	result, ok := s.revokeLocked(id)
	s.mu.Unlock()
	if ok {
		s.emit([]event{{op: "revoke", grant: result.Grant}})
	}
	return result, ok
}

func (s *Store) revokeLocked(id string) (*RevokeResult, bool) {
	var g *jscompat.Object
	for _, x := range s.grants {
		if str(x, "id") == id && !s.hasTombstone(id) {
			g = x
			break
		}
	}
	if g == nil {
		return nil, false
	}
	s.tombstones = append(s.tombstones, id)
	s.unpersisted[id] = true
	var kept []*jscompat.Object
	for _, x := range s.grants {
		if str(x, "id") != id {
			kept = append(kept, x)
		}
	}
	s.grants = kept
	s.trimTombstones(nil)
	persisted := s.persistLocked()
	return &RevokeResult{Grant: g, Persisted: persisted}, true
}

func (s *Store) Apply(op string, m *jscompat.Object, from *Source, requestID *int64) Reply {
	s.mu.Lock()
	events := s.pruneLocked()
	reply, more := s.applyLocked(op, m, from, requestID)
	s.mu.Unlock()
	s.emit(append(events, more...))
	return reply
}

func (s *Store) applyLocked(op string, m *jscompat.Object, from *Source, requestID *int64) (Reply, []event) {
	switch op {
	case "list":
		return Reply{OK: true, Grants: s.listLocked()}, nil
	case "create":
		return s.create(m, from, requestID)
	case "revoke":
		id, _ := m.Get("id")
		text, _ := id.(string)
		result, ok := s.revokeLocked(text)
		if !ok {
			return fail("no such grant"), nil
		}
		events := []event{{op: "revoke", grant: result.Grant}}
		if !result.Persisted {
			return fail("revoked in memory; NOT persisted"), events
		}
		return Reply{OK: true, Grant: result.Grant}, events
	}
	idv, _ := m.Get("id")
	var g *jscompat.Object
	for _, x := range s.grants {
		if v, _ := x.Get("id"); v == idv && idv != nil {
			g = x
			break
		}
	}
	if g == nil {
		return fail("no such grant"), nil
	}
	switch op {
	case "extend":
		if hasKey(m, "scope") || clientSentIdentity(m) {
			return fail("session scope cannot be changed"), nil
		}
		duration, _ := m.Get("duration")
		expiry := ExpiryFor(duration, float64(s.Clock()))
		if !expiry.Valid {
			return fail("extend needs an explicit duration: " + DurationHelp), nil
		}
		next := g.Clone()
		if expiry.Never {
			next.Set("expiresAt", nil)
		} else {
			next.Set("expiresAt", expiry.At)
		}
		return s.replace(g, next, "extend")
	case "edit":
		if hasKey(m, "scope") || clientSentIdentity(m) {
			return fail("session scope cannot be changed"), nil
		}
		edited := g.Clone()
		match, _ := g.Get("match")
		if v, has := m.Get("match"); has && v != nil {
			match = v
		}
		note, _ := g.Get("note")
		if v, has := m.Get("note"); has && v != nil {
			note = v
		}
		edited.Set("match", match)
		edited.Set("note", note)
		if e := textError(match, note); e != "" {
			return fail(e), nil
		}
		if e := fileDenyError(match.(string), s.hooks.FileAction); e != "" {
			return fail(e), nil
		}
		return s.replace(g, edited, "edit")
	}
	return fail("unknown grant operation '" + op + "'"), nil
}

func hasKey(m *jscompat.Object, key string) bool {
	_, ok := m.Get(key)
	return ok
}

var clientScopeKeys = []string{"session", "pid", "starttime", "sessionPid", "sessionStart"}

func clientSentIdentity(m *jscompat.Object) bool {
	for _, k := range clientScopeKeys {
		if hasKey(m, k) {
			return true
		}
	}
	return false
}

func (s *Store) replace(g, next *jscompat.Object, op string) (Reply, []event) {
	prev := s.grants
	wasDirty := s.dirty
	grants := make([]*jscompat.Object, len(prev))
	for i, x := range prev {
		if x == g {
			grants[i] = next
		} else {
			grants[i] = x
		}
	}
	s.grants = grants
	if !s.persistLocked() {
		s.grants = prev
		s.dirty = wasDirty
		return fail("could not persist grants.json; nothing changed"), nil
	}
	return Reply{OK: true, Grant: next}, []event{{op: op, grant: next}}
}

func (s *Store) mintID() (string, error) {
	for {
		var raw [4]byte
		if _, err := io.ReadFull(s.Rand, raw[:]); err != nil {
			return "", err
		}
		id := hex.EncodeToString(raw[:])
		taken := s.hasTombstone(id)
		for _, g := range s.grants {
			if str(g, "id") == id {
				taken = true
			}
		}
		if !taken {
			return id, nil
		}
	}
}

func joinTokens(argv []string) string { return strings.Join(argv, " ") }

func (s *Store) AuditReason(g *jscompat.Object) string {
	expires := "never"
	if v, _ := g.Get("expiresAt"); v != nil {
		if at, ok := v.(float64); ok {
			if text, valid := jscompat.ISOString(at); valid {
				expires = text
			} else {
				expires = "Invalid Date"
			}
		}
	}
	scope := ScopePhrase(g)
	if pin, ok := sessionPin(g); ok && !s.sessionLive(pin) {
		scope = "session ended"
	}
	uses, _ := num(g, "uses")
	reason := str(g, "id") + " expires " + expires + " uses " + jscompat.FormatNumber(uses) + " · " + scope
	if note := str(g, "note"); note != "" {
		reason += " - " + note
	}
	return reason
}

func sessionPin(g *jscompat.Object) (*jscompat.Object, bool) {
	v, _ := g.Get("session")
	pin, ok := v.(*jscompat.Object)
	return pin, ok
}
