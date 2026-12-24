package aws

import (
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"broker/internal/jscompat"
)

var refreshSessions = []string{"fresh", "expired", "norotate", "flight", "denied", "nofields", "malformed", "thrown", "none", "soon"}

func refreshConfig() string {
	var b strings.Builder
	for _, s := range refreshSessions {
		b.WriteString("[sso-session " + s + "]\nsso_start_url = https://" + s + ".awsapps.com/start\nsso_region = eu-west-1\n\n")
		b.WriteString("[profile p-" + s + "]\nsso_session = " + s + "\nsso_account_id = 111111111111\nsso_role_name = Role\nregion = eu-west-1\n\n")
	}
	b.WriteString("[profile p-flight-2]\nsso_session = flight\nsso_account_id = 222222222222\nsso_role_name = Role\nregion = eu-west-1\n")
	return b.String()
}

type refreshRig struct {
	*rig
	stub *stubTransport
}

func newRefreshRig(t *testing.T) *refreshRig {
	t.Helper()
	stub := &stubTransport{}
	r := newRig(t, "", func(o *Options) { o.HTTP = &http.Client{Transport: stub} })
	r.writeConfig(refreshConfig())
	return &refreshRig{rig: r, stub: stub}
}

func (r *refreshRig) writeCache(session string, over *jscompat.Object, drop ...string) {
	r.t.Helper()
	base := obj(
		"accessToken", "old-token-"+session,
		"expiresAt", isoIn(-60_000),
		"refreshToken", "old-refresh-"+session,
		"clientId", "cid-"+session,
		"clientSecret", "csec-"+session,
		"region", "eu-west-1",
		"startUrl", "https://"+session+".awsapps.com/start",
		"sessionName", session,
	)
	if over != nil {
		for _, key := range over.Keys() {
			v, _ := over.Get(key)
			base.Set(key, v)
		}
	}
	for _, key := range drop {
		base.Delete(key)
	}
	r.writeToken(session, base)
}

func (r *refreshRig) readCache(session string) *jscompat.Object {
	r.t.Helper()
	cache, ok := parseTokenFile(r.tokenPath(session))
	if !ok {
		r.t.Fatalf("cache for %s unreadable", session)
	}
	return cache
}

func (r *refreshRig) mint(name string) error {
	r.t.Helper()
	p := r.m.ResolveProfile(name)
	if p == nil {
		r.t.Fatalf("profile %s does not resolve", name)
	}
	_, err := r.m.MintFor(p)
	return err
}

func (r *refreshRig) lastCall() string {
	calls := r.mintLines()
	if len(calls) == 0 {
		return ""
	}
	return calls[len(calls)-1]
}

func answer(body any, status int) func(seenRequest) (*http.Response, error) {
	text := jscompat.JSONStringify(body)
	return func(seenRequest) (*http.Response, error) { return reply(status, text), nil }
}

func TestRefresh(t *testing.T) {
	r := newRefreshRig(t)
	c := &checks{t: t}

	r.writeCache("fresh", obj("expiresAt", isoIn(3_600_000)))
	_ = r.mint("p-fresh")
	c.ok("RF1: a token with hours left is used as it is and nothing is refreshed", r.stub.count() == 0, r.stub.count())
	c.ok("RF1b: the cached access token is what goes to the portal", strings.Contains(r.lastCall(), "token=old-token-fresh"), r.lastCall())

	r.stub.reset(answer(obj("accessToken", "new-token-soon", "expiresIn", 3600.0, "refreshToken", "new-refresh-soon"), 200))
	r.writeCache("soon", obj("expiresAt", isoIn(10_000)))
	_ = r.mint("p-soon")
	c.ok("RF2: a token inside the expiry buffer is refreshed before it is used", r.stub.count() == 1 && strings.Contains(r.lastCall(), "token=new-token-soon"), r.lastCall())

	r.stub.reset(answer(obj("accessToken", "new-token-expired", "expiresIn", 7200.0, "refreshToken", "new-refresh-expired"), 200))
	r.writeCache("expired", nil)
	_ = r.mint("p-expired")
	first := seenRequest{}
	if r.stub.count() > 0 {
		first = r.stub.seen[0]
	}
	c.ok("RF3: an expired token is refreshed with one POST to the session region's OIDC token endpoint", r.stub.count() == 1 && first.url == "https://oidc.eu-west-1.amazonaws.com/token" && first.method == "POST" && first.contentType == "application/json", first)
	c.ok("RF3b: the POST carries the refresh_token grant, client id and secret and the refresh token", first.body == `{"grantType":"refresh_token","clientId":"cid-expired","clientSecret":"csec-expired","refreshToken":"old-refresh-expired"}`, first.body)
	c.ok("RF3c: the refreshed access token is the one the portal is given", strings.Contains(r.lastCall(), "token=new-token-expired") && !strings.Contains(r.lastCall(), "old-token-expired"), r.lastCall())

	rotated := r.readCache("expired")
	c.ok("RF4: the rotated refresh token and new access token are written back to the cache file", field(rotated, "refreshToken") == "new-refresh-expired" && field(rotated, "accessToken") == "new-token-expired", rotated)
	left := jscompat.ParseDate(stringOf(field(rotated, "expiresAt"))) - float64(nowMs())
	c.ok("RF4b: the written expiry is now plus expiresIn", left > 7_000_000 && left <= 7_200_000, left)
	c.ok("RF4c: the other cache fields are kept", field(rotated, "clientId") == "cid-expired" && field(rotated, "clientSecret") == "csec-expired" && field(rotated, "region") == "eu-west-1" && field(rotated, "sessionName") == "expired" && field(rotated, "startUrl") == "https://expired.awsapps.com/start")
	info, statErr := os.Stat(r.tokenPath("expired"))
	entries, _ := os.ReadDir(r.cacheDir)
	noTemp := true
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp.") {
			noTemp = false
		}
	}
	c.ok("RF4d: the cache file stays mode 0600 and no temp file is left", statErr == nil && info.Mode().Perm() == 0o600 && noTemp, statErr, entries)

	r.stub.reset(answer(obj("accessToken", "new-token-norotate", "expiresIn", 3600.0), 200))
	r.writeCache("norotate", nil)
	_ = r.mint("p-norotate")
	c.ok("RF5: when AWS returns no new refresh token the old one is kept", field(r.readCache("norotate"), "refreshToken") == "old-refresh-norotate" && field(r.readCache("norotate"), "accessToken") == "new-token-norotate")

	gate := make(chan struct{})
	entered := make(chan struct{}, 1)
	r.stub.reset(func(seenRequest) (*http.Response, error) {
		<-gate
		return reply(200, jscompat.JSONStringify(obj("accessToken", "new-token-flight", "expiresIn", 3600.0, "refreshToken", "new-refresh-flight"))), nil
	})
	r.stub.entered = entered
	r.writeCache("flight", nil)
	done := make(chan error, 2)
	go func() { done <- r.mint("p-flight") }()
	<-entered
	go func() { done <- r.mint("p-flight-2") }()
	waitForWaiter(r.m, r.tokenPath("flight"))
	close(gate)
	<-done
	<-done
	calls := r.mintLines()
	c.ok("RF6: two mints that need the same session's token share one refresh", r.stub.count() == 1, r.stub.count())
	c.ok("RF6b: both mints used the refreshed token", len(calls) >= 2 && strings.Contains(calls[len(calls)-1], "token=new-token-flight") && strings.Contains(calls[len(calls)-2], "token=new-token-flight"), calls)

	callsBefore := len(r.mintLines())
	cases := []struct {
		session string
		how     string
		respond func(seenRequest) (*http.Response, error)
	}{
		{"denied", "a refresh the server refuses (HTTP 400)", answer(obj("error", "invalid_grant"), 400)},
		{"malformed", "a refresh answer with no expiresIn", answer(obj("accessToken", "x"), 200)},
		{"thrown", "a refresh that cannot reach the server", func(seenRequest) (*http.Response, error) { return nil, errors.New("network down") }},
	}
	for _, tc := range cases {
		r.stub.reset(tc.respond)
		r.writeCache(tc.session, nil)
		before, _ := os.ReadFile(r.tokenPath(tc.session))
		err := r.mint("p-" + tc.session)
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		c.ok("RF7: "+tc.how+" fails closed, naming the way back", err != nil && strings.Contains(msg, "SSO session '"+tc.session+"' expired and could not be refreshed") && strings.Contains(msg, "broker-run --aws-login "+tc.session), msg)
		after, _ := os.ReadFile(r.tokenPath(tc.session))
		c.ok("RF7b: "+tc.how+" leaves the cache file untouched", string(before) == string(after))
	}
	c.ok("RF7c: no refresh failure reached the portal", len(r.mintLines()) == callsBefore, callsBefore, len(r.mintLines()))

	r.stub.reset(nil)
	r.writeCache("nofields", nil, "refreshToken")
	noRefresh := r.mint("p-nofields")
	c.ok("RF8: an expired token with no refresh token fails without calling the server", noRefresh != nil && strings.Contains(noRefresh.Error(), "expired and could not be refreshed") && r.stub.count() == 0, noRefresh, r.stub.count())

	none := r.mint("p-none")
	c.ok("RF9: no cached token at all names the session and the login command", none != nil && strings.Contains(none.Error(), "No cached SSO token for sso-session 'none'") && strings.Contains(none.Error(), "broker-run --aws-login none"), none)

	logs := r.logs.lines()
	leaked := false
	for _, line := range logs {
		if strings.Contains(line, "old-refresh") || strings.Contains(line, "csec-") {
			leaked = true
		}
	}
	c.ok("RF10: a refresh failure is logged without the token or secret", len(logs) > 0 && !leaked, logs)

	c.done(23)
}

func waitForWaiter(m *Manager, file string) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		joined := m.refresh[file] != nil && m.refresh[file].waiters > 0
		m.mu.Unlock()
		if joined {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
}
