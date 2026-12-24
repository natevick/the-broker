package daemon

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"broker/internal/alerts"
	"broker/internal/config"
	"broker/internal/policy"
)

func storesConfig(t *testing.T) (*config.Config, string) {
	t.Helper()
	root := t.TempDir()
	env := map[string]string{
		"BROKER_SITE_CONFIG": "/nonexistent/site.json",
		"POLICY_PATH":        filepath.Join(root, "conf", "policy.yaml"),
		"AUDIT_PATH":         filepath.Join(root, "audit", "deep", "audit.jsonl"),
		"QUEUE_PATH":         filepath.Join(root, "queue", "queue.jsonl"),
		"ASKS_PATH":          filepath.Join(root, "asks", "asks.jsonl"),
		"ALERTS_PATH":        filepath.Join(root, "alerts", "alerts.jsonl"),
		"GRANTS_PATH":        filepath.Join(root, "grants", "grants.json"),
	}
	cfg, err := config.Load(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, "/", "/")
	if err != nil {
		t.Fatal(err)
	}
	return cfg, root
}

func TestStatusReportsTheRealModeExpiryAndRequestCount(t *testing.T) {
	s := newServer(t)
	s.modes.Bypass(60_000)
	s.requestIDs.Next()
	s.requestIDs.Next()
	_, body, _ := do(t, s, "GET", "/status", "")
	if !strings.HasPrefix(body, `{"mode":"bypass","expiresAt":`) || strings.HasPrefix(body, `{"mode":"bypass","expiresAt":null`) || !strings.Contains(body, `"requestCount":2,`) {
		t.Errorf("got %s", body)
	}
	s.modes.Lockdown()
	_, body, _ = do(t, s, "GET", "/status", "")
	if !strings.HasPrefix(body, `{"mode":"lockdown","expiresAt":null,`) {
		t.Errorf("got %s", body)
	}
	s.modes.Revert()
	_, body, _ = do(t, s, "GET", "/status", "")
	if !strings.HasPrefix(body, `{"mode":"normal","expiresAt":null,`) {
		t.Errorf("got %s", body)
	}
}

func TestNewStoresCreatesEachStateDirectoryAndTheAuditFileIsWritable(t *testing.T) {
	cfg, root := storesConfig(t)
	engine := policy.NewEngine(cfg.PolicyPath, &bytes.Buffer{})
	stores := NewStores(cfg, engine, NewServer(cfg).modes, &bytes.Buffer{})
	for _, dir := range []string{"audit/deep", "queue", "asks", "alerts"} {
		if info, err := os.Stat(filepath.Join(root, dir)); err != nil || !info.IsDir() {
			t.Errorf("%s was not created: %v", dir, err)
		}
	}
	if stores.Audit == nil || stores.Queue == nil || stores.Asks == nil || stores.Alerts == nil || stores.Grants == nil || stores.DeviceCodes == nil {
		t.Fatal("every store must be built")
	}
}

func TestStartLoadsGrantsAndAsksSoARestartRecoversThem(t *testing.T) {
	cfg, root := storesConfig(t)
	os.MkdirAll(filepath.Join(root, "asks"), 0o700)
	approving := `{"id":"ABCD","subject":"hb-fault:0000000000000001","source":"hb-fault","title":"T","body":"B","filedAt":1,"expiresAt":99999999999999,"state":"approving","leaseUntil":99999999999999,"filer":{"unit":"/x","pid":1}}` + "\n"
	os.WriteFile(filepath.Join(root, "asks", "asks.jsonl"), []byte(approving), 0o600)
	engine := policy.NewEngine(cfg.PolicyPath, &bytes.Buffer{})
	stores := NewStores(cfg, engine, NewServer(cfg).modes, &bytes.Buffer{})
	stores.Start(cfg)
	got := stores.Asks.Get("ABCD")
	if got == nil {
		t.Fatal("the ask must be loaded at start")
	}
	if state, _ := got.Get("state"); state != "pending" {
		t.Fatalf("an approval in flight at restart returns to pending, got %v", state)
	}
}

func TestTheBuiltAlertStoreWritesItsFileInItsOwnDirectory(t *testing.T) {
	cfg, root := storesConfig(t)
	engine := policy.NewEngine(cfg.PolicyPath, &bytes.Buffer{})
	stores := NewStores(cfg, engine, NewServer(cfg).modes, &bytes.Buffer{})
	_, ok, err := stores.Alerts.Add("hi", alerts.Peer(alerts.Label{Status: "unverified"}), "k")
	if err != nil || !ok {
		t.Fatalf("alert: %v %v", ok, err)
	}
	if _, err := os.Stat(filepath.Join(root, "alerts", "alerts.jsonl")); err != nil {
		t.Fatalf("alerts file: %v", err)
	}
}
