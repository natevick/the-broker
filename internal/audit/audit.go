package audit

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"sync"
	"unicode"

	"broker/internal/jscompat"
)

const (
	tailReadMax = 256 * 1024
	resultMax   = 1000
)

var Unset any = jscompat.Undefined{}

type Entry struct{ obj *jscompat.Object }

func NewEntry() *Entry { return &Entry{obj: jscompat.NewObject()} }

func (e *Entry) Set(key string, value any) *Entry {
	e.obj.Set(key, value)
	return e
}

func (e *Entry) Spread(other *Entry) *Entry {
	if other == nil {
		return e
	}
	for _, k := range other.obj.Keys() {
		v, _ := other.obj.Get(k)
		e.obj.Set(k, v)
	}
	return e
}

func (e *Entry) Get(key string) (any, bool) { return e.obj.Get(key) }

func (e *Entry) clone() *Entry { return &Entry{obj: e.obj.Clone()} }

func Head(timestamp string, requestID int64, action string, reason, profile any, decision, decisionReason, mode string) *Entry {
	return NewEntry().
		Set("timestamp", timestamp).Set("requestId", requestID).Set("action", action).
		Set("reason", reason).Set("profile", profile).
		Set("decision", decision).Set("decisionReason", decisionReason).Set("mode", mode)
}

func Plain(timestamp string, requestID int64, action, decision, decisionReason, mode string) *Entry {
	return NewEntry().
		Set("timestamp", timestamp).Set("requestId", requestID).Set("action", action).
		Set("decision", decision).Set("decisionReason", decisionReason).Set("mode", mode)
}

func QueueExpired(timestamp string, requestID int64, action string, reason, profile, awsProfile any, credentials []string, decision, decisionReason, mode string) *Entry {
	e := NewEntry().
		Set("timestamp", timestamp).Set("requestId", requestID).Set("action", action).
		Set("reason", reason).Set("profile", profile).Set("awsProfile", awsProfile)
	if len(credentials) > 0 {
		e.Set("credentials", credentials)
	}
	return e.Set("decision", decision).Set("decisionReason", decisionReason).Set("mode", mode)
}

func GrantEvent(timestamp string, requestID int64, action string, profile, awsProfile any, credentials []string, decision, decisionReason, mode, grantID string) *Entry {
	return NewEntry().
		Set("timestamp", timestamp).Set("requestId", requestID).Set("action", action).
		Set("profile", profile).Set("awsProfile", awsProfile).Set("credentials", nonNil(credentials)).
		Set("decision", decision).Set("decisionReason", decisionReason).Set("mode", mode).
		Set("grantId", grantID)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func ArgvAudit(argv []string) *Entry {
	for _, token := range argv {
		if token == "" || hasSpace(token) {
			return NewEntry().Set("argv", nonNil(append([]string{}, argv...)))
		}
	}
	return NewEntry()
}

func hasSpace(s string) bool {
	for _, r := range s {
		if jscompat.IsSpace(r) {
			return true
		}
	}
	return false
}

func CommandResult(exitCode any, stdout, stderr *string, startedAt, nowMs float64) *jscompat.Object {
	raw := nowMs - startedAt
	duration := 0.0
	if !math.IsNaN(raw) && !math.IsInf(raw, 0) {
		duration = math.Max(0, math.Trunc(raw))
	}
	out := jscompat.NewObject()
	out.Set("exitCode", exitCode)
	out.Set("durationMs", duration)
	if stdout != nil {
		out.Set("stdout", jscompat.Slice(*stdout, 0, resultMax))
	}
	if stderr != nil {
		out.Set("stderr", jscompat.Slice(*stderr, 0, resultMax))
	}
	return out
}

func escapesAsUnits(r rune) bool {
	return (r >= 0x7f && r <= 0x9f) || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r)
}

func Encode(e *Entry) (string, error) {
	text, err := jscompat.Marshal(e.obj)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if escapesAsUnits(r) {
			writeUnits(&b, r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String(), nil
}

func writeUnits(b *strings.Builder, r rune) {
	if r <= 0xffff {
		fmt.Fprintf(b, `\u%04x`, r)
		return
	}
	v := r - 0x10000
	fmt.Fprintf(b, `\u%04x\u%04x`, 0xd800+(v>>10), 0xdc00+(v&0x3ff))
}

type Session struct {
	Status    string
	ID        *string
	Claims    *string
	HerdrPane *string
}

func (s Session) object() *jscompat.Object {
	o := jscompat.NewObject()
	o.Set("status", s.Status)
	if s.ID != nil {
		o.Set("id", *s.ID)
	}
	if s.Claims != nil {
		o.Set("claims", *s.Claims)
	}
	if s.HerdrPane != nil {
		o.Set("herdrPane", *s.HerdrPane)
	}
	return o
}

type sessionKey struct{}

func WithSession(ctx context.Context, s *Session) context.Context {
	return context.WithValue(ctx, sessionKey{}, s)
}

func sessionFrom(ctx context.Context) *Session {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(sessionKey{}).(*Session)
	return s
}

type Logger struct {
	Stderr io.Writer

	file      string
	mu        sync.Mutex
	followers map[int]func(string)
	nextID    int
}

func NewLogger(file string, stderr io.Writer) *Logger {
	if stderr == nil {
		stderr = os.Stderr
	}
	_ = os.MkdirAll(dirname(file), 0o777)
	return &Logger{file: file, Stderr: stderr, followers: map[int]func(string){}}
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

func (l *Logger) Follow(fn func(line string)) func() {
	l.mu.Lock()
	defer l.mu.Unlock()
	id := l.nextID
	l.nextID++
	l.followers[id] = fn
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.followers, id)
	}
}

func (l *Logger) Tail(maxLines int) []string {
	if maxLines <= 0 {
		return []string{}
	}
	f, err := os.Open(l.file)
	if err != nil {
		return []string{}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return []string{}
	}
	size := info.Size()
	length := size
	if length > tailReadMax {
		length = tailReadMax
	}
	start := size - length
	buf := make([]byte, length)
	n, _ := f.ReadAt(buf, start)
	text := jscompat.DecodeUTF8(buf[:n])
	if start > 0 {
		nl := strings.IndexByte(text, '\n')
		if nl >= 0 {
			text = text[nl+1:]
		} else {
			text = ""
		}
	}
	lines := []string{}
	for _, line := range strings.Split(text, "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return lines
}

func exempt(decision string) bool {
	return strings.HasPrefix(decision, "grant-") || decision == "mode"
}

func (l *Logger) Log(ctx context.Context, entry *Entry) {
	recorded := entry.clone()
	if v, ok := recorded.Get("reason"); ok {
		_, isString := v.(string)
		_, isUndefined := v.(jscompat.Undefined)
		if !isString && !isUndefined {
			recorded.obj.Delete("reason")
		}
	}
	if ambient := sessionFrom(ctx); ambient != nil {
		decision, _ := recorded.Get("decision")
		name, _ := decision.(string)
		current, has := recorded.Get("session")
		_, unset := current.(jscompat.Undefined)
		if (!has || unset) && !exempt(name) {
			recorded.Set("session", ambient.object())
		}
	}
	line, err := Encode(recorded)
	if err == nil {
		err = l.append(line + "\n")
	}
	if err != nil {
		fmt.Fprintln(l.Stderr, "[audit] write failed:", errorText(err))
		return
	}
	l.mu.Lock()
	followers := make([]func(string), 0, len(l.followers))
	for id := 0; id < l.nextID; id++ {
		if fn, ok := l.followers[id]; ok {
			followers = append(followers, fn)
		}
	}
	l.mu.Unlock()
	for _, fn := range followers {
		l.deliver(fn, line)
	}
}

func errorText(err error) string {
	if pe, ok := err.(*os.PathError); ok {
		return pe.Err.Error()
	}
	return err.Error()
}

func (l *Logger) deliver(fn func(string), line string) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintln(l.Stderr, "[audit] listener failed:", r)
		}
	}()
	fn(line)
}

func (l *Logger) append(text string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.OpenFile(l.file, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o666)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
