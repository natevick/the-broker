package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"
)

// clearAfter is how long a request must be gone from a connected broker before
// its notification is cleared: a reconnect replays live requests a moment late.
const clearAfter = 5 * time.Second

const (
	deviceAlertTTL  = time.Hour
	deviceRetryWait = 10 * time.Second
	deviceRetries   = 6
	deviceRepush    = 30 * time.Second // least time between pushes for one event
)

type deviceEvent struct {
	kind string
	id   string
}

type deviceAck struct {
	node string
	deviceEvent
}

// openPush is a notification that is out. A push can stand for several alerts,
// and is cleared when none of them is left.
type openPush struct {
	ids     []string
	push    devicePush
	at      time.Time
	gen     uint64 // the broker connection its fingerprint belongs to
	sending int
	retry   map[string]*deviceRetry // by device, after a failure that may pass
	missing time.Time               // zero while live
}

type deviceRetry struct {
	tries int
	due   time.Time
}

// deviceSend is one push on its way to one device.
type deviceSend struct {
	device Device
	push   devicePush
	open   *openPush // nil for a clear
}

// DeviceNotifier sends native pushes for approvals, alerts and device codes,
// and a clear once each is over. It is separate from Notifier, whose web pushes
// coalesce approvals.
type DeviceNotifier struct {
	store  *DeviceStore
	sender DeviceSender
	src    PushSource
	clock  func() time.Time
	log    *slog.Logger

	mu     sync.Mutex
	open   map[deviceEvent]*openPush
	acks   map[deviceAck]bool
	alerts *alertWatch
	// clearing counts clears on their way, so a push never overtakes one.
	clearing map[deviceEvent]int
	wg       sync.WaitGroup
}

func newDeviceNotifier(store *DeviceStore, sender DeviceSender, src PushSource, clock func() time.Time, log *slog.Logger) *DeviceNotifier {
	return &DeviceNotifier{store: store, sender: sender, src: src, clock: clock, log: log,
		open: map[deviceEvent]*openPush{}, acks: map[deviceAck]bool{}, alerts: newAlertWatch(), clearing: map[deviceEvent]int{}}
}

func (n *DeviceNotifier) UseAlertWatermark(path string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.alerts.use(path)
}

func (n *DeviceNotifier) Run(ctx context.Context) {
	go n.every(ctx, n.PollAlerts)
	n.every(ctx, n.Poll)
}

func (n *DeviceNotifier) every(ctx context.Context, poll func(context.Context)) {
	ticker := time.NewTicker(pushPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			poll(ctx)
		}
	}
}

// Poll starts sends and does not wait for them: one that hangs must not hold up
// the next request.
func (n *DeviceNotifier) Poll(ctx context.Context) {
	st := n.src.PushState()
	devices := n.store.List()
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.clock()
	live := liveEvents(st)[pushApproval]
	sends := n.openNewLocked(devices, pushApproval, live, st.Gen, st.Connected, now.Add(approvalTTLSeconds*time.Second))
	sends = append(sends, n.retryLocked(devices, pushApproval, live, now)...)
	sends = append(sends, n.closeGoneLocked(devices, pushApproval, live, st.Connected, now)...)
	n.startLocked(ctx, sends)
}

func (n *DeviceNotifier) PollAlerts(ctx context.Context) {
	st := n.src.PushState()
	devices := n.store.List()
	ready := st.Connected && st.AlertsReady
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.clock()
	live := liveEvents(st)
	var sends []deviceSend
	// An id that is not opaque is left to web push, which sends it without one.
	fresh := slices.DeleteFunc(n.alerts.fresh(st, now), func(id string) bool { return opaqueID(id) == "" })
	n.alerts.save(0, n.log)
	if len(fresh) > 0 {
		newest := fresh[len(fresh)-1]
		p := devicePush{Kind: pushAlert, ID: newest, Expires: now.Add(deviceAlertTTL)}
		if len(fresh) > 1 {
			p.Count = len(fresh)
		}
		sends = n.openLocked(devices, &openPush{ids: fresh, push: p})
	}
	codes := slices.DeleteFunc(slices.Clone(live[pushDeviceCode]), func(id string) bool { return opaqueID(id) == "" })
	sends = append(sends, n.openNewLocked(devices, pushDeviceCode, codes, 0, ready, now.Add(deviceCodeTTL*time.Second))...)
	for kind, ids := range map[string][]string{pushAlert: live[pushAlert], pushDeviceCode: codes} {
		sends = append(sends, n.retryLocked(devices, kind, ids, now)...)
		sends = append(sends, n.closeGoneLocked(devices, kind, ids, ready, now)...)
	}
	n.startLocked(ctx, sends)
}

func (n *DeviceNotifier) openLocked(devices []Device, o *openPush) []deviceSend {
	o.retry, o.at = map[string]*deviceRetry{}, n.clock()
	n.open[deviceEvent{o.push.Kind, o.push.ID}] = o
	var sends []deviceSend
	for _, d := range devices {
		sends = append(sends, deviceSend{d, o.push, o})
	}
	return sends
}

// openNewLocked also pushes an event again when gen moved: a reconnect changes
// a request's fingerprint, so the notification already out cannot decide it.
func (n *DeviceNotifier) openNewLocked(devices []Device, kind string, live []string, gen uint64, connected bool, expires time.Time) []deviceSend {
	var sends []deviceSend
	for _, id := range live {
		ev := deviceEvent{kind, id}
		old := n.open[ev]
		if n.clearing[ev] > 0 || (old != nil && (old.gen == gen || old.sending > 0 || !connected || n.clock().Sub(old.at) < deviceRepush)) {
			continue
		}
		n.forgetAcksLocked(kind, []string{id})
		sends = append(sends, n.openLocked(devices, &openPush{ids: []string{id}, gen: gen, push: devicePush{Kind: kind, ID: id, Expires: expires}})...)
	}
	return sends
}

func (n *DeviceNotifier) retryLocked(devices []Device, kind string, live []string, now time.Time) []deviceSend {
	var sends []deviceSend
	for ev, o := range n.open {
		if ev.kind != kind || !anyIn(o.ids, live) {
			continue
		}
		for _, d := range devices {
			r := o.retry[d.ID]
			if r == nil || r.due.IsZero() || now.Before(r.due) || n.ackedLocked(d.nodes(), ev) {
				continue
			}
			r.due = time.Time{}
			sends = append(sends, deviceSend{d, o.push, o})
		}
	}
	return sends
}

func (n *DeviceNotifier) closeGoneLocked(devices []Device, kind string, live []string, ready bool, now time.Time) []deviceSend {
	var sends []deviceSend
	for ev, o := range n.open {
		if ev.kind != kind {
			continue
		}
		switch {
		case anyIn(o.ids, live), !ready:
			o.missing = time.Time{}
		case o.missing.IsZero():
			o.missing = now
		case now.Sub(o.missing) >= clearAfter && o.sending == 0:
			delete(n.open, ev)
			n.forgetAcksLocked(kind, o.ids)
			for _, d := range devices {
				sends = append(sends, deviceSend{d, devicePush{Kind: kind, ID: ev.id, Expires: now.Add(time.Hour), Clear: true}, nil})
			}
		}
	}
	return sends
}

func anyIn(ids, live []string) bool {
	return slices.ContainsFunc(ids, func(id string) bool { return slices.Contains(live, id) })
}

func (n *DeviceNotifier) forgetAcksLocked(kind string, ids []string) {
	for a := range n.acks {
		if a.kind == kind && slices.Contains(ids, a.id) {
			delete(n.acks, a)
		}
	}
}

func (n *DeviceNotifier) startLocked(ctx context.Context, sends []deviceSend) {
	for _, s := range sends {
		if s.device.PushToken == "" {
			continue
		}
		if s.open != nil {
			s.open.sending++
		} else {
			n.clearing[deviceEvent{s.push.Kind, s.push.ID}]++
		}
		n.wg.Go(func() {
			n.finish(s, n.deliver(ctx, s.device, s.push))
		})
	}
}

func (n *DeviceNotifier) finish(s deviceSend, again bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if s.open == nil {
		ev := deviceEvent{s.push.Kind, s.push.ID}
		if n.clearing[ev]--; n.clearing[ev] == 0 {
			delete(n.clearing, ev)
		}
		return
	}
	s.open.sending--
	if !again {
		delete(s.open.retry, s.device.ID)
		return
	}
	r := s.open.retry[s.device.ID]
	if r == nil {
		r = &deviceRetry{}
		s.open.retry[s.device.ID] = r
	}
	if r.tries++; r.tries <= deviceRetries {
		r.due = n.clock().Add(deviceRetryWait)
	}
}

// deliver reports whether a failed push is worth sending again.
func (n *DeviceNotifier) deliver(ctx context.Context, d Device, p devicePush) (again bool) {
	sendCtx, cancel := context.WithTimeout(ctx, pushSendTimeout)
	defer cancel()
	status, reason, err := n.sender.Send(sendCtx, d, p)
	ok := err == nil && status == http.StatusOK
	fields := []any{"device", d.ID, "event", p.Kind, "clear", p.Clear}
	switch {
	case ok:
	case status == http.StatusGone, reason == "BadDeviceToken", reason == "DeviceTokenNotForTopic":
		if rmErr := n.store.DropToken(d.PushToken); rmErr != nil {
			n.log.Error("could not drop a dead device token", append(fields, "err", rmErr.Error())...)
			return false
		}
		n.log.Info("dropped a device token apple no longer accepts", append(fields, "status", status, "reason", reason)...)
	case err != nil:
		n.log.Warn("device push failed", append(fields, "err", scrubURLError(err))...)
		return !errors.Is(err, errBadDevice)
	default:
		n.log.Warn("device push refused by apple", append(fields, "status", status, "reason", reason)...)
		return status == http.StatusTooManyRequests || status >= 500 || reason == "ExpiredProviderToken"
	}
	return false
}

// Ack records that a device on these nodes got a push. It covers every event
// the push stood for, on each node, since a phone's web push may come from any.
func (n *DeviceNotifier) Ack(nodes []string, kind, id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	o := n.open[deviceEvent{kind, id}]
	if o == nil {
		return false
	}
	for _, covered := range o.ids {
		for _, node := range nodes {
			n.acks[deviceAck{node, deviceEvent{kind, covered}}] = true
		}
	}
	return true
}

func (n *DeviceNotifier) ackedLocked(nodes []string, ev deviceEvent) bool {
	return slices.ContainsFunc(nodes, func(node string) bool { return n.acks[deviceAck{node, ev}] })
}

func (n *DeviceNotifier) Acked(nodeID, kind, id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.acks[deviceAck{nodeID, deviceEvent{kind, id}}]
}

func (n *DeviceNotifier) Expects(nodeID string) bool {
	return slices.ContainsFunc(n.store.List(), func(d Device) bool { return d.hasNode(nodeID) && d.PushToken != "" })
}
