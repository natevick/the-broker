package daemon

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"broker/internal/alerts"
	"bufio"
)

const (
	gcpOperatorToken = "ya29.operator-token-ABCDEFGHIJKLMNOPQRSTUV"
	gcpMintedToken   = "ya29.minted-token-abcdefghijklmnopqrstuvwxyz"
	gcpLoginURL      = "https://accounts.google.com/o/oauth2/auth?response_type=code&client_id=fake&state=fakestate"
	gcpLoginCode     = "4/0AFakeAuthCode-abcdefghijklmnop_QRSTUV"
	gcpReadSA        = "reader@my-project-1.iam.gserviceaccount.com"
	gcpWriteSA       = "writer@my-project-1.iam.gserviceaccount.com"
)

const gcpTestPolicy = `default: ask
rules:
  - match: "gcpreport *"
    action: allow
    creds: [CLOUDSDK_AUTH_ACCESS_TOKEN_FILE, CLOUDSDK_CONFIG, CLOUDSDK_CORE_PROJECT, GOOGLE_OAUTH_ACCESS_TOKEN]
  - match: "gcpsleep *"
    action: allow
    creds: [CLOUDSDK_AUTH_ACCESS_TOKEN_FILE, CLOUDSDK_CONFIG, CLOUDSDK_CORE_PROJECT, GOOGLE_OAUTH_ACCESS_TOKEN]
  - match: "gcpquestion *"
    action: allow
    creds: [CLOUDSDK_AUTH_ACCESS_TOKEN_FILE, CLOUDSDK_CONFIG, CLOUDSDK_CORE_PROJECT, GOOGLE_OAUTH_ACCESS_TOKEN]
gcp_profiles:
  prod-ro:
    service_account: ` + gcpReadSA + `
    project: my-project-1
    tier: allow
  prod-rw:
    service_account: ` + gcpWriteSA + `
    project: my-project-1
    tier: ask
  frozen:
    service_account: frozen@my-project-1.iam.gserviceaccount.com
    project: my-project-1
    tier: deny
`

const gcpFakeGcloud = `#!/bin/sh
dir="@DIR@"
case "$1 $2" in
  "auth print-access-token") printf '%s\n' "$(cat "$dir/operator-token")" ;;
  "auth login")
    echo "Go to the following link in your browser: $(cat "$dir/login-url")" >&2
    printf 'Enter authorization code: ' >&2
    read code
    printf '%s' "$code" > "$dir/got-code"
    ;;
  *) exit 9 ;;
esac
`

const gcpFakeSudo = `#!/bin/sh
echo "$*" >> "@DIR@/sudo.log"
while [ $# -gt 0 ]; do
  case "$1" in
    -n|--preserve-env=*) shift ;;
    -u) shift 2 ;;
    --) shift; break ;;
    *) break ;;
  esac
done
exec "$@"
`

const gcpFakeUmask = `#!/bin/sh
umask 0077
while [ $# -gt 0 ]; do
  case "$1" in
    --setenv) export "$2"; shift 2 ;;
    --fresh-dir) shift 2 ;;
    --) shift; break ;;
    *) break ;;
  esac
done
exec "$@"
`

const gcpFakeReport = `#!/bin/sh
file="$CLOUDSDK_AUTH_ACCESS_TOKEN_FILE"
dir="$(dirname "$file")"
echo "FILE_MATCHES_ENV=$([ "$(cat "$file")" = "$GOOGLE_OAUTH_ACCESS_TOKEN" ] && echo yes || echo no)"
echo "TOKEN_IS_MINTED=$([ "$GOOGLE_OAUTH_ACCESS_TOKEN" = "@MINTED@" ] && echo yes || echo no)"
echo "DIR_MODE=$(ls -ld "$dir" | cut -c1-10)"
echo "FILE_MODE=$(ls -l "$file" | cut -c1-10)"
echo "CONFIG_IS_EMPTY_UNDER_DIR=$([ "$CLOUDSDK_CONFIG" = "$dir/config" ] && [ -z "$(ls -A "$CLOUDSDK_CONFIG")" ] && echo yes || echo no)"
echo "PROJECT=$CLOUDSDK_CORE_PROJECT"
echo "DIR=$dir"
`

const gcpFakeSleep = `#!/bin/sh
echo "$CLOUDSDK_AUTH_ACCESS_TOKEN_FILE" > "@DIR@/sleep-file"
exec sleep 30
`

type gcpFixture struct {
	t        *testing.T
	s        *Server
	dir      string
	base     string
	audit    string
	iamCalls atomic.Int32
	iamMu    sync.Mutex
	iamMode  string
	pane     *paneConn
}

func newGcpFixture(t *testing.T, policyText string, withPane bool, extra map[string]string) *gcpFixture {
	t.Helper()
	dir := repoTempDir(t)
	f := &gcpFixture{t: t, dir: dir, base: filepath.Join(dir, "tokens"), audit: filepath.Join(dir, "audit.jsonl")}
	env := isolationEnv(t, dir)
	for _, d := range []string{f.base, filepath.Join(dir, "bin"), filepath.Join(dir, "conf"), filepath.Join(dir, "gcloud-config")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]struct {
		text string
		mode os.FileMode
	}{
		"bin/gcloud":       {gcpFakeGcloud, 0o755},
		"bin/sudo":         {gcpFakeSudo, 0o755},
		"bin/gcpreport":    {gcpFakeReport, 0o755},
		"bin/gcpsleep":     {gcpFakeSleep, 0o755},
		"bin/gcpquestion":  {"#!/bin/sh\nif read -r answer; then echo ANSWERED; else echo NO_ANSWER; fi\n", 0o755},
		"umask-exec":       {gcpFakeUmask, 0o755},
		"operator-token":   {gcpOperatorToken, 0o600},
		"login-url":        {gcpLoginURL, 0o600},
		"conf/policy.yaml": {policyText, 0o600},
	}
	for name, file := range files {
		text := strings.NewReplacer("@DIR@", dir, "@MINTED@", gcpMintedToken).Replace(file.text)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), file.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, name), file.mode); err != nil {
			t.Fatal(err)
		}
	}
	iam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.iamCalls.Add(1)
		f.iamMu.Lock()
		mode := f.iamMode
		f.iamMu.Unlock()
		if mode == "403" {
			w.WriteHeader(403)
			_, _ = io.WriteString(w, `{"error":{"message":"caller `+gcpOperatorToken+` may not act as `+gcpMintedToken+`"}}`)
			return
		}
		at := time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05Z")
		_, _ = io.WriteString(w, `{"accessToken":"`+gcpMintedToken+`","expireTime":"`+at+`"}`)
	}))
	t.Cleanup(iam.Close)

	t.Setenv("PATH", filepath.Join(dir, "bin")+":"+os.Getenv("PATH"))
	t.Setenv("HOME", dir)
	sock := shortDir(t)
	for k, v := range map[string]string{
		"POLICY_PATH":             filepath.Join(dir, "conf", "policy.yaml"),
		"BROKER_SOCKET":           filepath.Join(dir, "exec.sock"),
		"APPROVE_SOCKET":          filepath.Join(sock, "approve.sock"),
		"AUDIT_PATH":              f.audit,
		"QUEUE_PATH":              filepath.Join(dir, "queue.jsonl"),
		"GRANTS_PATH":             filepath.Join(dir, "grants.json"),
		"OP_READ_STATE_PATH":      filepath.Join(dir, "op-reads.json"),
		"PATH":                    filepath.Join(dir, "bin") + ":/usr/bin:/bin",
		"BROKER_RUNNER_USER":      "runner",
		"GCP_BIN":                 filepath.Join(dir, "bin", "gcloud"),
		"GCP_CONFIG_DIR":          filepath.Join(dir, "gcloud-config"),
		"GCP_IAM_CREDENTIALS_URL": iam.URL,
		"GCP_TOKEN_DIR":           f.base,
		"GCP_LOGIN_TIMEOUT_MS":    "20000",
	} {
		env[k] = v
	}
	for k, v := range extra {
		env[k] = v
	}
	f.s, _ = execServer(t, env)
	if err := os.MkdirAll(f.s.cfg.PinnedCwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if withPane {
		f.s.pane.start()
		conn, err := net.Dial("unix", filepath.Join(sock, "approve.sock"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		awaitPaneClient(t, f.s)
		f.pane = &paneConn{conn: conn, reader: bufio.NewReader(conn)}
	}
	return f
}

func (f *gcpFixture) exec(body string) (int, string) {
	code, text, _ := do(f.t, f.s, "POST", "/exec", body)
	return code, text
}

func (f *gcpFixture) auditText() string {
	data, _ := os.ReadFile(f.audit)
	return string(data)
}

func (f *gcpFixture) leftovers() []string {
	entries, _ := os.ReadDir(f.base)
	out := []string{}
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func noSecrets(t *testing.T, what, text string) {
	t.Helper()
	for _, secret := range []string{gcpOperatorToken, gcpMintedToken, gcpLoginCode} {
		if strings.Contains(text, secret) {
			t.Errorf("%s holds %q: %s", what, secret, text)
		}
	}
}

func TestTheGcpProfilesRouteListsNameServiceAccountProjectAndTierAndNothingElse(t *testing.T) {
	f := newGcpFixture(t, gcpTestPolicy, false, nil)
	code, body, ctype := do(t, f.s, "GET", "/gcp/profiles", "")
	want := `{"profiles":[` +
		`{"name":"frozen","serviceAccount":"frozen@my-project-1.iam.gserviceaccount.com","project":"my-project-1","policy":"deny"},` +
		`{"name":"prod-ro","serviceAccount":"` + gcpReadSA + `","project":"my-project-1","policy":"allow"},` +
		`{"name":"prod-rw","serviceAccount":"` + gcpWriteSA + `","project":"my-project-1","policy":"ask"}]}`
	if code != 200 || body != want || ctype != "application/json" {
		t.Errorf("got %d %s", code, body)
	}
	empty := newGcpFixture(t, "default: ask\nrules: []\n", false, nil)
	if code, body, _ := do(t, empty.s, "GET", "/gcp/profiles", ""); code != 200 || body != `{"profiles":[]}` {
		t.Errorf("no profiles: %d %s", code, body)
	}
}

func TestAnAllowTierGcpProfileRunsWithThePrivateFileTheEnvAndAnEmptyConfigThenCleansUp(t *testing.T) {
	f := newGcpFixture(t, gcpTestPolicy, false, nil)
	code, body := f.exec(`{"command":"gcpreport","args":["x"],"gcpProfile":"prod-ro","reason":"e2e"}`)
	if code != 200 {
		dbg, _ := os.ReadFile(filepath.Join(f.dir, "sudo.log"))
		t.Fatalf("%d %s\nSUDO: %s", code, body, dbg)
	}
	for _, want := range []string{"FILE_MATCHES_ENV=yes", "TOKEN_IS_MINTED=yes", "DIR_MODE=drwx------", "FILE_MODE=-rw-------", "CONFIG_IS_EMPTY_UNDER_DIR=yes", "PROJECT=my-project-1"} {
		if !strings.Contains(body, want) {
			t.Errorf("%s missing from %s", want, body)
		}
	}
	noSecrets(t, "the response", body)
	if left := f.leftovers(); len(left) != 0 {
		t.Errorf("the token directory is gone after the run: %v", left)
	}
	log := f.auditText()
	noSecrets(t, "the audit", log)
	for _, want := range []string{`"decision":"allow"`, `"decisionReason":"Allowed by policy rule"`, `"gcpProfile":"prod-ro"`, `"gcpServiceAccount":"` + gcpReadSA + `"`, `"gcpProject":"my-project-1"`} {
		if !strings.Contains(log, want) {
			t.Errorf("%s missing from %s", want, log)
		}
	}
	sudo, _ := os.ReadFile(filepath.Join(f.dir, "sudo.log"))
	noSecrets(t, "any sudo argv", string(sudo))
	if f.iamCalls.Load() != 1 {
		t.Errorf("one mint: %d", f.iamCalls.Load())
	}
	if _, second := f.exec(`{"command":"gcpreport","args":["y"],"gcpProfile":"prod-ro"}`); !strings.Contains(second, "FILE_MATCHES_ENV=yes") || f.iamCalls.Load() != 1 {
		t.Errorf("the second run reuses the cached token: %d %s", f.iamCalls.Load(), second)
	}
}

func TestAnUnknownGcpProfileIsRefusedBeforeAnythingIsMintedAndAHostileNameIsContained(t *testing.T) {
	f := newGcpFixture(t, gcpTestPolicy, false, nil)
	code, body := f.exec(`{"command":"gcpreport","args":["x"],"gcpProfile":"nope"}`)
	if code != 400 || !strings.Contains(body, "Unknown GCP profile 'nope'. Available: frozen, prod-ro, prod-rw") {
		t.Errorf("%d %s", code, body)
	}
	hostile := strings.Repeat("A", 500) + "\nINJECT"
	_, long := f.exec(`{"command":"gcpreport","gcpProfile":"` + strings.Repeat("A", 500) + `\nINJECT"}`)
	if strings.Contains(long, hostile) || strings.Count(long, "A") > 100 {
		t.Errorf("an echoed name is cut: %s", long)
	}
	for _, value := range []string{`5`, `["prod-ro"]`, `{"a":1}`, `true`} {
		if code, _ := f.exec(`{"command":"gcpreport","gcpProfile":` + value + `}`); code != 400 {
			t.Errorf("%s: %d", value, code)
		}
	}
	for _, name := range []string{"PROD-RO", "prod-ro ", "prod-*", "__proto__", "constructor"} {
		if code, _ := f.exec(`{"command":"gcpreport","gcpProfile":"` + name + `"}`); code != 400 {
			t.Errorf("%q must be unknown: %d", name, code)
		}
	}
	if f.iamCalls.Load() != 0 || len(f.leftovers()) != 0 {
		t.Errorf("nothing was minted or created: %d %v", f.iamCalls.Load(), f.leftovers())
	}
	log := f.auditText()
	if !strings.Contains(log, `"decision":"deny"`) || !strings.Contains(log, `"decisionReason":"Unknown GCP profile 'nope'"`) || !strings.Contains(log, `"gcpProfile":"nope"`) {
		t.Errorf("the refusal is audited: %s", log)
	}
}

func TestADenyTierProfileIsRefusedWith403AndNothingIsMinted(t *testing.T) {
	f := newGcpFixture(t, gcpTestPolicy, false, nil)
	code, body := f.exec(`{"command":"gcpreport","gcpProfile":"frozen"}`)
	if code != 403 || !strings.Contains(body, "Action denied by policy (GCP profile 'frozen')") {
		t.Errorf("%d %s", code, body)
	}
	if f.iamCalls.Load() != 0 {
		t.Error("a denied profile never reaches IAM")
	}
	if log := f.auditText(); !strings.Contains(log, "GCP profile 'frozen' is not permitted by policy") {
		t.Errorf("%s", log)
	}
}

func TestAGcpProfileCannotBeMixedWithOpCredentialsSudoOrAnAwsProfile(t *testing.T) {
	fakeProfiles(t)
	f := newGcpFixture(t, gcpTestPolicy, false, nil)
	code, body := f.exec(`{"command":"gcpreport","gcpProfile":"prod-ro","profile":"b","credentials":["KEY"]}`)
	if code != 400 || !strings.Contains(body, "gcpProfile cannot be combined with credentials") {
		t.Errorf("credentials: %d %s", code, body)
	}
	code, body = f.exec(`{"command":"gcpreport","gcpProfile":"prod-ro","sudo":true}`)
	if code != 400 || !strings.Contains(body, gcpSudoRefusal) {
		t.Errorf("sudo: %d %s", code, body)
	}
	code, body = f.exec(`{"gcpLogin":true,"sudo":true}`)
	if code != 400 || !strings.Contains(body, gcpSudoRefusal) {
		t.Errorf("sudo with login: %d %s", code, body)
	}
	if f.iamCalls.Load() != 0 {
		t.Error("nothing was minted")
	}
}

func TestAFailedMintIs502NamesTheProfileRunsNothingAndLeaksNoToken(t *testing.T) {
	f := newGcpFixture(t, gcpTestPolicy, false, nil)
	f.iamMu.Lock()
	f.iamMode = "403"
	f.iamMu.Unlock()
	code, body := f.exec(`{"command":"gcpreport","args":["x"],"gcpProfile":"prod-ro"}`)
	if code != 502 || !strings.Contains(body, "GCP token mint failed for 'prod-ro'. Command NOT executed.") || !strings.Contains(body, "IAM Credentials answered HTTP 403") {
		t.Errorf("%d %s", code, body)
	}
	noSecrets(t, "the response", body)
	noSecrets(t, "the audit", f.auditText())
	if !strings.Contains(f.auditText(), "GCP mint failed: GCP token mint failed for 'prod-ro'") {
		t.Errorf("the failure is audited: %s", f.auditText())
	}
	if len(f.leftovers()) != 0 {
		t.Error("no directory for a run that never started")
	}
}

func TestAGcpRunThatAsksAQuestionGetsNoAnswerInsteadOfWaiting(t *testing.T) {
	f := newGcpFixture(t, gcpTestPolicy, false, map[string]string{"GCP_EXEC_TIMEOUT_MS": "10000"})
	code, body := f.exec(`{"command":"gcpquestion","args":["x"],"gcpProfile":"prod-ro"}`)
	if code != 200 || !strings.Contains(body, "NO_ANSWER") {
		t.Errorf("the question ends at once: %d %s", code, body)
	}
}

func TestARunPastTheExecTimeoutIsKilledAndItsTokenDirectoryRemoved(t *testing.T) {
	f := newGcpFixture(t, gcpTestPolicy, false, map[string]string{"GCP_EXEC_TIMEOUT_MS": "700"})
	started := time.Now()
	code, body := f.exec(`{"command":"gcpsleep","args":["x"],"gcpProfile":"prod-ro"}`)
	if time.Since(started) > 20*time.Second {
		t.Errorf("the limit came from the setting: %s", time.Since(started))
	}
	if code != 422 {
		t.Errorf("a killed run is a failed run: %d %s", code, body)
	}
	file, _ := os.ReadFile(filepath.Join(f.dir, "sleep-file"))
	if !strings.Contains(string(file), f.base) {
		t.Fatalf("the child ran with its file under the base: %q", file)
	}
	if left := f.leftovers(); len(left) != 0 {
		t.Errorf("removed after a timeout: %v", left)
	}
}

func TestEnteringLockdownDropsCachedGcpTokensAndSaysSoOnlyWhenItDroppedSome(t *testing.T) {
	f := newGcpFixture(t, gcpTestPolicy, false, nil)
	var out bytes.Buffer
	f.s.Out = &out
	f.s.modes.Lockdown()
	if out.Len() != 0 {
		t.Errorf("nothing cached, nothing logged: %q", out.String())
	}
	f.s.modes.Revert()
	if code, body := f.exec(`{"command":"gcpreport","args":["x"],"gcpProfile":"prod-ro"}`); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	f.s.modes.Lockdown()
	if out.String() != "[gcp] lockdown — dropped 1 cached token(s)\n" {
		t.Errorf("got %q", out.String())
	}
	f.s.modes.Revert()
	f.exec(`{"command":"gcpreport","args":["x"],"gcpProfile":"prod-ro"}`)
	if f.iamCalls.Load() != 2 {
		t.Errorf("the next run mints again: %d", f.iamCalls.Load())
	}
	f.s.modes.Lockdown()
	if code, body := f.exec(`{"command":"gcpreport","args":["x"],"gcpProfile":"prod-ro"}`); code != 403 || !strings.Contains(body, "lockdown") {
		t.Errorf("no run in lockdown: %d %s", code, body)
	}
}

func TestAnAskTierProfileShowsItsIdentityOffersNoAllowAlwaysAndAGrantCarriesTheServiceAccount(t *testing.T) {
	f := newGcpFixture(t, gcpTestPolicy, true, nil)
	done := execAsync(t, f.s, `{"command":"gcpreport","args":["x"],"gcpProfile":"prod-rw","reason":"why"}`)
	frame := f.pane.next(t)
	for _, want := range []string{
		`"gcp":{"profile":"prod-rw","serviceAccount":"` + gcpWriteSA + `","project":"my-project-1","tokenMinted":false}`,
		`"allowAlwaysNote":"Allow Always isn't available for a credentialed command; approve once or create a grant"`,
		`"grantable":true`,
	} {
		if !strings.Contains(frame, want) {
			t.Errorf("%s missing from %s", want, frame)
		}
	}
	if strings.Contains(frame, "allowAlwaysRule") || strings.Contains(frame, `"aws"`) {
		t.Errorf("%s", frame)
	}
	if f.iamCalls.Load() != 0 {
		t.Error("nothing is minted before approval")
	}
	id := between(frame, `"requestId":`, `,`)
	made := f.pane.rpc(t, `{"type":"grant.create","requestId":`+id+`,"scope":"all","match":"gcpreport x","ref":1}`)
	for _, want := range []string{`"ok":true`, `"gcpProfile":"prod-rw"`, `"gcpServiceAccount":"` + gcpWriteSA + `"`, `"gcpProject":"my-project-1"`} {
		if !strings.Contains(made, want) {
			t.Errorf("%s missing from %s", want, made)
		}
	}
	if got := <-done; !strings.Contains(got, "FILE_MATCHES_ENV=yes") {
		t.Errorf("the approved run executed: %s", got)
	}
	code, body := f.exec(`{"command":"gcpreport","args":["x"],"gcpProfile":"prod-rw"}`)
	if code != 200 || !strings.Contains(body, "FILE_MATCHES_ENV=yes") {
		t.Errorf("the grant covers the same profile with no new ask: %d %s", code, body)
	}
	if !strings.Contains(f.auditText(), `"decisionReason":"Allowed by grant `) {
		t.Errorf("%s", f.auditText())
	}

	other := execAsync(t, f.s, `{"command":"gcpreport","args":["x"],"gcpProfile":"prod-ro"}`)
	select {
	case got := <-other:
		if !strings.Contains(got, "FILE_MATCHES_ENV=yes") {
			t.Errorf("an allow tier profile runs: %s", got)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the allow tier run hung")
	}
}

func TestAGcpProfileNeverTakesTheAutoReadShortcut(t *testing.T) {
	policyText := "default: ask\nautoApproveReads: true\nrules: []\n" +
		"gcp_profiles:\n  prod-ro:\n    service_account: " + gcpReadSA + "\n    project: my-project-1\n    tier: allow\n"
	f := newGcpFixture(t, policyText, true, nil)
	plain := execAsync(t, f.s, `{"command":"gh","args":["pr","list"]}`)
	select {
	case <-plain:
	case <-time.After(20 * time.Second):
		t.Fatal("the control read should have run without asking")
	}
	if !strings.Contains(f.auditText(), "auto-approved read") {
		t.Fatalf("control: gh pr list is an auto-read without a profile: %s", f.auditText())
	}
	asked := execAsync(t, f.s, `{"command":"gh","args":["pr","list"],"gcpProfile":"prod-ro"}`)
	frame := f.pane.next(t)
	if !strings.Contains(frame, `"gcp":{"profile":"prod-ro"`) {
		t.Errorf("the same read with a GCP profile asks: %s", frame)
	}
	f.pane.send(t, `{"type":"decision","id":`+between(frame, `"requestId":`, `,`)+`,"decision":"deny"}`)
	<-asked
}

func TestAnAutonomousGcpRequestIsQueuedWithItsProfileAndReplayRechecksTheTier(t *testing.T) {
	f := newGcpFixture(t, gcpTestPolicy, true, nil)
	code, body := f.exec(`{"command":"gcpreport","args":["q"],"gcpProfile":"prod-rw","autonomous":true}`)
	if code != 202 || !strings.Contains(body, `"queued":true`) {
		t.Fatalf("%d %s", code, body)
	}
	queued, _ := os.ReadFile(filepath.Join(f.dir, "queue.jsonl"))
	if !strings.Contains(string(queued), `"gcpProfile":"prod-rw"`) {
		t.Errorf("the entry names the profile: %s", queued)
	}
	if f.iamCalls.Load() != 0 {
		t.Error("nothing is minted while queued")
	}
	_, dup := f.exec(`{"command":"gcpreport","args":["q"],"gcpProfile":"prod-rw","autonomous":true}`)
	if !strings.Contains(dup, `"duplicate":true`) {
		t.Errorf("the same request is a duplicate: %s", dup)
	}

	denied := strings.Replace(gcpTestPolicy, "    tier: ask\n", "    tier: deny\n", 1)
	if err := os.WriteFile(filepath.Join(f.dir, "conf", "policy.yaml"), []byte(denied), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(5 * time.Second)
	_ = os.Chtimes(filepath.Join(f.dir, "conf", "policy.yaml"), future, future)
	id := between(string(queued), `"id":`, `,`)
	got := f.pane.rpc(t, `{"type":"queue.approve","id":`+id+`,"ref":1}`)
	if !strings.Contains(got, `"ok":false`) || !strings.Contains(got, "names GCP profile prod-rw, which is no longer usable") {
		t.Errorf("replay refuses a profile that is now denied: %s", got)
	}
	if f.iamCalls.Load() != 0 {
		t.Error("a refused replay mints nothing")
	}
}

func TestTheGcpLoginFramesAnswerEveryMisuseWithAnErrorAndNeverEchoTheCode(t *testing.T) {
	f := newGcpFixture(t, gcpTestPolicy, true, nil)
	for line, want := range map[string]string{
		`{"type":"gcp.login.code","code":"` + gcpLoginCode + `","ref":1}`: "no gcloud login is waiting for a code",
		`{"type":"gcp.login.code","code":5,"ref":2}`:                      "code must be a string",
		`{"type":"gcp.login.code","ref":3}`:                               "code must be a string",
		`{"type":"gcp.login.code","code":"a b","ref":4}`:                  "the verification code is not in the expected form",
		`{"type":"gcp.nonsense","ref":5}`:                                 "unknown gcp operation",
	} {
		got := f.pane.rpc(t, line)
		if !strings.Contains(got, `"ok":false`) || !strings.Contains(got, want) || !strings.HasPrefix(got, `{"type":"gcp.login.result","op":"code","ref":`) {
			t.Errorf("%s -> %s", line, got)
		}
		noSecrets(t, "the reply", got)
	}
}

func TestGcpLoginIsRefusedWithoutASubscriberAndInLockdown(t *testing.T) {
	f := newGcpFixture(t, gcpTestPolicy, true, nil)
	code, body := f.exec(`{"gcpLogin":true}`)
	if code != 503 || !strings.Contains(body, "broker-web is not connected") {
		t.Errorf("%d %s", code, body)
	}
	f.s.modes.Lockdown()
	code, body = f.exec(`{"gcpLogin":true}`)
	if code != 403 || !strings.Contains(body, "lockdown") {
		t.Errorf("%d %s", code, body)
	}
	log := f.auditText()
	if !strings.Contains(log, `"decisionReason":"gcp-login failed: no broker-web connected to show the sign-in link"`) {
		t.Errorf("%s", log)
	}
}

func TestGcpLoginAsksPushesTheLinkTakesTheCodeOverThePaneAndAuditsNeitherOfThem(t *testing.T) {
	f := newGcpFixture(t, gcpTestPolicy, true, nil)
	if got := f.pane.rpc(t, `{"type":"alerts.subscribe","ref":9}`); !strings.Contains(got, `"ok":true`) {
		t.Fatalf("%s", got)
	}
	done := execAsync(t, f.s, `{"gcpLogin":true,"reason":"expired"}`)
	frame := f.pane.next(t)
	if !strings.Contains(frame, `"action":"Log in the operator's gcloud account?"`) || !strings.Contains(frame, `"details":"Sends you a Google sign-in link.`) {
		t.Fatalf("the approval prompt: %s", frame)
	}
	f.pane.send(t, `{"type":"decision","id":`+between(frame, `"requestId":`, `,`)+`,"decision":"approve"}`)

	var alert string
	for i := 0; i < 10; i++ {
		line := f.pane.next(t)
		if strings.Contains(line, `"kind":"gcp-login"`) {
			alert = line
			break
		}
	}
	if !strings.Contains(alert, `"verificationUrl":"`+gcpLoginURL+`"`) || !strings.Contains(alert, `"userCode":""`) || !strings.Contains(alert, `"session":"gcp"`) {
		t.Fatalf("the sign-in link reached the subscriber: %s", alert)
	}
	if reply := f.pane.rpc(t, `{"type":"gcp.login.code","code":"`+gcpLoginCode+`","ref":7}`); !strings.Contains(reply, `"ok":true`) || !strings.Contains(reply, `"ref":7`) {
		t.Fatalf("%s", reply)
	}
	got := <-done
	if !strings.Contains(got, `"refreshed":true`) || !strings.Contains(got, `"exitCode":0`) || !strings.Contains(got, "gcloud login refreshed.") {
		t.Errorf("%s", got)
	}
	noSecrets(t, "the response", got)
	if strings.Contains(got, "accounts.google.com") {
		t.Errorf("no link in the response: %s", got)
	}
	log := f.auditText()
	noSecrets(t, "the audit", log)
	if strings.Contains(log, "accounts.google.com") || strings.Contains(log, "state=fakestate") {
		t.Errorf("no link in the audit: %s", log)
	}
	for _, want := range []string{`"decisionReason":"gcp-login requested"`, `"decisionReason":"gcp-login approved"`, `"decisionReason":"gcp-login refreshed"`} {
		if !strings.Contains(log, want) {
			t.Errorf("%s missing from %s", want, log)
		}
	}
	if data, _ := os.ReadFile(filepath.Join(f.dir, "got-code")); string(data) != gcpLoginCode {
		t.Errorf("gcloud received the code on stdin: %q", data)
	}
	if len(f.s.stores.DeviceCodes.List()) != 0 {
		t.Error("the link is withdrawn when the login ends")
	}
}

func TestAGcpSubscriberIsEnoughForALoginAndSeesOnlySignInLinks(t *testing.T) {
	f := newGcpFixture(t, gcpTestPolicy, true, nil)
	f.s.stores.DeviceCodes.Add("aws1", "ops", alerts.DeviceCode{VerificationURL: "https://device.sso.us-east-1.amazonaws.com/", UserCode: "ABCD-EFGH"})
	got := f.pane.rpc(t, `{"type":"gcp.subscribe","ref":9}`)
	if !strings.HasPrefix(got, `{"type":"gcp.logins","op":"subscribe","ref":9,"ok":true,"deviceCodes":[]`) {
		t.Fatalf("subscribe: %s", got)
	}
	if f.s.pane.alertSubscribers() != 0 {
		t.Fatal("a gcp subscriber must not count as a place alerts and AWS codes are delivered")
	}
	done := execAsync(t, f.s, `{"gcpLogin":true}`)
	nextWith := func(want string) string {
		for i := 0; i < 10; i++ {
			if line := f.pane.next(t); strings.Contains(line, want) {
				return line
			}
		}
		t.Fatalf("no frame containing %s", want)
		return ""
	}
	frame := nextWith(`"type":"add"`)
	f.pane.send(t, `{"type":"decision","id":`+between(frame, `"requestId":`, `,`)+`,"decision":"approve"}`)
	link := nextWith(`"kind":"gcp-login"`)
	if !strings.HasPrefix(link, `{"type":"gcp.logins","deviceCodes":[{`) || strings.Contains(link, "ABCD-EFGH") {
		t.Fatalf("the link frame carries sign-in links only: %s", link)
	}
	if reply := f.pane.rpc(t, `{"type":"gcp.login.code","code":"`+gcpLoginCode+`","ref":7}`); !strings.Contains(reply, `"ok":true`) {
		t.Fatalf("%s", reply)
	}
	if got := <-done; !strings.Contains(got, `"refreshed":true`) {
		t.Fatalf("%s", got)
	}
	nextWith(`{"type":"gcp.logins","deviceCodes":[]}`)
}
