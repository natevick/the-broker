//go:build preview

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	previewPortEnv   = "BROKER_WEB_PREVIEW_PORT"
	previewNameEnv   = "BROKER_WEB_PREVIEW_NAME"
	previewUnlockURL = "/__preview/unlock"
	previewEmptyURL  = "/__preview/empty"
	previewNodeID    = "nPREVIEW"
	previewNodeAddr  = "100.64.0.70"
)

const previewHistory = "\x1b[1;36m~/acme-api\x1b[0m \x1b[32mmain\x1b[0m $ bundle exec rspec spec/requests/auth_spec.rb\r\n" +
	"\x1b[2mRandomized with seed 41027\x1b[0m\r\n" +
	"\x1b[32m.\x1b[0m\x1b[32m.\x1b[0m\x1b[32m.\x1b[0m\x1b[32m.\x1b[0m\x1b[31mF\x1b[0m\x1b[32m.\x1b[0m\x1b[32m.\x1b[0m\x1b[33m*\x1b[0m\x1b[32m.\x1b[0m\r\n\r\n" +
	"\x1b[1mFailures:\x1b[0m\r\n\r\n" +
	"  1) Auth refresh rotates the session token\r\n" +
	"     \x1b[31mFailure/Error: expect(response).to have_http_status(:ok)\x1b[0m\r\n" +
	"       expected the response to have status code \x1b[32m:ok\x1b[0m (200) but it was \x1b[31m:unauthorized\x1b[0m (401)\r\n" +
	"     \x1b[36m# ./spec/requests/auth_spec.rb:58\x1b[0m\r\n\r\n" +
	"Finished in 3.21 seconds (files took 1.4 seconds to load)\r\n" +
	"\x1b[31m9 examples, 1 failure, 1 pending\x1b[0m\r\n"

const previewBanner = "\x1b[2J\x1b[H\x1b[1;35m●\x1b[0m \x1b[1mClaude\x1b[0m  \x1b[2mworking on the refresh-token rotation\x1b[0m\r\n" +
	"\x1b[33m✻\x1b[0m Reading \x1b[36mapp/controllers/sessions_controller.rb\x1b[0m\r\n" +
	"\x1b[32m+\x1b[0m \x1b[32m  token = SessionToken.rotate!(current_session)\x1b[0m\r\n" +
	"\x1b[31m-\x1b[0m \x1b[31m  token = SessionToken.issue(current_user)\x1b[0m\r\n"

type previewBroker struct {
	mu     sync.Mutex
	fx     *fixture
	grants []map[string]any
	queue  []map[string]any
	asks   []map[string]any
	alerts []map[string]any
	codes  []map[string]any
	repeat []map[string]any
	nextID int
}

func (p *previewBroker) hook(f *fakeBroker, frame map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	typ, _ := frame["type"].(string)
	id := frame["id"]
	switch typ {
	case "mode.set":
		expires := previewModeExpiry(p.fx.clock.Now(), frame["duration"])
		f.send(map[string]any{"type": "mode", "mode": frame["mode"], "expiresAt": expires})
		f.send(map[string]any{"type": "mode.result", "ref": frame["ref"], "ok": true})
	case "repeat-asks":
		f.send(map[string]any{"type": "repeat-asks.result", "ref": frame["ref"], "ok": true, "days": frame["days"], "total": 214, "groups": p.repeat})
	case "alerts.dismiss":
		p.alerts = previewWithout(p.alerts, id)
		f.send(map[string]any{"type": "alerts", "items": p.alerts, "deviceCodes": p.codes})
		f.send(map[string]any{"type": "alerts.result", "op": "dismiss", "ref": frame["ref"], "ok": true, "id": id})
	case "queue.approve", "queue.deny":
		p.queue = previewWithout(p.queue, id)
		f.send(map[string]any{"type": "queue", "items": p.queue})
		f.send(map[string]any{"type": "queue.result", "op": typ[len("queue."):], "ref": frame["ref"], "ok": true, "id": id, "exitCode": 0})
	case "asks.deny":
		p.asks = previewWithout(p.asks, id)
		f.send(map[string]any{"type": "asks", "items": p.asks})
		f.send(map[string]any{"type": "asks.result", "op": "deny", "ref": frame["ref"], "ok": true, "id": id})
	case "asks.approve":
		f.send(map[string]any{"type": "asks.result", "op": "approve", "ref": frame["ref"], "ok": true, "id": id, "lease": strings.Repeat("ab", 16)})
	case "asks.settle":
		p.asks = previewWithout(p.asks, id)
		f.send(map[string]any{"type": "asks", "items": p.asks})
		f.send(map[string]any{"type": "asks.result", "op": "settle", "ref": frame["ref"], "ok": true, "id": id})
	case "grant.revoke":
		p.grants = previewWithout(p.grants, id)
		p.sendGrants(f, frame["ref"])
	case "grant.create":
		p.nextID++
		now := p.fx.clock.Now()
		p.grants = append(p.grants, map[string]any{
			"id": fmt.Sprintf("n%03d", p.nextID), "match": frame["match"], "creds": []string{}, "expiresAt": previewModeExpiry(now, frame["duration"]),
			"note": frame["note"], "createdAt": now.UnixMilli(), "uses": 0, "session": "*",
		})
		p.sendGrants(f, frame["ref"])
	}
}

func (p *previewBroker) empty() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, add := range previewPending(p.fx.clock.Now()) {
		p.fx.fb.send(map[string]any{"type": "remove", "id": add["requestId"]})
	}
	p.queue, p.asks = nil, nil
	p.fx.fb.send(map[string]any{"type": "queue", "items": []map[string]any{}})
	p.fx.fb.send(map[string]any{"type": "asks", "items": []map[string]any{}})
}

func (p *previewBroker) sendGrants(f *fakeBroker, ref any) {
	f.send(map[string]any{"type": "grant.result", "ref": ref, "ok": true, "grants": p.grants})
}

func previewWithout(items []map[string]any, id any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		if fmt.Sprint(it["id"]) != fmt.Sprint(id) {
			out = append(out, it)
		}
	}
	return out
}

func previewModeExpiry(now time.Time, duration any) any {
	var d time.Duration
	switch v := duration.(type) {
	case float64:
		d = time.Duration(v) * time.Millisecond
	case string:
		d = map[string]time.Duration{"15m": 15 * time.Minute, "1h": time.Hour, "8h": 8 * time.Hour}[v]
	}
	if d == 0 {
		return nil
	}
	return now.Add(d).UnixMilli()
}

func previewAudit(at time.Time, f map[string]any) string {
	f["timestamp"] = at.UTC().Format("2006-01-02T15:04:05.000Z")
	raw, _ := json.Marshal(f)
	return string(raw)
}

func previewActivity(now time.Time) []string {
	type row struct {
		ago      time.Duration
		action   string
		decision string
		reason   string
		profile  string
		grantID  string
		session  string
		exit     int
		ms       int
	}
	rows := []row{
		{170, "git fetch --all --prune", "allow", "auto-approved read: git fetch", "", "", "k7m2x9qa", 0, 1840},
		{166, "rg -n SessionToken app lib", "allow", "Allowed by policy rule", "", "", "k7m2x9qa", 0, 212},
		{161, "bundle exec rspec spec/requests/auth_spec.rb", "allow", "Allowed by grant e41a", "", "e41a", "k7m2x9qa", 1, 5230},
		{155, "kubectl --context staging-eu get pods -n payments-api", "allow", "Approved by the operator", "staging", "", "p3r8d2ne", 0, 940},
		{151, "rm -rf node_modules/.cache", "deny", "Denied by policy rule", "", "", "k7m2x9qa", -1, 0},
		{148, "terraform plan -out=tfplan", "allow", "Approved by the operator", "infra", "", "z5w1c6hb", 0, 48200},
		{143, "psql -h db.internal -c 'select count(*) from invoices'", "deny", "Denied by the operator", "", "", "p3r8d2ne", -1, 0},
		{139, "curl -sS https://status.example.test/api/v2/summary.json", "allow", "auto-approved read: curl GET", "", "", "p3r8d2ne", 0, 380},
		{134, "aws s3 ls s3://acme-artifacts/releases/", "allow", "Allowed by grant 9b02", "", "9b02", "z5w1c6hb", 0, 1210},
		{128, "git push origin feature/rotate-session-tokens", "timeout", "no answer in time", "", "", "k7m2x9qa", -1, 0},
		{122, "git push origin feature/rotate-session-tokens", "allow", "Approved by the operator", "personal", "", "k7m2x9qa", 0, 2650},
		{118, "docker compose -f ops/compose.yml ps", "allow", "Allowed by policy rule", "", "", "z5w1c6hb", 0, 330},
		{113, "npm test -- --runInBand", "allow", "Allowed by grant 7c55", "", "7c55", "q9v4m1ja", 1, 21400},
		{109, "npm test -- --runInBand", "allow", "Allowed by grant 7c55", "", "7c55", "q9v4m1ja", 0, 19800},
		{104, "grant create: kubectl get pods *", "grant-create", "d8f3 expires 15m uses 0 · all sessions - reads while debugging", "", "d8f3", "", 0, 0},
		{99, "kubectl --context staging-eu get pods *", "allow", "Allowed by grant d8f3", "", "d8f3", "p3r8d2ne", 0, 870},
		{96, "kubectl --context staging-eu logs deploy/checkout-api", "allow", "Allowed by grant d8f3", "", "d8f3", "p3r8d2ne", 0, 1320},
		{92, "sudo systemctl restart nginx", "deny", "Refused: sudo is never auto-approved", "", "", "z5w1c6hb", -1, 0},
		{88, "ls -la /srv/agent/app/config", "allow", "auto-approved read: ls", "", "", "k7m2x9qa", 0, 14},
		{83, "cat /srv/agent/app/config/feature_flags.yml", "allow", "auto-approved read: cat", "", "", "k7m2x9qa", 0, 9},
		{79, "write file: /srv/agent/app/config/feature_flags.yml", "allow", "Approved by the operator", "", "", "k7m2x9qa", 0, 21},
		{74, "rake db:migrate:status", "allow", "Allowed by grant b610", "", "b610", "q9v4m1ja", 0, 3190},
		{70, "rake db:migrate", "deny", "Denied by the operator", "", "", "q9v4m1ja", -1, 0},
		{66, "gh pr view 482 --json title,state,reviews", "allow", "Approved by the operator", "personal", "", "k7m2x9qa", 0, 1710},
		{61, "gh pr merge 482 --squash", "timeout", "no answer in time", "personal", "", "k7m2x9qa", -1, 0},
		{57, "dig +short api.example.test", "allow", "auto-approved read: dig", "", "", "p3r8d2ne", 0, 52},
		{52, "kubectl --context prod-us get nodes", "deny", "Refused: lockdown", "", "", "p3r8d2ne", -1, 0},
		{47, "terraform apply tfplan", "deny", "Denied by the operator", "infra", "", "z5w1c6hb", -1, 0},
		{41, "git -C /srv/agent/repo log --oneline -20", "allow", "auto-approved read: git log", "", "", "k7m2x9qa", 0, 61},
		{36, "aws sts get-caller-identity", "allow", "Allowed by policy rule", "", "", "z5w1c6hb", 0, 1480},
		{31, "bundle exec rubocop app/controllers", "allow", "Allowed by grant e41a", "", "e41a", "k7m2x9qa", 0, 7710},
		{24, "kubectl --context staging-eu apply -f deploy/overlays/staging/api-deployment.yaml", "allow", "Approved by the operator", "staging", "", "p3r8d2ne", 1, 2260},
		{18, "flyctl status --app acme-edge", "allow", "Approved by the operator", "personal", "", "z5w1c6hb", 0, 2090},
		{11, "git fetch --all --prune", "allow", "auto-approved read: git fetch", "", "", "k7m2x9qa", 0, 1620},
		{6, "echo done > /tmp/agent-note.txt", "deny", "Denied by policy rule", "", "", "q9v4m1ja", -1, 0},
	}
	lines := make([]string, 0, len(rows))
	for _, r := range rows {
		f := map[string]any{"action": r.action, "decision": r.decision, "decisionReason": r.reason}
		if r.profile != "" {
			f["profile"] = r.profile
		}
		if r.grantID != "" {
			f["grantId"] = r.grantID
		}
		if r.session != "" {
			f["session"] = map[string]any{"id": r.session, "status": "verified", "herdrPane": "w1:p1"}
		}
		if r.exit >= 0 && r.decision == "allow" {
			f["result"] = map[string]any{"exitCode": r.exit, "durationMs": r.ms}
		}
		lines = append(lines, previewAudit(now.Add(-r.ago*time.Minute), f))
	}
	return append([]string{"broker restarted; audit log reopened"}, lines...)
}

func previewGrants(now time.Time) []map[string]any {
	at := func(d time.Duration) int64 { return now.Add(d).UnixMilli() }
	return []map[string]any{
		{"id": "e41a", "match": "bundle exec rspec *", "creds": []string{}, "expiresAt": at(3 * time.Hour), "note": "specs while refactoring auth", "createdAt": at(-3 * time.Hour), "uses": 14, "session": map[string]any{"pid": 4821, "starttime": 77120, "label": "k7m2x9qa"}},
		{"id": "d8f3", "match": "kubectl --context staging-eu get pods *", "creds": []string{"KUBE_TOKEN"}, "profile": "staging", "expiresAt": at(4 * time.Minute), "note": "reads while debugging", "createdAt": at(-11 * time.Minute), "uses": 3, "session": "*"},
		{"id": "b610", "match": "rake db:migrate:status", "creds": []string{}, "expiresAt": nil, "note": "", "createdAt": at(-72 * time.Hour), "uses": 41, "session": "*"},
		{"id": "9b02", "match": "aws s3 ls *", "creds": []string{}, "awsProfile": "acme-ro", "awsAccountId": "210987654321", "awsRoleName": "ReadOnly", "expiresAt": at(26 * time.Minute), "note": "artifact listing", "createdAt": at(-34 * time.Minute), "uses": 2, "session": "*"},
		{"id": "7c55", "match": "npm test -- *", "creds": []string{"NPM_TOKEN", "REGISTRY_PASSWORD", "CI_BOT_KEY", "SENTRY_TOKEN"}, "expiresAt": at(55 * time.Minute), "note": "", "createdAt": at(-65 * time.Minute), "uses": 6, "session": map[string]any{"pid": 5190, "starttime": 80311, "label": "q9v4m1ja"}},
		{"id": "a0c9", "match": "psql -h db.internal -c *", "creds": []string{"PGPASSWORD"}, "expiresAt": at(-20 * time.Minute), "note": "one-off report", "createdAt": at(-80 * time.Minute), "uses": 9, "session": "*"},
		{"id": "c117", "match": "git push origin feature/*", "creds": []string{"GH_TOKEN"}, "expiresAt": at(6 * time.Hour), "note": "", "createdAt": at(-5 * time.Hour), "uses": 5, "session": map[string]any{"pid": 3301, "starttime": 61007, "label": "z5w1c6hb", "ended": true}},
	}
}

func previewPending(now time.Time) []map[string]any {
	at := func(d time.Duration) int64 { return now.Add(d).UnixMilli() }
	longCommand := "kubectl --context staging-eu apply -f ./deploy/overlays/staging/api-deployment.yaml --namespace payments-api --server-side --force-conflicts --field-manager=release-bot --timeout=300s --wait=true --prune -l app.kubernetes.io/part-of=checkout"
	return []map[string]any{
		{
			"type": "add", "requestId": 1041, "action": "git -C /srv/agent/acme-api fetch --all --prune", "reason": "refresh refs before rebasing the auth branch",
			"argv": []string{"git", "-C", "/srv/agent/acme-api", "fetch", "--all", "--prune"}, "cwd": "/srv/agent/acme-api", "grantable": true,
			"expiresAt": at(27 * time.Minute), "timeoutMs": 1800000, "allowAlwaysRule": "git fetch *",
			"session": map[string]any{"id": "p3r8d2ne", "status": "verified", "herdrPane": "w1:p1"},
		},
		{
			"type": "add", "requestId": 1042, "action": longCommand, "reason": "roll the staging api deployment to the image built from this branch",
			"argv":        []string{"kubectl", "--context", "staging-eu", "apply", "-f", "./deploy/overlays/staging/api-deployment.yaml", "--namespace", "payments-api", "--server-side", "--force-conflicts", "--field-manager=release-bot", "--timeout=300s", "--wait=true", "--prune", "-l", "app.kubernetes.io/part-of=checkout"},
			"credentials": []string{"KUBE_TOKEN", "REGISTRY_PASSWORD"}, "context": "acme/platform", "profile": "staging", "cwd": "/srv/agent/acme-platform",
			"aws":       map[string]any{"profile": "acme-rw", "accountId": "210987654321", "roleName": "DeployStaging", "stsMinted": true},
			"grantable": true, "expiresAt": at(14 * time.Minute), "timeoutMs": 1800000,
			"session": map[string]any{"status": "unverified", "claims": "release-bot", "herdrPane": "w2:p1"},
		},
		{
			"type": "add", "requestId": 1043, "action": "\U0001F4DD write file: /srv/agent/acme-api/config/feature_flags.yml", "reason": "turn on the new refresh flow for the canary group",
			"details":   "--- a/config/feature_flags.yml\n+++ b/config/feature_flags.yml\n@@ -12,7 +12,9 @@ flags:\n   checkout_v2:\n     enabled: true\n-  refresh_rotation:\n-    enabled: false\n+  refresh_rotation:\n+    enabled: true\n+    groups:\n+      - canary\n   legacy_invoices:\n     enabled: false",
			"cwd":       "/srv/agent/acme-api",
			"expiresAt": at(9 * time.Minute), "timeoutMs": 1800000,
			"session": map[string]any{"id": "k7m2x9qa", "status": "verified", "herdrPane": "w1:p1"},
		},
	}
}

func previewQueue(now time.Time) []map[string]any {
	stamp := func(d time.Duration) string { return now.Add(d).UTC().Format(time.RFC3339) }
	return []map[string]any{
		{
			"id": 1790000000101, "command": "bundle", "args": []string{"exec", "rake", "db:seed:replant"}, "profile": "staging", "awsProfile": "",
			"credentials": []string{"DATABASE_URL"}, "cwd": "/srv/agent/acme-api", "fullCommand": "bundle exec rake db:seed:replant",
			"reason": "reset the staging fixtures after the schema change", "queuedAt": stamp(-47 * time.Minute),
		},
		{
			"id": 1790000000102, "command": "", "fullCommand": "write /srv/agent/acme-api/docs/runbook.md", "queuedAt": stamp(-12 * time.Minute),
			"reason":    "document the token rotation rollout",
			"writeFile": map[string]any{"path": "/srv/agent/acme-api/docs/runbook.md", "content": "# Token rotation rollout\n\n1. Enable `refresh_rotation` for the canary group.\n2. Watch `auth.refresh.401` for ten minutes.\n3. Widen to everyone.\n\nRollback: set `enabled: false` and redeploy.\n"},
		},
	}
}

func previewAsks(now time.Time) []map[string]any {
	ask := func(id, title, body string, filed time.Duration) map[string]any {
		return map[string]any{
			"id": id, "subject": "hb-fault:0123456789abcdef", "source": "hb-fault", "title": title, "body": body,
			"link": "https://app.honeybadger.io/projects/48213/faults/9021", "filedAt": now.Add(filed).UnixMilli(), "expiresAt": now.Add(filed + 24*time.Hour).UnixMilli(),
			"state": "pending", "filer": map[string]any{"unit": "/system.slice/webhooks.service", "pid": 7},
		}
	}
	return []map[string]any{
		ask("K7M2", "NoMethodError in InvoiceMailer#deliver (acme-billing)", "undefined method `email' for nil:NilClass\n\napp/mailers/invoice_mailer.rb:31 in `deliver'\n212 occurrences in the last hour, first seen after deploy 4812.\n\nRecommended: guard the nil customer and backfill the 14 invoices created without one.", -35*time.Minute),
		ask("R4T9", "Elevated 5xx on checkout-api after deploy 4812", "p95 latency 2.4s (baseline 380ms); 5xx rate 3.1%.\nAll errors come from one pod (checkout-api-7d9f-x2kqp).\n\nRecommended: restart that pod and compare its image digest with the others.", -8*time.Minute),
	}
}

func previewAlerts(now time.Time) (items, codes []map[string]any) {
	stamp := func(d time.Duration) string { return now.Add(d).UTC().Format("2006-01-02T15:04:05.000Z") }
	peer := func(id, status, pane string) map[string]any {
		return map[string]any{"id": id, "status": status, "herdrPane": pane}
	}
	items = []map[string]any{
		{"id": "al-3", "at": stamp(-4 * time.Minute), "text": "Deploy to staging finished, but the smoke test hit a 401 on /api/session/refresh. I stopped before touching prod.", "read": false, "peer": peer("p3r8d2ne", "verified", "w1:p1")},
		{"id": "al-2", "at": stamp(-52 * time.Minute), "text": "Rebase onto main completed with no conflicts.", "read": true, "peer": peer("k7m2x9qa", "verified", "w1:p1")},
		{"id": "al-1", "at": stamp(-3 * time.Hour), "text": "Terraform plan shows 2 resources to change in acme-edge. Waiting for you before applying.", "read": true, "peer": peer("z5w1c6hb", "unverified", "w3:p1")},
	}
	codes = []map[string]any{{
		"id": "dc-1", "session": "z5w1c6hb", "verificationUrl": "https://device.sso.us-east-1.amazonaws.com/", "userCode": "WDJB-MJHT",
		"at": stamp(-2 * time.Minute), "expiresAt": stamp(8 * time.Minute),
	}}
	return items, codes
}

func previewRepeats(now time.Time) []map[string]any {
	stamp := func(d time.Duration) string { return now.Add(d).UTC().Format("2006-01-02T15:04:05.000Z") }
	group := func(shape string, count, approved, denied, timedOut int, over map[string]any) map[string]any {
		g := map[string]any{
			"shape": shape, "tool": strings.Fields(shape)[0], "count": count, "approved": approved, "denied": denied, "timedOut": timedOut,
			"firstAt": stamp(-6 * 24 * time.Hour), "lastAt": stamp(-19 * time.Minute), "distinctCommands": 3,
			"examples": []map[string]any{{"command": shape + " staging-eu", "count": count/2 + 1}, {"command": shape + " prod-us", "count": count / 2}},
			"argv":     strings.Fields(shape), "creds": []string{}, "autoNow": false, "autoRefusal": "kubectl get is not an allowlisted read prefix", "grantable": true,
		}
		for k, v := range over {
			g[k] = v
		}
		return g
	}
	return []map[string]any{
		group("kubectl get pods", 38, 36, 1, 1, map[string]any{"creds": []string{"KUBE_TOKEN"}, "profile": "staging", "session": map[string]any{"id": "p3r8d2ne", "status": "verified"}}),
		group("bundle exec rspec", 27, 27, 0, 0, map[string]any{"autoRefusal": "bundle is not an allowlisted read prefix", "session": map[string]any{"id": "k7m2x9qa", "status": "verified"}}),
		group("aws sts get-caller-identity", 19, 19, 0, 0, map[string]any{"autoNow": true, "autoRefusal": "", "awsProfile": "acme-ro"}),
		group("terraform plan -out=tfplan", 9, 6, 2, 1, map[string]any{"creds": []string{"TF_TOKEN", "AWS_ACCESS_KEY_ID"}, "profile": "infra", "grantable": false, "grantRefusal": "terraform plan writes a file the grant cannot scope"}),
	}
}

func previewPanes() *fakePaneSource {
	src := newFakePaneSource("agent")
	src.set("",
		PaneView{Workspace: "acme-api", Pane: "w1:p1", Agent: "claude", State: "working", Title: "Refactor auth middleware", Cwd: "/srv/agent/acme-api"},
		PaneView{Workspace: "acme-api", Pane: "w1:p2", Agent: "grok", State: "idle", Title: "Draft release notes for v2.14", Cwd: "/srv/agent/acme-api"},
		PaneView{Workspace: "infra", Pane: "w2:p1", Agent: "claude", State: "blocked", Title: "Terraform plan needs a decision", Cwd: "/srv/agent/infra"},
		PaneView{Workspace: "docs", Pane: "w3:p1", Agent: "codex", State: "done", Title: "Fix broken links in runbooks", Cwd: "/srv/agent/docs"},
		PaneView{Workspace: "approvals", Pane: "w9:p1", Agent: approvalTUIAgent, State: "idle", Title: "broker-approve", Cwd: "/srv/agent"},
	)
	src.set("agent",
		PaneView{Workspace: "webhooks", Pane: "w1:p1", Agent: "claude", State: "working", Title: "Investigate checkout 5xx after deploy 4812", Cwd: "/home/agent/webhooks"},
		PaneView{Workspace: "release-bot", Pane: "w2:p1", Agent: "claude", State: "blocked", Title: "Roll staging to the new image", Cwd: "/home/agent/platform"},
		PaneView{Workspace: "billing", Pane: "w3:p1", Agent: "claude", State: "idle", Title: "", Cwd: "/home/agent/billing"},
		PaneView{Workspace: "", Pane: "w4:p1", Agent: "shell", State: "unknown", Title: "tail -f log/production.log", Cwd: "/home/agent"},
	)
	return src
}

type previewServer struct {
	fx      *fixture
	broker  *previewBroker
	chats   *previewChats
	cred    string
	handler http.Handler
}

func (ps *previewServer) empty(w http.ResponseWriter, r *http.Request) {
	ps.broker.empty()
	w.WriteHeader(http.StatusNoContent)
}

func (ps *previewServer) unlock(w http.ResponseWriter, r *http.Request) {
	sess, err := ps.fx.sessions.Create(ps.cred, previewNodeID)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, sessionCookieFor(sess.ID))
	http.Redirect(w, r, "/", http.StatusFound)
}

func newPreviewServer(t *testing.T, origin string) *previewServer {
	t.Helper()
	herdrDir := newFakeHerdrDir(t)
	herdrDir.write("pane-read.out", previewHistory)
	herdrDir.write("attach-banner.out", previewBanner)
	killLeftovers(t, herdrDir)
	panes := previewPanes()
	var audit *TerminalAudit
	var chats *previewChats
	fx := newFixtureWith(t, func(fx *fixture, d *AppDeps) {
		var err error
		audit, err = openTerminalAudit(filepath.Join(fx.dir, "terminal-audit.jsonl"), fx.clock.Now)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { audit.Close() })
		d.Origin = origin
		d.RPID = "localhost"
		d.Name = os.Getenv(previewNameEnv)
		d.Herdr = herdrDir.herdr("agent")
		d.Panes = newPanes(panes, fx.clock.Now, slog.New(slog.NewTextHandler(&syncBuffer{}, nil)), nil)
		d.Audit = audit
		d.Approval = []string{"agent"}
		d.Ask = AskConfig{Machine: "agent", Cwd: "/home/agent", Agent: "claude"}
		if os.Getenv(previewChatEnv) != "off" {
			if chats, err = newPreviewChats(fx, d, filepath.Join(fx.dir, "chat")); err != nil {
				t.Fatal(err)
			}
		}
	})
	t.Cleanup(fx.app.Close)
	fx.clock.Advance(time.Since(fx.clock.Now()))
	fx.who.set("127.0.0.1:0", Identity{StableID: previewNodeID, LoginName: testOwner, Addrs: []netip.Addr{netip.MustParseAddr(previewNodeAddr)}})
	stored, err := fx.creds.Add(newSoftAuthenticatorCredential(t), "preview passkey")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range time.Tick(time.Second) {
			fx.clock.Advance(time.Second)
		}
	}()

	now := fx.clock.Now()
	pb := &previewBroker{fx: fx, grants: previewGrants(now), queue: previewQueue(now), asks: previewAsks(now), repeat: previewRepeats(now), nextID: 100}
	pb.alerts, pb.codes = previewAlerts(now)
	fx.fb.setHook(pb.hook)
	for _, add := range previewPending(now) {
		fx.addPending(add)
	}
	fx.fb.send(map[string]any{"type": "grants", "grants": pb.grants})
	fx.fb.send(map[string]any{"type": "queue", "items": pb.queue})
	fx.fb.send(map[string]any{"type": "asks", "items": pb.asks})
	fx.fb.send(map[string]any{"type": "alerts", "items": pb.alerts, "deviceCodes": pb.codes})
	fx.fb.send(map[string]any{"type": "mode", "mode": "normal", "expiresAt": nil})
	for _, line := range previewActivity(now) {
		fx.fb.send(map[string]any{"type": "activity", "line": line})
	}
	waitFor(t, "seeded state", func() bool {
		s := fx.broker.Snapshot()
		return len(s.Pending) == 3 && len(s.Grants) == len(pb.grants) && len(s.Queue) == 2 && len(s.Asks) == 2 && s.Alerts.Total == 3 && s.Mode.Mode == "normal" && len(s.Activity) == len(previewActivity(now))
	})

	if chats != nil {
		if err := chats.seed(fx.clock.Now(), stored.ID); err != nil {
			t.Fatal(err)
		}
	}
	ps := &previewServer{fx: fx, broker: pb, chats: chats, cred: stored.ID}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+previewUnlockURL, ps.unlock)
	mux.HandleFunc("GET "+previewEmptyURL, ps.empty)
	mux.HandleFunc("GET "+previewInputURL, ps.input)
	mux.HandleFunc("GET "+previewNoChatsURL, ps.noChats)
	mux.Handle("/", fx.handler)
	ps.handler = mux
	return ps
}

func TestPreviewServer(t *testing.T) {
	port := os.Getenv(previewPortEnv)
	if port == "" {
		t.Skipf("set %s to serve the preview", previewPortEnv)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		t.Fatalf("%s must be a port number: %v", previewPortEnv, err)
	}
	ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://" + ln.Addr().String()
	ps := newPreviewServer(t, origin)
	srv := &http.Server{Handler: ps.handler, ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
	})
	fmt.Printf("preview: %s/  (lock screen)\npreview: %s%s  (unlocked)\npreview: %s%s  (GET clears approvals, asks and queued items)\npreview: %s%s  (GET allows typing into terminals for this session)\npreview: %s%s  (GET deletes every chat)\n", origin, origin, previewUnlockURL, origin, previewEmptyURL, origin, previewInputURL, origin, previewNoChatsURL)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
}
