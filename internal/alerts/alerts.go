package alerts

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"broker/internal/jscompat"
)

const (
	Keep          = 500
	TextMax       = 4000
	CallerLimit   = 20
	GlobalLimit   = 60
	LimitWindowMs = 10 * 60_000
	DeviceCodeTTL = 10 * 60_000
	KindGcpLogin  = "gcp-login"
)

type Label struct {
	ID        *string
	Status    string
	HerdrPane *string
}

func Peer(label Label) *jscompat.Object {
	o := jscompat.NewObject()
	if label.ID != nil && *label.ID != "" {
		o.Set("id", *label.ID)
	}
	o.Set("status", label.Status)
	if label.HerdrPane != nil && *label.HerdrPane != "" {
		o.Set("herdrPane", *label.HerdrPane)
	}
	return o
}

func CallerKey(label Label) string {
	if label.ID != nil {
		return *label.ID
	}
	return "unverified"
}

func capText(text string) string {
	if jscompat.Len(text) > TextMax {
		return jscompat.Slice(text, 0, TextMax-1) + "…"
	}
	return text
}

type Store struct {
	Clock func() int64
	Rand  io.Reader
	Log   io.Writer

	file       string
	mu         sync.Mutex
	items      []*jscompat.Object
	listeners  []func()
	callerHits map[string][]int64
	globalHits []int64
}

func New(file string) *Store {
	_ = os.MkdirAll(dirname(file), 0o777)
	s := &Store{
		file:       file,
		Clock:      func() int64 { return time.Now().UnixMilli() },
		Rand:       rand.Reader,
		Log:        os.Stderr,
		callerHits: map[string][]int64{},
	}
	s.items = s.load()
	return s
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

func (s *Store) load() []*jscompat.Object {
	raw, err := os.ReadFile(s.file)
	if err != nil {
		return nil
	}
	var items []*jscompat.Object
	for _, row := range strings.Split(strings.ReplaceAll(jscompat.DecodeUTF8(raw), "\r\n", "\n"), "\n") {
		if row == "" {
			continue
		}
		v, err := jscompat.Parse(row)
		if err != nil {
			continue
		}
		if o, ok := v.(*jscompat.Object); ok {
			items = append(items, o)
		}
	}
	if len(items) > Keep {
		items = items[len(items)-Keep:]
	}
	return items
}

func (s *Store) persist() error {
	var b strings.Builder
	for i, e := range s.items {
		text, err := jscompat.Marshal(e)
		if err != nil {
			return err
		}
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(text)
	}
	if len(s.items) > 0 {
		b.WriteByte('\n')
	}
	tmp := fmt.Sprintf("%s.tmp.%d", s.file, os.Getpid())
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.file)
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
					fmt.Fprintln(s.Log, "[alerts] change listener failed:", r)
				}
			}()
			fn()
		}()
	}
}

func after(hits []int64, since int64) []int64 {
	var out []int64
	for _, t := range hits {
		if t > since {
			out = append(out, t)
		}
	}
	return out
}

func (s *Store) withinLimit(key string, now int64) bool {
	since := now - LimitWindowMs
	s.globalHits = after(s.globalHits, since)
	for k, hits := range s.callerHits {
		live := after(hits, since)
		if len(live) == 0 {
			delete(s.callerHits, k)
		} else {
			s.callerHits[k] = live
		}
	}
	own := s.callerHits[key]
	if len(own) >= CallerLimit || len(s.globalHits) >= GlobalLimit {
		return false
	}
	s.callerHits[key] = append(append([]int64{}, own...), now)
	s.globalHits = append(s.globalHits, now)
	return true
}

func (s *Store) mintID() (string, error) {
	for {
		var raw [5]byte
		if _, err := io.ReadFull(s.Rand, raw[:]); err != nil {
			return "", err
		}
		id := hex.EncodeToString(raw[:])
		taken := false
		for _, e := range s.items {
			if v, _ := e.Get("id"); v == id {
				taken = true
				break
			}
		}
		if !taken {
			return id, nil
		}
	}
}

func (s *Store) Add(text string, peer *jscompat.Object, key string) (*jscompat.Object, bool, error) {
	s.mu.Lock()
	now := s.Clock()
	if !s.withinLimit(key, now) {
		s.mu.Unlock()
		return nil, false, nil
	}
	id, err := s.mintID()
	if err != nil {
		s.mu.Unlock()
		return nil, false, err
	}
	at, ok := jscompat.ISOString(float64(now))
	if !ok {
		s.mu.Unlock()
		return nil, false, fmt.Errorf("alerts: clock out of range")
	}
	entry := jscompat.NewObject()
	entry.Set("id", id)
	entry.Set("at", at)
	entry.Set("text", capText(text))
	entry.Set("peer", peer)
	entry.Set("read", false)
	s.items = append(s.items, entry)
	if len(s.items) > Keep {
		s.items = s.items[len(s.items)-Keep:]
	}
	err = s.persist()
	s.mu.Unlock()
	if err != nil {
		return nil, false, err
	}
	s.changed()
	return entry, true, nil
}

func (s *Store) List() []*jscompat.Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*jscompat.Object, len(s.items))
	for i, e := range s.items {
		out[i] = e.Clone()
	}
	return out
}

func (s *Store) Dismiss(id string) (bool, error) {
	s.mu.Lock()
	var entry *jscompat.Object
	for _, e := range s.items {
		if v, _ := e.Get("id"); v == id {
			entry = e
			break
		}
	}
	if entry == nil {
		s.mu.Unlock()
		return false, nil
	}
	read, _ := entry.Get("read")
	if isTruthy(read) {
		s.mu.Unlock()
		return true, nil
	}
	entry.Set("read", true)
	err := s.persist()
	s.mu.Unlock()
	if err != nil {
		return true, err
	}
	s.changed()
	return true, nil
}

func isTruthy(v any) bool {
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

type DeviceCode struct {
	VerificationURL string
	UserCode        string
}

type DeviceCodes struct {
	Clock func() int64
	After func(d time.Duration, f func()) (stop func())
	Log   io.Writer

	ttlMs     int64
	mu        sync.Mutex
	entries   map[string]*held
	order     []string
	listeners []func()
}

type held struct {
	entry *jscompat.Object
	stop  func()
}

func NewDeviceCodes(ttlMs int64) *DeviceCodes {
	return &DeviceCodes{
		Clock: func() int64 { return time.Now().UnixMilli() },
		After: func(d time.Duration, f func()) func() {
			t := time.AfterFunc(d, f)
			return func() { t.Stop() }
		},
		Log:     os.Stderr,
		ttlMs:   ttlMs,
		entries: map[string]*held{},
	}
}

func (d *DeviceCodes) OnChange(fn func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.listeners = append(d.listeners, fn)
}

func (d *DeviceCodes) changed() {
	d.mu.Lock()
	listeners := append([]func(){}, d.listeners...)
	d.mu.Unlock()
	for _, fn := range listeners {
		func() {
			defer func() {
				if r := recover(); r != nil {
					fmt.Fprintln(d.Log, "[alerts] device code listener failed:", r)
				}
			}()
			fn()
		}()
	}
}

func (d *DeviceCodes) Add(id, session string, code DeviceCode) {
	d.add(id, session, code, "")
}

func (d *DeviceCodes) AddLogin(id, session, url string) {
	d.add(id, session, DeviceCode{VerificationURL: url}, KindGcpLogin)
}

func (d *DeviceCodes) add(id, session string, code DeviceCode, kind string) {
	d.Remove(id)
	now := d.Clock()
	at, _ := jscompat.ISOString(float64(now))
	expiresAt, _ := jscompat.ISOString(float64(now + d.ttlMs))
	entry := jscompat.NewObject()
	entry.Set("id", id)
	entry.Set("session", session)
	entry.Set("verificationUrl", code.VerificationURL)
	entry.Set("userCode", code.UserCode)
	entry.Set("at", at)
	entry.Set("expiresAt", expiresAt)
	if kind != "" {
		entry.Set("kind", kind)
	}
	stop := d.After(time.Duration(d.ttlMs)*time.Millisecond, func() { d.Remove(id) })
	d.mu.Lock()
	d.entries[id] = &held{entry: entry, stop: stop}
	d.order = append(d.order, id)
	d.mu.Unlock()
	d.changed()
}

func (d *DeviceCodes) Remove(id string) {
	d.mu.Lock()
	h, ok := d.entries[id]
	if !ok {
		d.mu.Unlock()
		return
	}
	delete(d.entries, id)
	for i, k := range d.order {
		if k == id {
			d.order = append(d.order[:i:i], d.order[i+1:]...)
			break
		}
	}
	d.mu.Unlock()
	h.stop()
	d.changed()
}

func (d *DeviceCodes) List() []*jscompat.Object {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]*jscompat.Object, 0, len(d.order))
	for _, id := range d.order {
		out = append(out, d.entries[id].entry.Clone())
	}
	return out
}
