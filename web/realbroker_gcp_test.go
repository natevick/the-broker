package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRealBrokerWebFinishesAGcloudLogin(t *testing.T) {
	approve := os.Getenv("REAL_GCP_APPROVE_SOCK")
	if approve == "" {
		t.Skip("needs a real broker: run test/clients_gcp_e2e_test.sh")
	}
	code := os.Getenv("REAL_GCP_CODE")
	var real *Broker
	fx := newFixtureWith(t, func(fx *fixture, d *AppDeps) {
		real = newBroker(unixDialer(approve), time.Now, slog.New(slog.NewTextHandler(fx.logs, nil)))
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go real.Run(ctx)
		waitFor(t, "real broker connect", func() bool { return real.Snapshot().Connected })
		d.Broker = real
	})
	cookie := fx.phoneCookie()
	wait := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(90 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if err := os.WriteFile(os.Getenv("REAL_READY_FILE"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	var pending PendingView
	wait("the login approval", func() bool {
		if snap := real.Snapshot(); len(snap.Pending) == 1 {
			pending = snap.Pending[0]
			return true
		}
		return false
	})
	if rec := fx.post("/api/approve", map[string]any{"id": pending.ID, "fingerprint": pending.Fingerprint}, cookie); rec.Code != http.StatusOK {
		t.Fatalf("approve %d %s", rec.Code, rec.Body)
	}
	var signIn DeviceCodeView
	wait("the sign-in link", func() bool {
		for _, d := range real.Snapshot().DeviceCodes {
			if d.Kind == kindGcpLogin {
				signIn = d
				return true
			}
		}
		return false
	})
	if !signIn.Link || !strings.HasPrefix(signIn.URL, "https://accounts.google.com/") || signIn.Code != "" {
		t.Fatalf("%+v", signIn)
	}
	rec := fx.post(signInPath, map[string]any{"id": signIn.ID, "code": code}, cookie)
	if rec.Code != http.StatusOK {
		t.Fatalf("code %d %s", rec.Code, rec.Body)
	}
	wait("the link to be withdrawn", func() bool { return len(real.Snapshot().DeviceCodes) == 0 })
	if strings.Contains(fx.logs.String(), code) || strings.Contains(rec.Body.String(), code) {
		t.Fatal("broker-web logged or echoed the code")
	}
}
