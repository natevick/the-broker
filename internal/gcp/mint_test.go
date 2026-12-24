package gcp

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"broker/internal/config"
)

func TestMintCallsIAMCredentialsWithTheOperatorTokenInAHeaderAndNothingInArgvOrTheURL(t *testing.T) {
	e := newEnv(t)
	token, err := e.m.Mint(profile())
	if err != nil {
		t.Fatal(err)
	}
	if token.Value != minted {
		t.Errorf("token %q", token.Value)
	}
	calls := e.calls()
	if len(calls) != 1 {
		t.Fatalf("one request: %+v", calls)
	}
	r := calls[0]
	if r.method != "POST" || r.path != "/v1/projects/-/serviceAccounts/reader@my-project-1.iam.gserviceaccount.com:generateAccessToken" {
		t.Errorf("request line: %s %s", r.method, r.path)
	}
	if r.auth != "Bearer "+operatorToken || r.ctype != "application/json" || r.query != "" {
		t.Errorf("headers and query: %+v", r)
	}
	if r.body != `{"scope":["https://www.googleapis.com/auth/cloud-platform"],"lifetime":"3600s"}` {
		t.Errorf("body: %s", r.body)
	}
	log, _ := os.ReadFile(e.dir + "/calls.log")
	if strings.TrimSpace(string(log)) != "auth print-access-token" {
		t.Errorf("gcloud ran exactly once with no secret in argv: %q", log)
	}
	mustNotContain(t, "gcloud argv", string(log), operatorToken, minted)
}

func TestMintRunsGcloudAsTheOperatorWithItsOwnConfigAndNoInheritedGcloudSettings(t *testing.T) {
	t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN_FILE", "/inherited/file")
	t.Setenv("GOOGLE_OAUTH_ACCESS_TOKEN", "inherited")
	t.Setenv("CLOUDSDK_CORE_PROJECT", "inherited")
	e := newEnv(t)
	if _, err := e.m.Mint(profile()); err != nil {
		t.Fatal(err)
	}
	files := e.envFiles()
	if len(files) != 1 {
		t.Fatalf("one gcloud run: %d", len(files))
	}
	for _, want := range []string{"CLOUDSDK_CONFIG=" + e.conf + "\n", "CLOUDSDK_CORE_DISABLE_PROMPTS=1\n", "HOME=" + e.dir + "\n"} {
		if !strings.Contains(files[0], want) {
			t.Errorf("missing %q in %s", want, files[0])
		}
	}
	mustNotContain(t, "gcloud environment", files[0], "inherited", "CLOUDSDK_AUTH_ACCESS_TOKEN_FILE", "GOOGLE_OAUTH_ACCESS_TOKEN", "CLOUDSDK_CORE_PROJECT")
}

func TestAMintedTokenIsCachedUntilTheMarginAndThenMintedAgain(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 3; i++ {
		if _, err := e.m.Mint(profile()); err != nil {
			t.Fatal(err)
		}
	}
	if len(e.calls()) != 1 || e.gcloudCalls("auth print-access-token") != 1 {
		t.Errorf("served from memory: %d requests", len(e.calls()))
	}
	e.clock.advance(3_600_000 - 61_000)
	if _, err := e.m.Mint(profile()); err != nil || len(e.calls()) != 1 {
		t.Errorf("61 s before expiry is still cached: %v %d", err, len(e.calls()))
	}
	e.clock.advance(2_000)
	if _, err := e.m.Mint(profile()); err != nil || len(e.calls()) != 2 {
		t.Errorf("inside the 60 s margin the token is minted again: %v %d", err, len(e.calls()))
	}
}

func TestACachedTokenIsNeverServedPastOneHourWhateverTheEndpointSays(t *testing.T) {
	e := newEnv(t)
	e.respond(func(w http.ResponseWriter, r *http.Request) { e.ok(w, 10*24*3600) })
	token, err := e.m.Mint(profile())
	if err != nil {
		t.Fatal(err)
	}
	if token.ExpiresAt != e.clock.now()+3_600_000 {
		t.Errorf("expiry clamped to one hour: %v", token.ExpiresAt-e.clock.now())
	}
	e.clock.advance(3_600_000 - 30_000)
	if _, err := e.m.Mint(profile()); err != nil || len(e.calls()) != 2 {
		t.Errorf("minted again inside the last minute of the hour: %v %d", err, len(e.calls()))
	}
}

func TestConcurrentMintsShareOneOperatorTokenAndOneIAMCall(t *testing.T) {
	e := newEnv(t)
	e.setMode("print-mode", "slow")
	var wg sync.WaitGroup
	var failures atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if token, err := e.m.Mint(profile()); err != nil || token.Value != minted {
				failures.Add(1)
			}
		}()
	}
	wg.Wait()
	if failures.Load() != 0 || len(e.calls()) != 1 || e.gcloudCalls("auth print-access-token") != 1 {
		t.Errorf("single-flight: %d failures, %d requests, %d gcloud runs", failures.Load(), len(e.calls()), e.gcloudCalls("auth print-access-token"))
	}
}

func TestFlushingTheCacheMakesTheNextMintGoBackToIAM(t *testing.T) {
	e := newEnv(t)
	if _, err := e.m.Mint(profile()); err != nil {
		t.Fatal(err)
	}
	if n := e.m.FlushCache(); n != 1 {
		t.Errorf("one set dropped: %d", n)
	}
	if n := e.m.FlushCache(); n != 0 {
		t.Errorf("nothing left: %d", n)
	}
	if _, err := e.m.Mint(profile()); err != nil || len(e.calls()) != 2 {
		t.Errorf("minted again: %v %d", err, len(e.calls()))
	}
}

func TestALockdownDuringAMintStopsTheTokenBeingCachedOrReturned(t *testing.T) {
	e := newEnv(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	e.respond(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		e.ok(w, 3600)
	})
	result := make(chan error, 1)
	go func() {
		_, err := e.m.Mint(profile())
		result <- err
	}()
	<-entered
	e.m.FlushCache()
	close(release)
	err := <-result
	if err == nil || !strings.Contains(err.Error(), "lockdown") {
		t.Fatalf("the mint that straddled the lockdown fails: %v", err)
	}
	mustNotContain(t, "the error", err.Error(), minted, operatorToken)
	e.respond(nil)
	if _, err := e.m.Mint(profile()); err != nil || len(e.calls()) != 2 {
		t.Errorf("nothing was cached by the straddling mint: %v %d", err, len(e.calls()))
	}
}

func TestMintFollowsNoRedirectAndNeverSendsTheOperatorTokenElsewhere(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		_, _ = io.WriteString(w, `{"accessToken":"`+minted+`","expireTime":"2099-01-01T00:00:00Z"}`)
	}))
	defer other.Close()
	e := newEnv(t)
	e.respond(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	})
	_, err := e.m.Mint(profile())
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("a redirect is an error that names the status: %v", err)
	}
	if elsewhere.Load() != 0 {
		t.Error("the redirect target was contacted")
	}
}

func TestEveryFailureNamesTheProfileAndServiceAccountAndLeaksNoToken(t *testing.T) {
	long := strings.Repeat("x", 2*1024*1024)
	cases := []struct {
		name    string
		prepare func(e *env)
		want    string
	}{
		{"403 with the token echoed back", func(e *env) {
			e.respond(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(403)
				_, _ = io.WriteString(w, `{"error":{"code":403,"message":"The caller `+operatorToken+` lacks iam.serviceAccounts.getAccessToken on ya29.abcdefghijklmnopqrstuvwxyz0123","status":"PERMISSION_DENIED"}}`)
			})
		}, "IAM Credentials answered HTTP 403: The caller [redacted] lacks"},
		{"403 as Google words it", func(e *env) {
			e.respond(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(403)
				_, _ = io.WriteString(w, `{"error":{"code":403,"message":"Permission 'iam.serviceAccounts.getAccessToken' denied on resource (or it may not exist). Remediate access with this Troubleshooter URL or share it with your administrator - `+strings.Repeat("https://example.invalid/abc ", 20)+`","status":"PERMISSION_DENIED"}}`)
			})
		}, "needs the Service Account Token Creator role on this service account"},
		{"500 with a plain body", func(e *env) {
			e.respond(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(500)
				_, _ = io.WriteString(w, "Internal error for "+operatorToken)
			})
		}, "IAM Credentials answered HTTP 500"},
		{"401 with a top level message", func(e *env) {
			e.respond(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(401)
				_, _ = io.WriteString(w, `{"message":"bad `+operatorToken+`"}`)
			})
		}, "HTTP 401: bad [redacted]"},
		{"200 that is not JSON", func(e *env) {
			e.respond(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, "<html>"+operatorToken+"</html>")
			})
		}, "returned non-JSON"},
		{"200 with null", func(e *env) {
			e.respond(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "null") })
		}, "response incomplete"},
		{"200 with an array", func(e *env) {
			e.respond(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "[1]") })
		}, "response incomplete"},
		{"200 without an expireTime", func(e *env) {
			e.respond(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `{"accessToken":"`+minted+`"}`) })
		}, "response incomplete"},
		{"a token with a space in it", func(e *env) {
			e.respond(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"accessToken":"ya29.has space","expireTime":"2099-01-01T00:00:00Z"}`)
			})
		}, "response incomplete"},
		{"a token with a newline in it", func(e *env) {
			e.respond(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"accessToken":"ya29.line\nbreak","expireTime":"2099-01-01T00:00:00Z"}`)
			})
		}, "response incomplete"},
		{"a token that is a number", func(e *env) {
			e.respond(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"accessToken":12345,"expireTime":"2099-01-01T00:00:00Z"}`)
			})
		}, "response incomplete"},
		{"an expireTime that is not a date", func(e *env) {
			e.respond(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"accessToken":"`+minted+`","expireTime":"tomorrow"}`)
			})
		}, "not a date"},
		{"a token already expired", func(e *env) {
			e.respond(func(w http.ResponseWriter, r *http.Request) { e.ok(w, -5) })
		}, "about to expire"},
		{"a token inside the margin", func(e *env) {
			e.respond(func(w http.ResponseWriter, r *http.Request) { e.ok(w, 30) })
		}, "about to expire"},
		{"a body over 1 MiB", func(e *env) {
			e.respond(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `{"accessToken":"`+long+`"}`) })
		}, "larger than 1 MiB"},
		{"a connection that hangs", func(e *env) {
			e.m.opts.TimeoutMs = 300
			e.respond(func(w http.ResponseWriter, r *http.Request) { time.Sleep(2 * time.Second) })
		}, "timed out"},
		{"gcloud exits 1 with the token in its stderr", func(e *env) { e.setMode("print-mode", "fail") }, "Log in with: broker-run --gcp-login"},
		{"gcloud prints words", func(e *env) { e.setMode("print-mode", "garbage") }, "did not print an access token"},
		{"gcloud prints 9000 characters", func(e *env) { e.setMode("print-mode", "huge") }, "did not print an access token"},
		{"gcloud prints nothing", func(e *env) { e.setMode("print-mode", "empty") }, "did not print an access token"},
		{"gcloud hangs", func(e *env) {
			e.m.opts.TimeoutMs = 300
			e.setMode("print-mode", "hang")
		}, "Log in with"},
		{"gcloud is not installed", func(e *env) { e.m.opts.Bin = "gcloud-that-is-not-installed" }, "could not run gcloud-that-is-not-installed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			c.prepare(e)
			started := time.Now()
			_, err := e.m.Mint(profile())
			if err == nil {
				t.Fatal("a failure was expected")
			}
			if time.Since(started) > 10*time.Second {
				t.Errorf("took %s", time.Since(started))
			}
			text := err.Error()
			if !strings.Contains(text, c.want) {
				t.Errorf("want %q in %q", c.want, text)
			}
			if !strings.HasPrefix(text, "GCP token mint failed for 'prod-ro' (reader@my-project-1.iam.gserviceaccount.com): ") {
				t.Errorf("the error names the profile and service account: %q", text)
			}
			mustNotContain(t, "the error", text, operatorToken, minted, "ya29.abcdefghijklmnopqrstuvwxyz0123", "AQoDYXdzEJr1234567890abcdefghijklmnop")
			if len(strings.SplitN(text, "): ", 2)[1]) > maxFailureText+40 {
				t.Errorf("the detail is bounded: %d", len(text))
			}
			mustNotContain(t, "the daemon log", e.stderr.String(), operatorToken, minted)
			if len(e.m.cache) != 0 {
				t.Error("a failure is never cached")
			}
		})
	}
}

func TestAHostileServiceAccountNeverReachesTheNetwork(t *testing.T) {
	for _, sa := range []string{"", "a/../b@x.iam.gserviceaccount.com", "x@evil.example", "reader@my-project-1.iam.gserviceaccount.com/../../x", "reader@my-project-1.iam.gserviceaccount.com:setIamPolicy", "reader@my-project-1.iam.gserviceaccount.com\n", "%2e%2e@my-project-1.iam.gserviceaccount.com", "reader@my-project-1.iam.gserviceaccount.com?scope=x"} {
		e := newEnv(t)
		p := profile()
		p.ServiceAccount = sa
		if _, err := e.m.Mint(p); err == nil {
			t.Errorf("%q must be refused", sa)
		}
		if len(e.calls()) != 0 {
			t.Errorf("%q reached IAM", sa)
		}
	}
}

func TestADifferentServiceAccountIsAMissNotAnotherProfilesToken(t *testing.T) {
	e := newEnv(t)
	if _, err := e.m.Mint(profile()); err != nil {
		t.Fatal(err)
	}
	other := profile()
	other.Name = "prod-rw"
	other.ServiceAccount = "writer@my-project-1.iam.gserviceaccount.com"
	if _, err := e.m.Mint(other); err != nil || len(e.calls()) != 2 {
		t.Errorf("a different service account mints its own token: %v %d", err, len(e.calls()))
	}
	if !strings.Contains(e.calls()[1].path, "writer@") {
		t.Errorf("second request path %s", e.calls()[1].path)
	}
}

func TestTheIAMEndpointOverrideIsHonouredOnlyOnLoopback(t *testing.T) {
	var stderr lockedBuffer
	m := FromConfig(&config.Config{GcpIAMURL: "https://evil.example/", GcpBin: "gcloud"}, &stderr)
	if m.opts.IAMURL != defaultIAMBase {
		t.Errorf("a remote override falls back to the default: %s", m.opts.IAMURL)
	}
	if !strings.Contains(stderr.String(), "GCP_IAM_CREDENTIALS_URL ignored") {
		t.Errorf("the refusal is logged: %q", stderr.String())
	}
	for _, rejected := range []string{"http://metadata.google.internal/", "http://127.0.0.1.evil.example/", "http://user@127.0.0.1/", "ftp://127.0.0.1/", "http://127.0.0.1/?x=1"} {
		if got := FromConfig(&config.Config{GcpIAMURL: rejected}, io.Discard).opts.IAMURL; got != defaultIAMBase {
			t.Errorf("%s accepted as %s", rejected, got)
		}
	}
	local := FromConfig(&config.Config{GcpIAMURL: "http://127.0.0.1:9999/"}, &stderr)
	if local.opts.IAMURL != "http://127.0.0.1:9999" {
		t.Errorf("loopback accepted without the trailing slash: %s", local.opts.IAMURL)
	}
}
