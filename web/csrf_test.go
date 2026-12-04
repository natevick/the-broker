package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var postRoutes = []string{
	"/api/auth/login/begin", "/api/auth/login/finish", "/api/enroll/begin", "/api/enroll/finish",
	"/api/lock", "/api/ping", "/api/approve", "/api/deny", "/api/always", "/api/deny-batch", "/api/queue/approve", "/api/queue/deny", "/api/queue/deny-batch", "/api/grant/preview", "/api/grant/create", "/api/grant/new", "/api/grant/new/preview",
	"/api/grant/edit", "/api/grant/extend", "/api/grant/revoke", "/api/mode",
}

func TestPostWithoutTheCustomHeaderIsForbidden(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(map[string]any{"requestId": 1, "action": "ls", "argv": []string{"ls"}, "grantable": true})
	cookie := fx.phoneCookie()
	for _, path := range postRoutes {
		if rec := fx.post(path, map[string]any{"id": 1}, cookie, withoutHeader("X-Broker-Web")); rec.Code != http.StatusForbidden {
			t.Fatalf("%s without header: %d", path, rec.Code)
		}
		if rec := fx.post(path, map[string]any{"id": 1}, cookie, withHeader("X-Broker-Web", "0")); rec.Code != http.StatusForbidden {
			t.Fatalf("%s with wrong header value: %d", path, rec.Code)
		}
	}
	fx.barrier()
	if len(fx.fb.decisions()) != 0 {
		t.Fatal("a forged request reached the broker")
	}
}

func TestPostWithWrongOrMissingOriginIsForbidden(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(map[string]any{"requestId": 1, "action": "ls", "argv": []string{"ls"}})
	cookie := fx.phoneCookie()
	for _, origin := range []string{"https://evil.example", "http://" + testFQDN, "https://" + testFQDN + ":8443", "https://" + testFQDN + ".evil.example", "null", ""} {
		for _, path := range postRoutes {
			var rec = fx.post(path, map[string]any{"id": 1}, cookie, withHeader("Origin", origin))
			if origin == "" {
				rec = fx.post(path, map[string]any{"id": 1}, cookie, withoutHeader("Origin"))
			}
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s with origin %q: %d", path, origin, rec.Code)
			}
		}
	}
	fx.barrier()
	if len(fx.fb.decisions()) != 0 {
		t.Fatal("a forged request reached the broker")
	}
}

func TestPostThatIsNotSameOriginFetchIsForbidden(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(map[string]any{"requestId": 1, "action": "ls", "argv": []string{"ls"}})
	cookie := fx.phoneCookie()
	for _, site := range []string{"cross-site", "same-site", "none", ""} {
		for _, path := range postRoutes {
			opt := withHeader("Sec-Fetch-Site", site)
			if site == "" {
				opt = withoutHeader("Sec-Fetch-Site")
			}
			if rec := fx.post(path, map[string]any{"id": 1}, cookie, opt); rec.Code != http.StatusForbidden {
				t.Fatalf("%s with Sec-Fetch-Site %q: %d", path, site, rec.Code)
			}
		}
	}
	fx.barrier()
	if len(fx.fb.decisions()) != 0 {
		t.Fatal("a cross-site request reached the broker")
	}
}

func TestSameOriginPostWithAllThreeChecksIsServed(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(map[string]any{"requestId": 1, "action": "ls", "argv": []string{"ls"}})
	if rec := fx.post("/api/approve", map[string]any{"id": 1, "fingerprint": fx.fp(1)}, fx.phoneCookie()); rec.Code != http.StatusOK {
		t.Fatalf("legitimate approve: %d %s", rec.Code, rec.Body)
	}
}

func TestGetCannotChangeState(t *testing.T) {
	fx := newFixture(t)
	fx.addPending(map[string]any{"requestId": 1, "action": "ls", "argv": []string{"ls"}, "grantable": true})
	cookie := fx.phoneCookie()
	fx.barrier()
	before := len(fx.fb.rawLines())
	for _, path := range postRoutes {
		rec := fx.get(path+"?id=1&mode=lockdown&decision=approve", cookie, withHeader("Sec-Fetch-Site", "same-origin"))
		if rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s: %d", path, rec.Code)
		}
	}
	for _, method := range []string{"PUT", "DELETE", "PATCH"} {
		if rec := fx.serve(method, "/api/approve", []byte(`{"id":1}`), cookie, withHeader("X-Broker-Web", "1"), withHeader("Origin", testOrigin), withHeader("Sec-Fetch-Site", "same-origin")); rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s: %d", method, rec.Code)
		}
	}
	fx.barrier()
	if len(fx.fb.rawLines()) != before+1 || len(fx.fb.decisions()) != 0 {
		t.Fatal("a GET or other verb wrote to the broker")
	}
	if _, ok := fx.broker.Pending(1); !ok {
		t.Fatal("pending request changed")
	}
}

func TestCrossSiteApiReadIsForbidden(t *testing.T) {
	fx := newFixture(t)
	cookie := fx.phoneCookie()
	for _, site := range []string{"cross-site", "same-site"} {
		if rec := fx.get("/api/state", cookie, withHeader("Sec-Fetch-Site", site)); rec.Code != http.StatusForbidden {
			t.Fatalf("api read with Sec-Fetch-Site %q: %d", site, rec.Code)
		}
	}
	if rec := fx.get("/api/state", cookie, withHeader("Sec-Fetch-Site", "same-origin")); rec.Code != http.StatusOK {
		t.Fatalf("same-origin read: %d", rec.Code)
	}
}

func TestOversizedBodiesAndUnknownFieldsAreRefused(t *testing.T) {
	fx := newFixture(t)
	cookie := fx.phoneCookie()
	if rec := fx.post("/api/approve", map[string]any{"id": 1, "decision": "deny"}, cookie); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}
	var into struct {
		Note string `json:"note"`
	}
	oversized := `{"note":"` + strings.Repeat("a", maxBodyBytes) + `"}`
	req := httptest.NewRequest("POST", "/x", strings.NewReader(oversized))
	if readJSON(httptest.NewRecorder(), req, &into) {
		t.Fatal("a body over the limit was decoded")
	}
	small := httptest.NewRequest("POST", "/x", strings.NewReader(`{"note":"ok"}`))
	if !readJSON(httptest.NewRecorder(), small, &into) || into.Note != "ok" {
		t.Fatal("a small body was refused")
	}
}
