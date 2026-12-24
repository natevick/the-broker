package asks

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"math/big"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"broker/internal/jscompat"
)

const (
	IDAlphabet  = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"
	TTLDefault  = 24 * 60 * 60 * 1000
	LeaseMs     = 5 * 60 * 1000
	RetainMs    = 7 * 24 * 60 * 60 * 1000
	OpenCap     = 25
	ClosedCap   = 100
	titleMax    = 120
	bodyMax     = 2000
	errorMax    = 200
	paneMax     = 100
	StatePend   = "pending"
	StateAppr   = "approving"
	StateDone   = "approved"
	StateDenied = "denied"
	StateExp    = "expired"
	StateSuper  = "superseded"
)

var Sources = []string{"hb-fault", "hb-alarm", "nr"}

var (
	IDRE      = mustCompile(`^[23456789ABCDEFGHJKMNPQRSTUVWXYZ]{4}$`)
	subjectRE = mustCompile(`^(hb-fault|hb-alarm|nr):[0-9a-f]{16}$`)
)

func mustCompile(source string) *jscompat.Regexp {
	re, err := jscompat.Compile(source, "")
	if err != nil {
		panic(err)
	}
	return re
}

type Filer struct {
	Unit string
	Pid  int
}

type FileResult struct {
	OK         bool
	ID         string
	Superseded string
	Status     int
	Error      string
}

type Step struct {
	OK    bool
	ID    string
	Lease string
	Error string
}

type Hooks struct {
	TTLMs      float64
	FilerUnits []string
	OnEvent    func(kind string, ask *jscompat.Object, detail string)
	OnRefused  func(filer Filer, err string)
	Refusal    func() string
}

type Store struct {
	Clock func() int64
	Rand  io.Reader
	Log   io.Writer

	file      string
	hooks     Hooks
	mu        sync.Mutex
	asks      []*jscompat.Object
	leases    map[string]string
	listeners []func()
}

func New(file string, hooks Hooks) *Store {
	_ = os.MkdirAll(dirname(file), 0o777)
	return &Store{
		Clock:  func() int64 { return time.Now().UnixMilli() },
		Rand:   rand.Reader,
		Log:    os.Stderr,
		file:   file,
		hooks:  hooks,
		leases: map[string]string{},
	}
}

func dirname(p string) string {
	i := strings.LastIndexByte(p, '/')
	switch {
	case i < 0:
		return "."
	case i == 0:
		return "/"
	}
	return p[:i]
}

type effects []func()

func (e *effects) add(fn func()) { *e = append(*e, fn) }

func (e effects) run() {
	for _, fn := range e {
		fn()
	}
}

func (s *Store) event(kind string, ask *jscompat.Object, detail string) func() {
	return func() {
		if s.hooks.OnEvent != nil {
			s.hooks.OnEvent(kind, ask, detail)
		}
	}
}

func (s *Store) OnChange(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listeners = append(s.listeners, fn)
}

func (s *Store) changed() func() {
	listeners := append([]func(){}, s.listeners...)
	return func() {
		for _, fn := range listeners {
			func() {
				defer func() {
					if r := recover(); r != nil {
						fmt.Fprintln(s.Log, "[asks] change listener failed:", r)
					}
				}()
				fn()
			}()
		}
	}
}

func str(a *jscompat.Object, key string) string {
	v, _ := a.Get(key)
	s, _ := v.(string)
	return s
}

func num(a *jscompat.Object, key string) (float64, bool) {
	v, ok := a.Get(key)
	f, isNumber := v.(float64)
	return f, ok && isNumber
}

func isOpen(a *jscompat.Object) bool {
	state := str(a, "state")
	return state == StatePend || state == StateAppr
}

func (s *Store) isoOrInvalid(ms float64) string {
	if text, ok := jscompat.ISOString(ms); ok {
		return text
	}
	return "Invalid Date"
}

func backToPending(a *jscompat.Object) *jscompat.Object {
	out := a.Clone()
	out.Delete("leaseUntil")
	out.Set("state", StatePend)
	return out
}

func patched(a *jscompat.Object, patch *jscompat.Object) *jscompat.Object {
	out := a.Clone()
	for _, k := range patch.Keys() {
		v, _ := patch.Get(k)
		if _, undefined := v.(jscompat.Undefined); undefined {
			out.Delete(k)
		} else {
			out.Set(k, v)
		}
	}
	return out
}

func patch(pairs ...any) *jscompat.Object {
	o := jscompat.NewObject()
	for i := 0; i < len(pairs); i += 2 {
		o.Set(pairs[i].(string), pairs[i+1])
	}
	return o
}

func (s *Store) Load() {
	var fx effects
	s.mu.Lock()
	s.loadLocked(&fx)
	s.mu.Unlock()
	fx.run()
}

func (s *Store) loadLocked(fx *effects) {
	var loaded []*jscompat.Object
	if raw, err := os.ReadFile(s.file); err == nil {
		for _, line := range strings.Split(strings.ReplaceAll(jscompat.DecodeUTF8(raw), "\r\n", "\n"), "\n") {
			if line == "" {
				continue
			}
			v, err := jscompat.Parse(line)
			o, isObject := v.(*jscompat.Object)
			if err != nil || !isObject {
				fmt.Fprintln(s.Log, "[asks] skipped an unreadable line in", s.file)
				continue
			}
			loaded = append(loaded, o)
		}
	}
	s.asks = loaded
	s.leases = map[string]string{}
	var lapsed []*jscompat.Object
	for _, a := range s.asks {
		if str(a, "state") == StateAppr {
			lapsed = append(lapsed, a)
		}
	}
	if len(lapsed) > 0 {
		next := make([]*jscompat.Object, len(s.asks))
		for i, a := range s.asks {
			if str(a, "state") == StateAppr {
				next[i] = backToPending(a)
			} else {
				next[i] = a
			}
		}
		if err := s.commit(next); err != nil {
			fmt.Fprintln(s.Log, "[asks] could not persist restart recovery:", err)
		} else {
			for _, a := range lapsed {
				fx.add(s.event("ask-lease-lapsed", patched(a, patch("state", StatePend)), "broker restarted"))
			}
		}
	}
	s.pruneLocked(fx)
}

func (s *Store) bounded(all []*jscompat.Object) []*jscompat.Object {
	var closed []*jscompat.Object
	for _, a := range all {
		if !isOpen(a) {
			closed = append(closed, a)
		}
	}
	if len(closed) <= ClosedCap {
		return all
	}
	sorted := append([]*jscompat.Object{}, closed...)
	sort.SliceStable(sorted, func(i, j int) bool {
		di, _ := num(sorted[i], "decidedAt")
		dj, _ := num(sorted[j], "decidedAt")
		return di < dj
	})
	oldest := map[*jscompat.Object]bool{}
	for _, a := range sorted[:len(closed)-ClosedCap] {
		oldest[a] = true
	}
	var out []*jscompat.Object
	for _, a := range all {
		if !oldest[a] {
			out = append(out, a)
		}
	}
	return out
}

func (s *Store) commit(all []*jscompat.Object) error {
	next := s.bounded(all)
	var b strings.Builder
	for i, a := range next {
		text, err := jscompat.Marshal(a)
		if err != nil {
			return err
		}
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(text)
	}
	if len(next) > 0 {
		b.WriteByte('\n')
	}
	tmp := fmt.Sprintf("%s.tmp.%d", s.file, os.Getpid())
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.file); err != nil {
		return err
	}
	s.asks = next
	return nil
}

func (s *Store) pruneLocked(fx *effects) {
	now := float64(s.Clock())
	type pending struct {
		kind   string
		ask    *jscompat.Object
		detail string
	}
	var events []pending
	var next []*jscompat.Object
	for _, a := range s.asks {
		state := str(a, "state")
		expiresAt, hasExpires := num(a, "expiresAt")
		leaseUntil, hasLease := num(a, "leaseUntil")
		decidedAt, hasDecided := num(a, "decidedAt")
		switch {
		case state == StatePend && hasExpires && expiresAt <= now:
			expired := patched(a, patch("state", StateExp, "decidedAt", now))
			events = append(events, pending{"ask-expired", expired, "unanswered past " + s.isoOrInvalid(expiresAt)})
			next = append(next, expired)
		case state == StateAppr && hasLease && leaseUntil <= now:
			delete(s.leases, str(a, "id"))
			if hasExpires && expiresAt <= now {
				expired := patched(backToPending(a), patch("state", StateExp, "decidedAt", now))
				events = append(events, pending{"ask-expired", expired, "lease lapsed past " + s.isoOrInvalid(expiresAt)})
				next = append(next, expired)
			} else {
				lapsed := backToPending(a)
				events = append(events, pending{"ask-lease-lapsed", lapsed, "approve was never settled"})
				next = append(next, lapsed)
			}
		case hasDecided && decidedAt+RetainMs <= now:
		default:
			next = append(next, a)
		}
	}
	if len(next) == len(s.asks) && len(events) == 0 {
		return
	}
	if err := s.commit(next); err != nil {
		fmt.Fprintln(s.Log, "[asks] prune could not persist:", err)
		return
	}
	for _, e := range events {
		fx.add(s.event(e.kind, e.ask, e.detail))
	}
	fx.add(s.changed())
}

func (s *Store) Prune() {
	var fx effects
	s.mu.Lock()
	s.pruneLocked(&fx)
	s.mu.Unlock()
	fx.run()
}

func (s *Store) List() []*jscompat.Object {
	var fx effects
	s.mu.Lock()
	s.pruneLocked(&fx)
	out := []*jscompat.Object{}
	for _, a := range s.asks {
		if isOpen(a) {
			out = append(out, a)
		}
	}
	s.mu.Unlock()
	fx.run()
	return out
}

func (s *Store) Get(id string) *jscompat.Object {
	var fx effects
	s.mu.Lock()
	s.pruneLocked(&fx)
	found := s.find(id)
	s.mu.Unlock()
	fx.run()
	return found
}

func (s *Store) find(id string) *jscompat.Object {
	for _, a := range s.asks {
		if str(a, "id") == id {
			return a
		}
	}
	return nil
}

func (s *Store) replace(id string, p *jscompat.Object, fx *effects) (*jscompat.Object, error) {
	var updated *jscompat.Object
	next := make([]*jscompat.Object, len(s.asks))
	for i, a := range s.asks {
		if str(a, "id") != id {
			next[i] = a
			continue
		}
		updated = patched(a, p)
		next[i] = updated
	}
	if err := s.commit(next); err != nil {
		return nil, err
	}
	fx.add(s.changed())
	return updated, nil
}

func (s *Store) mintID() (string, error) {
	for {
		id := make([]byte, 4)
		for i := range id {
			n, err := rand.Int(s.Rand, big.NewInt(int64(len(IDAlphabet))))
			if err != nil {
				return "", err
			}
			id[i] = IDAlphabet[n.Int64()]
		}
		if s.find(string(id)) == nil {
			return string(id), nil
		}
	}
}

func (s *Store) mintLease() (string, error) {
	var raw [16]byte
	if _, err := io.ReadFull(s.Rand, raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func (s *Store) Submit(input any, filer Filer) (FileResult, error) {
	var fx effects
	s.mu.Lock()
	result, err := s.submitLocked(input, filer, &fx)
	s.mu.Unlock()
	fx.run()
	return result, err
}

func refuse(status int, msg string) FileResult { return FileResult{Status: status, Error: msg} }

func (s *Store) submitLocked(input any, filer Filer, fx *effects) (FileResult, error) {
	s.pruneLocked(fx)
	if !contains(s.hooks.FilerUnits, filer.Unit) {
		msg := "this caller may not file asks"
		if s.hooks.OnRefused != nil {
			fx.add(func() { s.hooks.OnRefused(filer, msg) })
		}
		return refuse(403, msg), nil
	}
	parsed, bad := s.validate(input)
	if bad != "" {
		return refuse(400, bad), nil
	}
	subject := str(parsed, "subject")
	var open []*jscompat.Object
	for _, a := range s.asks {
		if isOpen(a) && str(a, "subject") == subject {
			open = append(open, a)
		}
	}
	for _, a := range open {
		if f, _ := a.Get("filer"); !filerUnitIs(f, filer.Unit) {
			return refuse(409, "that subject is already open from another filer"), nil
		}
	}
	for _, a := range open {
		if str(a, "state") == StateAppr {
			return refuse(409, "that subject is being approved; file again once it is decided"), nil
		}
	}
	now := float64(s.Clock())
	id, err := s.mintID()
	if err != nil {
		return FileResult{}, err
	}
	type pending struct {
		kind   string
		ask    *jscompat.Object
		detail string
	}
	var events []pending
	openSet := map[*jscompat.Object]bool{}
	for _, a := range open {
		openSet[a] = true
	}
	kept := make([]*jscompat.Object, len(s.asks))
	for i, a := range s.asks {
		if !openSet[a] {
			kept[i] = a
			continue
		}
		replaced := patched(a, patch("state", StateSuper, "decidedAt", now, "supersededBy", id))
		events = append(events, pending{"ask-superseded", replaced, "replaced by " + id})
		kept[i] = replaced
	}
	openCount := 0
	for _, a := range kept {
		if isOpen(a) {
			openCount++
		}
	}
	if openCount >= OpenCap {
		return refuse(429, fmt.Sprintf("%d asks are already open", OpenCap)), nil
	}
	ask := jscompat.NewObject()
	ask.Set("id", id)
	for _, k := range parsed.Keys() {
		v, _ := parsed.Get(k)
		ask.Set(k, v)
	}
	ask.Set("filedAt", now)
	ask.Set("expiresAt", now+s.hooks.TTLMs)
	ask.Set("state", StatePend)
	fo := jscompat.NewObject()
	fo.Set("unit", filer.Unit)
	fo.Set("pid", float64(filer.Pid))
	ask.Set("filer", fo)
	title := str(ask, "title")
	body := str(ask, "body")
	events = append(events, pending{"ask-filed", ask, fmt.Sprintf("subject=%s source=%s titleLen=%d bodyLen=%d filer=%s pid=%d", subject, str(ask, "source"), jscompat.Len(title), jscompat.Len(body), filer.Unit, filer.Pid)})
	if err := s.commit(append(kept, ask)); err != nil {
		return FileResult{}, err
	}
	for _, e := range events {
		fx.add(s.event(e.kind, e.ask, e.detail))
	}
	fx.add(s.changed())
	out := FileResult{OK: true, ID: id}
	if len(open) > 0 {
		out.Superseded = str(open[0], "id")
	}
	return out, nil
}

func filerUnitIs(f any, unit string) bool {
	o, ok := f.(*jscompat.Object)
	if !ok {
		return false
	}
	v, _ := o.Get("unit")
	return v == unit
}

func (s *Store) validate(input any) (*jscompat.Object, string) {
	o, ok := input.(*jscompat.Object)
	if !ok {
		return nil, "ask must be a JSON object"
	}
	subject, _ := o.Get("subject")
	subjectText, isString := subject.(string)
	if !isString || !subjectRE.Test(subjectText) {
		return nil, "subject must look like hb-fault:<16 hex>"
	}
	source, _ := o.Get("source")
	sourceText, isString := source.(string)
	if !isString || !contains(Sources, sourceText) {
		return nil, "source must be one of " + strings.Join(Sources, ", ")
	}
	if !strings.HasPrefix(subjectText, sourceText+":") {
		return nil, "subject must start with its source"
	}
	title, _ := o.Get("title")
	titleText, isString := title.(string)
	if !isString || jscompat.Trim(titleText) == "" || jscompat.Len(titleText) > titleMax || Unsafe(titleText) {
		return nil, fmt.Sprintf("title must be one line of 1 to %d characters with no control characters", titleMax)
	}
	body, _ := o.Get("body")
	bodyText, isString := body.(string)
	if !isString || jscompat.Len(bodyText) > bodyMax || Unsafe(strings.ReplaceAll(bodyText, "\n", "")) {
		return nil, fmt.Sprintf("body must be at most %d characters, and may hold newlines but no other control characters", bodyMax)
	}
	out := jscompat.NewObject()
	out.Set("subject", subjectText)
	out.Set("source", sourceText)
	out.Set("title", titleText)
	out.Set("body", bodyText)
	if link, has := o.Get("link"); has {
		if text, isString := link.(string); isString {
			if kept, ok := allowedLink(text); ok {
				out.Set("link", kept)
			}
		}
	}
	return out, ""
}

func (s *Store) Approve(id string) (Step, error) {
	var fx effects
	s.mu.Lock()
	step, err := s.approveLocked(id, &fx)
	s.mu.Unlock()
	fx.run()
	return step, err
}

func (s *Store) approveLocked(id string, fx *effects) (Step, error) {
	s.pruneLocked(fx)
	if s.hooks.Refusal != nil {
		if r := s.hooks.Refusal(); r != "" {
			return Step{Error: r}, nil
		}
	}
	ask := s.find(id)
	if ask == nil {
		return Step{Error: "ask not found"}, nil
	}
	if state := str(ask, "state"); state != StatePend {
		return Step{Error: "ask is " + state + ", not pending"}, nil
	}
	if expiresAt, has := num(ask, "expiresAt"); has && expiresAt <= float64(s.Clock()) {
		return Step{Error: "ask has expired"}, nil
	}
	lease, err := s.mintLease()
	if err != nil {
		return Step{}, err
	}
	if _, err := s.replace(id, patch("state", StateAppr, "leaseUntil", float64(s.Clock()+LeaseMs), "lastError", jscompat.Undefined{}), fx); err != nil {
		return Step{}, err
	}
	s.leases[id] = lease
	return Step{OK: true, ID: id, Lease: lease}, nil
}

func (s *Store) Settle(id string, pane, errValue, lease any) (Step, error) {
	var fx effects
	s.mu.Lock()
	step, err := s.settleLocked(id, pane, errValue, lease, &fx)
	s.mu.Unlock()
	fx.run()
	return step, err
}

func isUndefined(v any) bool {
	_, ok := v.(jscompat.Undefined)
	return ok
}

func (s *Store) settleLocked(id string, pane, errValue, lease any, fx *effects) (Step, error) {
	s.pruneLocked(fx)
	ask := s.find(id)
	if ask == nil {
		return Step{Error: "ask not found"}, nil
	}
	if state := str(ask, "state"); state != StateAppr {
		return Step{Error: "ask is " + state + ", not approving"}, nil
	}
	held, isHeld := s.leases[id]
	leaseText, isString := lease.(string)
	if !isString || !isHeld || leaseText != held {
		return Step{Error: "that lease is not the one holding this ask"}, nil
	}
	hasPane, hasError := !isUndefined(pane), !isUndefined(errValue)
	if hasPane == hasError {
		return Step{Error: "settle needs exactly one of pane or error"}, nil
	}
	if hasPane {
		if s.hooks.Refusal != nil {
			if r := s.hooks.Refusal(); r != "" {
				return Step{Error: r}, nil
			}
		}
		paneText, isString := pane.(string)
		if !isString || paneText == "" || jscompat.Len(paneText) > paneMax || Unsafe(paneText) {
			return Step{Error: "pane must be a short single-line string"}, nil
		}
		approved, err := s.replace(id, patch("state", StateDone, "decidedAt", float64(s.Clock()), "leaseUntil", jscompat.Undefined{}, "pane", paneText), fx)
		if err != nil {
			return Step{}, err
		}
		delete(s.leases, id)
		fx.add(s.event("ask-approve", approved, "pane="+paneText))
		return Step{OK: true, ID: id}, nil
	}
	text := ""
	if t, ok := errValue.(string); ok {
		text = t
	}
	lastError := cleanLine(text, errorMax)
	if lastError == "" {
		lastError = "approve failed"
	}
	failed, err := s.replace(id, patch("state", StatePend, "leaseUntil", jscompat.Undefined{}, "lastError", lastError), fx)
	if err != nil {
		return Step{}, err
	}
	delete(s.leases, id)
	fx.add(s.event("ask-start-failed", failed, lastError))
	return Step{OK: true, ID: id}, nil
}

func (s *Store) Deny(id string) (Step, error) {
	var fx effects
	s.mu.Lock()
	step, err := s.denyLocked(id, &fx)
	s.mu.Unlock()
	fx.run()
	return step, err
}

func (s *Store) denyLocked(id string, fx *effects) (Step, error) {
	s.pruneLocked(fx)
	ask := s.find(id)
	if ask == nil {
		return Step{Error: "ask not found"}, nil
	}
	if state := str(ask, "state"); state != StatePend {
		return Step{Error: "ask is " + state + ", not pending"}, nil
	}
	denied, err := s.replace(id, patch("state", StateDenied, "decidedAt", float64(s.Clock())), fx)
	if err != nil {
		return Step{}, err
	}
	fx.add(s.event("ask-deny", denied, "denied by the operator"))
	return Step{OK: true, ID: id}, nil
}

func Validate(input any) (*jscompat.Object, string) { return (&Store{}).validate(input) }
