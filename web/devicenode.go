package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"
)

const (
	maxDeviceNodes = 2
	nodeRequestTTL = 10 * time.Minute
	whyNode        = "unknown node for device"
)

var (
	errNodesFull = errors.New("the device is bound to two nodes already; name the one to replace")
	errNotBound  = errors.New("the device is not bound to that node")
	errNoNodeAsk = errors.New("that device has no request to add that node")
	errNodeAsked = errors.New("that node is already bound to the device")
)

// nodes lists the tailnet nodes a device may sign from, enrolling node first.
// Records written before there could be two have only NodeID.
func (d Device) nodes() []string {
	if len(d.Nodes) == 0 && d.NodeID != "" {
		return []string{d.NodeID}
	}
	return d.Nodes
}

// checkNodes refuses a record no broker-web would write: nodes are distinct,
// at most two, and nodeId is the first.
func checkNodes(d Device) error {
	nodes := d.nodes()
	sorted := slices.Clone(nodes)
	slices.Sort(sorted)
	switch {
	case len(nodes) == 0 || len(nodes) > maxDeviceNodes || slices.Contains(nodes, ""):
		return errors.New("needs one or two nodes")
	case len(slices.Compact(sorted)) != len(nodes):
		return errors.New("lists a node twice")
	case d.NodeID != nodes[0]:
		return errors.New("nodeId is not the first of nodeIds")
	}
	return nil
}

func (d Device) hasNode(node string) bool {
	return slices.Contains(d.nodes(), node)
}

// BindNode adds node to the device, or puts it in place of replace. NodeID
// stays the first node, so an older broker-web still accepts that one.
func (s *DeviceStore) BindNode(id, node, replace string) (Device, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := slices.Clone(s.list)
	for i := range next {
		if next[i].ID != id {
			continue
		}
		nodes := slices.Clone(next[i].nodes())
		switch {
		case node == "":
			return Device{}, errBadDevice
		case slices.Contains(nodes, node):
			return Device{}, errNodeAsked
		case replace != "":
			at := slices.Index(nodes, replace)
			if at < 0 {
				return Device{}, errNotBound
			}
			nodes[at] = node
		case len(nodes) >= maxDeviceNodes:
			return Device{}, errNodesFull
		default:
			nodes = append(nodes, node)
		}
		next[i].Nodes, next[i].NodeID = nodes, nodes[0]
		if err := s.saveLocked(next); err != nil {
			return Device{}, err
		}
		return next[i], nil
	}
	return Device{}, errNoDevice
}

type nodeRequest struct {
	Device string    `json:"device"`
	Label  string    `json:"label"`
	Node   string    `json:"node"`
	Name   string    `json:"name"`
	Asked  time.Time `json:"asked"`
}

// nodeRequests holds at most one request per device to add a node. They are
// in memory: a restart forgets them, and the app asks again.
type nodeRequests struct {
	mu    sync.Mutex
	clock func() time.Time
	byDev map[string]nodeRequest
}

func newNodeRequests(clock func() time.Time) *nodeRequests {
	return &nodeRequests{clock: clock, byDev: map[string]nodeRequest{}}
}

func (q *nodeRequests) pruneLocked() {
	for id, r := range q.byDev {
		if q.clock().Sub(r.Asked) >= nodeRequestTTL {
			delete(q.byDev, id)
		}
	}
}

// put records a request and reports whether it is new, so a repeat is not
// logged again. A request from another node takes the place of the old one.
func (q *nodeRequests) put(r nodeRequest) (nodeRequest, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked()
	old, ok := q.byDev[r.Device]
	if ok && old.Node == r.Node {
		return old, false
	}
	r.Asked = q.clock()
	q.byDev[r.Device] = r
	return r, true
}

func (q *nodeRequests) list() []nodeRequest {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked()
	out := []nodeRequest{}
	for _, r := range q.byDev {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b nodeRequest) int { return a.Asked.Compare(b.Asked) })
	return out
}

func (q *nodeRequests) drop(device string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.byDev, device)
}

// handleDeviceNode is reached from a node the device is not bound to (or one
// it is). It never binds anything: it queues the node for the operator to approve.
func (a *App) handleDeviceNode(w http.ResponseWriter, r *http.Request, c deviceCaller) {
	if c.Key == keyRead {
		a.log.Warn("a device asked to add a node with its read key", "device", c.Device.ID, "node", c.Node)
		writeError(w, http.StatusForbidden, "that key cannot add a node")
		return
	}
	var body struct{}
	if len(c.Body) > 0 && !decodeStrict(c.Body, &body) {
		writeError(w, http.StatusBadRequest, "bad request")
		return
	}
	if c.Device.hasNode(c.Node) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": "bound"})
		return
	}
	name := identityFrom(r).Name
	req, fresh := a.nodeAsks.put(nodeRequest{Device: c.Device.ID, Label: c.Device.Label, Node: c.Node, Name: name})
	if fresh {
		a.log.Warn("a device asks to be used from another node; approve it only if you just switched it",
			"device", c.Device.ID, "label", c.Device.Label, "node", c.Node, "name", name, "key", string(c.Key),
			"approve", "broker-web devices approve "+c.Device.ID+" "+c.Node)
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "status": "pending", "expires": req.Asked.Add(nodeRequestTTL)})
}

type approveNodeBody struct {
	ID      string `json:"id"`
	Node    string `json:"node"`
	Replace string `json:"replace"`
}

func (a *adminAPI) approveNode(w http.ResponseWriter, r *http.Request) {
	var body approveNodeBody
	if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad request"})
		return
	}
	id, err := a.devices.Resolve(body.ID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	// Only a node that asked can be approved, and only the one named here.
	if !a.nodeAsks.has(id, body.Node) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": errNoNodeAsk.Error()})
		return
	}
	next, err := a.devices.BindNode(id, body.Node, body.Replace)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errNodesFull) {
			status = http.StatusConflict
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	a.nodeAsks.drop(id)
	if body.Replace != "" {
		// Sessions stay bound to the node they started on; that node is gone.
		for _, sessionID := range a.sessions.RevokeNode(deviceCred(id), body.Replace) {
			a.terms.closeSession(sessionID, errTermLocked)
		}
	}
	a.log.Info("device node approved", "device", id, "node", body.Node, "replaced", body.Replace, "nodes", next.nodes())
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "nodes": next.nodes()})
}

func (q *nodeRequests) has(device, node string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked()
	r, ok := q.byDev[device]
	return ok && r.Node == node
}
