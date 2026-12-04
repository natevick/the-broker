package main

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func iosClient(id, kind, platform, state string) map[string]any {
	return map[string]any{"principal": map[string]any{"kind": "tailscale", "node": "nates-iphone"}, "client_id": id, "info": map[string]any{"kind": kind, "platform": platform}, "connection_state": state}
}

func runIOS(t *testing.T, clients []any, performErr *apiError, by string, args ...string) (string, string, int, []map[string]any) {
	t.Helper()
	var performs []map[string]any
	fake := startFakeControl(t, func(method string, payload json.RawMessage) (any, *apiError, bool) {
		switch method {
		case "client.list":
			return map[string]any{"clients": clients}, nil, false
		case "client.perform":
			var p map[string]any
			_ = json.Unmarshal(payload, &p)
			performs = append(performs, p)
			return map[string]any{"performed_by": by}, performErr, false
		}
		return map[string]any{}, nil, false
	})
	t.Setenv("BROKER_REX_SOCKET", fake.sock)
	out, errOut, code := runCLI(t, append([]string{"ios", "select"}, append(args, "--node", "nates-iphone")...)...)
	return out, errOut, code, performs
}

const iosSession, iosWindow = "session:11111111-1111-1111-1111-111111111111", "window:22222222-2222-2222-2222-222222222222"

func TestIOSSelectAsksOnlyTheOneConnectedIOSApp(t *testing.T) {
	clients := []any{
		iosClient("mac", "app", "macos", "connected"), iosClient("cli", "cli", "ios", "connected"),
		map[string]any{"client_id": "pad", "info": map[string]any{"kind": "app", "platform": "ios"}, "principal": map[string]any{"kind": "tailscale", "node": "nates-ipad"}},
		iosClient("gone", "app", "ios", "lost"), iosClient("phone", "app", "ios", "connected"),
	}
	_, errOut, code, performs := runIOS(t, clients, nil, "phone", "--session", iosSession, "--window", iosWindow)
	if code != 0 || len(performs) != 1 {
		t.Fatalf("%d %s %v", code, errOut, performs)
	}
	p := performs[0]
	if p["timeout_ms"] != float64(iosPerformLimit/time.Millisecond) || iosPerformLimit >= iosSelectBudget || p["origin"] != "api" || p["session_id"] != iosSession {
		t.Fatalf("%v", p)
	}
	if p["client_id"] != "phone" || p["action"] != "session.select" || !reflect.DeepEqual(p["args"], map[string]any{"session_id": iosSession, "window_id": iosWindow}) {
		t.Fatalf("%v", p)
	}
	_, _, _, performs = runIOS(t, clients, nil, "phone", "--session", iosSession)
	if !reflect.DeepEqual(performs[0]["args"], map[string]any{"session_id": iosSession}) {
		t.Fatalf("%v", performs)
	}
}

func TestIOSSelectRefusesInsteadOfGuessing(t *testing.T) {
	phone, twin := iosClient("phone", "app", "ios", "connected"), iosClient("twin", "app", "ios", "connected")
	pad, ssh := iosClient("pad", "app", "ios", "connected"), iosClient("ssh", "app", "ios", "connected")
	pad["principal"] = map[string]any{"kind": "tailscale", "node": "nates-ipad"}
	longer := iosClient("other", "app", "ios", "connected")
	longer["principal"] = map[string]any{"kind": "tailscale", "node": "nates-iphone-1"}
	shorter := iosClient("short", "app", "ios", "connected")
	shorter["principal"] = map[string]any{"kind": "tailscale", "node": "nates"}
	ssh["principal"] = map[string]any{"kind": "peer", "node": "nates-iphone"}
	for name, c := range map[string]struct {
		clients  []any
		err      *apiError
		by       string
		code     string
		performs int
	}{
		"none":             {[]any{iosClient("mac", "app", "macos", "connected")}, nil, "", codeNoIOS, 0},
		"two":              {[]any{phone, twin}, nil, "", codeAmbiguousIOS, 0},
		"only an iPad":     {[]any{pad}, nil, "", codeOtherIOS, 0},
		"not by tailscale": {[]any{ssh}, nil, "", codeOtherIOS, 0},
		"a shorter name":   {[]any{shorter}, nil, "", codeOtherIOS, 0},
		"a longer name":    {[]any{longer}, nil, "", codeOtherIOS, 0},
		"dropped":          {[]any{phone}, apiErrorFor("client_unavailable", "phone disconnected while the request waited"), "", "rex_client_unavailable", 1},
		"refused":          {[]any{phone}, apiErrorFor("forbidden", "off"), "", "rex_forbidden", 1},
		"other one":        {[]any{phone}, nil, "mac", "unexpected_client", 1},
	} {
		_, errOut, code, performs := runIOS(t, c.clients, c.err, c.by, "--session", iosSession)
		var reply herdrErrorReply
		decodeJSON(t, errOut, &reply)
		if code == 0 || reply.Error.Code != c.code || len(performs) != c.performs {
			t.Errorf("%s: %d %s %v", name, code, errOut, performs)
		}
	}
	for _, args := range [][]string{{}, {"--session", "x"}, {"--session", iosWindow}, {"--session", iosSession, "--window", "x"}, {"--session", iosSession, "extra"}} {
		if _, _, code, performs := runIOS(t, []any{phone}, nil, "phone", args...); code != exitUsage || len(performs) != 0 {
			t.Errorf("%q: %d %v", args, code, performs)
		}
	}
}

func TestIOSSelectRunsOnRemoteMachines(t *testing.T) {
	if err := checkRemoteArgv([]string{"ios", "select", "--session", iosSession}); err != nil {
		t.Fatal(err)
	}
}

func TestIOSSelectNeedsAPlainDeviceName(t *testing.T) {
	for _, node := range []string{"", "a b", "A", "-x", "a.b"} {
		if _, _, code := runCLI(t, "ios", "select", "--session", iosSession, "--node", node); code != exitUsage {
			t.Errorf("%q: %d", node, code)
		}
	}
}

func TestAnAskThatIsNeverAnsweredSaysSo(t *testing.T) {
	fake := startFakeControl(t, func(method string, _ json.RawMessage) (any, *apiError, bool) {
		if method == "client.list" {
			return map[string]any{"clients": []any{iosClient("phone", "app", "ios", "connected")}}, nil, false
		}
		return nil, nil, method == "client.perform"
	})
	t.Setenv("BROKER_REX_SOCKET", fake.sock)
	_, errOut, code := runCLI(t, "ios", "select", "--session", iosSession, "--node", "nates-iphone")
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if code == 0 || reply.Error.Code != codeUnanswered {
		t.Fatalf("%d %s", code, errOut)
	}
}

func TestIOSSelectIgnoresTheCaseOfTheDeviceName(t *testing.T) {
	phone := iosClient("phone", "app", "ios", "connected")
	phone["principal"] = map[string]any{"kind": "tailscale", "node": "Nates-iPhone"}
	if _, errOut, code, performs := runIOS(t, []any{phone}, nil, "phone", "--session", iosSession); code != 0 || len(performs) != 1 {
		t.Fatalf("%d %s", code, errOut)
	}
}
