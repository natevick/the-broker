package daemon

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"broker/internal/config"
	"broker/internal/jscompat"
)

func newServerWithPolicy(t *testing.T, policyText string) *Server {
	t.Helper()
	policyPath := filepath.Join(t.TempDir(), "policy.yaml")
	if err := os.WriteFile(policyPath, []byte(policyText), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"BROKER_SITE_CONFIG": "/nonexistent/site.json", "POLICY_PATH": policyPath}
	dir := t.TempDir()
	cfg, err := config.Load(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(cfg)
	s.attach(io.Discard, io.Discard)
	return s
}

func newServer(t *testing.T) *Server {
	t.Helper()
	return newServerWithPolicy(t, "default: ask\nrules:\n  - match: \"echo *\"\n    action: allow\n")
}

func TestStatusReportsAPolicyThatFailsLint(t *testing.T) {
	_, body, _ := do(t, newServerWithPolicy(t, "default: maybe\nrules: []\n"), "GET", "/status", "")
	want := "\"policyLint\":{\"ok\":false,\"errors\":[\"[policy] INVALID: `default` must be `ask` or `deny` (got \\\"maybe\\\").\"]}"
	if !strings.Contains(body, want) {
		t.Errorf("got %s", body)
	}
}

func do(t *testing.T, s *Server, method, url, body string) (int, string, string) {
	t.Helper()
	req := httptest.NewRequest(method, "http://localhost/", strings.NewReader(body))
	req.RequestURI = url
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String(), rec.Header().Get("Content-Type")
}

func TestStatusShapeAndStartupValues(t *testing.T) {
	code, body, ctype := do(t, newServer(t), "GET", "/status", "")
	want := `{"mode":"normal","expiresAt":null,"requestCount":0,"op":{"profiles":[],"warnings":[],"secretHold":{"ttlMs":600000,"held":0,"hits":0,"misses":0,"fallbacks":0,"readsLast10m":{}}},"policyLint":{"ok":true,"errors":[]},"idMismatches":0}`
	if code != 200 || body != want || ctype != "application/json" {
		t.Errorf("got %d %q %q", code, body, ctype)
	}
}

func TestRoutesMatchOnExactMethodAndRawURL(t *testing.T) {
	s := newServer(t)
	for _, c := range [][2]string{
		{"POST", "/status"}, {"GET", "/status?x=1"}, {"GET", "/status/"}, {"GET", "/st%61tus"}, {"GET", "/exec"}, {"PUT", "/exec"},
		{"POST", "/policy"}, {"GET", "/notify"}, {"POST", "/aws/profiles"}, {"GET", "/nope"}, {"GET", "/"}, {"GET", "/grantsx"},
		{"PUT", "/ask"}, {"POST", "/ask/abcd"}, {"GET", "/ask/a/b"},
	} {
		code, body, _ := do(t, s, c[0], c[1], "")
		if code != 404 || body != `{"error":"Not found"}` {
			t.Errorf("%s %s = %d %q", c[0], c[1], code, body)
		}
	}
}

func TestGrantsAcceptsGetOnlyAndRefusesEverythingElse(t *testing.T) {
	s := newServer(t)
	for _, c := range [][2]string{{"POST", "/grants"}, {"PUT", "/grants/x"}, {"DELETE", "/grants?a=1"}, {"PATCH", "/grants/"}, {"GET", "/grants/x"}, {"GET", "/grants?x"}} {
		code, body, _ := do(t, s, c[0], c[1], "")
		if code != 403 || !strings.HasPrefix(body, `{"error":"Grants can only be created`) {
			t.Errorf("%s %s = %d %q", c[0], c[1], code, body)
		}
	}
}

func TestEveryRouteIsServedByItsHandler(t *testing.T) {
	s := newServer(t)
	for _, c := range []struct {
		method, url, body string
		status            int
		prefix            string
	}{
		{"POST", "/exec", "{}", 400, `{"error":"Missing 'command'","requestId":`},
		{"POST", "/notify", `{"text":"x"}`, 200, `{"stored":true,"delivered":false,"id":"`},
		{"POST", "/notify", `{}`, 400, `{"error":"notify requires { text: string }"}`},
		{"GET", "/policy", "", 200, `{"path":`},
		{"GET", "/grants", "", 200, `{"grants":[]}`},
		{"GET", "/aws/profiles", "", 200, `{"profiles":`},
		{"GET", "/ask/ABCD", "", 404, `{"error":"ask not found"}`},
		{"GET", "/ask/", "", 400, `{"error":"id must be a 4-character ask id"}`},
		{"POST", "/ask", "{}", 403, `{"error":"could not identify the caller"}`},
	} {
		code, body, _ := do(t, s, c.method, c.url, c.body)
		if code != c.status || !strings.HasPrefix(body, c.prefix) {
			t.Errorf("%s %s = %d %q", c.method, c.url, code, body)
		}
	}
}

func TestMalformedBodyOnExecAndNotifyIs500WithAnErrorString(t *testing.T) {
	s := newServer(t)
	for _, url := range []string{"/exec", "/notify"} {
		for _, body := range []string{"{", "", "undefined", "{'a':1}", "\ufeff{}", strings.Repeat("[", 600) + strings.Repeat("]", 600)} {
			code, out, _ := do(t, s, "POST", url, body)
			if code != 500 || !strings.HasPrefix(out, `{"error":"`) {
				t.Errorf("POST %s %.20q = %d %q", url, body, code, out)
			}
		}
	}
}

func TestALargeBodyIsReadWhenItCarriesAFile(t *testing.T) {
	s := newServer(t)
	big := `{"writeFile":{"content":"` + strings.Repeat("a", 5<<20) + `"}}`
	if code, _, _ := do(t, s, "POST", "/exec", big); code != http.StatusBadRequest {
		t.Errorf("valid 5 MiB body = %d", code)
	}
	if code, _, _ := do(t, s, "POST", "/exec", big[:len(big)-2]); code != http.StatusInternalServerError {
		t.Errorf("malformed 5 MiB body = %d", code)
	}
}

func TestBodyInvalidUTF8IsReplacedNotRejected(t *testing.T) {
	if code, _, _ := do(t, newServer(t), "POST", "/exec", "{\"x\":\"a\xffb\"}"); code != http.StatusBadRequest {
		t.Errorf("got %d", code)
	}
}

func TestRequestIDsStartAtTheCurrentTimeAndSurviveJSON(t *testing.T) {
	before := time.Now().UnixMilli()
	id, err := newServer(t).requestIDs.Next()
	if err != nil {
		t.Fatal(err)
	}
	if id <= before || id > time.Now().UnixMilli()+1 {
		t.Errorf("the default seed is the current time in ms: %d after %d", id, before)
	}
	if id > 1<<53-1 {
		t.Errorf("an id is a safe integer: %d", id)
	}
	text, err := jscompat.Marshal(float64(id))
	if err != nil || text != strconv.FormatInt(id, 10) {
		t.Errorf("an id survives a JSON round trip exactly: %s %v", text, err)
	}
}
