package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultChatClaude = "/home/agent/.local/bin/claude"
	chatSystemPrompt  = "You are answering the operator in the agent chat of the broker web app, on his phone or desktop. Answer directly and keep it short unless he asks for depth. You are one of several agent sessions on this box. To see the others run: herdr agent list, herdr workspace list, and herdr pane read PANE --source recent-unwrapped --lines 200. To search what past sessions did, grep the transcripts under ~/.claude/projects. Replies render as simple markdown without links or images, so write URLs out in full."
	chatRexPrompt     = "You are answering the operator in the agent chat of the broker web app, on his phone or desktop. Answer directly and keep it short unless he asks for depth. You are one of several agent sessions on this box. To see the others run: rex ls --json, rex block ls -s SESSION --json, and rex capture -s SESSION -b BLOCK --trim --unwrap, which prints the whole scrollback, so keep only the last 200 lines. To search what past sessions did, grep the transcripts under ~/.claude/projects. Replies render as simple markdown without links or images, so write URLs out in full."
	chatLineMax       = 8 << 20
	chatStderrKeep    = 4 << 10
	chatSummaryMax    = 120
	chatToolMax       = 64
	chatErrorMax      = 300
	chatActivitiesMax = 500
	chatNoAnswer      = "agent did not answer"
)

var (
	chatTargetRE   = regexp.MustCompile(`^([A-Za-z0-9_][A-Za-z0-9_.-]*@)?[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	chatClaudeRE   = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	chatSummaryKey = []string{"description", "command", "file_path", "pattern", "prompt"}
)

func validChatTarget(s string) bool { return len(s) <= 64 && chatTargetRE.MatchString(s) }

func validChatClaude(s string) bool {
	return strings.HasPrefix(s, "/") && len(s) <= 256 && chatClaudeRE.MatchString(s)
}

type ChatSpec struct {
	SessionID string
	Resume    bool
	Prompt    string
}

type ChatRunner interface {
	Run(ctx context.Context, spec ChatSpec, stdout io.Writer) (stderr string, err error)
	Kill(ctx context.Context, sessionID string) error
}

var chatSSHOptions = []string{
	"-T", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "ForwardAgent=no", "-o", "ForwardX11=no",
	"-o", "ClearAllForwardings=yes", "-o", "PermitLocalCommand=no",
}

type sshChatRunner struct {
	bin    string
	target string
	claude string
	prompt string
}

func newSSHChatRunner(target, claude string) *sshChatRunner {
	return &sshChatRunner{bin: sshBin, target: target, claude: claude, prompt: chatSystemPrompt}
}

// WithMux tells the agent which multiplexer its sibling sessions live in, so the
// chat prompt names commands that exist there.
func (r *sshChatRunner) WithMux(mux string) *sshChatRunner {
	if mux == muxRex {
		r.prompt = chatRexPrompt
	}
	return r
}

func sshCommandArgs(target string, remote ...string) []string {
	return append(append(slices.Clone(chatSSHOptions), target, "--"), remote...)
}

func (r *sshChatRunner) sshArgs(remote ...string) []string {
	return sshCommandArgs(r.target, remote...)
}

func (r *sshChatRunner) argv(spec ChatSpec) []string {
	session := "--session-id"
	if spec.Resume {
		session = "--resume"
	}
	return r.sshArgs(
		r.claude, "-p", "--output-format", "stream-json", "--verbose", "--include-partial-messages",
		session, spec.SessionID, "--append-system-prompt", "'"+r.prompt+"'",
	)
}

func (r *sshChatRunner) killArgv(sessionID string) []string {
	return r.sshArgs("/usr/bin/pkill", "-TERM", "-f", "--", sessionID)
}

func (r *sshChatRunner) Run(ctx context.Context, spec ChatSpec, stdout io.Writer) (string, error) {
	if !validChatTarget(r.target) || !validChatClaude(r.claude) || !validChatID(spec.SessionID) {
		return "", errors.New("chat is misconfigured")
	}
	cmd := exec.CommandContext(ctx, r.bin, r.argv(spec)...)
	cmd.Env = childEnv()
	cmd.Stdin = strings.NewReader(spec.Prompt)
	cmd.Stdout = stdout
	stderr := &tailBuffer{max: chatStderrKeep}
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	return string(stderr.buf), err
}

func (r *sshChatRunner) Kill(ctx context.Context, sessionID string) error {
	if !validChatTarget(r.target) || !validChatID(sessionID) {
		return errors.New("chat is misconfigured")
	}
	cmd := exec.CommandContext(ctx, r.bin, r.killArgv(sessionID)...)
	cmd.Env = childEnv()
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return nil
	}
	return err
}

type chatBlock struct {
	Text string
	Tool *ChatActivity
}

type chatLine struct {
	Kind       string
	Text       string
	Blocks     []chatBlock
	IsError    bool
	Result     string
	DurationMs int64
}

const (
	lineInit      = "init"
	lineDelta     = "delta"
	lineAssistant = "assistant"
	lineResult    = "result"
	lineOther     = "other"
)

func parseChatLine(line []byte) (chatLine, bool) {
	var raw struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		Event   struct {
			Type  string `json:"type"`
			Delta struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
		} `json:"event"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		IsError    bool    `json:"is_error"`
		Result     string  `json:"result"`
		DurationMs float64 `json:"duration_ms"`
	}
	if json.Unmarshal(line, &raw) != nil || raw.Type == "" {
		return chatLine{}, false
	}
	switch raw.Type {
	case "system":
		if raw.Subtype == "init" {
			return chatLine{Kind: lineInit}, true
		}
	case "stream_event":
		if raw.Event.Type == "content_block_delta" && raw.Event.Delta.Type == "text_delta" {
			return chatLine{Kind: lineDelta, Text: cleanChatText(raw.Event.Delta.Text)}, true
		}
	case "assistant":
		var content []struct {
			Type  string         `json:"type"`
			Text  string         `json:"text"`
			Name  string         `json:"name"`
			Input map[string]any `json:"input"`
		}
		_ = json.Unmarshal(raw.Message.Content, &content)
		out := chatLine{Kind: lineAssistant}
		for _, b := range content {
			switch b.Type {
			case "text":
				out.Blocks = append(out.Blocks, chatBlock{Text: cleanChatText(b.Text)})
			case "tool_use":
				out.Blocks = append(out.Blocks, chatBlock{Tool: &ChatActivity{Tool: clip(oneLine(b.Name), chatToolMax), Summary: toolSummary(b.Input)}})
			}
		}
		return out, true
	case "result":
		return chatLine{Kind: lineResult, IsError: raw.IsError || (raw.Subtype != "" && raw.Subtype != "success"), Result: cleanChatText(raw.Result), DurationMs: int64(raw.DurationMs)}, true
	}
	return chatLine{Kind: lineOther}, true
}

func toolSummary(input map[string]any) string {
	for _, key := range chatSummaryKey {
		if s, ok := input[key].(string); ok {
			if summary := oneLine(s); summary != "" {
				return clip(summary, chatSummaryMax)
			}
		}
	}
	return ""
}

func scanLines(r io.Reader, limit int, fn func([]byte)) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var line []byte
	skipping := false
	for {
		part, more, err := br.ReadLine()
		if !skipping {
			if len(line)+len(part) > limit {
				skipping, line = true, nil
			} else {
				line = append(line, part...)
			}
		}
		if !more {
			if !skipping && len(line) > 0 {
				fn(line)
			}
			skipping, line = false, line[:0]
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func clipBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

func chatErrorText(stderr string) string {
	text := oneLine(stderr)
	if text == "" {
		return chatNoAnswer
	}
	if r := []rune(text); len(r) > chatErrorMax {
		return "…" + string(r[len(r)-chatErrorMax:])
	}
	return text
}
