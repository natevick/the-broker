package main

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

var styleNonceDirective = regexp.MustCompile(`; style-src-elem 'self' 'nonce-[A-Za-z0-9_-]{43}'$`)

func assertSecurityHeaders(t *testing.T, label string, h http.Header) {
	t.Helper()
	want := map[string]string{
		"Content-Security-Policy":   "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self' wss://" + testFQDN + "; frame-ancestors 'none'; base-uri 'none'; form-action 'self'",
		"X-Content-Type-Options":    "nosniff",
		"Referrer-Policy":           "no-referrer",
		"Strict-Transport-Security": "max-age=31536000",
	}
	for k, v := range want {
		got := h.Get(k)
		if k == "Content-Security-Policy" {
			got = styleNonceDirective.ReplaceAllString(got, "")
		}
		if got != v {
			t.Fatalf("%s: %s = %q, want %q", label, k, got, v)
		}
	}
	if strings.Contains(h.Get("Content-Security-Policy"), "unsafe") || strings.Count(h.Get("Content-Security-Policy"), "nonce-") > 1 {
		t.Fatalf("%s: CSP allows unsafe sources", label)
	}
}

func TestSecurityHeadersOnEveryRoute(t *testing.T) {
	fx := newFixture(t)
	cookie := fx.phoneCookie()
	routes := []struct {
		name string
		rec  *httptest.ResponseRecorder
	}{
		{"index", fx.get("/")},
		{"enroll page", fx.get("/enroll")},
		{"script", fx.get("/app.js")},
		{"stylesheet", fx.get("/style.css")},
		{"manifest", fx.get("/manifest.webmanifest")},
		{"service worker", fx.get("/sw.js")},
		{"icon", fx.get("/icon-192.png")},
		{"missing file", fx.get("/nope.txt")},
		{"auth status", fx.get("/api/auth/status")},
		{"locked state", fx.get("/api/state")},
		{"unlocked state", fx.get("/api/state", cookie)},
		{"approve", fx.post("/api/approve", map[string]any{"id": 9}, cookie)},
		{"login begin", fx.post("/api/auth/login/begin", map[string]any{})},
		{"forged post", fx.post("/api/approve", map[string]any{"id": 9}, cookie, withoutHeader("X-Broker-Web"))},
		{"wrong method", fx.serve("DELETE", "/api/approve", nil)},
		{"get on post route", fx.get("/api/approve")},
		{"gate rejection host box", fx.get("/", withNode(hostAddr))},
		{"gate rejection unknown node", fx.get("/api/state", withNode("100.64.9.9:1"))},
	}
	for _, r := range routes {
		assertSecurityHeaders(t, r.name, r.rec.Header())
	}
}

func TestEventStreamCarriesSecurityHeaders(t *testing.T) {
	fx := newFixture(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = phoneAddr
		fx.handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/api/events", nil)
	req.Header.Set("Cookie", sessionCookie+"="+fx.session("nPHONE"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("status %d type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	assertSecurityHeaders(t, "events", resp.Header)
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("events cache-control %q", resp.Header.Get("Cache-Control"))
	}
}

func TestApiResponsesAreNeverCached(t *testing.T) {
	fx := newFixture(t)
	if got := fx.get("/api/state", fx.phoneCookie()).Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("cache-control %q", got)
	}
}

func TestStaticAssetsAreServedWithSafeTypes(t *testing.T) {
	fx := newFixture(t)
	for path, want := range map[string]string{
		"/app.js":               "text/javascript",
		"/style.css":            "text/css",
		"/manifest.webmanifest": "application/manifest+json",
		"/icon.svg":             "image/svg+xml",
		"/icon-512.png":         "image/png",
		"/":                     "text/html",
		"/enroll":               "text/html",
	} {
		rec := fx.get(path)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), want) {
			t.Fatalf("%s: %d %q", path, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
}

func TestOnlyTheIndexPageCarriesAStyleNonceAndItMatchesThePageAndChangesPerLoad(t *testing.T) {
	fx := newFixture(t)
	nonceOf := func(rec *httptest.ResponseRecorder) string {
		m := regexp.MustCompile(`style-src-elem 'self' 'nonce-([A-Za-z0-9_-]{43})'`).FindStringSubmatch(rec.Header().Get("Content-Security-Policy"))
		if m == nil {
			return ""
		}
		return m[1]
	}
	first, second := fx.get("/"), fx.get("/")
	n1, n2 := nonceOf(first), nonceOf(second)
	if n1 == "" || n2 == "" || n1 == n2 {
		t.Fatalf("nonces %q %q", n1, n2)
	}
	if !strings.Contains(first.Body.String(), `<meta name="style-nonce" content="`+n1+`">`) || strings.Contains(first.Body.String(), styleNoncePlaceholder) {
		t.Fatal("the page does not carry the nonce from its own header")
	}
	if ct := first.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("content type %q", ct)
	}
	for _, path := range []string{"/enroll", "/app.js", "/style.css", "/api/auth/status"} {
		if nonceOf(fx.get(path)) != "" {
			t.Fatalf("%s carries a style nonce", path)
		}
	}
}
