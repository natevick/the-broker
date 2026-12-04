package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRealBrokerAlertsAndDeviceCodesReachBrokerWebWithNoChatBot(t *testing.T) {
	approve := os.Getenv("REAL_BROKER_APPROVE_SOCK")
	if approve == "" {
		t.Skip("needs a real broker: run test/web_alerts_e2e_test.sh")
	}
	execSock, finish := os.Getenv("REAL_BROKER_EXEC_SOCK"), os.Getenv("REAL_BROKER_FINISH_FILE")
	wantText, wantCode := os.Getenv("REAL_BROKER_ALERT_TEXT"), os.Getenv("REAL_BROKER_DEVICE_CODE")
	fx := newFixtureWith(t, func(fx *fixture, d *AppDeps) {
		real := newBroker(unixDialer(approve), time.Now, slog.New(slog.NewTextHandler(fx.logs, nil)))
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go real.Run(ctx)
		waitFor(t, "real broker connect", func() bool { return real.Snapshot().Connected })
		d.Broker = real
	})
	cookie := fx.phoneCookie()

	var alerts struct {
		Alerts []AlertView `json:"alerts"`
	}
	waitFor(t, "the alert POSTed to /notify shows in the API", func() bool {
		alerts.Alerts = nil
		_ = json.Unmarshal(fx.get("/api/alerts", cookie).Body.Bytes(), &alerts)
		return len(alerts.Alerts) == 1 && alerts.Alerts[0].Text == wantText && !alerts.Alerts[0].Read
	})
	id := alerts.Alerts[0].ID
	if rec := fx.post("/api/alerts/dismiss", map[string]any{"id": id}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("dismiss %d %s", rec.Code, rec.Body)
	}
	waitFor(t, "the dismissal reaches the real broker and comes back", func() bool {
		alerts.Alerts = nil
		_ = json.Unmarshal(fx.get("/api/alerts", cookie).Body.Bytes(), &alerts)
		return len(alerts.Alerts) == 1 && alerts.Alerts[0].Read
	})

	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", execSock)
	}}, Timeout: 60 * time.Second}
	type outcome struct {
		status int
		body   string
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		resp, err := client.Post("http://broker/exec", "application/json", bytes.NewReader([]byte(`{"awsLogin":"ops","reason":"e2e"}`)))
		if err != nil {
			done <- outcome{err: err}
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		done <- outcome{status: resp.StatusCode, body: string(raw)}
	}()

	var pending PendingView
	waitFor(t, "the login approval reaches broker-web", func() bool {
		snap := fx.app.broker.Snapshot()
		if len(snap.Pending) != 1 {
			return false
		}
		pending = snap.Pending[0]
		return true
	})
	if rec := fx.post("/api/approve", map[string]any{"id": pending.ID, "fingerprint": pending.Fingerprint}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("approve %d %s", rec.Code, rec.Body)
	}
	var state struct {
		DeviceCodes []DeviceCodeView `json:"deviceCodes"`
	}
	waitFor(t, "the device code shows in broker-web's state", func() bool {
		state.DeviceCodes = nil
		_ = json.Unmarshal(fx.get("/api/state", cookie).Body.Bytes(), &state)
		return len(state.DeviceCodes) == 1
	})
	if c := state.DeviceCodes[0]; c.Code != wantCode || c.Session != "ops" || !c.Link || !strings.HasPrefix(c.URL, "https://device.sso") {
		t.Fatalf("device code %+v", c)
	}
	if err := os.WriteFile(finish, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case out := <-done:
		if out.err != nil || out.status != http.StatusOK || !strings.Contains(out.body, "refreshed") {
			t.Fatalf("aws-login: %+v", out)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("aws-login never finished")
	}
	waitFor(t, "the device code leaves broker-web once the login ends", func() bool {
		state.DeviceCodes = nil
		_ = json.Unmarshal(fx.get("/api/state", cookie).Body.Bytes(), &state)
		return len(state.DeviceCodes) == 0
	})
}
