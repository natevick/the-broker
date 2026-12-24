package queue

import (
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"broker/internal/jscompat"
)

const (
	TTLDefaultMs = 24 * 60 * 60 * 1000
	MaxPending   = 25
	MaxBytes     = 8 << 20
)

type Hooks struct {
	TTLMs     float64
	OnExpired func(entry *jscompat.Object)
}

type AddResult struct {
	Status string
	Entry  *jscompat.Object
}

type Store struct {
	Clock func() int64
	Log   io.Writer

	file      string
	hooks     Hooks
	mu        sync.Mutex
	listeners []func()
}

func New(file string, hooks Hooks) *Store {
	_ = os.MkdirAll(dirname(file), 0o777)
	return &Store{
		file:  file,
		hooks: hooks,
		Clock: func() int64 { return time.Now().UnixMilli() },
		Log:   os.Stderr,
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

func CommandEntry(id int64, command string, args, profile, awsProfile, credentials, cwd any, fullCommand string, reason any, queuedAt string) *jscompat.Object {
	e := jscompat.NewObject()
	e.Set("id", id)
	e.Set("command", command)
	e.Set("args", args)
	e.Set("profile", profile)
	e.Set("awsProfile", awsProfile)
	e.Set("credentials", credentials)
	e.Set("cwd", cwd)
	e.Set("fullCommand", fullCommand)
	e.Set("reason", reason)
	e.Set("queuedAt", queuedAt)
	return e
}

func WriteEntry(id int64, fullCommand string, reason any, queuedAt, path, content string) *jscompat.Object {
	e := jscompat.NewObject()
	e.Set("id", id)
	e.Set("command", "")
	e.Set("fullCommand", fullCommand)
	e.Set("reason", reason)
	e.Set("queuedAt", queuedAt)
	w := jscompat.NewObject()
	w.Set("path", path)
	w.Set("content", content)
	e.Set("writeFile", w)
	return e
}

func (s *Store) OnChange(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listeners = append(s.listeners, fn)
}

func (s *Store) changed() {
	s.mu.Lock()
	listeners := append([]func(){}, s.listeners...)
	s.mu.Unlock()
	for _, fn := range listeners {
		func() {
			defer func() {
				if r := recover(); r != nil {
					fmt.Fprintln(s.Log, "[queue] change listener failed:", r)
				}
			}()
			fn()
		}()
	}
}

func (s *Store) readAll() []*jscompat.Object {
	raw, err := os.ReadFile(s.file)
	if err != nil {
		return nil
	}
	text := jscompat.DecodeUTF8(raw)
	var out []*jscompat.Object
	for _, line := range splitLines(text) {
		if line == "" {
			continue
		}
		v, err := jscompat.Parse(line)
		if err != nil {
			return nil
		}
		if o, ok := v.(*jscompat.Object); ok {
			out = append(out, o)
		} else {
			out = append(out, jscompat.NewObject())
		}
	}
	return out
}

func splitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.Split(text, "\n")
}

func withinBytes(entries []*jscompat.Object) (bool, error) {
	total := 0
	for _, e := range entries {
		text, err := jscompat.Marshal(e)
		if err != nil {
			return false, err
		}
		total += len(text) + 1
	}
	return total <= MaxBytes, nil
}

func (s *Store) FullText() string {
	s.mu.Lock()
	pending := len(s.readAll())
	s.mu.Unlock()
	if pending >= MaxPending {
		return fmt.Sprintf("%d pending", MaxPending)
	}
	return fmt.Sprintf("%d pending; together they may hold %d bytes", pending, MaxBytes)
}

func (s *Store) writeAll(entries []*jscompat.Object) error {
	var b strings.Builder
	for i, e := range entries {
		text, err := jscompat.Marshal(e)
		if err != nil {
			return err
		}
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(text)
	}
	if len(entries) > 0 {
		b.WriteByte('\n')
	}
	tmp := fmt.Sprintf("%s.tmp.%d", s.file, os.Getpid())
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.file)
}

func str(e *jscompat.Object, key string) (string, bool) {
	v, ok := e.Get(key)
	if !ok {
		return "", false
	}
	s, isString := v.(string)
	return s, isString
}

func (s *Store) pruneLocked() ([]*jscompat.Object, error) {
	all := s.readAll()
	cutoff := float64(s.Clock()) - s.hooks.TTLMs
	var expired, kept []*jscompat.Object
	for _, e := range all {
		queuedAt, _ := str(e, "queuedAt")
		if jscompat.ParseDate(queuedAt) > cutoff {
			kept = append(kept, e)
		} else {
			expired = append(expired, e)
		}
	}
	if len(expired) == 0 {
		return nil, nil
	}
	if err := s.writeAll(kept); err != nil {
		return nil, err
	}
	return expired, nil
}

func (s *Store) notifyExpired(expired []*jscompat.Object) {
	for _, e := range expired {
		func() {
			defer func() {
				if r := recover(); r != nil {
					fmt.Fprintln(s.Log, "[queue] expiry hook failed:", r)
				}
			}()
			if s.hooks.OnExpired != nil {
				s.hooks.OnExpired(e)
			}
		}()
	}
	s.changed()
}

func (s *Store) Prune() ([]*jscompat.Object, error) {
	s.mu.Lock()
	expired, err := s.pruneLocked()
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if len(expired) > 0 {
		s.notifyExpired(expired)
	}
	return expired, nil
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil, jscompat.Undefined:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0 && !math.IsNaN(x)
	}
	return true
}

func orNull(v any, ok bool) any {
	if !ok || v == nil {
		return nil
	}
	if _, undefined := v.(jscompat.Undefined); undefined {
		return nil
	}
	return v
}

func sortedUnits(items []any) []any {
	out := append([]any{}, items...)
	sort.SliceStable(out, func(i, j int) bool { return lessUnits(jscompat.ToString(out[i]), jscompat.ToString(out[j])) })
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

func DuplicateKey(e *jscompat.Object) (string, bool) {
	if w, ok := e.Get("writeFile"); ok && truthy(w) {
		return "", false
	}
	get := func(k string) (any, bool) { return e.Get(k) }
	command, hasCommand := get("command")
	args, hasArgs := get("args")
	cwd, hasCwd := get("cwd")
	profile, hasProfile := get("profile")
	awsProfile, hasAws := get("awsProfile")
	credentials, hasCreds := get("credentials")
	argKey := orNull(args, hasArgs)
	if argKey == nil {
		argKey = []any{}
	}
	var creds []any
	switch c := orNull(credentials, hasCreds).(type) {
	case nil:
	case []any:
		creds = sortedUnits(c)
	case string:
		for _, u := range jscompat.Units(c) {
			creds = append(creds, jscompat.FromUnits([]uint16{u}))
		}
		creds = sortedUnits(creds)
	}
	if creds == nil {
		creds = []any{}
	}
	key := []any{orNull(command, hasCommand), argKey, orNull(cwd, hasCwd), orNull(profile, hasProfile), orNull(awsProfile, hasAws), creds}
	if gcpProfile, has := get("gcpProfile"); has && truthy(gcpProfile) {
		key = append(key, gcpProfile)
	}
	text, err := jscompat.Marshal(key)
	if err != nil {
		return "", false
	}
	return text, true
}

func (s *Store) Add(entry *jscompat.Object) (AddResult, error) {
	s.mu.Lock()
	expired, err := s.pruneLocked()
	if err != nil {
		s.mu.Unlock()
		return AddResult{}, err
	}
	all := s.readAll()
	key, keyed := DuplicateKey(entry)
	if keyed {
		for _, e := range all {
			if k, ok := DuplicateKey(e); ok && k == key {
				s.mu.Unlock()
				s.afterPrune(expired)
				return AddResult{Status: "duplicate", Entry: e}, nil
			}
		}
	}
	if len(all) >= MaxPending {
		s.mu.Unlock()
		s.afterPrune(expired)
		return AddResult{Status: "full"}, nil
	}
	all = append(all, entry)
	if fits, err := withinBytes(all); err != nil || !fits {
		s.mu.Unlock()
		s.afterPrune(expired)
		return AddResult{Status: "full"}, err
	}
	err = s.writeAll(all)
	s.mu.Unlock()
	s.afterPrune(expired)
	if err != nil {
		return AddResult{}, err
	}
	s.changed()
	return AddResult{Status: "added", Entry: entry}, nil
}

func (s *Store) afterPrune(expired []*jscompat.Object) {
	if len(expired) > 0 {
		s.notifyExpired(expired)
	}
}

func (s *Store) List() ([]*jscompat.Object, error) {
	s.mu.Lock()
	expired, err := s.pruneLocked()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	all := s.readAll()
	s.mu.Unlock()
	s.afterPrune(expired)
	if all == nil {
		all = []*jscompat.Object{}
	}
	return all, nil
}

func sameID(e *jscompat.Object, id float64) bool {
	v, ok := e.Get("id")
	f, isNumber := v.(float64)
	return ok && isNumber && f == id
}

func (s *Store) Get(id float64) (*jscompat.Object, error) {
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	for _, e := range all {
		if sameID(e, id) {
			return e, nil
		}
	}
	return nil, nil
}

func (s *Store) Remove(id float64) (bool, error) {
	s.mu.Lock()
	all := s.readAll()
	var kept []*jscompat.Object
	for _, e := range all {
		if !sameID(e, id) {
			kept = append(kept, e)
		}
	}
	if len(kept) == len(all) {
		s.mu.Unlock()
		return false, nil
	}
	err := s.writeAll(kept)
	s.mu.Unlock()
	if err != nil {
		return false, err
	}
	s.changed()
	return true, nil
}
