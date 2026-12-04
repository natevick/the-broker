package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type fakeChatRunner struct {
	mu       sync.Mutex
	specs    []ChatSpec
	kills    []string
	killGate chan struct{}
	killErr  error
	script   func(ctx context.Context, spec ChatSpec, out io.Writer) (string, error)
}

func (f *fakeChatRunner) Kill(ctx context.Context, sessionID string) error {
	f.mu.Lock()
	f.kills = append(f.kills, sessionID)
	gate, err := f.killGate, f.killErr
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func (f *fakeChatRunner) killed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.kills...)
}

func (f *fakeChatRunner) Run(ctx context.Context, spec ChatSpec, out io.Writer) (string, error) {
	f.mu.Lock()
	f.specs = append(f.specs, spec)
	f.mu.Unlock()
	return f.script(ctx, spec, out)
}

func (f *fakeChatRunner) calls() []ChatSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ChatSpec(nil), f.specs...)
}

func jsonLine(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw) + "\n"
}

func initLine() string {
	return jsonLine(map[string]any{"type": "system", "subtype": "init", "session_id": "s"})
}

func deltaLine(text string) string {
	return jsonLine(map[string]any{"type": "stream_event", "event": map[string]any{"type": "content_block_delta", "delta": map[string]any{"type": "text_delta", "text": text}}})
}

func assistantLine(blocks ...map[string]any) string {
	return jsonLine(map[string]any{"type": "assistant", "message": map[string]any{"content": blocks}})
}

func textBlock(text string) map[string]any { return map[string]any{"type": "text", "text": text} }

func toolBlock(name string, input map[string]any) map[string]any {
	return map[string]any{"type": "tool_use", "id": "t1", "name": name, "input": input}
}

func resultLine(text string, isError bool) string {
	return jsonLine(map[string]any{"type": "result", "subtype": "success", "is_error": isError, "result": text, "duration_ms": 1234})
}

func answers(lines ...string) func(context.Context, ChatSpec, io.Writer) (string, error) {
	return func(ctx context.Context, spec ChatSpec, out io.Writer) (string, error) {
		for _, l := range lines {
			io.WriteString(out, l)
		}
		return "", nil
	}
}

func hangsUntilCancelled(lines ...string) func(context.Context, ChatSpec, io.Writer) (string, error) {
	return func(ctx context.Context, spec ChatSpec, out io.Writer) (string, error) {
		for _, l := range lines {
			io.WriteString(out, l)
		}
		<-ctx.Done()
		return "", ctx.Err()
	}
}

type chatFixture struct {
	*fixture
	runner *fakeChatRunner
	upload *fakeUploadRunner
	chat   *Chat
	store  *ChatStore
	dir    string
	cookie reqOpt
}

func newChatFixture(t *testing.T, script func(context.Context, ChatSpec, io.Writer) (string, error)) *chatFixture {
	t.Helper()
	cf := &chatFixture{runner: &fakeChatRunner{script: script}, upload: &fakeUploadRunner{}}
	cf.dir = filepath.Join(shortTempDir(t), "chat")
	cf.fixture = newFixtureWith(t, func(fx *fixture, d *AppDeps) {
		var err error
		cf.store, err = openChatStore(cf.dir, fx.clock.Now)
		if err != nil {
			t.Fatal(err)
		}
		cf.chat = newChat(cf.store, cf.runner, fx.clock.Now, d.Log)
		d.Chat = cf.chat
		d.Upload = newUploads(cf.upload)
	})
	t.Cleanup(cf.app.Close)
	cf.cookie = cf.phoneCookie()
	return cf
}

func (cf *chatFixture) newChat() string {
	cf.t.Helper()
	rec := cf.post("/api/chat/new", map[string]any{}, cf.cookie)
	if rec.Code != http.StatusOK {
		cf.t.Fatalf("new chat: %d %s", rec.Code, rec.Body)
	}
	return decodeBody(cf.t, rec)["chat"].(map[string]any)["id"].(string)
}

func (cf *chatFixture) send(id, text string) *httptest.ResponseRecorder {
	cf.t.Helper()
	return cf.post("/api/chat/send", map[string]any{"id": id, "text": text}, cf.cookie)
}

func (cf *chatFixture) waitIdle(id string) {
	cf.t.Helper()
	waitFor(cf.t, "turn to end", func() bool {
		for _, r := range cf.chat.Running() {
			if r == id {
				return false
			}
		}
		return true
	})
}

func (cf *chatFixture) view(id string) map[string]any {
	cf.t.Helper()
	rec := cf.get("/api/chat/messages?id="+id, cf.cookie)
	if rec.Code != http.StatusOK {
		cf.t.Fatalf("messages: %d %s", rec.Code, rec.Body)
	}
	return decodeBody(cf.t, rec)
}

func (cf *chatFixture) stream(id string) *eventStream {
	cf.t.Helper()
	return openStreamAt(cf.t, cf.fixture, cf.sessionCookieValue(), "/api/chat/events?id="+id)
}

func (cf *chatFixture) sessionCookieValue() string { return cf.session("nPHONE") }

func (es *eventStream) chatEvent() (string, map[string]any) {
	es.t.Helper()
	name := strings.TrimPrefix(es.next(), "event: ")
	data := strings.TrimPrefix(es.next(), "data: ")
	var m map[string]any
	if err := json.Unmarshal([]byte(data), &m); err != nil {
		es.t.Fatalf("event %s data %q: %v", name, data, err)
	}
	return name, m
}

func (es *eventStream) chatNames(until string) []string {
	es.t.Helper()
	var names []string
	for {
		name, _ := es.chatEvent()
		names = append(names, name)
		if name == until {
			return names
		}
	}
}

func TestChatIsOffUntilAnSSHTargetIsConfigured(t *testing.T) {
	fx := newFixture(t)
	cookie := fx.phoneCookie()
	rec := fx.get("/api/chat", cookie)
	if body := decodeBody(t, rec); rec.Code != http.StatusOK || body["enabled"] != false || body["chats"] != nil {
		t.Fatalf("%d %v", rec.Code, body)
	}
	id := "11111111-2222-4333-8444-555555555555"
	for _, path := range []string{"/api/chat/messages?id=" + id, "/api/chat/events?id=" + id} {
		if rec := fx.get(path, cookie); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d", path, rec.Code)
		}
	}
	for _, path := range []string{"/api/chat/new", "/api/chat/send", "/api/chat/stop", "/api/chat/delete"} {
		if rec := fx.post(path, map[string]any{"id": id, "text": "x"}, cookie); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s: %d", path, rec.Code)
		}
	}
}

func TestChatNeedsAnUnlockedSession(t *testing.T) {
	cf := newChatFixture(t, answers())
	id := cf.newChat()
	for _, path := range []string{"/api/chat", "/api/chat/messages?id=" + id, "/api/chat/events?id=" + id} {
		if rec := cf.get(path); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET %s: %d", path, rec.Code)
		}
	}
	for _, path := range []string{"/api/chat/new", "/api/chat/send", "/api/chat/stop", "/api/chat/delete"} {
		if rec := cf.post(path, map[string]any{"id": id, "text": "x"}); rec.Code != http.StatusUnauthorized {
			t.Errorf("POST %s: %d", path, rec.Code)
		}
	}
	if rec := cf.post("/api/chat/new", map[string]any{}, withHeader("Origin", "https://evil.example"), cf.cookie); rec.Code != http.StatusForbidden {
		t.Errorf("cross-origin new: %d", rec.Code)
	}
}

func TestChatListIsNewestFirstAndReportsRunningTurns(t *testing.T) {
	cf := newChatFixture(t, hangsUntilCancelled())
	first := cf.newChat()
	cf.clock.Advance(time.Minute)
	second := cf.newChat()
	body := decodeBody(t, cf.get("/api/chat", cf.cookie))
	chats := body["chats"].([]any)
	if body["enabled"] != true || len(chats) != 2 || chats[0].(map[string]any)["id"] != second || len(body["running"].([]any)) != 0 {
		t.Fatalf("%v", body)
	}
	if rec := cf.send(first, "go"); rec.Code != http.StatusAccepted {
		t.Fatal(rec.Body)
	}
	body = decodeBody(t, cf.get("/api/chat", cf.cookie))
	if running := body["running"].([]any); len(running) != 1 || running[0] != first {
		t.Fatalf("%v", body)
	}
	if body["chats"].([]any)[0].(map[string]any)["id"] != first {
		t.Fatalf("sending did not move the chat to the top: %v", body)
	}
}

func TestSendingStreamsStateDeltaActivityMessageAndDone(t *testing.T) {
	cf := newChatFixture(t, answers(
		initLine(),
		deltaLine("Hel"), deltaLine("lo"),
		assistantLine(textBlock("Hello")),
		assistantLine(toolBlock("Bash", map[string]any{"description": "List files", "command": "ls"})),
		deltaLine("All"), deltaLine(" done"),
		assistantLine(textBlock("All done")),
		resultLine("All done", false),
	))
	id := cf.newChat()
	es := cf.stream(id)
	if name, m := es.chatEvent(); name != "state" || m["running"] != false || m["text"] != "" {
		t.Fatalf("first event %s %v", name, m)
	}
	if rec := cf.send(id, "hi agent"); rec.Code != http.StatusAccepted || decodeBody(t, rec)["ok"] != true {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var seen []string
	var deltas []string
	var message map[string]any
	for len(seen) == 0 || seen[len(seen)-1] != "done" {
		name, m := es.chatEvent()
		seen = append(seen, name)
		switch name {
		case "delta":
			deltas = append(deltas, m["text"].(string))
		case "message":
			message = m
		case "activity":
			if m["tool"] != "Bash" || m["summary"] != "List files" {
				t.Fatalf("activity %v", m)
			}
		}
	}
	if got := strings.Join(seen, ","); got != "state,delta,delta,activity,delta,delta,message,done" {
		t.Fatalf("sequence %s", got)
	}
	if strings.Join(deltas, "") != "Hello\n\nAll done" {
		t.Fatalf("deltas %q", deltas)
	}
	if message["role"] != "agent" || message["text"] != "Hello\n\nAll done" || message["durationMs"] != float64(1234) || message["error"] != nil || len(message["activities"].([]any)) != 1 {
		t.Fatalf("message %v", message)
	}
	cf.waitIdle(id)
	view := cf.view(id)
	msgs := view["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["role"] != "user" || msgs[0].(map[string]any)["text"] != "hi agent" || msgs[1].(map[string]any)["text"] != "Hello\n\nAll done" || view["running"] != false {
		t.Fatalf("%v", view)
	}
	if view["chat"].(map[string]any)["title"] != "hi agent" || view["chat"].(map[string]any)["started"] != true {
		t.Fatalf("%v", view["chat"])
	}
}

func TestAReplyWithoutStreamedDeltasStillReachesTheLiveView(t *testing.T) {
	cf := newChatFixture(t, answers(assistantLine(textBlock("one")), assistantLine(textBlock("two")), resultLine("two", false)))
	id := cf.newChat()
	es := cf.stream(id)
	es.chatEvent()
	cf.send(id, "x")
	var live string
	for {
		name, m := es.chatEvent()
		if name == "delta" {
			live += m["text"].(string)
		}
		if name == "done" {
			break
		}
	}
	if live != "one\n\ntwo" {
		t.Fatalf("live %q", live)
	}
}

func TestFirstTurnUsesASessionIDAndLaterTurnsResume(t *testing.T) {
	cf := newChatFixture(t, answers(initLine(), assistantLine(textBlock("ok")), resultLine("ok", false)))
	id := cf.newChat()
	cf.send(id, "first")
	cf.waitIdle(id)
	cf.send(id, "second")
	cf.waitIdle(id)
	calls := cf.runner.calls()
	if len(calls) != 2 || calls[0].Resume || !calls[1].Resume || calls[0].SessionID != id || calls[1].SessionID != id || calls[0].Prompt != "first" || calls[1].Prompt != "second" {
		t.Fatalf("%+v", calls)
	}
}

func TestATurnThatProducedNothingLeavesTheChatUnstarted(t *testing.T) {
	cf := newChatFixture(t, func(ctx context.Context, spec ChatSpec, out io.Writer) (string, error) {
		return "ssh: connect to host agent-local port 22: Connection refused\n", fmt.Errorf("exit status 255")
	})
	id := cf.newChat()
	cf.send(id, "first")
	cf.waitIdle(id)
	cf.send(id, "again")
	cf.waitIdle(id)
	for _, c := range cf.runner.calls() {
		if c.Resume {
			t.Fatalf("resumed a session that never started: %+v", cf.runner.calls())
		}
	}
	view := cf.view(id)
	last := view["messages"].([]any)[3].(map[string]any)
	if last["role"] != "agent" || last["error"] != "ssh: connect to host agent-local port 22: Connection refused" || last["text"] != "" {
		t.Fatalf("%v", last)
	}
}

func TestAProcessThatEndsWithoutAResultIsAnErrorKeepingTheTextSoFar(t *testing.T) {
	cf := newChatFixture(t, func(ctx context.Context, spec ChatSpec, out io.Writer) (string, error) {
		io.WriteString(out, "WARN not json\n"+initLine()+deltaLine("half an ans"))
		return "", fmt.Errorf("exit status 1")
	})
	id := cf.newChat()
	es := cf.stream(id)
	es.chatEvent()
	cf.send(id, "x")
	names := es.chatNames("done")
	if strings.Join(names, ",") != "state,delta,error,message,done" {
		t.Fatalf("%v", names)
	}
	cf.waitIdle(id)
	last := cf.view(id)["messages"].([]any)[1].(map[string]any)
	if last["text"] != "half an ans" || last["error"] != "agent did not answer (exit status 1)" {
		t.Fatalf("%v", last)
	}
}

func TestAnErrorResultIsShownAsTheMessageError(t *testing.T) {
	cf := newChatFixture(t, answers(initLine(), resultLine("Session not found\nsorry", true)))
	id := cf.newChat()
	cf.send(id, "x")
	cf.waitIdle(id)
	last := cf.view(id)["messages"].([]any)[1].(map[string]any)
	if last["error"] != "Session not found sorry" {
		t.Fatalf("%v", last)
	}
}

func TestAgentTextIsCleanedOfInvisibleCharactersButKeepsMarkdownTabsAndNewlines(t *testing.T) {
	dirty := "**bold** `code`\n\ttabbed \u202eevil\u200b \x1b[31mred\x07\n- [x](javascript:alert(1))\r\n"
	cf := newChatFixture(t, answers(initLine(), deltaLine(dirty), assistantLine(textBlock(dirty)), resultLine(dirty, false)))
	id := cf.newChat()
	es := cf.stream(id)
	es.chatEvent()
	cf.send(id, "x")
	want := "**bold** `code`\n\ttabbed evil [31mred\n- [x](javascript:alert(1))\n"
	for {
		name, m := es.chatEvent()
		if name == "delta" && m["text"] != want {
			t.Fatalf("delta %q", m["text"])
		}
		if name == "message" && m["text"] != want {
			t.Fatalf("message %q", m["text"])
		}
		if name == "done" {
			break
		}
	}
}

func TestASecondSendToABusyChatIsRefused(t *testing.T) {
	cf := newChatFixture(t, hangsUntilCancelled(initLine()))
	id := cf.newChat()
	if rec := cf.send(id, "one"); rec.Code != http.StatusAccepted {
		t.Fatal(rec.Body)
	}
	if rec := cf.send(id, "two"); rec.Code != http.StatusConflict {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if msgs := cf.view(id)["messages"].([]any); len(msgs) != 1 {
		t.Fatalf("a refused send was stored: %v", msgs)
	}
}

func TestAtMostThreeTurnsRunAtOnce(t *testing.T) {
	cf := newChatFixture(t, hangsUntilCancelled())
	var ids []string
	for i := 0; i < 4; i++ {
		ids = append(ids, cf.newChat())
	}
	for _, id := range ids[:3] {
		if rec := cf.send(id, "go"); rec.Code != http.StatusAccepted {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	if rec := cf.send(ids[3], "go"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := cf.post("/api/chat/stop", map[string]any{"id": ids[0]}, cf.cookie); rec.Code != http.StatusOK {
		t.Fatal(rec.Body)
	}
	cf.waitIdle(ids[0])
	if rec := cf.send(ids[3], "go"); rec.Code != http.StatusAccepted {
		t.Fatalf("a freed slot was not reusable: %d %s", rec.Code, rec.Body)
	}
}

func TestStopKeepsThePartialTextAsAStoppedMessage(t *testing.T) {
	cf := newChatFixture(t, hangsUntilCancelled(initLine(), deltaLine("partial "), deltaLine("answer"), assistantLine(toolBlock("Read", map[string]any{"file_path": "/home/agent/a.md"}))))
	id := cf.newChat()
	es := cf.stream(id)
	es.chatEvent()
	cf.send(id, "x")
	for name := ""; name != "activity"; {
		name, _ = es.chatEvent()
	}
	if rec := cf.post("/api/chat/stop", map[string]any{"id": id}, cf.cookie); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var message map[string]any
	for name := ""; name != "done"; {
		var m map[string]any
		name, m = es.chatEvent()
		if name == "message" {
			message = m
		}
	}
	if message["text"] != "partial answer" || message["error"] != "stopped" || len(message["activities"].([]any)) != 1 {
		t.Fatalf("%v", message)
	}
	cf.waitIdle(id)
	if rec := cf.post("/api/chat/stop", map[string]any{"id": id}, cf.cookie); rec.Code != http.StatusConflict {
		t.Fatalf("stopping an idle chat: %d", rec.Code)
	}
	if rec := cf.send(id, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("a stopped chat could not continue: %d", rec.Code)
	}
}

func TestReloadingMidTurnShowsThePartialAndASubscriberStartsFromIt(t *testing.T) {
	cf := newChatFixture(t, hangsUntilCancelled(initLine(), deltaLine("so far"), assistantLine(toolBlock("Bash", map[string]any{"command": "ls"}))))
	id := cf.newChat()
	cf.send(id, "x")
	waitFor(t, "partial text", func() bool {
		p := cf.view(id)["partial"].(map[string]any)
		return p["text"] == "so far" && len(p["activities"].([]any)) == 1
	})
	view := cf.view(id)
	if view["running"] != true || view["partial"].(map[string]any)["activities"].([]any)[0].(map[string]any)["summary"] != "ls" {
		t.Fatalf("%v", view)
	}
	es := cf.stream(id)
	name, state := es.chatEvent()
	if name != "state" || state["running"] != true || state["text"] != "so far" || len(state["activities"].([]any)) != 1 {
		t.Fatalf("%s %v", name, state)
	}
}

func TestSeveralSubscribersEachGetTheWholeTurn(t *testing.T) {
	cf := newChatFixture(t, answers(initLine(), deltaLine("hi"), assistantLine(textBlock("hi")), resultLine("hi", false)))
	id := cf.newChat()
	a, b := cf.stream(id), cf.stream(id)
	a.chatEvent()
	b.chatEvent()
	cf.send(id, "x")
	for _, es := range []*eventStream{a, b} {
		if got := strings.Join(es.chatNames("done"), ","); got != "state,delta,message,done" {
			t.Fatalf("%s", got)
		}
	}
}

func TestDeleteIsRefusedWhileRunningThenRemovesTheChatAndItsFile(t *testing.T) {
	cf := newChatFixture(t, hangsUntilCancelled(initLine()))
	id := cf.newChat()
	cf.send(id, "x")
	if rec := cf.post("/api/chat/delete", map[string]any{"id": id}, cf.cookie); rec.Code != http.StatusConflict {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	cf.post("/api/chat/stop", map[string]any{"id": id}, cf.cookie)
	cf.waitIdle(id)
	file := filepath.Join(cf.dir, id+".jsonl")
	if _, err := os.Stat(file); err != nil {
		t.Fatal(err)
	}
	if rec := cf.post("/api/chat/delete", map[string]any{"id": id}, cf.cookie); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("messages file: %v", err)
	}
	if rec := cf.get("/api/chat/messages?id="+id, cf.cookie); rec.Code != http.StatusNotFound {
		t.Fatalf("%d", rec.Code)
	}
	if rec := cf.post("/api/chat/delete", map[string]any{"id": id}, cf.cookie); rec.Code != http.StatusNotFound {
		t.Fatalf("deleting twice: %d", rec.Code)
	}
}

func TestMessageSizeLimitsAndEmptyMessages(t *testing.T) {
	cf := newChatFixture(t, answers(initLine(), resultLine("ok", false)))
	id := cf.newChat()
	for name, text := range map[string]string{"empty": "", "spaces": " \n\t\r\n "} {
		if rec := cf.send(id, text); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if rec := cf.send(id, strings.Repeat("x", chatMaxText+1)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over 1 MB: %d", rec.Code)
	}
	if rec := cf.send(id, strings.Repeat("\n", chatMaxText)+"x"); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over 1 MB of escapes: %d", rec.Code)
	}
	if len(cf.runner.calls()) != 0 {
		t.Fatal("a refused message started a turn")
	}
	big := strings.Repeat("0123456789abcdef", chatMaxText/16)
	if rec := cf.send(id, big); rec.Code != http.StatusAccepted {
		t.Fatalf("exactly 1 MB: %d %s", rec.Code, rec.Body)
	}
	cf.waitIdle(id)
	if calls := cf.runner.calls(); len(calls) != 1 || calls[0].Prompt != big {
		t.Fatal("the whole message did not reach the runner")
	}
	if msgs := cf.view(id)["messages"].([]any); msgs[0].(map[string]any)["text"] != big {
		t.Fatal("the whole message was not stored")
	}
}

func TestPastedWindowsLineEndingsAreNormalised(t *testing.T) {
	cf := newChatFixture(t, answers(initLine(), resultLine("ok", false)))
	id := cf.newChat()
	cf.send(id, "a\r\nb\r\n")
	cf.waitIdle(id)
	if calls := cf.runner.calls(); calls[0].Prompt != "a\nb\n" {
		t.Fatalf("%q", calls[0].Prompt)
	}
}

func chatBody(path, id string) map[string]any {
	if path == "/api/chat/send" {
		return map[string]any{"id": id, "text": "x"}
	}
	return map[string]any{"id": id}
}

func TestChatIDsAreValidatedAndUnknownOnesAreNotFound(t *testing.T) {
	cf := newChatFixture(t, answers())
	unknown := "11111111-2222-4333-8444-555555555555"
	for _, id := range []string{"", "../index", "not-a-uuid", "..%2F..%2Fetc"} {
		for _, path := range []string{"/api/chat/messages?id=" + id, "/api/chat/events?id=" + id} {
			if rec := cf.get(path, cf.cookie); rec.Code != http.StatusBadRequest {
				t.Errorf("GET %s: %d", path, rec.Code)
			}
		}
		for _, path := range []string{"/api/chat/send", "/api/chat/stop", "/api/chat/delete"} {
			if rec := cf.post(path, chatBody(path, id), cf.cookie); rec.Code != http.StatusBadRequest {
				t.Errorf("POST %s %q: %d", path, id, rec.Code)
			}
		}
	}
	if rec := cf.get("/api/chat/messages?id="+unknown, cf.cookie); rec.Code != http.StatusNotFound {
		t.Errorf("unknown messages: %d", rec.Code)
	}
	for _, path := range []string{"/api/chat/send", "/api/chat/stop", "/api/chat/delete"} {
		if rec := cf.post(path, chatBody(path, unknown), cf.cookie); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s unknown: %d", path, rec.Code)
		}
	}
}

func TestAReplyIsCappedAtAMegabyte(t *testing.T) {
	huge := strings.Repeat("y", 2<<20)
	cf := newChatFixture(t, answers(initLine(), assistantLine(textBlock(huge)), resultLine(huge, false)))
	id := cf.newChat()
	cf.send(id, "x")
	cf.waitIdle(id)
	text := cf.view(id)["messages"].([]any)[1].(map[string]any)["text"].(string)
	if len(text) != chatMaxText+len(chatTruncated) || !strings.HasSuffix(text, chatTruncated) {
		t.Fatalf("stored %d bytes", len(text))
	}
}

func TestAMultiMegabyteStreamLineDoesNotBreakTheTurn(t *testing.T) {
	toolResult := jsonLine(map[string]any{"type": "user", "message": map[string]any{"content": []any{map[string]any{"type": "tool_result", "content": strings.Repeat("z", 6<<20)}}}})
	cf := newChatFixture(t, answers(initLine(), toolResult, assistantLine(textBlock("after")), resultLine("after", false)))
	id := cf.newChat()
	cf.send(id, "x")
	cf.waitIdle(id)
	last := cf.view(id)["messages"].([]any)[1].(map[string]any)
	if last["text"] != "after" || last["error"] != nil {
		t.Fatalf("%v", last)
	}
}

func TestATurnThatOutlivesItsTimeoutIsCancelledWithAClearError(t *testing.T) {
	cf := newChatFixture(t, hangsUntilCancelled(initLine(), deltaLine("slow")))
	cf.chat.limit = 50 * time.Millisecond
	id := cf.newChat()
	cf.send(id, "x")
	cf.waitIdle(id)
	last := cf.view(id)["messages"].([]any)[1].(map[string]any)
	if last["error"] != errChatTimeout.Error() || last["text"] != "slow" {
		t.Fatalf("%v", last)
	}
	if got := cf.runner.killed(); len(got) != 1 || got[0] != id {
		t.Fatalf("the far side was not told to stop after a timeout: %v", got)
	}
}

func TestStopAlsoKillsTheRemoteSessionAndTheChatStaysBusyUntilThatReturns(t *testing.T) {
	cf := newChatFixture(t, hangsUntilCancelled(initLine(), deltaLine("partial")))
	cf.runner.killGate = make(chan struct{})
	id := cf.newChat()
	cf.send(id, "x")
	waitFor(t, "the turn to start", func() bool { return len(cf.runner.calls()) == 1 })
	if rec := cf.post("/api/chat/stop", map[string]any{"id": id}, cf.cookie); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	waitFor(t, "the remote kill", func() bool { return len(cf.runner.killed()) == 1 })
	if got := cf.runner.killed(); got[0] != id {
		t.Fatalf("killed %v, want the chat's session %s", got, id)
	}
	if rec := cf.send(id, "again"); rec.Code != http.StatusConflict {
		t.Fatalf("sending while the remote kill is pending: %d", rec.Code)
	}
	if len(cf.chat.Running()) != 1 {
		t.Fatal("the turn was released before the kill returned")
	}
	close(cf.runner.killGate)
	cf.waitIdle(id)
	if rec := cf.send(id, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("sending after the kill returned: %d", rec.Code)
	}
}

func TestAKillThatHangsOrFailsStillEndsTheTurnAsStopped(t *testing.T) {
	for name, arrange := range map[string]func(*fakeChatRunner){
		"hangs": func(r *fakeChatRunner) { r.killGate = make(chan struct{}) },
		"errors": func(r *fakeChatRunner) {
			r.killErr = fmt.Errorf("ssh: connect to host agent-local port 22: Connection refused")
		},
	} {
		t.Run(name, func(t *testing.T) {
			cf := newChatFixture(t, hangsUntilCancelled(initLine(), deltaLine("partial")))
			cf.chat.killIn = 50 * time.Millisecond
			arrange(cf.runner)
			id := cf.newChat()
			cf.send(id, "x")
			waitFor(t, "the turn to start", func() bool { return len(cf.runner.calls()) == 1 })
			cf.post("/api/chat/stop", map[string]any{"id": id}, cf.cookie)
			cf.waitIdle(id)
			last := cf.view(id)["messages"].([]any)[1].(map[string]any)
			if last["error"] != "stopped" || last["text"] != "partial" {
				t.Fatalf("%v", last)
			}
		})
	}
}

func TestATurnThatEndsOnItsOwnDoesNotKillTheRemoteSession(t *testing.T) {
	cf := newChatFixture(t, answers(initLine(), assistantLine(textBlock("ok")), resultLine("ok", false)))
	id := cf.newChat()
	cf.send(id, "x")
	cf.waitIdle(id)
	if got := cf.runner.killed(); len(got) != 0 {
		t.Fatalf("killed %v", got)
	}
}

func TestClosingTheAppCancelsRunningTurns(t *testing.T) {
	cf := newChatFixture(t, hangsUntilCancelled(initLine(), deltaLine("mid")))
	id := cf.newChat()
	cf.send(id, "x")
	cf.app.Close()
	if !cf.chat.Wait(5 * time.Second) {
		t.Fatal("turns outlived the app")
	}
	last := cf.view(id)["messages"].([]any)[1].(map[string]any)
	if last["error"] != errChatShutdown.Error() || last["text"] != "mid" {
		t.Fatalf("%v", last)
	}
	if got := cf.runner.killed(); len(got) != 1 || got[0] != id {
		t.Fatalf("the far side was not told to stop at shutdown: %v", got)
	}
}

func TestSendingAfterTheServiceIsClosingIsRefusedWithoutStartingATurn(t *testing.T) {
	cf := newChatFixture(t, answers(initLine(), resultLine("ok", false)))
	id := cf.newChat()
	cf.chat.Close()
	rec := cf.send(id, "late")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(cf.runner.calls()) != 0 || len(cf.chat.Running()) != 0 {
		t.Fatal("a turn started after Close")
	}
	if msgs := cf.view(id)["messages"].([]any); len(msgs) != 0 {
		t.Fatalf("the refused message was stored: %v", msgs)
	}
	if !cf.chat.Wait(time.Second) {
		t.Fatal("Wait did not return")
	}
}

func sessionMismatchRunner(inUse, noConversation func(spec ChatSpec) bool) func(context.Context, ChatSpec, io.Writer) (string, error) {
	return func(ctx context.Context, spec ChatSpec, out io.Writer) (string, error) {
		switch {
		case inUse(spec):
			return "Error: Session ID " + spec.SessionID + " is already in use.\n", fmt.Errorf("exit status 1")
		case noConversation(spec):
			io.WriteString(out, jsonLine(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "result": ""}))
			return "No conversation found with session ID: " + spec.SessionID + "\n", fmt.Errorf("exit status 1")
		}
		io.WriteString(out, initLine()+assistantLine(textBlock("recovered"))+resultLine("recovered", false))
		return "", nil
	}
}

func never(ChatSpec) bool { return false }

func (cf *chatFixture) assertRecoveredQuietly(id string, es *eventStream, wantResume []bool) {
	cf.t.Helper()
	cf.waitIdle(id)
	calls := cf.runner.calls()
	if len(calls) != len(wantResume) {
		cf.t.Fatalf("%d runs, want %d: %+v", len(calls), len(wantResume), calls)
	}
	for i, c := range calls {
		if c.Resume != wantResume[i] || c.Prompt != "hello" {
			cf.t.Fatalf("run %d: %+v", i, c)
		}
	}
	msgs := cf.view(id)["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["text"] != "hello" || msgs[1].(map[string]any)["text"] != "recovered" || msgs[1].(map[string]any)["error"] != nil {
		cf.t.Fatalf("%v", msgs)
	}
	for _, name := range es.chatNames("done") {
		if name == "error" {
			cf.t.Fatal("a recovered turn emitted an error event")
		}
	}
}

func TestAFirstTurnRefusedAsAlreadyInUseIsRetriedOnceWithResume(t *testing.T) {
	cf := newChatFixture(t, sessionMismatchRunner(func(s ChatSpec) bool { return !s.Resume }, never))
	id := cf.newChat()
	es := cf.stream(id)
	es.chatEvent()
	cf.send(id, "hello")
	cf.assertRecoveredQuietly(id, es, []bool{false, true})
	if info, _ := cf.store.Get(id); !info.Started {
		t.Fatal("the chat was not marked started")
	}
}

func TestAResumeOfAMissingSessionIsRetriedOnceAsAFirstTurn(t *testing.T) {
	cf := newChatFixture(t, sessionMismatchRunner(never, func(s ChatSpec) bool { return s.Resume }))
	id := cf.newChat()
	if err := cf.store.MarkStarted(id); err != nil {
		t.Fatal(err)
	}
	es := cf.stream(id)
	es.chatEvent()
	cf.send(id, "hello")
	cf.assertRecoveredQuietly(id, es, []bool{true, false})
	if info, _ := cf.store.Get(id); !info.Started {
		t.Fatal("the recovered chat is not marked started again")
	}
}

func TestASessionRetryNeverLoopsWhenTheRetryAlsoFails(t *testing.T) {
	cases := map[string]struct {
		started bool
		runner  func(context.Context, ChatSpec, io.Writer) (string, error)
		resume  []bool
		want    string
	}{
		"in use then resume fails": {false, func(ctx context.Context, s ChatSpec, out io.Writer) (string, error) {
			if !s.Resume {
				return "Error: Session ID " + s.SessionID + " is already in use.\n", fmt.Errorf("exit status 1")
			}
			return "boom: disk full\n", fmt.Errorf("exit status 1")
		}, []bool{false, true}, "boom: disk full"},
		"missing then new fails": {true, func(ctx context.Context, s ChatSpec, out io.Writer) (string, error) {
			if s.Resume {
				return "No conversation found with session ID: " + s.SessionID + "\n", fmt.Errorf("exit status 1")
			}
			return "Error: Session ID " + s.SessionID + " is already in use.\n", fmt.Errorf("exit status 1")
		}, []bool{true, false}, "Error: Session ID"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cf := newChatFixture(t, tc.runner)
			id := cf.newChat()
			if tc.started {
				cf.store.MarkStarted(id)
			}
			cf.send(id, "hello")
			cf.waitIdle(id)
			calls := cf.runner.calls()
			if len(calls) != len(tc.resume) {
				t.Fatalf("%d runs, want %d: %+v", len(calls), len(tc.resume), calls)
			}
			for i, c := range calls {
				if c.Resume != tc.resume[i] {
					t.Fatalf("run %d: %+v", i, c)
				}
			}
			msgs := cf.view(id)["messages"].([]any)
			last := msgs[len(msgs)-1].(map[string]any)
			if len(msgs) != 2 || !strings.Contains(last["error"].(string), tc.want) {
				t.Fatalf("%v", msgs)
			}
		})
	}
}

func TestAChatWhoseMessagesFileIsOverSixteenMegabytesRefusesNewMessages(t *testing.T) {
	cf := newChatFixture(t, answers(initLine(), resultLine("ok", false)))
	id := cf.newChat()
	path := filepath.Join(cf.dir, id+".jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, chatFileMax); err != nil {
		t.Fatal(err)
	}
	if rec := cf.send(id, "at the limit"); rec.Code != http.StatusAccepted {
		t.Fatalf("a file of exactly the limit: %d", rec.Code)
	}
	cf.waitIdle(id)
	if err := os.Truncate(path, chatFileMax+1); err != nil {
		t.Fatal(err)
	}
	before := len(cf.runner.calls())
	rec := cf.send(id, "too much")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "this chat is full, start a new one") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(cf.runner.calls()) != before {
		t.Fatal("a turn started in a full chat")
	}
}

func TestReadingAHugeHistoryDoesNotStallTheServiceOrTheStore(t *testing.T) {
	cf := newChatFixture(t, answers(initLine(), resultLine("ok", false)))
	id := cf.newChat()
	path := filepath.Join(cf.dir, id+".jsonl")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skip("no fifo here:", err)
	}
	viewed := make(chan error, 1)
	go func() {
		_, err := cf.chat.View(id)
		viewed <- err
	}()
	time.Sleep(100 * time.Millisecond)
	free := make(chan struct{})
	go func() {
		cf.chat.Running()
		cf.store.List()
		_, _, cancel, _ := cf.chat.Subscribe(id)
		cancel()
		close(free)
	}()
	stalled := false
	select {
	case <-free:
	case <-time.After(2 * time.Second):
		stalled = true
	}
	w, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	if err := <-viewed; err != nil {
		t.Fatal(err)
	}
	if stalled {
		t.Fatal("a slow history read blocks the chat service and the store")
	}
}

func TestChatAuditLinesCarryIdsAndLengthsNeverText(t *testing.T) {
	secret := "my-secret-password-is-swordfish"
	reply := "agent-reply-containing-penguins"
	cf := newChatFixture(t, answers(initLine(), deltaLine(reply), assistantLine(toolBlock("Bash", map[string]any{"command": "echo tool-secret-marmalade"})), assistantLine(textBlock(reply)), resultLine(reply, false)))
	id := cf.newChat()
	cf.send(id, secret)
	cf.waitIdle(id)
	waitFor(t, "turn end audit", func() bool { return strings.Contains(cf.logs.String(), "chat-turn-end") })
	cf.send(id, secret)
	cf.waitIdle(id)
	cf.post("/api/chat/stop", map[string]any{"id": id}, cf.cookie)
	cf.post("/api/chat/delete", map[string]any{"id": id}, cf.cookie)
	logs := cf.logs.String()
	for _, want := range []string{"action=chat-new", "action=chat-send", "action=chat-delete", "action=chat-turn-end", "chat=" + id, "length=31", "result=ok", "durationMs="} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %q:\n%s", want, logs)
		}
	}
	for _, leak := range []string{secret, "swordfish", reply, "penguins", "marmalade"} {
		if strings.Contains(logs, leak) {
			t.Errorf("log leaks %q", leak)
		}
	}
}

func TestStoppedTurnIsAuditedAsAStopAndAnError(t *testing.T) {
	cf := newChatFixture(t, hangsUntilCancelled(initLine()))
	id := cf.newChat()
	cf.send(id, "x")
	cf.post("/api/chat/stop", map[string]any{"id": id}, cf.cookie)
	waitFor(t, "turn end audit", func() bool { return strings.Contains(cf.logs.String(), "chat-turn-end") })
	logs := cf.logs.String()
	containsAll(t, logs, "action=chat-stop", "result=error", "reason=stopped")
}

func TestReadingChatNeverKeepsTheSessionAlive(t *testing.T) {
	cf := newChatFixture(t, answers())
	id := cf.newChat()
	cookie := cf.session("nPHONE")
	before, _ := cf.sessions.Get(cookie, "nPHONE", false)
	cf.clock.Advance(10 * time.Minute)
	for _, path := range []string{"/api/chat", "/api/chat/messages?id=" + id} {
		if rec := cf.get(path, withCookie(cookie)); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
	if after, _ := cf.sessions.Get(cookie, "nPHONE", false); !after.LastSeen.Equal(before.LastSeen) {
		t.Fatal("a background chat read counted as activity")
	}
	cf.post("/api/chat/send", map[string]any{"id": id, "text": "x"}, withCookie(cookie))
	if after, _ := cf.sessions.Get(cookie, "nPHONE", false); !after.LastSeen.After(before.LastSeen) {
		t.Fatal("sending a message did not count as activity")
	}
}

func TestTheChatStreamSaysLockedWhenTheSessionEnds(t *testing.T) {
	cf := newChatFixture(t, answers())
	cf.app.heartbeat = 30 * time.Millisecond
	id := cf.newChat()
	es := cf.stream(id)
	es.chatEvent()
	cf.clock.Advance(sessionIdle + time.Minute)
	for i := 0; i < 20; i++ {
		if name, _ := es.chatEvent(); name == "locked" {
			return
		}
	}
	t.Fatal("no locked event")
}
