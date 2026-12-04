package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const chatTestID = "11111111-2222-4333-8444-555555555555"

var hardenedSSH = []string{"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes", "-o", "PermitLocalCommand=no"}

func TestChatArgvForTheFirstTurnAndForAResume(t *testing.T) {
	r := newSSHChatRunner("agent-local", "/home/agent/.local/bin/claude")
	prompt := "'" + chatSystemPrompt + "'"
	tail := []string{"agent-local", "--", "/home/agent/.local/bin/claude", "-p", "--output-format", "stream-json", "--verbose", "--include-partial-messages", "--session-id", chatTestID, "--append-system-prompt", prompt}
	first := append(slices.Clone(hardenedSSH), tail...)
	if got := r.argv(ChatSpec{SessionID: chatTestID, Prompt: "ignored"}); !slices.Equal(got, first) {
		t.Fatalf("first turn\n got %q\nwant %q", got, first)
	}
	resume := slices.Clone(first)
	resume[slices.Index(resume, "--session-id")] = "--resume"
	if got := r.argv(ChatSpec{SessionID: chatTestID, Resume: true}); !slices.Equal(got, resume) {
		t.Fatalf("resume\n got %q\nwant %q", got, resume)
	}
}

func TestChatKillArgvIsOneFixedPkillWithOnlyTheSessionIDVarying(t *testing.T) {
	r := newSSHChatRunner("agent-local", defaultChatClaude)
	want := append(slices.Clone(hardenedSSH), "agent-local", "--", "/usr/bin/pkill", "-TERM", "-f", "--", chatTestID)
	if got := r.killArgv(chatTestID); !slices.Equal(got, want) {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestTheSSHRunnerKillRunsPkillAndTreatsNoMatchAsDone(t *testing.T) {
	r := scriptRunner(t, `printf '%s\n' "$@" > $DIR/argv
exit 1`)
	if err := r.Kill(context.Background(), chatTestID); err != nil {
		t.Fatalf("pkill finding nothing is not a failure: %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(filepath.Dir(r.bin), "argv"))
	if want := strings.Join(r.killArgv(chatTestID), "\n") + "\n"; string(got) != want {
		t.Fatalf("argv\n%s\nwant\n%s", got, want)
	}
	failing := scriptRunner(t, "exit 255")
	if err := failing.Kill(context.Background(), chatTestID); err == nil {
		t.Fatal("an ssh failure was reported as success")
	}
	hanging := scriptRunner(t, "exec sleep 60")
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	if err := hanging.Kill(ctx, chatTestID); err == nil || time.Since(started) > 5*time.Second {
		t.Fatalf("a hung kill was not cut off: %v after %v", err, time.Since(started))
	}
}

func TestTheSSHRunnerKillRefusesAnUnvalidatedSessionOrTarget(t *testing.T) {
	for _, r := range []*sshChatRunner{
		{bin: "/nonexistent", target: "agent-local", claude: defaultChatClaude},
		{bin: "/nonexistent", target: "-oProxyCommand=x", claude: defaultChatClaude},
	} {
		id := "x; reboot"
		if r.target != "agent-local" {
			id = chatTestID
		}
		if err := r.Kill(context.Background(), id); err == nil || !strings.Contains(err.Error(), "misconfigured") {
			t.Errorf("%+v %q: %v", r, id, err)
		}
	}
}

func TestTheRexChatPromptNamesRexCommandsAndSurvivesTheRemoteShell(t *testing.T) {
	if strings.ContainsAny(chatRexPrompt, "'\\\n\r") {
		t.Fatalf("the rex system prompt carries a quote, backslash or newline: %q", chatRexPrompt)
	}
	if strings.Contains(chatRexPrompt, "herdr") || !strings.Contains(chatRexPrompt, "rex capture") {
		t.Fatalf("the rex system prompt should name rex commands only: %q", chatRexPrompt)
	}
	for mux, want := range map[string]string{muxHerdr: chatSystemPrompt, muxRex: chatRexPrompt} {
		argv := newSSHChatRunner("agent-local", defaultChatClaude).WithMux(mux).argv(ChatSpec{SessionID: chatTestID})
		if last := argv[len(argv)-1]; last != "'"+want+"'" {
			t.Errorf("mux %s: the prompt element is %q", mux, last)
		}
	}
}

func TestTheSystemPromptSurvivesTheRemoteShell(t *testing.T) {
	if strings.ContainsAny(chatSystemPrompt, "'\\\n\r") {
		t.Fatalf("the system prompt carries a quote, backslash or newline: %q", chatSystemPrompt)
	}
	argv := newSSHChatRunner("agent-local", defaultChatClaude).argv(ChatSpec{SessionID: chatTestID})
	last := argv[len(argv)-1]
	if !strings.HasPrefix(last, "'") || !strings.HasSuffix(last, "'") || strings.Count(last, "'") != 2 {
		t.Fatalf("the prompt element is not one single-quoted word: %q", last)
	}
}

func TestChatTargetAndClaudePathValidation(t *testing.T) {
	for _, ok := range []string{"agent-local", "agent.local", "agent_1", "agent@agent-local", "a", "_x"} {
		if !validChatTarget(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "-oProxyCommand=x", "-x", "a b", "a;b", "a$(id)", "a@b@c", "@host", "user@", "user@-x", "a/b", "a\nb", "agent'", strings.Repeat("a", 65)} {
		if validChatTarget(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, ok := range []string{"/home/agent/.local/bin/claude", "/usr/bin/claude", "/opt/claude-2.1/bin/claude_x"} {
		if !validChatClaude(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "claude", "./claude", "/a b", "/a;b", "/a$(id)", "/a'b", "/a\nb", "~/claude", "/a`b`"} {
		if validChatClaude(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestChatConfigReadsAndValidatesItsTwoVariables(t *testing.T) {
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }
	c, err := loadConfig(env(nil), "/home/x")
	if err != nil || c.ChatSSH != "" || c.ChatClaude != defaultChatClaude {
		t.Fatalf("%+v %v", c, err)
	}
	c, err = loadConfig(env(map[string]string{"BROKER_WEB_CHAT_SSH": " agent-local ", "BROKER_WEB_CHAT_CLAUDE": "/opt/claude"}), "/home/x")
	if err != nil || c.ChatSSH != "agent-local" || c.ChatClaude != "/opt/claude" {
		t.Fatalf("%+v %v", c, err)
	}
	for _, kv := range []map[string]string{
		{"BROKER_WEB_CHAT_SSH": "-oProxyCommand=x"},
		{"BROKER_WEB_CHAT_SSH": "a b"},
		{"BROKER_WEB_CHAT_CLAUDE": "claude"},
		{"BROKER_WEB_CHAT_CLAUDE": "/a;rm"},
	} {
		if _, err := loadConfig(env(kv), "/home/x"); err == nil {
			t.Errorf("%v accepted", kv)
		}
	}
}

func TestParseChatLineReadsEachKindOfStreamLine(t *testing.T) {
	cases := []struct {
		name string
		line string
		want chatLine
		ok   bool
	}{
		{"init", `{"type":"system","subtype":"init","session_id":"s"}`, chatLine{Kind: lineInit}, true},
		{"other system", `{"type":"system","subtype":"hook_started"}`, chatLine{Kind: lineOther}, true},
		{"text delta", `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"hel"}}}`, chatLine{Kind: lineDelta, Text: "hel"}, true},
		{"json delta", `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{"}}}`, chatLine{Kind: lineOther}, true},
		{"thinking delta", `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"hm"}}}`, chatLine{Kind: lineOther}, true},
		{"message start", `{"type":"stream_event","event":{"type":"message_start"}}`, chatLine{Kind: lineOther}, true},
		{"tool result", `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"x"}]}}`, chatLine{Kind: lineOther}, true},
		{"tool result as a string", `{"type":"user","message":{"content":"plain"}}`, chatLine{Kind: lineOther}, true},
		{"rate limit", `{"type":"rate_limit_event"}`, chatLine{Kind: lineOther}, true},
		{"assistant text", `{"type":"assistant","message":{"content":[{"type":"text","text":"Hi\u202e there"}]}}`, chatLine{Kind: lineAssistant, Blocks: []chatBlock{{Text: "Hi there"}}}, true},
		{"result", `{"type":"result","subtype":"success","is_error":false,"result":"done","duration_ms":1500.4}`, chatLine{Kind: lineResult, Result: "done", DurationMs: 1500}, true},
		{"error result", `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"boom"}`, chatLine{Kind: lineResult, IsError: true, Result: "boom"}, true},
		{"not json", `WARN mcp server failed to start`, chatLine{}, false},
		{"json without type", `{"hello":1}`, chatLine{}, false},
		{"json array", `[1,2]`, chatLine{}, false},
	}
	for _, c := range cases {
		got, ok := parseChatLine([]byte(c.line))
		if ok != c.ok || !slicesEqualBlocks(got.Blocks, c.want.Blocks) || got.Kind != c.want.Kind || got.Text != c.want.Text || got.IsError != c.want.IsError || got.Result != c.want.Result || got.DurationMs != c.want.DurationMs {
			t.Errorf("%s: got %+v %v, want %+v %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func slicesEqualBlocks(a, b []chatBlock) bool {
	return slices.EqualFunc(a, b, func(x, y chatBlock) bool {
		if (x.Tool == nil) != (y.Tool == nil) || x.Text != y.Text {
			return false
		}
		return x.Tool == nil || *x.Tool == *y.Tool
	})
}

func TestToolUseBecomesAnActivityWithAOneLineSummary(t *testing.T) {
	long := strings.Repeat("x", 300)
	cases := []struct {
		input   string
		summary string
	}{
		{`{"description":"List files","command":"ls -la"}`, "List files"},
		{`{"command":"ls\n  -la\t/tmp"}`, "ls -la /tmp"},
		{`{"description":"  ","command":"pwd"}`, "pwd"},
		{`{"file_path":"/home/agent/notes.md","pattern":"x"}`, "/home/agent/notes.md"},
		{`{"pattern":"TODO.*fix"}`, "TODO.*fix"},
		{`{"prompt":"summarise the repo"}`, "summarise the repo"},
		{`{"command":"` + long + `"}`, strings.Repeat("x", chatSummaryMax)},
		{`{"command":42,"unrelated":"x"}`, ""},
		{`{}`, ""},
	}
	for _, c := range cases {
		line := `{"type":"assistant","message":{"content":[{"type":"text","text":"on it"},{"type":"tool_use","id":"t1","name":"Bash","input":` + c.input + `}]}}`
		got, ok := parseChatLine([]byte(line))
		if !ok || len(got.Blocks) != 2 || got.Blocks[0].Text != "on it" || got.Blocks[1].Tool == nil || got.Blocks[1].Tool.Tool != "Bash" || got.Blocks[1].Tool.Summary != c.summary {
			t.Errorf("%s: %+v", c.input, got)
		}
	}
}

func TestScanLinesSkipsBlankLinesAndOverlongOnesAndKeepsTheRest(t *testing.T) {
	huge := strings.Repeat("a", 5<<20)
	in := "one\n\n" + huge + "\r\ntwo\n" + strings.Repeat("b", 2048) + "\nthree"
	var got []string
	err := scanLines(strings.NewReader(in), 4<<20, func(l []byte) { got = append(got, string(l)) })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || got[0] != "one" || got[1] != "two" || len(got[2]) != 2048 || got[3] != "three" {
		t.Fatalf("%d lines", len(got))
	}
	got = nil
	scanLines(strings.NewReader(huge+"\n"), 8<<20, func(l []byte) { got = append(got, string(l)) })
	if len(got) != 1 || len(got[0]) != len(huge) {
		t.Fatalf("a line under the limit was dropped: %d", len(got))
	}
}

func TestChatErrorTextIsACleanedTail(t *testing.T) {
	if got := chatErrorText(" \n\t "); got != chatNoAnswer {
		t.Fatal(got)
	}
	if got := chatErrorText("ssh: connect to host x port 22:\n\tConnection refused\x1b[31m\n"); got != "ssh: connect to host x port 22: Connection refused[31m" {
		t.Fatalf("%q", got)
	}
	long := strings.Repeat("noise ", 200) + "the end"
	got := chatErrorText(long)
	if !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, "the end") || len([]rune(got)) != chatErrorMax+1 {
		t.Fatalf("%q", got)
	}
}

func scriptRunner(t *testing.T, body string) *sshChatRunner {
	t.Helper()
	dir := shortTempDir(t)
	path := filepath.Join(dir, "fakessh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+strings.ReplaceAll(body, "$DIR", dir)+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return &sshChatRunner{bin: path, target: "agent-local", claude: defaultChatClaude}
}

func TestTheSSHRunnerSendsThePromptOnStdinWithAFilteredEnvAndStreamsStdout(t *testing.T) {
	t.Setenv("BW_CHAT_SECRET_TOKEN", "hunter2")
	t.Setenv("HERDR_SOCKET_PATH", "/x")
	r := scriptRunner(t, `printf '%s\n' "$@" > $DIR/argv
cat > $DIR/stdin
env > $DIR/env
echo '{"type":"result","subtype":"success","result":"ok"}'
echo 'warn on stderr' >&2`)
	dir := filepath.Dir(r.bin)
	prompt := "line one\n$(touch pwned) 'quoted' \"x\"\n" + strings.Repeat("p", 1<<20)
	var out bytes.Buffer
	stderr, err := r.Run(context.Background(), ChatSpec{SessionID: chatTestID, Resume: true, Prompt: prompt}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(stderr) != "warn on stderr" || !strings.Contains(out.String(), `"result":"ok"`) {
		t.Fatalf("stdout %q stderr %q", out.String(), stderr)
	}
	gotArgv, _ := os.ReadFile(filepath.Join(dir, "argv"))
	if want := strings.Join(r.argv(ChatSpec{SessionID: chatTestID, Resume: true}), "\n") + "\n"; string(gotArgv) != want {
		t.Fatalf("argv\n%s\nwant\n%s", gotArgv, want)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "stdin")); string(got) != prompt {
		t.Fatalf("stdin held %d bytes, want %d", len(got), len(prompt))
	}
	gotEnv, _ := os.ReadFile(filepath.Join(dir, "env"))
	if strings.Contains(string(gotEnv), "BW_CHAT_SECRET_TOKEN") || !strings.Contains(string(gotEnv), "HERDR_SOCKET_PATH=/x") {
		t.Fatalf("child env %q", gotEnv)
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
		t.Fatal("the prompt reached a shell")
	}
}

func TestTheSSHRunnerReportsAFailureWithItsStderr(t *testing.T) {
	r := scriptRunner(t, "echo 'Permission denied (publickey)' >&2\nexit 255")
	stderr, err := r.Run(context.Background(), ChatSpec{SessionID: chatTestID, Prompt: "x"}, &bytes.Buffer{})
	if err == nil || !strings.Contains(stderr, "Permission denied") {
		t.Fatalf("%q %v", stderr, err)
	}
}

func TestTheSSHRunnerIsKilledWhenItsContextIsCancelled(t *testing.T) {
	r := scriptRunner(t, "exec sleep 60")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := r.Run(ctx, ChatSpec{SessionID: chatTestID, Prompt: "x"}, &bytes.Buffer{})
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a killed process reported success")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not stop the process")
	}
}

func TestTheSSHRunnerRefusesAnUnvalidatedSessionTargetOrPath(t *testing.T) {
	for _, r := range []*sshChatRunner{
		{bin: "/nonexistent", target: "-oProxyCommand=x", claude: defaultChatClaude},
		{bin: "/nonexistent", target: "agent-local", claude: "claude; rm"},
	} {
		if _, err := r.Run(context.Background(), ChatSpec{SessionID: chatTestID}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "misconfigured") {
			t.Errorf("%+v: %v", r, err)
		}
	}
	r := newSSHChatRunner("agent-local", defaultChatClaude)
	r.bin = "/nonexistent"
	if _, err := r.Run(context.Background(), ChatSpec{SessionID: "x; reboot"}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "misconfigured") {
		t.Fatal(err)
	}
}
