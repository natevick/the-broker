package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"
)

const (
	activityKeep   = 500
	activityShown  = 200
	maxFrameBytes  = 16 << 20
	callTimeout    = 10 * time.Second
	writeTimeout   = 5 * time.Second
	backoffStart   = 500 * time.Millisecond
	backoffCeiling = 10 * time.Second
)

var (
	errBrokerDown = errors.New("broker is not connected")
	errNotPending = errors.New("that request is not pending")
	errNotGrant   = errors.New("that request cannot be granted")
	errStale      = errors.New("that request changed since it was shown; review it again")
	errNoAlways   = errors.New("that request does not offer Allow Always")
)

type reply struct {
	OK    bool
	Error string
	Raw   string
}

type Snapshot struct {
	Connected bool           `json:"connected"`
	ServerNow int64          `json:"serverNow"`
	Pending   []PendingView  `json:"pending"`
	Queue     []QueueView    `json:"queue"`
	Grants    []GrantView    `json:"grants"`
	Activity  []ActivityView `json:"activity"`
	Mode      ModeView       `json:"mode"`
	Notice    string         `json:"notice"`

	Alerts      AlertsSummary    `json:"alerts"`
	DeviceCodes []DeviceCodeView `json:"deviceCodes"`

	Asks    []AskView `json:"asks"`
	AsksOff string    `json:"asksOff"`
}

type Broker struct {
	dial  func(context.Context) (net.Conn, error)
	clock func() time.Time
	log   *slog.Logger

	mu          sync.Mutex
	conn        net.Conn
	connected   bool
	gen         uint64
	connectedAt time.Time
	pending     []event
	queue       []queueItem
	queueReady  bool
	alerts      []alertItem
	deviceCodes []deviceCodeItem
	alertsRev   uint64
	alertsReady bool
	asks        []askItem
	asksReady   bool
	started     map[string]string
	heldSettles map[string]heldSettle
	grants      []grant
	activity    []string
	mode        string
	modeExp     *int64
	notice      string
	ref         int
	waiters     map[int]chan reply
	subs        map[chan struct{}]struct{}
	afterCheck  func()
	beforeWrite func()
}

func newBroker(dial func(context.Context) (net.Conn, error), clock func() time.Time, log *slog.Logger) *Broker {
	return &Broker{dial: dial, clock: clock, log: log, waiters: map[int]chan reply{}, subs: map[chan struct{}]struct{}{}}
}

func unixDialer(path string) func(context.Context) (net.Conn, error) {
	return func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", path)
	}
}

func (b *Broker) Subscribe() (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		delete(b.subs, ch)
		b.mu.Unlock()
	}
}

func (b *Broker) notifyLocked() {
	for ch := range b.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (b *Broker) Poke() {
	b.mu.Lock()
	b.notifyLocked()
	b.mu.Unlock()
}

func (b *Broker) Run(ctx context.Context) {
	backoff := backoffStart
	for ctx.Err() == nil {
		conn, err := b.dial(ctx)
		if err != nil {
			b.log.Warn("broker dial failed", "err", err)
		} else {
			backoff = backoffStart
			b.session(ctx, conn)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, backoffCeiling)
	}
}

func (b *Broker) session(ctx context.Context, conn net.Conn) {
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	b.mu.Lock()
	b.conn = conn
	b.connected = true
	b.gen++
	b.connectedAt = b.clock()
	b.pending = nil
	b.queue = nil
	b.queueReady = false
	b.clearAlertsLocked()
	b.clearAsksLocked()
	b.notice = ""
	b.mu.Unlock()
	for _, t := range []string{"grant.subscribe", "activity.subscribe", "mode.subscribe", "queue.subscribe", "alerts.subscribe", "asks.subscribe"} {
		if err := b.send(map[string]any{"type": t, "ref": b.nextRef()}); err != nil {
			break
		}
	}
	held := b.takeHeldSettles()
	b.mu.Lock()
	b.notifyLocked()
	b.mu.Unlock()
	if len(held) > 0 {
		go b.retryHeldSettles(ctx, held)
	}

	sc := bufio.NewScanner(conn)
	sc.Buffer(make([]byte, 64*1024), maxFrameBytes)
	for sc.Scan() {
		b.handleLine(sc.Text())
	}
	conn.Close()

	b.mu.Lock()
	b.conn = nil
	b.connected = false
	b.pending = nil
	b.queue = nil
	b.queueReady = false
	b.clearAlertsLocked()
	b.clearAsksLocked()
	for ref, w := range b.waiters {
		w <- reply{Error: errBrokerDown.Error()}
		delete(b.waiters, ref)
	}
	b.notifyLocked()
	b.mu.Unlock()
}

func (b *Broker) nextRef() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ref++
	return b.ref
}

func (b *Broker) send(frame map[string]any) error {
	b.mu.Lock()
	conn := b.conn
	b.mu.Unlock()
	if conn == nil {
		return errBrokerDown
	}
	return writeFrame(conn, frame)
}

func writeFrame(conn net.Conn, frame map[string]any) error {
	payload, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err = conn.Write(append(payload, '\n'))
	return err
}

func (b *Broker) handleLine(line string) {
	var head struct {
		Type string `json:"type"`
	}
	if line == "" || json.Unmarshal([]byte(line), &head) != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch head.Type {
	case "add":
		var e event
		if json.Unmarshal([]byte(line), &e) != nil {
			return
		}
		b.addPendingLocked(e)
	case "remove":
		var e event
		if json.Unmarshal([]byte(line), &e) != nil {
			return
		}
		b.removePendingLocked(e.ID)
	case "grant.result":
		var raw struct {
			Ref    int             `json:"ref"`
			OK     bool            `json:"ok"`
			Error  string          `json:"error"`
			Grants json.RawMessage `json:"grants"`
		}
		if json.Unmarshal([]byte(line), &raw) != nil {
			return
		}
		b.setGrantsLocked(raw.Grants)
		b.deliverLocked(raw.Ref, reply{OK: raw.OK, Error: raw.Error})
	case "queue", "queue.result":
		var raw struct {
			Ref   int             `json:"ref"`
			OK    *bool           `json:"ok"`
			Error string          `json:"error"`
			Items json.RawMessage `json:"items"`
		}
		if json.Unmarshal([]byte(line), &raw) != nil {
			return
		}
		failed := raw.OK != nil && !*raw.OK
		if !failed {
			b.setQueueLocked(raw.Items)
		}
		if head.Type == "queue.result" {
			b.deliverLocked(raw.Ref, reply{OK: !failed, Error: raw.Error, Raw: line})
		}
	case "alerts", "alerts.result":
		var raw struct {
			Ref         int             `json:"ref"`
			OK          *bool           `json:"ok"`
			Error       string          `json:"error"`
			Items       json.RawMessage `json:"items"`
			DeviceCodes json.RawMessage `json:"deviceCodes"`
		}
		if json.Unmarshal([]byte(line), &raw) != nil {
			return
		}
		failed := raw.OK != nil && !*raw.OK
		if !failed {
			b.setAlertsLocked(raw.Items, raw.DeviceCodes)
		}
		if head.Type == "alerts.result" {
			b.deliverLocked(raw.Ref, reply{OK: !failed, Error: raw.Error, Raw: line})
		}
	case "gcp.login.result":
		var raw struct {
			Ref   int    `json:"ref"`
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(line), &raw) != nil {
			return
		}
		b.deliverLocked(raw.Ref, reply{OK: raw.OK, Error: raw.Error})
	case "asks", "asks.result":
		var raw struct {
			Ref   int             `json:"ref"`
			OK    *bool           `json:"ok"`
			Error string          `json:"error"`
			Items json.RawMessage `json:"items"`
		}
		if json.Unmarshal([]byte(line), &raw) != nil {
			return
		}
		failed := raw.OK != nil && !*raw.OK
		if !failed {
			b.setAsksLocked(raw.Items)
		}
		if head.Type == "asks.result" {
			b.deliverLocked(raw.Ref, reply{OK: !failed, Error: raw.Error, Raw: line})
		}
	case "grants":
		var raw struct {
			Grants json.RawMessage `json:"grants"`
		}
		if json.Unmarshal([]byte(line), &raw) != nil {
			return
		}
		b.setGrantsLocked(raw.Grants)
	case "activity":
		var m struct {
			Line string `json:"line"`
		}
		if json.Unmarshal([]byte(line), &m) != nil || m.Line == "" {
			return
		}
		b.activity = append(b.activity, m.Line)
		if len(b.activity) > activityKeep {
			b.activity = b.activity[len(b.activity)-activityKeep:]
		}
	case "activity.result":
		var m struct {
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(line), &m) != nil || m.OK || m.Error == "" {
			return
		}
		b.notice = cleanLine(m.Error)
	case "repeat-asks.result":
		var raw struct {
			Ref   int    `json:"ref"`
			OK    bool   `json:"ok"`
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(line), &raw) != nil {
			return
		}
		b.deliverLocked(raw.Ref, reply{OK: raw.OK, Error: raw.Error, Raw: line})
	case "mode", "mode.result":
		var raw struct {
			Ref       int             `json:"ref"`
			Mode      string          `json:"mode"`
			ExpiresAt json.RawMessage `json:"expiresAt"`
			OK        *bool           `json:"ok"`
			Error     string          `json:"error"`
		}
		if json.Unmarshal([]byte(line), &raw) != nil {
			return
		}
		failed := raw.OK != nil && !*raw.OK
		if !failed && raw.Mode != "" {
			b.mode = raw.Mode
			b.modeExp = nil
			var n int64
			if len(raw.ExpiresAt) > 0 && string(raw.ExpiresAt) != "null" && json.Unmarshal(raw.ExpiresAt, &n) == nil {
				b.modeExp = &n
			}
		}
		if head.Type == "mode.result" {
			if !b.deliverLocked(raw.Ref, reply{OK: !failed, Error: raw.Error}) && failed {
				b.notice = cleanLine(raw.Error)
			}
		}
	default:
		return
	}
	b.notifyLocked()
}

func (b *Broker) deliverLocked(ref int, r reply) bool {
	w, ok := b.waiters[ref]
	if !ok {
		return false
	}
	delete(b.waiters, ref)
	w <- r
	return true
}

func (b *Broker) setGrantsLocked(raw json.RawMessage) {
	if len(raw) == 0 || string(raw) == "null" {
		return
	}
	var gs []grant
	if json.Unmarshal(raw, &gs) != nil {
		return
	}
	b.grants = gs
}

func (b *Broker) addPendingLocked(e event) {
	for i := range b.pending {
		if b.pending[i].RequestID == e.RequestID {
			b.pending[i] = e
			return
		}
	}
	b.pending = append(b.pending, e)
}

func (b *Broker) removePendingLocked(id int) {
	for i := range b.pending {
		if b.pending[i].RequestID == id {
			b.pending = append(b.pending[:i], b.pending[i+1:]...)
			return
		}
	}
}

func (b *Broker) findPendingLocked(id int) (event, bool) {
	for _, e := range b.pending {
		if e.RequestID == id && !(e.ExpiresAt > 0 && b.clock().UnixMilli() > e.ExpiresAt) {
			return e, true
		}
	}
	return event{}, false
}

func fingerprintOf(e event, gen uint64) string {
	var session approvalSession
	if e.Session != nil {
		session = *e.Session
	}
	raw, _ := json.Marshal(struct {
		ID              int             `json:"id"`
		Action          string          `json:"action"`
		Argv            []string        `json:"argv"`
		Cwd             string          `json:"cwd"`
		Creds           []string        `json:"creds"`
		Profile         string          `json:"profile"`
		AWS             *awsID          `json:"aws"`
		ExpiresAt       int64           `json:"expiresAt"`
		TimeoutMs       int64           `json:"timeoutMs"`
		Details         string          `json:"details"`
		Reason          string          `json:"reason"`
		Context         string          `json:"context"`
		Root            bool            `json:"root"`
		Grantable       bool            `json:"grantable"`
		HasSess         bool            `json:"hasSession"`
		Session         approvalSession `json:"session"`
		AllowAlwaysRule string          `json:"allowAlwaysRule"`
		AllowAlwaysNote string          `json:"allowAlwaysNote"`
		Gen             uint64          `json:"gen"`
	}{e.RequestID, e.Action, e.Argv, e.Cwd, e.Credentials, e.Profile, e.AWS, e.ExpiresAt, e.TimeoutMs,
		e.Details, e.Reason, e.Context, e.Root, e.Grantable, e.Session != nil, session, e.AllowAlwaysRule, e.AllowAlwaysNote, gen})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (b *Broker) Pending(id int) (event, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.findPendingLocked(id)
}

type checkedRequest struct {
	event event
	gen   uint64
}

// settled reports whether the broker has been connected long enough to have
// replayed its requests, so that one not listed is really over.
func (b *Broker) settled() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.connected && b.clock().Sub(b.connectedAt) >= clearAfter
}

func (b *Broker) PendingChecked(id int, fingerprint string) (event, error) {
	c, err := b.pendingBound(id, fingerprint)
	return c.event, err
}

func (b *Broker) pendingBound(id int, fingerprint string) (checkedRequest, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, err := b.checkedLocked(id, fingerprint)
	return checkedRequest{event: e, gen: b.gen}, err
}

func (b *Broker) checkedLocked(id int, fingerprint string) (event, error) {
	if !b.connected {
		return event{}, errBrokerDown
	}
	e, ok := b.findPendingLocked(id)
	if !ok {
		return event{}, errNotPending
	}
	if fingerprint == "" || fingerprint != fingerprintOf(e, b.gen) {
		return event{}, errStale
	}
	return e, nil
}

func (b *Broker) Mode() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.mode
}

func (b *Broker) Decide(id int, fingerprint, decision string) error {
	if decision != "approve" && decision != "deny" && decision != "always" {
		return errors.New("decision must be approve, deny or always")
	}
	b.mu.Lock()
	if !b.connected || b.conn == nil {
		b.mu.Unlock()
		return errBrokerDown
	}
	e, err := b.checkedLocked(id, fingerprint)
	if err != nil {
		b.mu.Unlock()
		return err
	}
	if decision == "always" && !allowAlwaysOffered(e) {
		b.mu.Unlock()
		return errNoAlways
	}
	conn := b.conn
	b.mu.Unlock()
	if err := writeFrame(conn, map[string]any{"id": id, "decision": decision}); err != nil {
		return err
	}
	b.mu.Lock()
	b.removePendingLocked(id)
	b.notifyLocked()
	b.mu.Unlock()
	return nil
}

func (b *Broker) call(ctx context.Context, frame map[string]any, wantGen uint64) (reply, error) {
	return b.callWithin(ctx, frame, wantGen, callTimeout)
}

func (b *Broker) callWithin(ctx context.Context, frame map[string]any, wantGen uint64, timeout time.Duration) (reply, error) {
	ref := b.nextRef()
	frame["ref"] = ref
	w := make(chan reply, 1)
	b.mu.Lock()
	if !b.connected || b.conn == nil {
		b.mu.Unlock()
		return reply{}, errBrokerDown
	}
	if wantGen != 0 && b.gen != wantGen {
		b.mu.Unlock()
		return reply{}, errStale
	}
	conn := b.conn
	b.waiters[ref] = w
	b.mu.Unlock()
	cancel := func() {
		b.mu.Lock()
		delete(b.waiters, ref)
		b.mu.Unlock()
	}
	if b.beforeWrite != nil {
		b.beforeWrite()
	}
	if err := writeFrame(conn, frame); err != nil {
		cancel()
		return reply{}, err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-w:
		return r, nil
	case <-timer.C:
		cancel()
		return reply{}, errors.New("broker did not answer in time")
	case <-ctx.Done():
		cancel()
		return reply{}, ctx.Err()
	}
}

func (b *Broker) GrantFromPending(ctx context.Context, d grantDraft, fingerprint string) (reply, error) {
	c, err := b.pendingBound(d.Request.RequestID, fingerprint)
	if err != nil {
		return reply{}, err
	}
	if !c.event.Grantable {
		return reply{}, errNotGrant
	}
	if b.afterCheck != nil {
		b.afterCheck()
	}
	d.Request = c.event
	r, err := b.call(ctx, d.frame(0), c.gen)
	r.Error = cleanLine(r.Error)
	return r, err
}

func (b *Broker) GrantOp(ctx context.Context, frame map[string]any) (reply, error) {
	r, err := b.call(ctx, frame, 0)
	r.Error = cleanLine(r.Error)
	return r, err
}

func (b *Broker) RepeatAsks(ctx context.Context, days int) (repeatAsksWire, error) {
	r, err := b.call(ctx, map[string]any{"type": "repeat-asks", "days": days}, 0)
	if err != nil {
		return repeatAsksWire{}, err
	}
	if !r.OK {
		return repeatAsksWire{}, errors.New(cleanLine(r.Error))
	}
	var wire repeatAsksWire
	if json.Unmarshal([]byte(r.Raw), &wire) != nil {
		return repeatAsksWire{}, errors.New("the broker sent an unreadable repeat-asks answer")
	}
	return wire, nil
}

func (b *Broker) SetMode(ctx context.Context, mode string, duration any) (reply, error) {
	frame := map[string]any{"type": "mode.set", "mode": mode}
	if duration != nil {
		frame["duration"] = duration
	}
	r, err := b.call(ctx, frame, 0)
	r.Error = cleanLine(r.Error)
	return r, err
}

func (b *Broker) Snapshot() Snapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock()
	s := Snapshot{
		Connected: b.connected,
		ServerNow: now.UnixMilli(),
		Pending:   []PendingView{},
		Queue:     make([]QueueView, 0, len(b.queue)),
		Asks:      make([]AskView, 0, len(b.asks)),
		Grants:    make([]GrantView, 0, len(b.grants)),
		Mode:      ModeView{Mode: cleanLine(b.mode), ExpiresAt: b.modeExp},
		Notice:    b.notice,
	}
	for _, e := range b.pending {
		if e.ExpiresAt > 0 && now.UnixMilli() > e.ExpiresAt {
			continue
		}
		s.Pending = append(s.Pending, pendingView(e, fingerprintOf(e, b.gen)))
	}
	for _, q := range b.queue {
		s.Queue = append(s.Queue, queueView(q))
	}
	for _, a := range b.asks {
		v := askView(a)
		v.Started = cleanLine(b.started[a.ID])
		s.Asks = append(s.Asks, v)
	}
	for _, g := range b.grants {
		s.Grants = append(s.Grants, grantView(g))
	}
	s.Alerts = AlertsSummary{Total: len(b.alerts), Rev: b.alertsRev}
	for _, a := range b.alerts {
		if !a.Read {
			s.Alerts.Unread++
		}
	}
	s.DeviceCodes = make([]DeviceCodeView, 0, len(b.deviceCodes))
	for _, d := range b.deviceCodes {
		s.DeviceCodes = append(s.DeviceCodes, deviceCodeView(d))
	}
	lines := b.activity
	if len(lines) > activityShown {
		lines = lines[len(lines)-activityShown:]
	}
	s.Activity = make([]ActivityView, 0, len(lines))
	for _, l := range lines {
		s.Activity = append(s.Activity, presentActivity(l, b.grants))
	}
	return s
}

type PushGrant struct {
	ID        string
	ExpiresAt int64
}

type PushAlert struct {
	ID string
	At int64
}

type PushState struct {
	Gen         uint64
	Connected   bool
	Pending     []int
	Grants      []PushGrant
	Alerts      []PushAlert
	DeviceCodes []string
	AlertsReady bool
	Asks        []string
	AsksReady   bool
	Queued      []string
	QueueReady  bool
}

func (b *Broker) PushState() PushState {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock().UnixMilli()
	st := PushState{Gen: b.gen, Connected: b.connected, AlertsReady: b.alertsReady, AsksReady: b.asksReady, QueueReady: b.queueReady}
	for _, e := range b.pending {
		if !(e.ExpiresAt > 0 && now > e.ExpiresAt) {
			st.Pending = append(st.Pending, e.RequestID)
		}
	}
	for _, g := range b.grants {
		if g.ExpiresAt != nil {
			st.Grants = append(st.Grants, PushGrant{ID: g.ID, ExpiresAt: *g.ExpiresAt})
		}
	}
	for _, a := range b.alerts {
		if !a.Read {
			st.Alerts = append(st.Alerts, PushAlert{ID: a.ID, At: millis(a.At)})
		}
	}
	for _, d := range b.deviceCodes {
		st.DeviceCodes = append(st.DeviceCodes, d.ID)
	}
	for _, a := range b.asks {
		st.Asks = append(st.Asks, a.ID)
	}
	for _, q := range b.queue {
		st.Queued = append(st.Queued, strconv.Itoa(q.ID))
	}
	return st
}
