package daemon

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"broker/internal/alerts"
	"broker/internal/approval"
	"broker/internal/asks"
	"broker/internal/audit"
	"broker/internal/grants"
	"broker/internal/jscompat"
	"broker/internal/modes"
	"broker/internal/policy"
)

const (
	activityTail           = 200
	bypassDurationHelp     = "bypass needs a finite duration: 15m, 1h, 8h, until-midnight, or a positive integer of milliseconds"
	allowAlwaysUnavailable = "Allow Always isn't available for this command; approve once or create a grant"
	maxSafeInteger         = 9007199254740991
)

type queueControl interface {
	list() ([]*jscompat.Object, error)
	approve(id int64) reply
	deny(id int64) bool
	approving(id int64) bool
}

type alertControl struct {
	store       *alerts.Store
	deviceCodes *alerts.DeviceCodes
}

type paneServices struct {
	audit         *audit.Logger
	modes         *modes.Manager
	auditMode     func(status modes.Status, reason string)
	onAllowAlways approval.AllowAlwaysCommit
	repeatAsks    func(days any) (*jscompat.Object, error)
	queue         queueControl
	alerts        *alertControl
	asks          *asks.Store
	gcpCode       func(code string) error
}

type pendingApproval struct {
	req       approvalReq
	result    chan approval.Result
	settled   bool
	expiresAt *float64
	timeoutMs *float64
}

type Pane struct {
	path   string
	grants *grants.Store
	svc    paneServices
	stderr io.Writer
	stdout io.Writer

	mu              sync.Mutex
	listener        net.Listener
	clients         map[*paneClient]struct{}
	pending         map[int64]*pendingApproval
	grantClients    map[*paneClient]struct{}
	activityClients map[*paneClient]struct{}
	modeClients     map[*paneClient]struct{}
	queueClients    map[*paneClient]struct{}
	alertClients    map[*paneClient]struct{}
	askClients      map[*paneClient]struct{}
	gcpClients      map[*paneClient]struct{}
	grantFor        map[int64]string
	chmodFailed     bool
}

func newPane(path string, grantStore *grants.Store, svc paneServices, stdout, stderr io.Writer) *Pane {
	p := &Pane{
		path: path, grants: grantStore, svc: svc, stdout: stdout, stderr: stderr,
		clients: map[*paneClient]struct{}{}, pending: map[int64]*pendingApproval{},
		grantClients: map[*paneClient]struct{}{}, activityClients: map[*paneClient]struct{}{},
		modeClients: map[*paneClient]struct{}{}, queueClients: map[*paneClient]struct{}{},
		alertClients: map[*paneClient]struct{}{}, askClients: map[*paneClient]struct{}{},
		grantFor: map[int64]string{}, gcpClients: map[*paneClient]struct{}{},
	}
	if svc.audit != nil {
		svc.audit.Follow(func(line string) {
			p.mu.Lock()
			defer p.mu.Unlock()
			frame := encodeFrame(object("type", "activity", "line", line))
			for c := range p.activityClients {
				c.push(frame)
			}
		})
	}
	return p
}

func encodeFrame(v any) []byte {
	text, err := jscompat.Marshal(v)
	if err != nil {
		return nil
	}
	return []byte(text + "\n")
}

func (p *Pane) start() {
	_ = os.Remove(p.path)
	previous := syscall.Umask(approveBindUmask)
	ln, err := listenUnix(p.path)
	syscall.Umask(previous)
	if err != nil {
		fmt.Fprintln(p.stderr, "[pane] server error:", err)
		return
	}
	if err := os.Chmod(p.path, approveSocketMode); err != nil {
		fmt.Fprintln(p.stderr, "[pane] FATAL: chmod 0600 failed, closing socket:", err)
		p.mu.Lock()
		p.chmodFailed = true
		clients := p.clients
		p.clients = map[*paneClient]struct{}{}
		p.mu.Unlock()
		for c := range clients {
			c.close()
		}
		_ = ln.Close()
		return
	}
	fmt.Fprintf(p.stdout, "[pane] approval socket %s (0600)\n", p.path)
	p.mu.Lock()
	p.listener = ln
	p.mu.Unlock()
	go acceptAll(ln, p.stderr, p.onClient)
}

func (p *Pane) connected() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.clients) > 0
}

func (p *Pane) alertSubscribers() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.alertClients)
}

func (p *Pane) signInListeners() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.alertClients) + len(p.gcpClients)
}

func (p *Pane) gcpLogins() []any {
	logins := []any{}
	if p.svc.alerts == nil {
		return logins
	}
	for _, entry := range p.svc.alerts.deviceCodes.List() {
		if kind, _ := entry.Get("kind"); kind == alerts.KindGcpLogin {
			logins = append(logins, entry)
		}
	}
	return logins
}

func (p *Pane) broadcastDeviceCodes() {
	p.broadcastAlerts()
	p.sendAll(p.gcpClients, object("type", "gcp.logins", "deviceCodes", p.gcpLogins()))
}

func (p *Pane) onClient(conn net.Conn) {
	c := newPaneClient(conn)
	p.mu.Lock()
	if p.chmodFailed {
		p.mu.Unlock()
		_ = conn.Close()
		return
	}
	p.clients[c] = struct{}{}
	ids := make([]int64, 0, len(p.pending))
	for id := range p.pending {
		ids = append(ids, id)
	}
	sortIDs(ids)
	for _, id := range ids {
		pending := p.pending[id]
		c.push(encodeFrame(pending.req.frame(pending.expiresAt, pending.timeoutMs)))
	}
	p.mu.Unlock()
	go c.writeLoop()
	defer p.drop(c)

	reader := bufio.NewReader(conn)
	for {
		raw, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		if line := jscompat.Trim(jscompat.DecodeUTF8(raw)); line != "" {
			p.onLine(c, line)
		}
	}
}

func sortIDs(ids []int64) {
	for i := 1; i < len(ids); i++ {
		for j := i; j > 0 && ids[j] < ids[j-1]; j-- {
			ids[j], ids[j-1] = ids[j-1], ids[j]
		}
	}
}

func (p *Pane) drop(c *paneClient) {
	p.mu.Lock()
	delete(p.clients, c)
	delete(p.grantClients, c)
	delete(p.activityClients, c)
	delete(p.modeClients, c)
	delete(p.queueClients, c)
	delete(p.alertClients, c)
	delete(p.askClients, c)
	delete(p.gcpClients, c)
	p.mu.Unlock()
	c.finish()
}

func (p *Pane) send(c *paneClient, v any) {
	if frame := encodeFrame(v); frame != nil {
		c.push(frame)
	}
}

func (p *Pane) sendAll(set map[*paneClient]struct{}, v any) {
	frame := encodeFrame(v)
	if frame == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for c := range set {
		c.push(frame)
	}
}

func (p *Pane) subscribe(set map[*paneClient]struct{}, c *paneClient) {
	p.mu.Lock()
	set[c] = struct{}{}
	p.mu.Unlock()
}

func errorFrame(err error) *jscompat.Object {
	return object("ok", false, "error", err.Error())
}

func typeOf(msg *jscompat.Object) (string, bool) {
	v, _ := msg.Get("type")
	text, ok := v.(string)
	return text, ok
}

func (p *Pane) onLine(c *paneClient, line string) {
	parsed, err := jscompat.Parse(line)
	if err != nil {
		return
	}
	if parsed == nil {
		p.send(c, object("ok", false, "error", "Cannot read properties of null (reading 'type')"))
		return
	}
	msg, isObject := parsed.(*jscompat.Object)
	if !isObject {
		return
	}
	if kind, ok := typeOf(msg); ok {
		switch {
		case strings.HasPrefix(kind, "grant."):
			p.onGrant(c, msg, kind)
			return
		case strings.HasPrefix(kind, "activity."):
			p.onActivity(c, msg, kind)
			return
		case strings.HasPrefix(kind, "queue."):
			p.onQueue(c, msg, kind)
			return
		case strings.HasPrefix(kind, "alerts."):
			p.onAlerts(c, msg, kind)
			return
		case strings.HasPrefix(kind, "asks."):
			p.onAsks(c, msg, kind)
			return
		case kind == "repeat-asks":
			go p.onRepeatAsks(c, msg)
			return
		case strings.HasPrefix(kind, "mode."):
			p.onMode(c, msg, kind)
			return
		case strings.HasPrefix(kind, "gcp."):
			p.onGcp(c, msg, kind)
			return
		}
	}
	p.onDecision(msg)
}

func integerKey(v any) (int64, bool) {
	f, ok := v.(float64)
	if !ok || f != math.Trunc(f) || math.Abs(f) > maxSafeInteger {
		return 0, false
	}
	return int64(f), true
}

func (p *Pane) onDecision(msg *jscompat.Object) {
	idValue, hasID := msg.Get("id")
	if !hasID || idValue == nil {
		return
	}
	id, ok := integerKey(idValue)
	if !ok {
		return
	}
	p.mu.Lock()
	pending := p.pending[id]
	p.mu.Unlock()
	if pending == nil || pending.settled {
		return
	}
	decisionValue, _ := msg.Get("decision")
	text, isText := decisionValue.(string)
	if !isText {
		return
	}
	decision, ok := approval.DecisionFor(text, pending.req.Root)
	if !ok {
		return
	}
	if decision != approval.AllowAlways {
		p.settle(id, approval.Result{Decision: decision})
		return
	}
	if !approval.OffersAllowAlways(pending.req.Request) {
		p.settle(id, approval.Result{Decision: approval.AllowAlways, Detail: orDefault(pending.req.AllowAlwaysNote, allowAlwaysUnavailable)})
		return
	}
	outcome := policy.Commit{Detail: orDefault(pending.req.AllowAlwaysNote, allowAlwaysUnavailable)}
	if len(pending.req.Argv) > 0 {
		outcome = policy.Commit{Detail: allowAlwaysUnavailable}
		if p.svc.onAllowAlways != nil {
			outcome = p.svc.onAllowAlways(pending.req.Argv)
		}
	}
	p.settle(id, approval.Result{Decision: approval.AllowAlways, Installed: outcome.Installed, Detail: outcome.Detail})
}

func orDefault(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

func (p *Pane) settle(id int64, result approval.Result) {
	p.mu.Lock()
	pending := p.pending[id]
	if pending == nil || pending.settled {
		p.mu.Unlock()
		return
	}
	pending.settled = true
	delete(p.pending, id)
	frame := encodeFrame(object("type", "remove", "id", id, "by", "pane"))
	for c := range p.clients {
		c.push(frame)
	}
	p.mu.Unlock()
	pending.result <- result
}

func (p *Pane) requestApproval(req approvalReq, timeoutMs float64) <-chan approval.Result {
	pending := &pendingApproval{req: req, result: make(chan approval.Result, 1)}
	if timeoutMs != 0 && !math.IsNaN(timeoutMs) {
		expires := float64(time.Now().UnixMilli()) + timeoutMs
		pending.expiresAt = &expires
	}
	if timeoutMs > 0 {
		window := timeoutMs
		pending.timeoutMs = &window
	}
	frame := encodeFrame(req.frame(pending.expiresAt, pending.timeoutMs))
	p.mu.Lock()
	p.pending[int64(req.RequestID)] = pending
	for c := range p.clients {
		c.push(frame)
	}
	p.mu.Unlock()
	return pending.result
}

func (p *Pane) cancel(id int64, by string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	pending := p.pending[id]
	if pending == nil {
		return
	}
	pending.settled = true
	delete(p.pending, id)
	frame := encodeFrame(object("type", "remove", "id", id, "by", by))
	for c := range p.clients {
		c.push(frame)
	}
}

func (p *Pane) takeGrantID(requestID int64) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	id, ok := p.grantFor[requestID]
	delete(p.grantFor, requestID)
	return id, ok
}

func replyWith(c *paneClient, p *Pane, kind, op string, msg *jscompat.Object) func(r *jscompat.Object) {
	return func(r *jscompat.Object) {
		out := object("type", kind, "op", op)
		if ref, ok := msg.Get("ref"); ok {
			out.Set("ref", ref)
		}
		for _, k := range r.Keys() {
			v, _ := r.Get(k)
			out.Set(k, v)
		}
		p.send(c, out)
	}
}

func suffix(kind, prefix string) string { return kind[len(prefix):] }

func (p *Pane) onActivity(c *paneClient, msg *jscompat.Object, kind string) {
	op := suffix(kind, "activity.")
	reply := replyWith(c, p, "activity.result", op, msg)
	if op != "subscribe" {
		reply(object("ok", false, "error", "activity is read-only"))
		return
	}
	if p.svc.audit == nil {
		reply(object("ok", false, "error", "activity is not enabled"))
		return
	}
	p.subscribe(p.activityClients, c)
	reply(object("ok", true))
	for _, line := range p.svc.audit.Tail(activityTail) {
		p.send(c, object("type", "activity", "line", line))
	}
}

func itemsOf(items []*jscompat.Object) []any {
	out := make([]any, len(items))
	for i, item := range items {
		out[i] = item
	}
	return out
}

func (p *Pane) onQueue(c *paneClient, msg *jscompat.Object, kind string) {
	op := suffix(kind, "queue.")
	reply := replyWith(c, p, "queue.result", op, msg)
	queue := p.svc.queue
	if queue == nil {
		reply(object("ok", false, "error", "the queue is not enabled"))
		return
	}
	if op == "list" || op == "subscribe" {
		items, err := queue.list()
		if err != nil {
			reply(errorFrame(err))
			return
		}
		if op == "subscribe" {
			p.subscribe(p.queueClients, c)
		}
		reply(object("ok", true, "items", itemsOf(items)))
		return
	}
	if op != "approve" && op != "deny" {
		reply(object("ok", false, "error", "unknown queue operation"))
		return
	}
	idValue, _ := msg.Get("id")
	id, isInteger := integerKey(idValue)
	if !isInteger {
		reply(object("ok", false, "error", "id must be a queued item id"))
		return
	}
	if op == "deny" {
		if queue.approving(id) {
			reply(object("ok", false, "id", id, "error", "queued item is being approved"))
			return
		}
		if queue.deny(id) {
			reply(object("ok", true, "id", id))
		} else {
			reply(object("ok", false, "id", id, "error", "queued item not found"))
		}
		return
	}
	go func() {
		res := queue.approve(id)
		body, _ := res.body.(*jscompat.Object)
		if res.status >= 400 {
			text := fmt.Sprintf("status %d", res.status)
			if body != nil {
				if v, ok := body.Get("error"); ok {
					if s, isString := v.(string); isString {
						text = s
					}
				}
			}
			reply(object("ok", false, "id", id, "status", res.status, "error", text))
			return
		}
		out := object("ok", true, "id", id, "status", res.status)
		if body != nil {
			if v, ok := body.Get("exitCode"); ok {
				if n, isNumber := v.(float64); isNumber {
					out.Set("exitCode", n)
				}
			}
		}
		reply(out)
	}()
}

func (p *Pane) broadcastQueue() {
	p.mu.Lock()
	empty := len(p.queueClients) == 0
	p.mu.Unlock()
	if empty || p.svc.queue == nil {
		return
	}
	items, _ := p.svc.queue.list()
	p.sendAll(p.queueClients, object("type", "queue", "items", itemsOf(items)))
}

func alertsSnapshot(a *alertControl) *jscompat.Object {
	return object("items", itemsOf(a.store.List()), "deviceCodes", itemsOf(a.deviceCodes.List()))
}

func spread(dst, src *jscompat.Object) {
	for _, k := range src.Keys() {
		v, _ := src.Get(k)
		dst.Set(k, v)
	}
}

func (p *Pane) onAlerts(c *paneClient, msg *jscompat.Object, kind string) {
	op := suffix(kind, "alerts.")
	reply := replyWith(c, p, "alerts.result", op, msg)
	a := p.svc.alerts
	if a == nil {
		reply(object("ok", false, "error", "alerts are not enabled"))
		return
	}
	switch op {
	case "list":
		out := object("ok", true)
		spread(out, alertsSnapshot(a))
		reply(out)
		return
	case "subscribe":
		p.subscribe(p.alertClients, c)
		out := object("ok", true)
		spread(out, alertsSnapshot(a))
		reply(out)
		return
	case "dismiss":
	default:
		reply(object("ok", false, "error", "unknown alerts operation"))
		return
	}
	idValue, _ := msg.Get("id")
	id, isString := idValue.(string)
	if !isString {
		reply(object("ok", false, "error", "id must be an alert id"))
		return
	}
	dismissed, err := a.store.Dismiss(id)
	switch {
	case err != nil:
		reply(errorFrame(err))
	case dismissed:
		reply(object("ok", true, "id", id))
	default:
		reply(object("ok", false, "id", id, "error", "alert not found"))
	}
}

func (p *Pane) broadcastAlerts() {
	p.mu.Lock()
	empty := len(p.alertClients) == 0
	p.mu.Unlock()
	if empty {
		return
	}
	snapshot := object("type", "alerts")
	if p.svc.alerts != nil {
		spread(snapshot, alertsSnapshot(p.svc.alerts))
	} else {
		snapshot.Set("items", []any{})
		snapshot.Set("deviceCodes", []any{})
	}
	p.sendAll(p.alertClients, snapshot)
}

func stepObject(step asks.Step) *jscompat.Object {
	if !step.OK {
		return object("ok", false, "error", step.Error)
	}
	out := object("ok", true, "id", step.ID)
	if step.Lease != "" {
		out.Set("lease", step.Lease)
	}
	return out
}

func present(msg *jscompat.Object, key string) any {
	if v, ok := msg.Get(key); ok {
		return v
	}
	return jscompat.Undefined{}
}

func (p *Pane) onAsks(c *paneClient, msg *jscompat.Object, kind string) {
	op := suffix(kind, "asks.")
	reply := replyWith(c, p, "asks.result", op, msg)
	store := p.svc.asks
	if store == nil {
		reply(object("ok", false, "error", "asks are not enabled"))
		return
	}
	if op == "list" || op == "subscribe" {
		if op == "subscribe" {
			p.subscribe(p.askClients, c)
		}
		reply(object("ok", true, "items", itemsOf(store.List())))
		return
	}
	idValue, _ := msg.Get("id")
	id, isString := idValue.(string)
	if !isString || !asks.IDRE.Test(id) {
		reply(object("ok", false, "error", "id must be an ask id"))
		return
	}
	var step asks.Step
	var err error
	switch op {
	case "approve":
		step, err = store.Approve(id)
	case "deny":
		step, err = store.Deny(id)
	case "settle":
		step, err = store.Settle(id, present(msg, "pane"), present(msg, "error"), present(msg, "lease"))
	default:
		reply(object("ok", false, "error", "unknown asks operation"))
		return
	}
	if err != nil {
		reply(errorFrame(err))
		return
	}
	reply(stepObject(step))
}

func (p *Pane) broadcastAsks() {
	p.mu.Lock()
	empty := len(p.askClients) == 0
	p.mu.Unlock()
	if empty || p.svc.asks == nil {
		return
	}
	p.sendAll(p.askClients, object("type", "asks", "items", itemsOf(p.svc.asks.List())))
}

func (p *Pane) onRepeatAsks(c *paneClient, msg *jscompat.Object) {
	respond := func(r *jscompat.Object) {
		out := object("type", "repeat-asks.result")
		if ref, ok := msg.Get("ref"); ok {
			out.Set("ref", ref)
		}
		spread(out, r)
		p.send(c, out)
	}
	if p.svc.repeatAsks == nil {
		respond(object("ok", false, "error", "repeat asks are not enabled"))
		return
	}
	result, err := p.svc.repeatAsks(present(msg, "days"))
	if err != nil {
		respond(errorFrame(err))
		return
	}
	out := object("ok", true)
	spread(out, result)
	respond(out)
}

func bypassMs(duration any, now float64) (int64, bool) {
	if duration == "indefinite" {
		return 0, false
	}
	expiry := grants.ExpiryFor(duration, now)
	if !expiry.Valid || expiry.Never {
		return 0, false
	}
	ms := expiry.At - now
	if ms <= 0 || ms != math.Trunc(ms) || ms > maxSafeInteger {
		return 0, false
	}
	return int64(ms), true
}

func (p *Pane) onMode(c *paneClient, msg *jscompat.Object, kind string) {
	op := suffix(kind, "mode.")
	reply := replyWith(c, p, "mode.result", op, msg)
	m := p.svc.modes
	if m == nil {
		reply(object("ok", false, "error", "mode control is not enabled"))
		return
	}
	switch op {
	case "subscribe", "get":
		if op == "subscribe" {
			p.subscribe(p.modeClients, c)
		}
		status := m.Status()
		reply(object("ok", true, "mode", string(status.Mode), "expiresAt", status.ExpiresAt))
		return
	case "set":
	default:
		reply(object("ok", false, "error", "unknown mode operation"))
		return
	}
	want, _ := msg.Get("mode")
	var reason string
	switch want {
	case "normal":
		m.Revert()
		reason = "normal"
	case "lockdown":
		m.Lockdown()
		reason = "lockdown"
	case "bypass":
		duration, _ := msg.Get("duration")
		ms, ok := bypassMs(duration, float64(time.Now().UnixMilli()))
		if !ok {
			reply(object("ok", false, "error", bypassDurationHelp))
			return
		}
		m.Bypass(ms)
		label := "duration"
		switch d := duration.(type) {
		case string:
			label = d
		case float64:
			label = jscompat.FormatNumber(d)
		}
		reason = "bypass for " + label
	default:
		reply(object("ok", false, "error", "mode must be normal, bypass, or lockdown"))
		return
	}
	status := m.Status()
	if p.svc.auditMode != nil {
		func() {
			defer func() {
				if r := recover(); r != nil {
					fmt.Fprintln(p.stderr, "[pane] mode audit failed:", r)
				}
			}()
			p.svc.auditMode(status, reason)
		}()
	}
	p.sendAll(p.modeClients, object("type", "mode", "mode", string(status.Mode), "expiresAt", status.ExpiresAt))
	reply(object("ok", true, "mode", string(status.Mode), "expiresAt", status.ExpiresAt))
}

func (p *Pane) onGrant(c *paneClient, msg *jscompat.Object, kind string) {
	op := suffix(kind, "grant.")
	reply := replyWith(c, p, "grant.result", op, msg)
	if p.grants == nil {
		reply(object("ok", false, "error", "grants are not enabled"))
		return
	}
	if op == "subscribe" {
		p.subscribe(p.grantClients, c)
		reply(object("ok", true, "grants", itemsOf(p.grants.List())))
		return
	}
	_, fromRequest := msg.Get("requestId")
	fromRequest = fromRequest && op == "create"
	var pending *pendingApproval
	if fromRequest {
		requestID, _ := msg.Get("requestId")
		if id, ok := integerKey(requestID); ok {
			p.mu.Lock()
			pending = p.pending[id]
			p.mu.Unlock()
		}
		if pending == nil || pending.settled || !pending.req.Grantable {
			reply(object("ok", false, "error", "that request is not pending, or cannot be granted"))
			return
		}
	}
	var from *grants.Source
	var requestID *int64
	if pending != nil {
		from = grantSource(pending.req)
		id := int64(pending.req.RequestID)
		requestID = &id
	}
	result := p.grants.Apply(op, msg, from, requestID)
	reply(replyObject(result))
	if result.OK && pending != nil && result.Grant != nil {
		granted, _ := result.Grant.Get("id")
		text, _ := granted.(string)
		p.mu.Lock()
		p.grantFor[int64(pending.req.RequestID)] = text
		p.mu.Unlock()
		p.settle(int64(pending.req.RequestID), approval.Result{Decision: approval.Approved})
	}
}

func replyObject(r grants.Reply) *jscompat.Object {
	if !r.OK {
		return object("ok", false, "error", r.Error)
	}
	out := object("ok", true)
	if r.Grant != nil {
		out.Set("grant", r.Grant)
	}
	if r.Grants != nil {
		out.Set("grants", itemsOf(r.Grants))
	}
	return out
}

func (p *Pane) broadcastGrants(op, id string) {
	if p.grants == nil {
		return
	}
	list := itemsOf(p.grants.List())
	p.sendAll(p.grantClients, object("type", "grants", "op", op, "id", id, "grants", list))
}

func (p *Pane) onGcp(c *paneClient, msg *jscompat.Object, kind string) {
	if kind == "gcp.subscribe" {
		p.subscribe(p.gcpClients, c)
		replyWith(c, p, "gcp.logins", "subscribe", msg)(object("ok", true, "deviceCodes", p.gcpLogins()))
		return
	}
	reply := replyWith(c, p, "gcp.login.result", "code", msg)
	if kind != "gcp.login.code" {
		reply(object("ok", false, "error", "unknown gcp operation"))
		return
	}
	if p.svc.gcpCode == nil {
		reply(object("ok", false, "error", "gcp login is not enabled"))
		return
	}
	value, _ := msg.Get("code")
	code, isString := value.(string)
	if !isString {
		reply(object("ok", false, "error", "code must be a string"))
		return
	}
	if err := p.svc.gcpCode(code); err != nil {
		reply(object("ok", false, "error", err.Error()))
		return
	}
	reply(object("ok", true))
}
