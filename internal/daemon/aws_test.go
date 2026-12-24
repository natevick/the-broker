package daemon

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"broker/internal/jscompat"
)

const awsTestConfig = `[sso-session ops]
sso_start_url = https://example.awsapps.com/start
sso_region = us-east-1

[profile b-prod]
sso_session = ops
sso_account_id = 111111111111
sso_role_name = ReadOnly
region = us-east-1

[profile A-prod]
sso_session = ops
sso_account_id = 222222222222
sso_role_name = Admin

[profile unlisted]
sso_session = ops
sso_account_id = 333333333333
sso_role_name = Other
region = eu-west-1

[profile broken]
sso_session = nowhere
sso_account_id = 444444444444
sso_role_name = Broken
`

const awsTestPolicy = "default: ask\nrules: []\naws_profiles:\n  b-prod: allow\n  A-prod: ask\n"

const awsFakeCLI = `#!/bin/sh
printf '{"roleCredentials":{"accessKeyId":"AKIAFAKE","secretAccessKey":"secret","sessionToken":"token","expiration":%s}}' "$(( ( $(date +%s) + 3600 ) * 1000 ))"
`

func awsServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	cache := filepath.Join(dir, "cache")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"aws-config": awsTestConfig, "aws-bin": awsFakeCLI, "policy.yaml": awsTestPolicy} {
		mode := os.FileMode(0o644)
		if name == "aws-bin" {
			mode = 0o755
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", dir)
	portal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, fmt.Sprintf(`{"roleCredentials":{"accessKeyId":"AKIAFAKE","secretAccessKey":"secret","sessionToken":"token","expiration":%d}}`, time.Now().Add(time.Hour).UnixMilli()))
	}))
	t.Cleanup(portal.Close)
	s, _ := execServer(t, map[string]string{
		"AWS_SSO_PORTAL_URL":   portal.URL,
		"POLICY_PATH":          filepath.Join(dir, "policy.yaml"),
		"AWS_CONFIG_FILE":      filepath.Join(dir, "aws-config"),
		"AWS_SSO_CACHE_DIR":    cache,
		"AWS_BIN":              filepath.Join(dir, "aws-bin"),
		"GRANTS_PATH":          filepath.Join(dir, "grants.json"),
		"BROKER_SOCKET":        filepath.Join(dir, "run", "exec.sock"),
		"OP_READ_STATE_PATH":   filepath.Join(dir, "op-reads.json"),
		"AWS_TIMEOUT_MS":       "15000",
		"AWS_LOGIN_TIMEOUT_MS": "1000",
	})
	token, _ := jscompat.Marshal(object("sessionName", "ops", "accessToken", "t", "expiresAt", time.Now().Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")))
	if err := os.WriteFile(filepath.Join(cache, "ops.json"), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func TestTheAwsProfilesHandlerListsNamesAccountsRolesRegionsAndTiersNeverCredentials(t *testing.T) {
	s, _ := awsServer(t)
	rec := httptest.NewRecorder()
	s.awsProfiles(rec)
	want := `{"profiles":[` +
		`{"name":"A-prod","accountId":"222222222222","roleName":"Admin","policy":"ask"},` +
		`{"name":"b-prod","accountId":"111111111111","roleName":"ReadOnly","region":"us-east-1","policy":"allow"},` +
		`{"name":"unlisted","accountId":"333333333333","roleName":"Other","region":"eu-west-1","policy":"deny"}]}`
	if rec.Code != 200 || rec.Body.String() != want || rec.Header().Get("Content-Type") != "application/json" {
		t.Errorf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestTheAwsProfilesHandlerAnswersAnEmptyListWhenTheConfigIsUnreadable(t *testing.T) {
	s, dir := awsServer(t)
	if err := os.Remove(filepath.Join(dir, "aws-config")); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.awsProfiles(rec)
	if rec.Code != 200 || rec.Body.String() != `{"profiles":[]}` {
		t.Errorf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestAnAwsGrantTakesItsAccountAndRoleFromTheConfig(t *testing.T) {
	s, _ := awsServer(t)
	s.stores = NewStores(s.cfg, s.policy, s.modes, &bytes.Buffer{})
	reply := s.stores.Grants.Apply("create", object("match", "aws sts get-caller-identity", "awsProfile", "b-prod", "scope", "all"), nil, nil)
	if !reply.OK {
		t.Fatalf("not ok: %s", reply.Error)
	}
	account, _ := reply.Grant.Get("awsAccountId")
	role, _ := reply.Grant.Get("awsRoleName")
	if account != "111111111111" || role != "ReadOnly" {
		t.Errorf("got %v %v", account, role)
	}
	missing := s.stores.Grants.Apply("create", object("match", "aws sts get-caller-identity", "awsProfile", "broken", "scope", "all"), nil, nil)
	if missing.OK || missing.Error != "AWS profile 'broken' is not permitted by policy" {
		t.Errorf("an unlisted profile is refused by policy first: %+v", missing)
	}
}

func TestEnteringLockdownDropsCachedAwsCredentialsBeforeTheOpReadsAndSaysSoOnlyWhenItDroppedSome(t *testing.T) {
	fakeProfiles(t)
	s, _ := awsServer(t)
	var out bytes.Buffer
	s.Out = &out
	s.modes.Lockdown()
	if out.Len() != 0 {
		t.Errorf("nothing cached, nothing logged: %q", out.String())
	}
	s.modes.Revert()
	p := s.aws.ResolveProfile("b-prod")
	if _, err := s.aws.MintFor(p); err != nil {
		t.Fatal(err)
	}
	profile, _ := s.ops.GetProfile("a")
	if _, err := s.ops.ReadEnvironment(profile); err != nil {
		t.Fatal(err)
	}
	s.modes.Lockdown()
	want := "[aws] lockdown — dropped 1 cached credential set(s)\n[op] lockdown — dropped 1 held environment read(s)\n"
	if out.String() != want {
		t.Errorf("got %q", out.String())
	}
	if s.aws.FlushCache() != 0 {
		t.Error("the cache is empty after lockdown")
	}
}

func TestTheAwsRouteIsServedThroughTheServer(t *testing.T) {
	s, _ := awsServer(t)
	code, body, _ := do(t, s, "GET", "/aws/profiles", "")
	if code != 200 || !strings.HasPrefix(body, `{"profiles":[{"name":"A-prod"`) {
		t.Errorf("got %d %s", code, body)
	}
}
