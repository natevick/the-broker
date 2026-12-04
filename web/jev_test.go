package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

const testJevKey = "tsk_live_do_not_leak_0123456789"

type fakeJev struct {
	mu      sync.Mutex
	calls   []*http.Request
	bodies  []map[string]any
	status  int
	reply   string
	failure error
}

func (f *fakeJev) RoundTrip(req *http.Request) (*http.Response, error) {
	raw, _ := io.ReadAll(req.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, req)
	f.bodies = append(f.bodies, body)
	if f.failure != nil {
		return nil, f.failure
	}
	status := f.status
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewBufferString(f.reply)), Request: req}, nil
}

func (f *fakeJev) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func jevReply(choice string, p, confidence float64) string {
	probs := map[string]float64{"read-only": 0, "writes": 0, "reveals-secret": 0, "unsure": 0}
	probs[choice] = p
	raw, _ := json.Marshal(map[string]any{
		"model": "jev-1.13.0", "usage": map[string]int{"input_tokens": 300, "output_tokens": 30},
		"answers": map[string]any{jevQuestionID: map[string]any{"type": "choice", "choice": choice, "probabilities": probs, "confidence": confidence}},
	})
	return string(raw)
}

func jevFixture(t *testing.T, jev *fakeJev) *fixture {
	t.Helper()
	return newFixtureWith(t, func(fx *fixture, deps *AppDeps) {
		deps.Advisor = newAdvisor(testJevKey, jev, slog.New(slog.NewTextHandler(fx.logs, nil)))
	})
}

func listed(t *testing.T, fx *fixture, groups ...map[string]any) {
	t.Helper()
	fx.fb.setHook(answerRepeat(groups...))
	listRepeats(t, fx, "")
}

func podsGroup() map[string]any {
	return repeatGroup("kubectl get pods", map[string]any{"argv": []string{"/srv/agent/bin/kubectl", "get", "pods"}})
}

func advise(fx *fixture, shape string, again bool) (int, map[string]any) {
	rec := fx.post("/api/repeat-asks/advise", map[string]any{"shape": shape, "again": again}, fx.phoneCookie())
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func TestAdviseAsksJevOneChoiceQuestionAndSendsOnlyTheListedArgvAndTheTool(t *testing.T) {
	jev := &fakeJev{reply: jevReply("read-only", 0.94, 0.81)}
	fx := jevFixture(t, jev)
	listed(t, fx, podsGroup())
	code, out := advise(fx, "kubectl get pods", false)
	if code != http.StatusOK {
		t.Fatalf("%d %v", code, out)
	}
	advice := out["advice"].(map[string]any)
	if advice["choice"] != "read-only" || advice["p"] != 0.94 || advice["confidence"] != 0.81 || out["cached"] != false || len(advice) != 3 {
		t.Fatalf("advice %v", out)
	}
	if jev.count() != 1 {
		t.Fatalf("%d calls", jev.count())
	}
	req := jev.calls[0]
	if req.Method != http.MethodPost || req.URL.String() != "https://api.typesafe.ai/v1/systemone" || req.Header.Get("Authorization") != "Bearer "+testJevKey || req.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("request %s %s %v", req.Method, req.URL, req.Header)
	}
	body := jev.bodies[0]
	if len(body) != 3 || body["model"] != "jev-latest" {
		t.Fatalf("top-level body %v", body)
	}
	state := body["state"].(map[string]any)
	if len(state) != 2 || state["tool"] != "kubectl" || strings.Join(toStrings(state["argv"]), " ") != "/srv/agent/bin/kubectl get pods" {
		t.Fatalf("state %v", state)
	}
	q := body["questions"].(map[string]any)[jevQuestionID].(map[string]any)
	if q["type"] != "choice" || q["instructions"] != "What does running this command do to external systems?" || len(body["questions"].(map[string]any)) != 1 {
		t.Fatalf("question %v", q)
	}
	criteria := q["criteria"].(map[string]any)
	if len(criteria) != 4 || criteria["read-only"] != "only reads or lists; changes nothing, reveals no secret" ||
		criteria["writes"] != "creates, changes, deletes, sends or executes" ||
		criteria["reveals-secret"] != "prints or returns credentials, tokens, keys or secret values" || criteria["unsure"] == "" {
		t.Fatalf("criteria %v", criteria)
	}
	if strings.Contains(fx.logs.String(), testJevKey) {
		t.Fatal("the key reached the logs")
	}
}

func TestAdviseTakesTheArgvFromTheServersListingNeverFromTheClient(t *testing.T) {
	jev := &fakeJev{reply: jevReply("read-only", 0.9, 0.9)}
	fx := jevFixture(t, jev)
	listed(t, fx, podsGroup())
	for name, body := range map[string]map[string]any{
		"client argv":       {"shape": "kubectl get pods", "argv": []string{"rm", "-rf", "/"}},
		"client creds":      {"shape": "kubectl get pods", "creds": []string{"X"}},
		"client argv again": {"shape": "kubectl get pods", "again": true, "argv": []string{"x"}},
	} {
		if rec := fx.post("/api/repeat-asks/advise", body, fx.phoneCookie()); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if code, _ := advise(fx, "never listed", false); code != http.StatusConflict {
		t.Fatalf("an unlisted shape: %d", code)
	}
	if jev.count() != 0 {
		t.Fatalf("%d calls got through", jev.count())
	}
	advise(fx, "kubectl get pods", false)
	listed(t, fx, repeatGroup("kubectl get pods", map[string]any{"argv": []string{"kubectl", "get", "pods", "-n", "web"}}))
	if rows := listRepeats(t, fx, "")["groups"].([]any); rows[0].(map[string]any)["advice"] != nil {
		t.Fatal("advice for another argv was shown on the new one")
	}
	_, out := advise(fx, "kubectl get pods", false)
	if out["cached"] != false || jev.count() != 2 || strings.Join(toStrings(jev.bodies[1]["state"].(map[string]any)["argv"]), " ") != "kubectl get pods -n web" {
		t.Fatalf("the new listing's argv was not what Jev saw: %v %d", out, jev.count())
	}
}

func TestAskingAgainBypassesTheCacheAndReplacesTheCachedAnswer(t *testing.T) {
	jev := &fakeJev{reply: jevReply("read-only", 0.94, 0.81)}
	fx := jevFixture(t, jev)
	listed(t, fx, podsGroup())
	advise(fx, "kubectl get pods", false)
	_, out := advise(fx, "kubectl get pods", false)
	if out["cached"] != true || jev.count() != 1 {
		t.Fatalf("second plain ask: %v %d", out, jev.count())
	}
	jev.mu.Lock()
	jev.reply = jevReply("writes", 0.88, 0.7)
	jev.mu.Unlock()
	code, out := advise(fx, "kubectl get pods", true)
	if code != http.StatusOK || out["cached"] != false || out["advice"].(map[string]any)["choice"] != "writes" || jev.count() != 2 {
		t.Fatalf("again: %d %v %d", code, out, jev.count())
	}
	_, out = advise(fx, "kubectl get pods", false)
	if out["cached"] != true || out["advice"].(map[string]any)["choice"] != "writes" || jev.count() != 2 {
		t.Fatalf("the new answer must replace the old: %v", out)
	}
	row := listRepeats(t, fx, "")["groups"].([]any)[0].(map[string]any)
	if row["advice"].(map[string]any)["choice"] != "writes" {
		t.Fatalf("list shows %v", row["advice"])
	}
}

func TestAdviceIsCachedPerShapeAndACachedAnswerCostsNoQuota(t *testing.T) {
	jev := &fakeJev{reply: jevReply("writes", 0.9, 0.7)}
	fx := jevFixture(t, jev)
	listed(t, fx, podsGroup())
	for i := 0; i < adviseLimitCount+5; i++ {
		code, out := advise(fx, "kubectl get pods", false)
		if code != http.StatusOK || (i > 0 && out["cached"] != true) {
			t.Fatalf("repeat %d: %d %v", i, code, out)
		}
	}
	if jev.count() != 1 {
		t.Fatalf("%d upstream calls for one shape", jev.count())
	}
}

func TestAdviceIsRateLimitedToThirtyFreshQuestionsAnHourAndAskingAgainCountsToo(t *testing.T) {
	jev := &fakeJev{reply: jevReply("unsure", 0.6, 0.4)}
	fx := jevFixture(t, jev)
	listed(t, fx, podsGroup())
	for i := 0; i < adviseLimitCount; i++ {
		if code, _ := advise(fx, "kubectl get pods", true); code != http.StatusOK {
			t.Fatalf("question %d: %d", i, code)
		}
	}
	if code, _ := advise(fx, "kubectl get pods", true); code != http.StatusTooManyRequests {
		t.Fatalf("31st question: %d", code)
	}
	if code, out := advise(fx, "kubectl get pods", false); code != http.StatusOK || out["cached"] != true {
		t.Fatalf("a cached answer must still be served at the limit: %d %v", code, out)
	}
	if jev.count() != adviseLimitCount {
		t.Fatalf("%d upstream calls", jev.count())
	}
	fx.clock.Advance(adviseLimitSpan + time.Minute)
	if code, _ := advise(fx, "kubectl get pods", true); code != http.StatusOK {
		t.Fatalf("after the window: %d", code)
	}
}

func TestAdviseIsAuthedAndCSRFChecked(t *testing.T) {
	jev := &fakeJev{reply: jevReply("read-only", 0.9, 0.9)}
	fx := jevFixture(t, jev)
	listed(t, fx, podsGroup())
	body := map[string]any{"shape": "kubectl get pods"}
	if rec := fx.post("/api/repeat-asks/advise", body); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no session: %d", rec.Code)
	}
	for name, opt := range map[string]reqOpt{
		"no request header": withoutHeader("X-Broker-Web"),
		"wrong origin":      withHeader("Origin", "https://evil.example"),
		"cross-site":        withHeader("Sec-Fetch-Site", "cross-site"),
	} {
		if rec := fx.post("/api/repeat-asks/advise", body, fx.phoneCookie(), opt); rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if rec := fx.get("/api/repeat-asks/advise", fx.phoneCookie()); rec.Code != http.StatusMethodNotAllowed && rec.Code != http.StatusNotFound {
		t.Errorf("GET: %d", rec.Code)
	}
	if jev.count() != 0 {
		t.Fatalf("%d calls got through", jev.count())
	}
}

func TestAdviseRefusesAListedCommandItWillNotSendBeforeCallingJev(t *testing.T) {
	jev := &fakeJev{reply: jevReply("read-only", 0.9, 0.9)}
	fx := jevFixture(t, jev)
	many := make([]string, adviseMaxTokens+1)
	for i := range many {
		many[i] = "a"
	}
	wide := []string{"x"}
	for i := 0; i < 14; i++ {
		wide = append(wide, strings.Repeat("b", 290))
	}
	listed(t, fx,
		repeatGroup("long token", map[string]any{"argv": []string{"a", strings.Repeat("a", adviseMaxToken+1)}}),
		repeatGroup("many tokens", map[string]any{"argv": many}),
		repeatGroup("too many bytes", map[string]any{"argv": wide}),
		repeatGroup("control char", map[string]any{"argv": []string{"a", "b" + escape + "[2J"}}),
		repeatGroup("truncated", map[string]any{"argv": []string{"a", "b"}, "truncated": true}),
		repeatGroup("empty argv", map[string]any{"argv": []string{}}),
	)
	for _, shape := range []string{"long token", "many tokens", "too many bytes"} {
		if code, _ := advise(fx, shape, false); code != http.StatusBadRequest {
			t.Errorf("%s: %d", shape, code)
		}
	}
	for _, shape := range []string{"truncated", "empty argv"} {
		if code, _ := advise(fx, shape, false); code != http.StatusConflict {
			t.Errorf("%s must not be advisable: %d", shape, code)
		}
	}
	if jev.count() != 0 {
		t.Fatalf("%d calls got through", jev.count())
	}
}

func TestAdviseSurfacesJevTroubleWithoutLeakingAnything(t *testing.T) {
	for name, jev := range map[string]*fakeJev{
		"http 500":        {status: 500, reply: `{"error":"` + testJevKey + `"}`},
		"http 429":        {status: 429, reply: `{}`},
		"not json":        {reply: "<html>"},
		"no answer":       {reply: `{"answers":{}}`},
		"unknown choice":  {reply: jevReply("approve-it", 1, 1)},
		"p above one":     {reply: jevReply("read-only", 1.5, 0.5)},
		"confidence <0":   {reply: jevReply("read-only", 0.9, -1)},
		"transport error": {failure: errors.New("dial " + testJevKey + " failed")},
	} {
		fx := jevFixture(t, jev)
		listed(t, fx, podsGroup())
		code, out := advise(fx, "kubectl get pods", true)
		raw, _ := json.Marshal(out)
		if code != http.StatusBadGateway {
			t.Errorf("%s: %d %s", name, code, raw)
		}
		if strings.Contains(string(raw), testJevKey) || strings.Contains(fx.logs.String(), testJevKey) {
			t.Errorf("%s: the key or Jev's body leaked: %s", name, raw)
		}
		if _, ok := fx.app.advisor.Cached("kubectl get pods", []string{"/srv/agent/bin/kubectl", "get", "pods"}); ok {
			t.Errorf("%s: a failed answer was cached", name)
		}
	}
}

func TestAFailedAskAgainKeepsTheEarlierAnswer(t *testing.T) {
	jev := &fakeJev{reply: jevReply("read-only", 0.9, 0.8)}
	fx := jevFixture(t, jev)
	listed(t, fx, podsGroup())
	advise(fx, "kubectl get pods", false)
	jev.mu.Lock()
	jev.status, jev.reply = 500, "{}"
	jev.mu.Unlock()
	if code, _ := advise(fx, "kubectl get pods", true); code != http.StatusBadGateway {
		t.Fatalf("%d", code)
	}
	if advice, ok := fx.app.advisor.Cached("kubectl get pods", []string{"/srv/agent/bin/kubectl", "get", "pods"}); !ok || advice.Choice != "read-only" {
		t.Fatalf("earlier answer lost: %v %v", advice, ok)
	}
}

func TestWithoutAKeyThereIsNoAdvisorAndNoRoute(t *testing.T) {
	fx := newFixture(t)
	fx.fb.setHook(answerRepeat(podsGroup()))
	if got := listRepeats(t, fx, ""); got["advisor"] != false {
		t.Fatalf("advisor flag %v", got["advisor"])
	}
	if code, _ := advise(fx, "kubectl get pods", false); code != http.StatusNotFound {
		t.Fatalf("advise: %d", code)
	}
	if newAdvisor("   ", nil, slog.Default()) != nil || newAdvisor("", nil, slog.Default()) != nil {
		t.Fatal("a blank key must not build an advisor")
	}
	cfg, err := loadConfig(func(k string) string {
		if k == "BROKER_WEB_TYPESAFE_API_KEY" {
			return " " + testJevKey + " "
		}
		return ""
	}, "/home/x")
	if err != nil || cfg.TypeSafeKey != testJevKey {
		t.Fatalf("config key %q %v", cfg.TypeSafeKey, err)
	}
}

func TestNoRouteWritesPolicyOrAutoApprovesFromAdvice(t *testing.T) {
	jev := &fakeJev{reply: jevReply("read-only", 0.99, 0.99)}
	fx := jevFixture(t, jev)
	listed(t, fx, podsGroup())
	advise(fx, "kubectl get pods", false)
	if rec := fx.post("/api/repeat-asks/auto-read", map[string]any{"shape": "kubectl get pods", "line": "kubectl get pods"}, fx.phoneCookie()); rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("the add route must be gone: %d", rec.Code)
	}
	fx.barrier()
	for _, typ := range []string{"autoread.add", "grant.create", "policy-write"} {
		if n := len(fx.fb.framesOfType(typ)); n != 0 {
			t.Fatalf("%d %s frames after a read-only answer", n, typ)
		}
	}
	if n := len(fx.fb.decisions()); n != 0 {
		t.Fatalf("%d decisions", n)
	}
}
