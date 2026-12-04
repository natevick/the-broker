package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const padAddr = "100.64.0.10:40005"

func nodeAdmin(fx *fixture) *adminAPI {
	return &adminAPI{codes: fx.codes, creds: fx.creds, sessions: fx.sessions, terms: fx.app.terms, push: fx.push, devices: fx.app.devices, nodeAsks: fx.app.nodeAsks, log: fx.app.log}
}

func adminDo(t *testing.T, a *adminAPI, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	raw, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	a.handler().ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(string(raw))))
	return rec
}

func approveNode(t *testing.T, fx *fixture, id, node, replace string) *httptest.ResponseRecorder {
	t.Helper()
	return adminDo(t, nodeAdmin(fx), "POST", "/devices/nodes/approve", approveNodeBody{ID: id, Node: node, Replace: replace})
}

func (d *softDevice) askNode(key deviceKey, addr string) *httptest.ResponseRecorder {
	d.t.Helper()
	return d.do(key, "POST", "/api/device/node", nil, withNode(addr))
}

func TestAnotherNodeIsNamedOnlyAfterAGoodSignature(t *testing.T) {
	fx, d := deviceFixture(t)
	rec := d.do(keyRead, "GET", "/api/device/pending", nil, withNode(tabletAddr))
	if body := decodeBody(t, rec); rec.Code != 401 || body["code"] != "unknown_node" {
		t.Fatalf("%d %v", rec.Code, body)
	}
	p := d.parts("/api/device/pending")
	p.method = "GET"
	bad := p
	bad.nonce = "nonce-tampered-0000"
	rec = fx.serve("GET", p.target, []byte{}, withHeader(deviceHeader, d.id), withHeader(deviceTimeHeader, p.ts), withHeader(deviceNonceHeader, bad.nonce), withHeader(deviceSigHeader, "MEUCIQ"), withNode(tabletAddr))
	if rec.Code != 401 || decodeBody(t, rec)["code"] != nil {
		t.Fatalf("a bad signature learned the node is unknown: %s", rec.Body)
	}
	fx.clock.Advance(time.Hour)
	old := strconv.FormatInt(fx.clock.Now().Add(-time.Hour).UnixMilli(), 10)
	rec = fx.serve("GET", "/api/device/pending", []byte{}, withHeader(deviceHeader, d.id), withHeader(deviceTimeHeader, old), withHeader(deviceNonceHeader, "nonce-clock-00000001"), withHeader(deviceSigHeader, "x"), withNode(tabletAddr))
	if rec.Code != 401 || decodeBody(t, rec)["code"] != nil {
		t.Fatalf("another node was told about the clock: %s", rec.Body)
	}
	if !strings.Contains(fx.logs.String(), whyNode) {
		t.Fatal("the refusal was not logged")
	}
}

func TestANewNodeIsQueuedUntilNateApprovesIt(t *testing.T) {
	fx, d := deviceFixture(t)
	if rec := d.askNode(keyRead, tabletAddr); rec.Code != http.StatusForbidden {
		t.Fatalf("read key: %d", rec.Code)
	}
	first := decodeBody(t, d.askNode(keyQuick, tabletAddr))
	if first["status"] != "pending" {
		t.Fatal(first)
	}
	fx.clock.Advance(time.Minute)
	if again := decodeBody(t, d.askNode(keyFull, tabletAddr)); again["expires"] != first["expires"] || strings.Count(fx.logs.String(), "asks to be used from another node") != 1 {
		t.Fatalf("a repeat changed the request or was logged again: %v", again)
	}
	if rec := d.do(keyRead, "GET", "/api/device/pending", nil, withNode(tabletAddr)); rec.Code != 401 {
		t.Fatalf("a queued node was let in: %d", rec.Code)
	}
	var listed []nodeRequest
	if err := json.Unmarshal(adminDo(t, nodeAdmin(fx), "GET", "/devices/nodes", nil).Body.Bytes(), &listed); err != nil || len(listed) != 1 || listed[0].Node != "nTABLET" || listed[0].Device != d.id {
		t.Fatalf("%+v %v", listed, err)
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"a node that did not ask": approveNode(t, fx, d.id, "nOTHER", ""),
		"another device":          approveNode(t, fx, "zz", "nTABLET", ""),
	} {
		if rec.Code != 400 {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if rec := approveNode(t, fx, d.id[:4], "nTABLET", ""); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if left := fx.app.nodeAsks.list(); len(left) != 0 {
		t.Fatalf("an approved request is still listed: %+v", left)
	}
	for _, addr := range []string{phoneAddr, tabletAddr} {
		if rec := d.do(keyRead, "GET", "/api/device/pending", nil, withNode(addr)); rec.Code != 200 {
			t.Errorf("%s: %d", addr, rec.Code)
		}
	}
	if body := decodeBody(t, d.askNode(keyQuick, tabletAddr)); body["status"] != "bound" {
		t.Fatal(body)
	}
	if rec := approveNode(t, fx, d.id, "nTABLET", ""); rec.Code != 400 {
		t.Fatalf("approved twice: %d", rec.Code)
	}
}

func TestAQueuedNodeExpiresAndALaterAskReplacesIt(t *testing.T) {
	fx, d := deviceFixture(t)
	fx.who.set(padAddr, Identity{StableID: "nPAD", Name: "ipad", LoginName: testOwner, Addrs: []netip.Addr{netip.MustParseAddr("100.64.0.10")}})
	d.askNode(keyQuick, tabletAddr)
	d.askNode(keyQuick, padAddr)
	if rec := approveNode(t, fx, d.id, "nTABLET", ""); rec.Code != 400 {
		t.Fatal("a replaced request was approved")
	}
	fx.clock.Advance(nodeRequestTTL)
	if rec := approveNode(t, fx, d.id, "nPAD", ""); rec.Code != 400 {
		t.Fatal("an expired request was approved")
	}
}

func TestAThirdNodeMustReplaceOneAndEndsItsSessions(t *testing.T) {
	fx, d := deviceFixture(t)
	fx.who.set(padAddr, Identity{StableID: "nPAD", Name: "ipad", LoginName: testOwner, Addrs: []netip.Addr{netip.MustParseAddr("100.64.0.10")}})
	d.askNode(keyQuick, tabletAddr)
	approveNode(t, fx, d.id, "nTABLET", "")
	phone := d.unlock()
	// Unlocking ends the device's other sessions, so the second is made here.
	kept, err := fx.sessions.CreateNative(deviceCred(d.id), "nTABLET")
	if err != nil {
		t.Fatal(err)
	}
	tablet := withHeader("Authorization", "Bearer "+kept.ID)
	d.askNode(keyQuick, padAddr)
	if rec := approveNode(t, fx, d.id, "nPAD", ""); rec.Code != http.StatusConflict {
		t.Fatalf("a third node was added: %d", rec.Code)
	}
	for _, bad := range []string{"nOTHER", "nPAD"} {
		if rec := approveNode(t, fx, d.id, "nPAD", bad); rec.Code != 400 {
			t.Errorf("replace %s: %d", bad, rec.Code)
		}
	}
	if rec := approveNode(t, fx, d.id, "nPAD", "nPHONE"); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got, _ := fx.app.devices.Get(d.id)
	if !slices.Equal(got.nodes(), []string{"nPAD", "nTABLET"}) || got.NodeID != "nPAD" {
		t.Fatalf("%+v", got)
	}
	if rec := d.do(keyRead, "GET", "/api/device/pending", nil); rec.Code != 401 || decodeBody(t, rec)["code"] != "unknown_node" {
		t.Fatalf("the replaced node still signs: %d", rec.Code)
	}
	if rec := fx.get("/api/state", phone); rec.Code != 401 {
		t.Fatalf("the replaced node's session lives: %d", rec.Code)
	}
	if rec := fx.get("/api/state", tablet, withNode(tabletAddr)); rec.Code != 200 {
		t.Fatalf("the kept node's session ended: %d", rec.Code)
	}
}

func TestOldDeviceRecordsKeepTheirNodeAndStayReadableByAnOlderBrokerWeb(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "devices.json")
	if err := os.WriteFile(path, []byte(`{"devices":[{"id":"abc","label":"iPhone","nodeId":"nPHONE","keys":{}}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := openDeviceStore(path, newFakeClock().Now)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := s.Get("abc")
	if !d.hasNode("nPHONE") || d.hasNode("") || d.hasNode("nTABLET") {
		t.Fatalf("%+v", d)
	}
	if _, err := s.BindNode("abc", "nTABLET", ""); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	var file struct {
		Devices []struct {
			NodeID string   `json:"nodeId"`
			Nodes  []string `json:"nodeIds"`
		} `json:"devices"`
	}
	if json.Unmarshal(raw, &file) != nil || file.Devices[0].NodeID != "nPHONE" || !slices.Equal(file.Devices[0].Nodes, []string{"nPHONE", "nTABLET"}) {
		t.Fatalf("%s", raw)
	}
	if _, err := s.BindNode("abc", "nPAD", ""); err != errNodesFull {
		t.Fatal(err)
	}
}

func TestARevokedDeviceLosesItsQueuedNode(t *testing.T) {
	fx, d := deviceFixture(t)
	d.askNode(keyQuick, tabletAddr)
	adminDo(t, nodeAdmin(fx), "POST", "/devices/revoke", map[string]string{"id": d.id})
	if rec := approveNode(t, fx, d.id, "nTABLET", ""); rec.Code != 400 || len(fx.app.nodeAsks.list()) != 0 {
		t.Fatal(rec.Code)
	}
}

func TestTheHostAndTaggedNodesCannotAskForADevice(t *testing.T) {
	fx, d := deviceFixture(t)
	fx.who.set(padAddr, Identity{StableID: "nTAGGED", Name: "server", LoginName: testOwner, Tagged: true, Addrs: []netip.Addr{netip.MustParseAddr("100.64.0.10")}})
	for _, addr := range []string{hostAddr, padAddr} {
		if rec := d.askNode(keyQuick, addr); rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d", addr, rec.Code)
		}
	}
	if len(fx.app.nodeAsks.list()) != 0 {
		t.Fatal("an ask was queued")
	}
}

func TestAReceiptOnEitherNodeHoldsWebPushOnBoth(t *testing.T) {
	nf, _ := newAlertFixture(t)
	if _, err := nf.fx.app.devices.BindNode(nf.d.id, "nTABLET", ""); err != nil {
		t.Fatal(err)
	}
	if !nf.n.Expects("nTABLET") {
		t.Fatal("the second node expects no native push")
	}
	nf.alerts("a1")
	nf.run(1)
	if rec := nf.d.do(keyRead, "POST", "/api/device/receipt", map[string]string{"t": pushAlert, "id": "a1"}, withNode(tabletAddr)); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	if !nf.n.Acked("nPHONE", pushAlert, "a1") || !nf.n.Acked("nTABLET", pushAlert, "a1") {
		t.Fatal("the receipt held web push on one node only")
	}
}

func TestUnlockingOnTheSecondNodeGivesASessionForThatNode(t *testing.T) {
	fx, d := deviceFixture(t)
	if _, err := fx.app.devices.BindNode(d.id, "nTABLET", ""); err != nil {
		t.Fatal(err)
	}
	rec := d.do(keyFull, "POST", "/api/device/unlock", nil, withNode(tabletAddr))
	bearer := withHeader("Authorization", "Bearer "+decodeBody(t, rec)["session"].(string))
	if rec := fx.get("/api/state", bearer, withNode(tabletAddr)); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	if !strings.Contains(fx.logs.String(), "action=device.unlock") || !strings.Contains(fx.logs.String(), "node=nTABLET") {
		t.Fatal("the audit names the wrong node")
	}
}

func TestASessionStartedOnTheSecondNodeIsAuditedThere(t *testing.T) {
	tf, d := newDeviceSessionFixture(t)
	if _, err := tf.app.devices.BindNode(d.id, "nTABLET", ""); err != nil {
		t.Fatal(err)
	}
	if rec := d.do(keyFull, "POST", "/api/device/session/new", alertSession(nil), withNode(tabletAddr)); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	raw, err := os.ReadFile(tf.auditPath)
	if err != nil || !strings.Contains(string(raw), `"node":"nTABLET"`) {
		t.Fatalf("%s %v", raw, err)
	}
}

func TestARefusedRequestFromAnUnboundNodeCannotBeReplayedOnceItIsBound(t *testing.T) {
	fx, d := deviceFixture(t)
	d.seq++
	ts, nonce := strconv.FormatInt(fx.clock.Now().UnixMilli(), 10), "nonce-replay-000000001"
	headers := []reqOpt{withHeader(deviceHeader, d.id), withHeader(deviceTimeHeader, ts), withHeader(deviceNonceHeader, nonce),
		withHeader(deviceSigHeader, d.sign(keyRead, requestMessage(testOrigin, d.id, "GET", "/api/device/pending", ts, nonce, []byte{}))), withNode(tabletAddr)}
	if rec := fx.serve("GET", "/api/device/pending", []byte{}, headers...); rec.Code != 401 {
		t.Fatal(rec.Code)
	}
	if _, err := fx.app.devices.BindNode(d.id, "nTABLET", ""); err != nil {
		t.Fatal(err)
	}
	if rec := fx.serve("GET", "/api/device/pending", []byte{}, headers...); rec.Code != 401 {
		t.Fatalf("the refused request was replayed: %d", rec.Code)
	}
}

func TestANodeIsNeverBoundTwice(t *testing.T) {
	fx, d := deviceFixture(t)
	if _, err := fx.app.devices.BindNode(d.id, "nTABLET", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.app.devices.BindNode(d.id, "nTABLET", "nPHONE"); err != errNodeAsked {
		t.Fatal(err)
	}
	// An ask that an approve raced is no longer listed.
	fx.app.nodeAsks.put(nodeRequest{Device: d.id, Node: "nTABLET"})
	if rec := adminDo(t, nodeAdmin(fx), "GET", "/devices/nodes", nil); strings.Contains(rec.Body.String(), "nTABLET") {
		t.Fatal(rec.Body)
	}
}

func TestADeviceFileNoBrokerWebWouldWriteIsRefused(t *testing.T) {
	for name, nodes := range map[string]string{
		"three":     `"nodeId":"a","nodeIds":["a","b","c"]`,
		"twice":     `"nodeId":"a","nodeIds":["a","a"]`,
		"not first": `"nodeId":"b","nodeIds":["a","b"]`,
		"empty":     `"nodeId":"","nodeIds":[]`,
		"blank":     `"nodeId":"a","nodeIds":["a",""]`,
	} {
		path := filepath.Join(t.TempDir(), "devices.json")
		if err := os.WriteFile(path, []byte(`{"devices":[{"id":"abc",`+nodes+`,"keys":{}}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openDeviceStore(path, newFakeClock().Now); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestTheNodeCommandsListAndApprove(t *testing.T) {
	fx, d := deviceFixture(t)
	dir := shortTempDir(t)
	if err := serveAdmin(t.Context(), filepath.Join(dir, "admin.sock"), nodeAdmin(fx)); err != nil {
		t.Fatal(err)
	}
	cfg := Config{StateDir: dir}
	run := func(args ...string) (string, string, int) {
		var out, errOut strings.Builder
		code := runDevices(cfg, args, &out, &errOut)
		return out.String(), errOut.String(), code
	}
	if out, _, code := run("nodes"); code != 0 || !strings.Contains(out, "no device asks") {
		t.Fatalf("%d %s", code, out)
	}
	d.askNode(keyQuick, tabletAddr)
	out, _, code := run("nodes")
	if code != 0 || !strings.Contains(out, "approve: broker-web devices approve "+d.id+" nTABLET") {
		t.Fatalf("%d %s", code, out)
	}
	for _, bad := range [][]string{{"approve", d.id}, {"approve", d.id, "nTABLET", "--replace"}, {"approve", d.id, "nTABLET", "--swap", "nPHONE"}} {
		if _, _, code := run(bad...); code != 2 {
			t.Errorf("%q: %d", bad, code)
		}
	}
	if out, _, code := run("approve", d.id, "nTABLET"); code != 0 || !strings.Contains(out, "nPHONE and nTABLET") {
		t.Fatalf("%d %s", code, out)
	}
	fx.who.set(padAddr, Identity{StableID: "nPAD", Name: "ipad", LoginName: testOwner, Addrs: []netip.Addr{netip.MustParseAddr("100.64.0.10")}})
	d.askNode(keyQuick, padAddr)
	if _, errOut, code := run("approve", d.id, "nPAD"); code != 1 || !strings.Contains(errOut, "add --replace") {
		t.Fatalf("%d %s", code, errOut)
	}
	if out, _, code := run("approve", d.id, "nPAD", "--replace", "nPHONE"); code != 0 || !strings.Contains(out, "nPAD and nTABLET") {
		t.Fatalf("%d %s", code, out)
	}
}
