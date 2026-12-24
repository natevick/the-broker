package aws

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"broker/internal/config"
	"broker/internal/jscompat"
)

func names(list []*Profile) string {
	out := make([]string, len(list))
	for i, p := range list {
		out[i] = p.Name
	}
	return strings.Join(out, ",")
}

func TestProfileListSortsLikeLocaleCompare(t *testing.T) {
	r := newRig(t, "", nil)
	var b strings.Builder
	b.WriteString("[sso-session s]\nsso_start_url = https://x\nsso_region = us-east-1\n")
	for _, n := range []string{"b-prod", "A-prod", "a-prod", "B-prod", "_x", "10-x", "2-x", "é-x", "e-x", "z-x"} {
		b.WriteString("[profile " + n + "]\nsso_session = s\nsso_account_id = 1\nsso_role_name = R\n")
	}
	r.writeConfig(b.String())
	want := "_x,10-x,2-x,a-prod,A-prod,b-prod,B-prod,e-x,é-x,z-x"
	if got := names(r.m.ListProfiles()); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestConfigParsingFollowsTheTypeScriptQuirks(t *testing.T) {
	r := newRig(t, "", nil)
	text := "sso_account_id = 111\nsso_role_name = Early\n" +
		"\ufeff[sso-session s1]\nsso_start_url = https://one\nsso_region = eu-west-1\n" +
		"[profile first]\nsso_session = s1\n" +
		"[profile first]\nsso_session = s1\nsso_account_id = 222\nsso_role_name = Second\nregion =\n" +
		"[ profile   spaced name ]\nsso_session = s1\nsso_account_id = 3\nsso_role_name = R\n" +
		"[profile nosession]\nsso_session = missing\nsso_account_id = 4\nsso_role_name = R\n" +
		"[profile bystart]\nsso_start_url = https://two\nsso_region = ap-south-1\nsso_account_id = 5\nsso_role_name = R\n" +
		"[profile noregion]\nsso_start_url = https://three\nsso_account_id = 6\nsso_role_name = R\n" +
		"[default]\nsso_session = s1\nsso_account_id = 7\nsso_role_name = D\n" +
		"; comment\n# comment\n[profile emptyregion]\nsso_session = s2\nsso_account_id = 8\nsso_role_name = R\n" +
		"[sso-session s2]\nsso_start_url = https://four\nsso_region =\n"
	r.writeConfig(text)
	got := map[string]*Profile{}
	for _, p := range r.m.ListProfiles() {
		got[p.Name] = p
	}
	if p := got["first"]; p == nil || p.AccountID != "222" || p.Region == nil || *p.Region != "" || p.SSORegion != "eu-west-1" {
		t.Errorf("the second block of a repeated name replaces the first: %+v", p)
	}
	if p := got["spaced name"]; p == nil {
		t.Errorf("a padded header resolves to the trimmed name: %v", names(r.m.ListProfiles()))
	}
	if got["nosession"] != nil || got["noregion"] != nil || got["emptyregion"] != nil {
		t.Errorf("a missing session, a missing region or an empty session region is not usable: %v", names(r.m.ListProfiles()))
	}
	if p := got["bystart"]; p == nil || p.SessionName != "https://two" || p.SSORegion != "ap-south-1" {
		t.Errorf("a profile with its own start url is its own session: %+v", p)
	}
	if got["default"] == nil {
		t.Errorf("the default profile resolves")
	}
	if ResolveProfileFile(filepath.Join(r.root, "missing"), "first") != nil || len(ListProfilesFile(filepath.Join(r.root, "missing"))) != 0 {
		t.Errorf("an unreadable config yields nothing")
	}
}

func TestKeysBeforeTheFirstHeaderLeakIntoItAsTypeScriptDoes(t *testing.T) {
	r := newRig(t, "", nil)
	r.writeConfig("sso_account_id = 9\nsso_role_name = Leaked\nsso_start_url = https://x\nsso_region = us-east-1\n[profile p]\n")
	p := r.m.ResolveProfile("p")
	if p == nil || p.AccountID != "9" || p.RoleName != "Leaked" {
		t.Errorf("got %+v", p)
	}
}

func TestSigninHostRecognition(t *testing.T) {
	yes := []string{
		"https://us-east-1.signin.aws/x", "https://A.SIGNIN.AWS/x", "https://a.signin.aws", "https://a.signin.aws:443/x",
		"https:///a.signin.aws/x", "https://@a.signin.aws/x", "https://a.signin.aws?x", "https://a.signin.aws#x", "https://a.signin.aws\\@evil.com/",
	}
	no := []string{
		"https://a.signin.aws.evil.com/", "https://evil-signin.aws/", "https://user@a.signin.aws/", "https://u:p@a.signin.aws/", "https://a.signin.aws:99999/",
		"https://a.signin.aws:x/", "https://a.b.signin.aws/", "https://.signin.aws/", "https://a.signin.aws./", "http://a.signin.aws/", "https://a%2esignin.aws/",
		"https://ａ.signin.aws/", "https://a.signin.aws.",
	}
	for _, u := range yes {
		if !isSigninURL(u) {
			t.Errorf("%q should be a sign-in url", u)
		}
	}
	for _, u := range no {
		if isSigninURL(u) {
			t.Errorf("%q must not be a sign-in url", u)
		}
	}
}

func TestIPv4AddressesAreTriedFirstAndIPv6IsStillTheFallback(t *testing.T) {
	v6 := net.IPAddr{IP: net.ParseIP("::1")}
	v4a := net.IPAddr{IP: net.ParseIP("127.0.0.1")}
	v4b := net.IPAddr{IP: net.ParseIP("127.0.0.2")}
	got := ipv4First([]net.IPAddr{v6, v4a, v4b})
	if len(got) != 3 || got[0].String() != "127.0.0.1" || got[1].String() != "127.0.0.2" || got[2].String() != "::1" {
		t.Errorf("order: %v", got)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	accepted := make(chan struct{}, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			accepted <- struct{}{}
			conn.Close()
		}
	}()
	var asked []string
	dial := ipv4FirstDialer(func(_ context.Context, host string) ([]net.IPAddr, error) {
		asked = append(asked, host)
		return []net.IPAddr{v6, {IP: net.ParseIP("127.0.0.1")}}, nil
	})
	conn, err := dial(context.Background(), "tcp", net.JoinHostPort("oidc.example.test", port))
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	select {
	case <-accepted:
	case <-time.After(5 * time.Second):
		t.Error("the IPv4 listener never saw the connection")
	}
	if len(asked) != 1 || asked[0] != "oidc.example.test" {
		t.Errorf("resolver asked %v", asked)
	}
	onlyV6 := ipv4FirstDialer(func(context.Context, string) ([]net.IPAddr, error) { return []net.IPAddr{v6}, nil })
	if c, err := onlyV6(context.Background(), "tcp", net.JoinHostPort("x.test", port)); err == nil {
		c.Close()
		t.Error("a host with only an IPv6 address that refuses must fail, not hang")
	}
}

func TestADefaultClientDoesNotUseProxyVariables(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	t.Setenv("https_proxy", "http://127.0.0.1:1")
	transport := newHTTPClient().Transport.(*http.Transport)
	req, _ := http.NewRequest("POST", "https://oidc.eu-west-1.amazonaws.com/token", nil)
	if transport.Proxy != nil {
		if u, _ := transport.Proxy(req); u != nil {
			t.Errorf("proxy %v", u)
		}
	}
}

func mintWith(t *testing.T, respond func(portalRequest) (*http.Response, error)) (*rig, error) {
	t.Helper()
	r := newRig(t, "", nil)
	r.writeConfig(gateConfig)
	r.writeToken("ops", obj("accessToken", "tok", "expiresAt", isoIn(3_600_000)))
	r.portal.setRespond(respond)
	_, err := r.m.MintFor(r.m.ResolveProfile("corp-prd-ro"))
	return r, err
}

func TestMintFailuresAreNamedAndTheErrorIsCut(t *testing.T) {
	cases := []struct {
		name, body, want string
		status           int
	}{
		{"not json", "nope", "aws sso get-role-credentials returned non-JSON for 'corp-prd-ro'", 200},
		{"incomplete", `{"roleCredentials":{"accessKeyId":"a"}}`, "aws sso get-role-credentials response incomplete for 'corp-prd-ro'", 200},
		{"array", "[]", "aws sso get-role-credentials response incomplete for 'corp-prd-ro'", 200},
		{"forbidden", `{"message":"No access"}`, "aws sso get-role-credentials failed for 'corp-prd-ro': SSO portal answered HTTP 403: No access", 403},
		{"server error without a message", "<html>boom</html>", "aws sso get-role-credentials failed for 'corp-prd-ro': SSO portal answered HTTP 500", 500},
		{"message that is not text", `{"message":5}`, "aws sso get-role-credentials failed for 'corp-prd-ro': SSO portal answered HTTP 401", 401},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mintWith(t, func(portalRequest) (*http.Response, error) { return reply(tc.status, tc.body), nil })
			var awsErr *Error
			if err == nil || err.Error() != tc.want {
				t.Fatalf("got %v", err)
			}
			if e, ok := err.(*Error); ok {
				awsErr = e
			}
			if awsErr == nil || awsErr.Profile == nil || *awsErr.Profile != "corp-prd-ro" {
				t.Errorf("profile on error: %+v", awsErr)
			}
		})
	}
	_, err := mintWith(t, func(portalRequest) (*http.Response, error) {
		return reply(500, `{"message":"`+strings.Repeat("x y ", 200)+`"}`), nil
	})
	if err == nil || jscompat.Len(strings.TrimPrefix(err.Error(), "aws sso get-role-credentials failed for 'corp-prd-ro': ")) != 300 {
		t.Errorf("the failure text is cut at 300 units: %v", err)
	}
	_, err = mintWith(t, func(portalRequest) (*http.Response, error) { return nil, errors.New("connection refused") })
	if err == nil || err.Error() != "aws sso get-role-credentials failed for 'corp-prd-ro': connection refused" {
		t.Errorf("a transport failure is named: %v", err)
	}
	_, err = mintWith(t, func(portalRequest) (*http.Response, error) {
		return reply(200, strings.Repeat("x", 1024*1024+1)), nil
	})
	if err == nil || !strings.Contains(err.Error(), "the response is larger than 1 MiB") {
		t.Errorf("an oversized answer is refused: %v", err)
	}
}

func TestTheSSOAccessTokenTravelsOnlyInTheHeaderOfOneGetToThePortal(t *testing.T) {
	r := newRig(t, "", nil)
	r.writeConfig(gateConfig)
	r.writeToken("ops", obj("accessToken", "tok-secret-value", "expiresAt", isoIn(3_600_000)))
	if _, err := r.m.MintFor(r.m.ResolveProfile("corp-prd-ro")); err != nil {
		t.Fatal(err)
	}
	r.portal.mu.Lock()
	defer r.portal.mu.Unlock()
	if len(r.portal.seen) != 1 {
		t.Fatalf("%d requests", len(r.portal.seen))
	}
	q := r.portal.seen[0]
	if q.method != "GET" || q.url != "https://portal.sso.us-east-1.amazonaws.com/federation/credentials?role_name=CorpEngineeringReadOnly&account_id=111111111111" {
		t.Errorf("request: %s %s", q.method, q.url)
	}
	if q.token != "tok-secret-value" || q.accept != "application/json" {
		t.Errorf("headers: %+v", q)
	}
	if strings.Contains(q.url, "tok-secret-value") {
		t.Error("the token is in the URL")
	}
}

func TestARoleNameWithSpecialCharactersIsEncodedInTheQuery(t *testing.T) {
	r := newRig(t, "", nil)
	r.writeConfig("[sso-session ops]\nsso_start_url = https://x\nsso_region = us-east-1\n[profile odd]\nsso_session = ops\nsso_account_id = 1\nsso_role_name = A+B&c=d e\n")
	r.writeToken("ops", obj("accessToken", "tok", "expiresAt", isoIn(3_600_000)))
	if _, err := r.m.MintFor(r.m.ResolveProfile("odd")); err != nil {
		t.Fatal(err)
	}
	if got := r.mintLines(); len(got) != 1 || got[0] != "role=A+B&c=d e account=1 token=tok" {
		t.Errorf("the portal saw %v", got)
	}
}

func TestAnErrorNeverCarriesTheAccessTokenWhateverThePortalEchoes(t *testing.T) {
	const token = "AQoDYXdzEJr-sso-access-token-0123456789"
	r := newRig(t, "", nil)
	r.writeConfig(gateConfig)
	r.writeToken("ops", obj("accessToken", token, "expiresAt", isoIn(3_600_000)))
	cases := []struct {
		name    string
		respond func(portalRequest) (*http.Response, error)
	}{
		{"message echoes the token", func(q portalRequest) (*http.Response, error) {
			return reply(403, `{"message":"bad token `+q.token+` for role"}`), nil
		}},
		{"message holds a token-shaped run", func(portalRequest) (*http.Response, error) {
			return reply(403, `{"message":"saw AQoDYXdzEJrabcdefghijklmnop0123456789 here"}`), nil
		}},
		{"body that is not JSON echoes the token", func(q portalRequest) (*http.Response, error) {
			return reply(500, "Internal error for "+q.token), nil
		}},
		{"transport error echoes the token", func(q portalRequest) (*http.Response, error) {
			return nil, errors.New("write failed for " + q.token)
		}},
		{"a 200 that is not JSON", func(q portalRequest) (*http.Response, error) {
			return reply(200, q.token), nil
		}},
		{"a 200 with an incomplete answer that echoes the token", func(q portalRequest) (*http.Response, error) {
			return reply(200, `{"roleCredentials":{"accessKeyId":"`+q.token+`"}}`), nil
		}},
	}
	for _, tc := range cases {
		r.portal.setRespond(tc.respond)
		r.m.FlushCache()
		_, err := r.m.MintFor(r.m.ResolveProfile("corp-prd-ro"))
		if err == nil {
			t.Errorf("%s: no error", tc.name)
			continue
		}
		if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "AQoDYXdzEJr") {
			t.Errorf("%s: the error carries the token: %v", tc.name, err)
		}
	}
	if logged := strings.Join(r.logs.lines(), "\n"); strings.Contains(logged, token) {
		t.Errorf("the log carries the token: %s", logged)
	}
}

func TestARedirectFromThePortalIsNotFollowedSoTheTokenCannotLeaveIt(t *testing.T) {
	leak := make(chan string, 1)
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		leak <- req.Header.Get("x-amz-sso_bearer_token")
	}))
	defer elsewhere.Close()
	portal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, elsewhere.URL, http.StatusFound)
	}))
	defer portal.Close()
	r := newRig(t, "", func(o *Options) {
		o.PortalURL = func(string) (string, bool) { return portal.URL, true }
	})
	r.m.opts.HTTP = newHTTPClient()
	r.writeConfig(gateConfig)
	r.writeToken("ops", obj("accessToken", "tok-redirect", "expiresAt", isoIn(3_600_000)))
	_, err := r.m.MintFor(r.m.ResolveProfile("corp-prd-ro"))
	if err == nil || err.Error() != "aws sso get-role-credentials failed for 'corp-prd-ro': SSO portal answered HTTP 302" {
		t.Errorf("got %v", err)
	}
	select {
	case got := <-leak:
		t.Errorf("the redirect target received %q", got)
	default:
	}
}

func TestAnSSORegionThatIsNotAPlainNameNeverReachesThePortalHost(t *testing.T) {
	r := newRig(t, "", nil)
	reached := 0
	for _, region := range []string{"evil.example/x#", "eu west", "EU-WEST-1", "a.b", "us-east-1@evil.example", ""} {
		r.writeConfig("[sso-session ops]\nsso_start_url = https://x\nsso_region = " + region + "\n[profile p]\nsso_session = ops\nsso_account_id = 1\nsso_role_name = R\nregion = us-east-1\n")
		r.writeToken("ops", obj("accessToken", "tok", "expiresAt", isoIn(3_600_000)))
		p := r.m.ResolveProfile("p")
		if p == nil {
			continue
		}
		reached++
		_, err := r.m.MintFor(p)
		if err == nil || err.Error() != "aws sso get-role-credentials failed for 'p': the SSO region is not a plain region name" {
			t.Errorf("region %q: %v", region, err)
		}
	}
	if reached != 5 {
		t.Errorf("%d hostile regions reached the mint, want 5", reached)
	}
	if n := len(r.mintLines()); n != 0 {
		t.Errorf("no request may be made for a hostile region: %d", n)
	}
	if got, ok := portalURL("us-gov-west-1"); !ok || got != "https://portal.sso.us-gov-west-1.amazonaws.com/federation/credentials" {
		t.Errorf("a plain region still builds the URL: %q %v", got, ok)
	}
}

func TestThePortalOverrideIsHonouredOnlyOnALoopbackAddress(t *testing.T) {
	for _, raw := range []string{"http://127.0.0.1:8080/x", "http://localhost:1/x", "https://[::1]:9/x"} {
		if got, ok := loopbackURL(raw); !ok || got != raw {
			t.Errorf("%q should be accepted", raw)
		}
	}
	for _, raw := range []string{"https://portal.sso.us-east-1.amazonaws.com/x", "http://evil.example/", "ftp://127.0.0.1/", "http://127.0.0.1.evil.example/", "http://user@127.0.0.1/", "http://127.0.0.1/?q=1", "", "127.0.0.1:80", "http://10.0.0.1/"} {
		if _, ok := loopbackURL(raw); ok {
			t.Errorf("%q must be refused", raw)
		}
	}
	var stderr syncBuffer
	m := FromConfig(&config.Config{AwsPortalURL: "http://evil.example/"}, &stderr)
	if got, _ := m.opts.PortalURL("us-east-1"); got != "https://portal.sso.us-east-1.amazonaws.com/federation/credentials" {
		t.Errorf("a refused override leaves the real host: %q", got)
	}
	if lines := stderr.lines(); len(lines) != 1 || !strings.Contains(lines[0], "AWS_SSO_PORTAL_URL ignored") {
		t.Errorf("the refusal is logged: %v", lines)
	}
	m = FromConfig(&config.Config{AwsPortalURL: "http://127.0.0.1:9/x"}, &stderr)
	if got, ok := m.opts.PortalURL("us-east-1"); !ok || got != "http://127.0.0.1:9/x" {
		t.Errorf("a loopback override is used: %q", got)
	}
	if _, ok := m.opts.PortalURL("bad region"); ok {
		t.Error("the region is validated even with an override")
	}
}

func TestACachedCredentialSetIsCopiedAndCarriesTheRegionOnlyWhenOneIsSet(t *testing.T) {
	r := newRig(t, "", nil)
	r.writeConfig(gateConfig + "\n[profile noregion]\nsso_session = ops\nsso_account_id = 1\nsso_role_name = N\n")
	r.writeToken("ops", obj("accessToken", "tok", "expiresAt", isoIn(3_600_000)))
	first, _ := r.m.MintFor(r.m.ResolveProfile("corp-prd-rw"))
	first.Set("AWS_ACCESS_KEY_ID", "mutated")
	again, _ := r.m.MintFor(r.m.ResolveProfile("corp-prd-rw"))
	if v, _ := again.Get("AWS_ACCESS_KEY_ID"); v == "mutated" {
		t.Error("a caller that edits its copy changed the cache")
	}
	if got := strings.Join(again.Keys(), ","); got != "AWS_ACCESS_KEY_ID,AWS_SECRET_ACCESS_KEY,AWS_SESSION_TOKEN,AWS_DEFAULT_REGION" {
		t.Errorf("keys: %s", got)
	}
	bare, _ := r.m.MintFor(r.m.ResolveProfile("noregion"))
	if got := strings.Join(bare.Keys(), ","); got != "AWS_ACCESS_KEY_ID,AWS_SECRET_ACCESS_KEY,AWS_SESSION_TOKEN" {
		t.Errorf("keys without a region: %s", got)
	}
}

func TestConcurrentMintsForOneIdentityCallThePortalOnce(t *testing.T) {
	r := newRig(t, "", nil)
	r.portal.delay = 300 * time.Millisecond
	r.writeConfig(gateConfig)
	r.writeToken("ops", obj("accessToken", "tok", "expiresAt", isoIn(3_600_000)))
	p := r.m.ResolveProfile("corp-prd-ro")
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = r.m.MintFor(p) }()
	}
	wg.Wait()
	if n := len(r.mintLines()); n != 1 {
		t.Errorf("%d portal calls", n)
	}
}

func TestAMissingExpirationFallsBackToAnHourAndAStaleOneIsNotReused(t *testing.T) {
	var now float64 = 1_800_000_000_000
	r := newRig(t, "", func(o *Options) {
		o.Now = func() float64 { return now }
	})
	r.portal.setRespond(func(portalRequest) (*http.Response, error) {
		return reply(200, `{"roleCredentials":{"accessKeyId":"a","secretAccessKey":"b","sessionToken":"c"}}`), nil
	})
	r.writeConfig(gateConfig)
	r.writeToken("ops", obj("accessToken", "tok", "expiresAt", "2100-01-01T00:00:00Z"))
	p := r.m.ResolveProfile("corp-prd-ro")
	_, _ = r.m.MintFor(p)
	now += 3_600_000 - 61_000
	_, _ = r.m.MintFor(p)
	if n := len(r.mintLines()); n != 1 {
		t.Errorf("inside the hour: %d calls", n)
	}
	now += 2_000
	_, _ = r.m.MintFor(p)
	if n := len(r.mintLines()); n != 2 {
		t.Errorf("inside the 60 s margin of the hour it must re-mint: %d calls", n)
	}
}

func TestTheTokenCacheIsFoundBySessionNameStartURLOrAScan(t *testing.T) {
	r := newRig(t, "", nil)
	r.writeConfig(gateConfig)
	good := obj("accessToken", "tok", "expiresAt", isoIn(3_600_000), "sessionName", "ops", "startUrl", "https://example.awsapps.com/start")
	text, _ := jscompat.Marshal(good)
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(r.cacheDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	session := &SSOSession{Name: "ops", StartURL: strPtr("https://example.awsapps.com/start")}
	if r.m.readSsoToken("ops", session.StartURL) != nil {
		t.Fatal("an empty cache dir has no token")
	}
	write("zzz.json", "not json")
	write("aaa.json", `{"sessionName":"other","accessToken":"x","expiresAt":"y"}`)
	write("null.json", "null")
	write("mmm.json", text)
	if e := r.m.readSsoToken("ops", nil); e == nil || filepath.Base(e.path) != "mmm.json" {
		t.Errorf("scan by sessionName: %+v", e)
	}
	if e := r.m.readSsoToken("other-name", session.StartURL); e == nil || filepath.Base(e.path) != "mmm.json" {
		t.Errorf("scan by startUrl: %+v", e)
	}
	if e := r.m.readSsoToken("nobody", nil); e != nil {
		t.Errorf("no match: %+v", e)
	}
	write(tokenName("ops"), `{"accessToken":"","expiresAt":"x"}`)
	if e := r.m.readSsoToken("ops", nil); e == nil || filepath.Base(e.path) != "mmm.json" {
		t.Errorf("a hashed file with an empty token is skipped: %+v", e)
	}
	write(tokenName("ops"), `{"accessToken":"hashed","expiresAt":"x"}`)
	if e := r.m.readSsoToken("ops", nil); e == nil || filepath.Base(e.path) != tokenName("ops") {
		t.Errorf("the hashed name wins: %+v", e)
	}
}

func strPtr(s string) *string { return &s }

func TestARegionThatIsNotAPlainNameIsNeverPutInTheRefreshHost(t *testing.T) {
	stub := &stubTransport{}
	r := newRefreshRig(t)
	r.m.opts.HTTP = &http.Client{Transport: stub}
	for _, region := range []string{"evil.example/x#", "eu west", "EU-WEST-1", "", "a.b"} {
		r.writeCache("expired", obj("region", region))
		err := r.mint("p-expired")
		if err == nil || !strings.Contains(err.Error(), "expired and could not be refreshed") {
			t.Errorf("region %q: %v", region, err)
		}
	}
	if stub.count() != 0 {
		t.Errorf("no request may be made for a hostile region: %d", stub.count())
	}
	if got, ok := oidcURL("us-gov-west-1"); !ok || got != "https://oidc.us-gov-west-1.amazonaws.com/token" {
		t.Errorf("a plain region still builds the URL: %q %v", got, ok)
	}
}

func TestRefreshAnswersThatEscapeAsErrorsInTypeScript(t *testing.T) {
	r := newRefreshRig(t)
	r.stub.reset(func(seenRequest) (*http.Response, error) { return reply(200, "null"), nil })
	r.writeCache("expired", nil)
	if err := r.mint("p-expired"); err == nil || err.Error() != "Cannot read properties of null (reading 'accessToken')" {
		t.Errorf("a JSON null answer: %v", err)
	}
	r.stub.reset(func(seenRequest) (*http.Response, error) {
		return reply(200, `{"accessToken":"x","expiresIn":1e300}`), nil
	})
	r.writeCache("expired", nil)
	if err := r.mint("p-expired"); err == nil || err.Error() != "Invalid time value" {
		t.Errorf("an expiry past the date range: %v", err)
	}
	r.stub.reset(func(seenRequest) (*http.Response, error) { return reply(200, `[1]`), nil })
	r.writeCache("expired", nil)
	if err := r.mint("p-expired"); err == nil || !strings.Contains(err.Error(), "expired and could not be refreshed") {
		t.Errorf("an array answer: %v", err)
	}
	r.stub.reset(func(seenRequest) (*http.Response, error) { return reply(200, `{not json`), nil })
	if err := r.mint("p-expired"); err == nil || !strings.Contains(err.Error(), "expired and could not be refreshed") {
		t.Errorf("a malformed answer: %v", err)
	}
}

func TestTheRefreshKeepsTheKeyOrderOfTheCacheAndSurvivesAFailedWriteBack(t *testing.T) {
	r := newRefreshRig(t)
	r.stub.reset(answer(obj("accessToken", "n", "expiresIn", 3600.0, "refreshToken", "r"), 200))
	r.writeCache("expired", obj("extra", "kept"))
	_ = r.mint("p-expired")
	data, _ := os.ReadFile(r.tokenPath("expired"))
	text := string(data)
	order := []string{`"accessToken"`, `"expiresAt"`, `"refreshToken"`, `"clientId"`, `"clientSecret"`, `"region"`, `"startUrl"`, `"sessionName"`, `"extra"`}
	last := -1
	for _, key := range order {
		at := strings.Index(text, key)
		if at <= last {
			t.Fatalf("key order broken at %s: %s", key, text)
		}
		last = at
	}
	if err := os.Chmod(r.cacheDir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(r.cacheDir, 0o755)
	if os.Geteuid() == 0 {
		t.Skip("directory permissions do not bind root")
	}
	r.stub.reset(answer(obj("accessToken", "n2", "expiresIn", 3600.0, "refreshToken", "r2"), 200))
	_ = os.Chmod(r.cacheDir, 0o755)
	r.m.FlushCache()
	r.writeCache("expired", nil)
	_ = os.Chmod(r.cacheDir, 0o500)
	if err := r.mint("p-expired"); err != nil {
		t.Errorf("a failed write-back still uses the refreshed token: %v", err)
	}
	logged := strings.Join(r.logs.lines(), "\n")
	if !strings.Contains(logged, "[aws] SSO refresh write-back failed: EACCES: permission denied, open '") {
		t.Errorf("the failure is logged in Node's wording: %s", logged)
	}
}

func TestLoginTimeoutKillsTheChildAndNamesTheMinutes(t *testing.T) {
	r := newRig(t, "#!/bin/sh\nprintf 'pid %s\\n' \"$$\" > \"@CALLS@\"\nexec sleep 600\n", func(o *Options) { o.LoginTimeoutMs = 300 })
	r.writeConfig(loginConfig)
	session := r.m.ResolveSSOSession("ops")
	started := time.Now()
	res := r.m.SSOLogin(session, nil)
	if res.Refreshed || res.ExitCode != -1 || res.Message != "AWS SSO 'ops' not refreshed — timed out after 0m waiting for the code to be entered." {
		t.Errorf("%+v", res)
	}
	if time.Since(started) > 10*time.Second {
		t.Errorf("took %v", time.Since(started))
	}
	data, _ := os.ReadFile(r.calls)
	pid := strings.TrimSpace(strings.TrimPrefix(string(data), "pid "))
	if err := exec_kill0(pid); err == nil {
		t.Errorf("the login child %s is still alive", pid)
	}
}

func TestLoginReportsAnUnrunnableCLIAndAnExternalKill(t *testing.T) {
	missing := newRig(t, "", func(o *Options) { o.Bin = "/nonexistent/aws" })
	missing.writeConfig(loginConfig)
	res := missing.m.SSOLogin(missing.m.ResolveSSOSession("ops"), nil)
	if res.Refreshed || res.ExitCode != -1 || res.Message != "AWS SSO 'ops' not refreshed — could not run /nonexistent/aws: spawn /nonexistent/aws ENOENT" {
		t.Errorf("%+v", res)
	}
	killed := newRig(t, "#!/bin/sh\necho 'half a line' >&2\nkill -9 $$\n", nil)
	killed.writeConfig(loginConfig)
	res = killed.m.SSOLogin(killed.m.ResolveSSOSession("ops"), nil)
	if res.Refreshed || res.ExitCode != -1 || res.Message != "AWS SSO 'ops' not refreshed — aws sso login exited null: half a line" {
		t.Errorf("%+v", res)
	}
}

func TestLoginFailureTextNeverCarriesTheCodeOrTheUrlAndIsCutAtThreeHundredUnits(t *testing.T) {
	script := "#!/bin/sh\nprintf 'visit https://device.sso.us-east-1.amazonaws.com/?user_code=WXYZ-ABCD then WXYZ-ABCD ' >&2\nhead -c 400 /dev/zero | tr '\\0' z >&2\nexit 2\n"
	r := newRig(t, script, nil)
	r.writeConfig(loginConfig)
	res := r.m.SSOLogin(r.m.ResolveSSOSession("ops"), func(DeviceCode) error { return nil })
	if strings.Contains(res.Message, "WXYZ") || strings.Contains(res.Message, "device.sso") {
		t.Errorf("leak: %s", res.Message)
	}
	tail := strings.TrimPrefix(res.Message, "AWS SSO 'ops' not refreshed — aws sso login exited 2: ")
	if jscompat.Len(tail) != 300 || res.ExitCode != 2 {
		t.Errorf("tail of %d units, exit %d", jscompat.Len(tail), res.ExitCode)
	}
}

func TestSessionExpiryIsOnlyReportedForAFutureToken(t *testing.T) {
	r := newRig(t, "", func(o *Options) { o.Now = func() float64 { return 1_800_000_000_000 } })
	r.writeConfig(loginConfig)
	session := r.m.ResolveSSOSession("ops")
	if r.m.SessionExpiry(session) != nil {
		t.Error("no token")
	}
	r.writeToken("ops", obj("accessToken", "t", "expiresAt", "2030-01-01T00:00:00.000Z"))
	if got := r.m.SessionExpiry(session); got == nil || *got != "2030-01-01T00:00:00.000Z" {
		t.Errorf("future: %v", got)
	}
	r.writeToken("ops", obj("accessToken", "t", "expiresAt", "2001-01-01T00:00:00Z"))
	if r.m.SessionExpiry(session) != nil {
		t.Error("past")
	}
	r.writeToken("ops", obj("accessToken", "t", "expiresAt", "garbage"))
	if r.m.SessionExpiry(session) != nil {
		t.Error("unparseable")
	}
}

func TestTheLoginChildEnvironmentIsExactlyWhatTypeScriptBuilds(t *testing.T) {
	r := newRig(t, "#!/bin/sh\nenv | sort > \"@CALLS@\"\n", func(o *Options) {
		o.Getenv = func(k string) string {
			if k == "PATH" {
				return ""
			}
			return os.Getenv(k)
		}
		o.Home = func() string { return "/home/fake" }
	})
	r.writeConfig(loginConfig)
	r.m.SSOLogin(r.m.ResolveSSOSession("ops"), nil)
	data, _ := os.ReadFile(r.calls)
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		key, _, _ := strings.Cut(line, "=")
		switch key {
		case "PATH":
			if line != "PATH=/usr/local/bin:/usr/bin:/bin" {
				t.Errorf("the default path: %s", line)
			}
		case "HOME":
			if line != "HOME=/home/fake" {
				t.Errorf("home: %s", line)
			}
		case "AWS_CONFIG_FILE":
			if line != "AWS_CONFIG_FILE="+r.config {
				t.Errorf("config file: %s", line)
			}
		case "PYTHONUNBUFFERED":
			if line != "PYTHONUNBUFFERED=1" {
				t.Errorf("unbuffered: %s", line)
			}
		case "PWD", "_", "SHLVL", "OLDPWD":
		default:
			t.Errorf("unexpected variable in the child: %s", line)
		}
	}
}

func TestDescribeNamesTheIdentity(t *testing.T) {
	if got := Describe(&Profile{Name: "p", AccountID: "1", RoleName: "R"}); got != "p → 1 R" {
		t.Errorf("%q", got)
	}
}
