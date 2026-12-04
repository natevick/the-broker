package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

const (
	pushPollInterval   = time.Second
	approvalCoalesce   = 10 * time.Second
	grantExpiryWarning = 5 * time.Minute
	brokerDownAfter    = 60 * time.Second
	pushSendTimeout    = 15 * time.Second
	seenApprovalsKept  = 1024
	seenAlertsKept     = 1024
	approvalTTLSeconds = 300
	grantTTLSeconds    = 300
	brokerTTLSeconds   = 300
	alertTTLSeconds    = 300
	askTTLSeconds      = 3600
	seenAsksKept       = 1024
	queuedTTLSeconds   = 3600
	seenQueuedKept     = 1024
	deviceCodeTTL      = 300
	testTTLSeconds     = 60
)

const (
	pushApproval   = "approval"
	pushGrant      = "grant"
	pushBroker     = "broker"
	pushWaiting    = "waiting"
	pushAlert      = "alert"
	pushDeviceCode = "devicecode"
	pushAsk        = "ask"
	pushQueued     = "queued"
	pushTest       = "test"
)

var opaqueIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

type PushPayload struct {
	Type  string `json:"t"`
	ID    string `json:"id,omitempty"`
	Count int    `json:"n,omitempty"`
}

func (p PushPayload) bytes() []byte {
	raw, _ := json.Marshal(p)
	return raw
}

type pushOptions struct {
	TTL    int
	Urgent bool
}

type PushSender interface {
	Send(ctx context.Context, sub PushSub, payload []byte, opts pushOptions) (int, error)
}

type PushSource interface {
	PushState() PushState
}

type CredentialChecker interface {
	Has(id string) bool
}

type heldApprovals struct {
	last  time.Time
	count int
	id    string
}

// NativeCover answers for the native app: whether a node should get its
// notifications there, and whether the app has confirmed a given one.
type NativeCover interface {
	Expects(nodeID string) bool
	Acked(nodeID, kind, id string) bool
}

// waitingPush is a web push held back to see if the native app confirms it got
// the event. Without that receipt it is sent: a duplicate beats a lost one.
type waitingPush struct {
	kind string
	id   string
	due  time.Time
	at   int64 // when an alert was raised, else 0
}

const (
	nativeAckWait = 10 * time.Second
	waitingGiveUp = 10 * time.Second
)

type Notifier struct {
	store  *PushStore
	sender PushSender
	src    PushSource
	creds  CredentialChecker
	clock  func() time.Time
	log    *slog.Logger

	mu           sync.Mutex
	seenIDs      map[int]bool
	seenOrder    []int
	grantWarned  map[string]bool
	downSince    time.Time
	downSent     bool
	held         map[string]*heldApprovals
	alerts       *alertWatch
	asksSeen     map[string]bool
	asksOrder    []string
	asksSeeded   bool
	queuedSeen   map[string]bool
	queuedOrder  []string
	queuedSeeded bool
	codesSeen    map[string]bool
	native       NativeCover
	waiting      map[string][]waitingPush
}

func newNotifier(store *PushStore, sender PushSender, src PushSource, creds CredentialChecker, clock func() time.Time, log *slog.Logger) *Notifier {
	return &Notifier{
		store: store, sender: sender, src: src, creds: creds, clock: clock, log: log,
		seenIDs: map[int]bool{}, grantWarned: map[string]bool{}, held: map[string]*heldApprovals{}, waiting: map[string][]waitingPush{},
		alerts: newAlertWatch(), codesSeen: map[string]bool{}, asksSeen: map[string]bool{}, queuedSeen: map[string]bool{},
	}
}

type pushJob struct {
	sub     PushSub
	payload PushPayload
	opts    pushOptions
}

func (n *Notifier) Run(ctx context.Context) {
	ticker := time.NewTicker(pushPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n.Poll(ctx)
		}
	}
}

func (n *Notifier) rememberApproval(id int) {
	n.seenIDs[id] = true
	n.seenOrder = append(n.seenOrder, id)
	if len(n.seenOrder) > seenApprovalsKept {
		delete(n.seenIDs, n.seenOrder[0])
		n.seenOrder = n.seenOrder[1:]
	}
}

func (n *Notifier) UseAlertWatermark(path string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.alerts.use(path)
}

func (n *Notifier) rememberAsk(id string) {
	n.asksSeen[id] = true
	n.asksOrder = append(n.asksOrder, id)
	if len(n.asksOrder) > seenAsksKept {
		delete(n.asksSeen, n.asksOrder[0])
		n.asksOrder = n.asksOrder[1:]
	}
}

func (n *Notifier) rememberQueued(id string) {
	n.queuedSeen[id] = true
	n.queuedOrder = append(n.queuedOrder, id)
	if len(n.queuedOrder) > seenQueuedKept {
		delete(n.queuedSeen, n.queuedOrder[0])
		n.queuedOrder = n.queuedOrder[1:]
	}
}

func opaqueID(s string) string {
	if opaqueIDRE.MatchString(s) {
		return s
	}
	return ""
}

func (n *Notifier) Poll(ctx context.Context) {
	now := n.clock()
	st := n.src.PushState()
	subs := n.deliverable()

	n.mu.Lock()
	var fresh []string
	for _, id := range st.Pending {
		if !n.seenIDs[id] {
			n.rememberApproval(id)
			fresh = append(fresh, strconv.Itoa(id))
		}
	}
	freshAlerts := n.alerts.fresh(st, now)
	var freshAsks []string
	if st.Connected && st.AsksReady {
		seeding := !n.asksSeeded
		for _, id := range st.Asks {
			if n.asksSeen[id] {
				continue
			}
			n.rememberAsk(id)
			if !seeding {
				freshAsks = append(freshAsks, id)
			}
		}
		n.asksSeeded = true
	}
	var freshQueued []string
	if st.Connected && st.QueueReady {
		seeding := !n.queuedSeeded
		for _, id := range st.Queued {
			if n.queuedSeen[id] {
				continue
			}
			n.rememberQueued(id)
			if !seeding {
				freshQueued = append(freshQueued, id)
			}
		}
		n.queuedSeeded = true
	}
	var freshCodes []string
	liveCodes := map[string]bool{}
	for _, id := range st.DeviceCodes {
		liveCodes[id] = true
		if !n.codesSeen[id] {
			n.codesSeen[id] = true
			freshCodes = append(freshCodes, id)
		}
	}
	if st.AlertsReady {
		for id := range n.codesSeen {
			if !liveCodes[id] {
				delete(n.codesSeen, id)
			}
		}
	}
	var warnGrants []string
	liveGrants := map[string]bool{}
	for _, g := range st.Grants {
		key := g.ID + "@" + strconv.FormatInt(g.ExpiresAt, 10)
		liveGrants[key] = true
		left := time.UnixMilli(g.ExpiresAt).Sub(now)
		if left > 0 && left <= grantExpiryWarning && !n.grantWarned[key] {
			n.grantWarned[key] = true
			warnGrants = append(warnGrants, g.ID)
		}
	}
	for key := range n.grantWarned {
		if !liveGrants[key] {
			delete(n.grantWarned, key)
		}
	}
	brokerDown := false
	if st.Connected {
		n.downSince, n.downSent = time.Time{}, false
	} else {
		if n.downSince.IsZero() {
			n.downSince = now
		}
		if !n.downSent && now.Sub(n.downSince) >= brokerDownAfter {
			n.downSent, brokerDown = true, true
		}
	}
	endpoints := map[string]bool{}
	for _, sub := range subs {
		endpoints[sub.Endpoint] = true
	}
	for ep := range n.held {
		if !endpoints[ep] {
			delete(n.held, ep)
		}
	}
	for ep := range n.waiting {
		if !endpoints[ep] {
			delete(n.waiting, ep)
		}
	}
	offered := map[string][]string{pushApproval: fresh, pushAlert: freshAlerts, pushDeviceCode: freshCodes}
	live := liveEvents(st)
	var jobs []pushJob
	for _, sub := range subs {
		h := n.held[sub.Endpoint]
		if h == nil {
			h = &heldApprovals{}
			n.held[sub.Endpoint] = h
		}
		ready := n.webReadyLocked(sub, offered, live, st, now)
		for _, id := range ready[pushApproval] {
			h.count++
			h.id = id
		}
		if h.count > 0 && (h.last.IsZero() || now.Sub(h.last) >= approvalCoalesce) {
			jobs = append(jobs, pushJob{sub, PushPayload{Type: pushApproval, ID: h.id, Count: h.count}, pushOptions{TTL: approvalTTLSeconds, Urgent: true}})
			h.last, h.count = now, 0
		}
		for _, id := range warnGrants {
			jobs = append(jobs, pushJob{sub, PushPayload{Type: pushGrant, ID: opaqueID(id)}, pushOptions{TTL: grantTTLSeconds}})
		}
		if brokerDown {
			jobs = append(jobs, pushJob{sub, PushPayload{Type: pushBroker}, pushOptions{TTL: brokerTTLSeconds}})
		}
		if alerts := ready[pushAlert]; len(alerts) > 0 {
			payload := PushPayload{Type: pushAlert, ID: opaqueID(alerts[len(alerts)-1])}
			if len(alerts) > 1 {
				payload.Count = len(alerts)
			}
			jobs = append(jobs, pushJob{sub, payload, pushOptions{TTL: alertTTLSeconds}})
		}
		for _, id := range freshAsks {
			jobs = append(jobs, pushJob{sub, PushPayload{Type: pushAsk, ID: opaqueID(id)}, pushOptions{TTL: askTTLSeconds}})
		}
		for _, id := range freshQueued {
			jobs = append(jobs, pushJob{sub, PushPayload{Type: pushQueued, ID: opaqueID(id)}, pushOptions{TTL: queuedTTLSeconds}})
		}
		for _, id := range ready[pushDeviceCode] {
			jobs = append(jobs, pushJob{sub, PushPayload{Type: pushDeviceCode, ID: opaqueID(id)}, pushOptions{TTL: deviceCodeTTL, Urgent: true}})
		}
	}
	n.alerts.save(n.oldestHeldAlertLocked(), n.log)
	n.mu.Unlock()
	n.dispatch(ctx, jobs)
}

func alertTime(st PushState, kind, id string) int64 {
	if kind == pushAlert {
		for _, a := range st.Alerts {
			if a.ID == id {
				return a.At
			}
		}
	}
	return 0
}

func (n *Notifier) oldestHeldAlertLocked() int64 {
	var oldest int64
	for _, held := range n.waiting {
		for _, w := range held {
			if w.at > 0 && (oldest == 0 || w.at < oldest) {
				oldest = w.at
			}
		}
	}
	return oldest
}

// liveEvents lists, by kind, what the broker still shows.
func liveEvents(st PushState) map[string][]string {
	live := map[string][]string{pushDeviceCode: st.DeviceCodes}
	for _, id := range st.Pending {
		live[pushApproval] = append(live[pushApproval], strconv.Itoa(id))
	}
	for _, a := range st.Alerts {
		live[pushAlert] = append(live[pushAlert], a.ID)
	}
	return live
}

// webReadyLocked returns, by kind, the events to web push to sub now.
func (n *Notifier) webReadyLocked(sub PushSub, offered, live map[string][]string, st PushState, now time.Time) map[string][]string {
	if n.native == nil || len(n.waiting[sub.Endpoint]) == 0 && !n.native.Expects(sub.NodeID) {
		return offered
	}
	ready := map[string][]string{}
	for kind, ids := range offered {
		if !n.native.Expects(sub.NodeID) {
			ready[kind] = slices.Clone(ids)
			continue
		}
		for _, id := range ids {
			n.waiting[sub.Endpoint] = append(n.waiting[sub.Endpoint], waitingPush{kind, id, now.Add(nativeAckWait), alertTime(st, kind, id)})
		}
	}
	var keep []waitingPush
	for _, w := range n.waiting[sub.Endpoint] {
		// An outage is waited out: until it ends nobody knows what is live, and
		// the replay after it can be a moment late.
		unknown := !st.Connected || (w.kind != pushApproval && !st.AlertsReady)
		switch {
		case n.native.Acked(sub.NodeID, w.kind, w.id):
		case now.Before(w.due):
			keep = append(keep, w)
		case unknown:
			w.due = now
			keep = append(keep, w)
		case slices.Contains(live[w.kind], w.id):
			ready[w.kind] = append(ready[w.kind], w.id)
		case now.Before(w.due.Add(waitingGiveUp)):
			keep = append(keep, w)
		}
	}
	n.waiting[sub.Endpoint] = keep
	return ready
}

func (n *Notifier) deliverable() []PushSub {
	var out []PushSub
	for _, sub := range n.store.All() {
		if n.creds.Has(sub.CredID) {
			out = append(out, sub)
		}
	}
	return out
}

func (n *Notifier) SendTest(ctx context.Context, subs []PushSub) {
	jobs := make([]pushJob, 0, len(subs))
	for _, sub := range subs {
		if n.creds.Has(sub.CredID) {
			jobs = append(jobs, pushJob{sub, PushPayload{Type: pushTest}, pushOptions{TTL: testTTLSeconds}})
		}
	}
	n.dispatch(ctx, jobs)
}

func (n *Notifier) NotifyWaiting(ctx context.Context, paneID string) {
	var jobs []pushJob
	for _, sub := range n.deliverable() {
		jobs = append(jobs, pushJob{sub, PushPayload{Type: pushWaiting, ID: opaqueID(paneID)}, pushOptions{TTL: approvalTTLSeconds}})
	}
	n.dispatch(ctx, jobs)
}

func (n *Notifier) dispatch(ctx context.Context, jobs []pushJob) {
	var wg sync.WaitGroup
	for _, job := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n.deliver(ctx, job)
		}()
	}
	wg.Wait()
}

func (n *Notifier) deliver(ctx context.Context, job pushJob) {
	sendCtx, cancel := context.WithTimeout(ctx, pushSendTimeout)
	defer cancel()
	status, err := n.sender.Send(sendCtx, job.sub, job.payload.bytes(), job.opts)
	fields := []any{"event", job.payload.Type, "host", job.sub.host(), "credential", job.sub.CredID}
	switch {
	case errors.Is(err, errBadSubscription), status == http.StatusNotFound, status == http.StatusGone:
		if rmErr := n.store.RemoveEndpoint(job.sub.Endpoint); rmErr != nil {
			n.log.Error("could not drop a dead push subscription", append(fields, "err", rmErr.Error())...)
			return
		}
		n.log.Info("dropped a push subscription the push service no longer accepts", append(fields, "status", status)...)
	case err != nil:
		n.log.Warn("push failed", append(fields, "err", scrubURLError(err))...)
	case status < 200 || status >= 300:
		n.log.Warn("push refused by the push service", append(fields, "status", status)...)
	}
}

func scrubURLError(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return cleanLine(ue.Op + ": " + ue.Err.Error())
	}
	return cleanLine(err.Error())
}

var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("2001:db8::/32"),
}

func publicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, p := range nonPublicPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

func refuseNonPublic(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !publicAddr(ip) {
		return fmt.Errorf("refusing to connect to a non-public address")
	}
	return nil
}

func newPushHTTPClient() *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second, Control: refuseNonPublic}
	return &http.Client{
		Timeout: pushSendTimeout,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   5 * time.Second,
			ResponseHeaderTimeout: 10 * time.Second,
			ForceAttemptHTTP2:     true,
			// Without pings a dead connection is reused until the kernel gives up.
			HTTP2: &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout: 5 * time.Second},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type webPushSender struct {
	keys    VAPIDKeys
	subject string
	client  webpush.HTTPClient
}

func (s webPushSender) Send(ctx context.Context, sub PushSub, payload []byte, opts pushOptions) (int, error) {
	if _, err := validatePushEndpoint(sub.Endpoint); err != nil {
		return 0, err
	}
	options := &webpush.Options{
		HTTPClient:      s.client,
		Subscriber:      strings.TrimPrefix(s.subject, "mailto:"),
		TTL:             opts.TTL,
		Urgency:         webpush.UrgencyNormal,
		VAPIDPublicKey:  s.keys.Public,
		VAPIDPrivateKey: s.keys.Private,
	}
	if opts.Urgent {
		options.Urgency = webpush.UrgencyHigh
	}
	resp, err := webpush.SendNotificationWithContext(ctx, payload, &webpush.Subscription{
		Endpoint: sub.Endpoint,
		Keys:     webpush.Keys{P256dh: sub.P256dh, Auth: sub.Auth},
	}, options)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	return resp.StatusCode, nil
}
