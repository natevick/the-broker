package main

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestVersionReportsServer(t *testing.T) {
	s := startRex(t)
	s.setEnv(t)
	out, errOut, code := runCLI(t, "--version")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	m := regexp.MustCompile(`^broker-rex ` + regexp.QuoteMeta(version) + ` \(rex \S+, api (\d+)\)\n$`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("unexpected version line %q", out)
	}
	if served, _ := strconv.Atoi(m[1]); served < apiRevision {
		t.Fatalf("the server reports api %d, older than the adapter's %d", served, apiRevision)
	}
}

func TestVersionFailsWhenServerIsUnreachable(t *testing.T) {
	t.Setenv("BROKER_REX_SOCKET", t.TempDir()+"/missing.sock")
	_, errOut, code := runCLI(t, "--version")
	if code == 0 {
		t.Fatal("expected a non-zero exit")
	}
	var reply herdrErrorReply
	decodeJSON(t, errOut, &reply)
	if reply.Error.Code != "server_unreachable" {
		t.Fatalf("code %q", reply.Error.Code)
	}
}

func TestVersionNeverAutostartsAServer(t *testing.T) {
	dir := t.TempDir()
	sock := dir + "/s.sock"
	t.Setenv("BROKER_REX_SOCKET", sock)
	runCLI(t, "--version")
	if _, err := statPath(sock); err == nil {
		t.Fatal("a socket appeared; the adapter must never start a server")
	}
}

func TestControlCallReturnsAPIErrors(t *testing.T) {
	s := startRex(t)
	c, ctx := s.client(t)
	err := c.Call(ctx, "session.attach", map[string]string{"session_id": "session:01a1e2bb-ee7b-7774-a878-abe61cf8c836"}, nil)
	if !isAPICode(err, "session_not_found", "conflict") {
		t.Fatalf("expected a rex API error, got %v", err)
	}
}

func TestUnknownCommandExitsTwo(t *testing.T) {
	for _, args := range [][]string{{"bogus"}, {"agent", "bogus"}, {}, {"--machine", "-x", "agent", "list"}} {
		_, errOut, code := runCLI(t, args...)
		if code != exitUsage {
			t.Errorf("%v: exit %d (%s)", args, code, errOut)
		}
		var reply herdrErrorReply
		decodeJSON(t, errOut, &reply)
		if reply.Error.Code != "usage" {
			t.Errorf("%v: code %q", args, reply.Error.Code)
		}
	}
}

func TestAnEscapedSocketAddressIsDecodedAndAPathIsNot(t *testing.T) {
	t.Setenv("BROKER_REX_SOCKET", "")
	for address, want := range map[string]string{
		"unix:///Users/a/Library/Application%20Support/rex/server.sock": "/Users/a/Library/Application Support/rex/server.sock",
		"unix:///run/user/1000/rex/server.sock":                         "/run/user/1000/rex/server.sock",
		"unix:///a/100%/server.sock":                                    "/a/100%/server.sock",
	} {
		t.Setenv("REX_SERVER", address)
		if got := socketPath(); got != want {
			t.Errorf("%s: %s", address, got)
		}
	}
	t.Setenv("BROKER_REX_SOCKET", "/a/b%20c/server.sock")
	if got := socketPath(); got != "/a/b%20c/server.sock" {
		t.Errorf("a plain path was decoded: %s", got)
	}
}

func TestSocketResolutionOrder(t *testing.T) {
	t.Setenv("BROKER_REX_SOCKET", "/a/one.sock")
	t.Setenv("REX_SERVER", "unix:///b/two.sock")
	t.Setenv("XDG_RUNTIME_DIR", "/c")
	if got := socketPath(); got != "/a/one.sock" {
		t.Fatalf("override: %s", got)
	}
	t.Setenv("BROKER_REX_SOCKET", "")
	if got := socketPath(); got != "/b/two.sock" {
		t.Fatalf("REX_SERVER: %s", got)
	}
	t.Setenv("REX_SERVER", "tcp://example:1")
	if got := socketPath(); got != "/c/rex/server.sock" {
		t.Fatalf("XDG: %s", got)
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	if got := socketPath(); !strings.HasSuffix(got, "/rex/server.sock") || !strings.HasPrefix(got, "/run/user/") {
		t.Fatalf("fallback: %s", got)
	}
}

func TestTheTestProcessCannotReachTheLiveServerByAccident(t *testing.T) {
	if got := socketPath(); got != unreachableSocket {
		t.Fatalf("a test that forgets to isolate would talk to %s", got)
	}
	if _, _, code := runCLI(t, "agent", "list"); code == 0 {
		t.Fatal("agent list succeeded without an isolated server")
	}
}

func TestClientCloseDoesNotWaitOutAPeerThatNeverAnswersTheCloseHandshake(t *testing.T) {
	fake := startFakeControl(t, func(string, json.RawMessage) (any, *apiError, bool) { return map[string]any{}, nil, false })
	fake.stall = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Dial(ctx, fake.sock)
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	c.Close()
	if elapsed := time.Since(began); elapsed > time.Second {
		t.Fatalf("Close blocked for %v on an unresponsive server", elapsed)
	}
}

func exitsByItsOwnDeadline(t *testing.T, fake *fakeControl, budget time.Duration, args ...string) {
	t.Helper()
	t.Setenv("BROKER_REX_SOCKET", fake.sock)
	began := time.Now()
	out, errOut, code := runCLI(t, args...)
	elapsed := time.Since(began)
	if code != 0 || out == "" {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	if elapsed > budget+150*time.Millisecond {
		t.Fatalf("%v: a good answer was written but the process lingered %v, past its %v deadline (a caller would kill it and drop the answer)", args, elapsed, budget)
	}
}

func TestAProcessWithAStalledCloseHandshakeStillExitsByItsOwnDeadline(t *testing.T) {
	block := fakeBlockID(0)
	handler := func(method string, _ json.RawMessage) (any, *apiError, bool) {
		switch method {
		case "target.resolve":
			return map[string]any{"results": []any{map[string]any{"status": "resolved", "target": map[string]string{"kind": "block", "session_id": fakeSession, "window_id": fakeWindow, "block_id": block}}}}, nil, false
		case "session.attach_all":
			return map[string]any{"sessions": []map[string]string{{"session_id": fakeSession, "label": "fake"}}}, nil, false
		case "session.view":
			return map[string]any{"active_window_id": fakeWindow, "windows": []any{map[string]any{"window_id": fakeWindow, "layers": []any{map[string]any{"blocks": []map[string]string{{"block_id": block, "creator_name": terminalCreator, "flavor": terminalFlavor}}}}}}}, nil, false
		case terminalPrefix + "process":
			return map[string]any{"foreground": map[string]any{"pid": 5, "name": "claude", "argv0": "claude"}}, nil, false
		case terminalPrefix + "program_status":
			return map[string]any{"records": []any{}}, nil, false
		case terminalPrefix + "title":
			return map[string]any{"title": "t"}, nil, false
		}
		return map[string]any{}, nil, false
	}
	t.Run("pane process-info", func(t *testing.T) {
		fake := startFakeControl(t, handler)
		fake.delay = func(m string) time.Duration {
			if m == terminalPrefix+"process" {
				return processInfoBudget - 100*time.Millisecond
			}
			return 0
		}
		fake.stallAfter = func(m string) bool { return m == terminalPrefix+"process" }
		exitsByItsOwnDeadline(t, fake, processInfoBudget, "pane", "process-info", "--pane", block)
	})
	t.Run("agent list", func(t *testing.T) {
		fake := startFakeControl(t, handler)
		fake.delay = func(m string) time.Duration {
			if m == terminalPrefix+"title" {
				return listBudget - 200*time.Millisecond
			}
			return 0
		}
		fake.stallAfter = func(m string) bool { return m == terminalPrefix+"title" }
		exitsByItsOwnDeadline(t, fake, listBudget, "agent", "list")
	})
}
