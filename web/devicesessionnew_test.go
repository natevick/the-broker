package main

import (
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func newDeviceSessionFixture(t *testing.T) (*termFixture, *softDevice) {
	t.Helper()
	tf := newTermFixture(t)
	store, err := openDeviceStore(filepath.Join(tf.fixture.dir, "devices.json"), tf.clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	tf.app.devices = store
	tf.handler = tf.app.Handler()
	tf.pushAlerts([]map[string]any{alertFrame("a1", "disk full", false)})
	return tf, newSoftDevice(t, tf.fixture).enroll()
}

func alertSession(overrides map[string]any) map[string]any {
	body := newSessionBodyFor(overrides)
	if _, set := body["alert"]; !set {
		body["alert"] = "a1"
	}
	return body
}

func TestOnlyTheFullKeyStartsASessionFromAnAlert(t *testing.T) {
	tf, d := newDeviceSessionFixture(t)
	for _, key := range []deviceKey{keyRead, keyQuick} {
		if rec := d.do(key, "POST", "/api/device/session/new", alertSession(nil)); rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d", key, rec.Code)
		}
	}
	if rec := tf.serve("POST", "/api/device/session/new", alertSession(nil), d.unlock()); rec.Code != http.StatusUnauthorized {
		t.Errorf("bearer session: %d", rec.Code)
	}
	if rec := tf.post("/api/device/session/new", alertSession(nil), withCookie(tf.cookie)); rec.Code == http.StatusOK {
		t.Error("a cookie session was accepted")
	}
	if len(tf.argvs()) != 0 {
		t.Fatalf("herdr ran: %q", tf.argvs())
	}
	rec := d.do(keyFull, "POST", "/api/device/session/new", alertSession(nil))
	body := decodeBody(t, rec)
	if rec.Code != 200 || body["ok"] != true || body["pane"] != "w7:p1" || body["label"] != "Fix login" || body["machine"] != "" {
		t.Fatalf("%d %v", rec.Code, body)
	}
	if body["session"] != "w7" || body["window"] != "w7:t1" {
		t.Fatalf("ids %v", body)
	}
	if got := tf.argvs(); len(got) != 3 || !slices.Equal(got[2], []string{"agent", "prompt", "w7:p1", "hello\nworld"}) {
		t.Fatalf("argv %q", got)
	}
	last := tf.auditLines()[len(tf.auditLines())-1]
	if last["event"] != auditSessionCreate || last["credential"] != "device:"+d.id || last["node"] != "nPHONE" {
		t.Fatalf("audit %v", last)
	}
	if logs := tf.logs.String(); !strings.Contains(logs, "device.session-new") || strings.Contains(logs, "hello") {
		t.Fatal("not logged, or the prompt was")
	}
}

func TestASessionNeedsAListedAlertAndAValidBody(t *testing.T) {
	tf, d := newDeviceSessionFixture(t)
	for name, c := range map[string]struct {
		body map[string]any
		want int
	}{
		"unlisted alert": {alertSession(map[string]any{"alert": "zz"}), 409},
		"no alert":       {alertSession(map[string]any{"alert": ""}), 409},
		"unknown field":  {alertSession(map[string]any{"extra": 1}), 400},
		"machine":        {alertSession(map[string]any{"machine": "evil"}), 400},
		"agent":          {alertSession(map[string]any{"kind": "bash"}), 400},
		"directory":      {alertSession(map[string]any{"cwd": "/a/../b"}), 400},
		"prompt":         {alertSession(map[string]any{"prompt": "a\x1b[2J"}), 400},
	} {
		if rec := d.do(keyFull, "POST", "/api/device/session/new", c.body); rec.Code != c.want {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if len(tf.argvs()) != 0 {
		t.Fatalf("herdr ran: %q", tf.argvs())
	}
}

func TestDeviceSessionsShareTheHourlyLimitAndReportAHalfStart(t *testing.T) {
	tf, d := newDeviceSessionFixture(t)
	tf.dir.setEnv(tf.herdr, "BW_FAKE_OPENED_CWD=/home/operator")
	for i := range newSessionLimit + 1 {
		rec := d.do(keyFull, "POST", "/api/device/session/new", alertSession(nil))
		if i == newSessionLimit {
			if rec.Code != http.StatusTooManyRequests {
				t.Fatalf("past the limit: %d", rec.Code)
			}
			return
		}
		if body := decodeBody(t, rec); rec.Code != http.StatusBadGateway || body["ok"] != false || body["step"] != "workspace" || body["session"] != "w7" || body["pane"] != "w7:p1" {
			t.Fatalf("%d %v", rec.Code, body)
		}
	}
}

func TestWebSessionReplyIsUnchanged(t *testing.T) {
	tf, _ := newDeviceSessionFixture(t)
	tf.grantInput()
	_, body := tf.createSession(nil)
	if len(body) != 4 {
		t.Fatalf("%v", body)
	}
}

func TestASessionIsRefusedWithoutTerminals(t *testing.T) {
	fx, d := deviceFixture(t)
	fx.pushAlerts([]map[string]any{alertFrame("a1", "x", false)})
	if rec := d.do(keyFull, "POST", "/api/device/session/new", alertSession(nil)); rec.Code != http.StatusServiceUnavailable {
		t.Fatal(rec.Code)
	}
}

func TestCreatedHomeKeepsOnlyPlainIDs(t *testing.T) {
	reply := func(session, window string) []byte {
		return []byte(`{"result":{"root_pane":{"pane_id":"p","workspace_id":"` + session + `","tab_id":"` + window + `"}}}`)
	}
	for _, c := range [][4]string{{"s1", "w1", "s1", "w1"}, {"--x", "w1", "", ""}, {"s1", "a b", "s1", ""}, {"", "w1", "", ""}} {
		if s, w := parseCreatedHome(reply(c[0], c[1])); s != c[2] || w != c[3] {
			t.Errorf("%q: %q %q", c, s, w)
		}
	}
}
