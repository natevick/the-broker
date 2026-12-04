package main

import (
	"context"
	"encoding/json"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	herdrCreateTimeout = 15 * time.Second
	herdrAgentReadyMs  = 60000
	herdrStartTimeout  = 75 * time.Second
	herdrPromptTimeout = 15 * time.Second
	herdrDetailLimit   = 200
	agentNameMax       = 32

	stepWorkspace = "workspace"
	stepAgent     = "agent"
	stepPrompt    = "prompt"
)

var (
	herdrAgentKinds = []string{"pi", "claude", "codex", "gemini", "cursor", "devin", "agy", "cline", "omp", "mastracode", "opencode", "copilot", "kimi", "kiro", "droid", "amp", "grok", "hermes", "kilo", "qodercli", "qwen", "letta", "maki", "muse"}
	herdrErrorCode  = regexp.MustCompile(`^[a-z0-9_]{1,48}$`)
	nameJunk        = regexp.MustCompile(`[^a-z0-9]+`)
)

type SessionSpec struct {
	Machine string
	Label   string
	Cwd     string
	Kind    string
	Prompt  string
}

type stepError struct {
	Step   string
	Detail string
	Code   string
	Pane   string
}

func (e *stepError) Error() string { return e.Step + " step failed: " + e.Detail }

func (h *Herdr) StartSession(ctx context.Context, spec SessionSpec) (string, error) {
	pane, err := h.startSession(ctx, spec, nil)
	return pane.Pane, err
}

// startedPane is where a session opened. Session and Window are the
// multiplexer's own ids, empty when its reply named none.
type startedPane struct {
	Pane    string
	Session string
	Window  string
}

func (h *Herdr) startSession(ctx context.Context, spec SessionSpec, gate func(step string) error) (startedPane, error) {
	created, stderr, err := h.exec(ctx, herdrCreateTimeout, spec.Machine, "workspace", "create", "--cwd", spec.Cwd, "--label", spec.Label, "--no-focus")
	if err != nil {
		return startedPane{}, &stepError{Step: stepWorkspace, Detail: herdrDetail(stderr, err)}
	}
	pane, openedIn, ok := parseCreatedPane(created)
	if !ok {
		return startedPane{}, &stepError{Step: stepWorkspace, Detail: "the workspace may have been created, but " + h.mux + "'s reply named no pane"}
	}
	at := startedPane{Pane: pane}
	at.Session, at.Window = parseCreatedHome(created)
	if openedIn != path.Clean(spec.Cwd) {
		return at, &stepError{Step: stepWorkspace, Pane: pane, Detail: h.mux + " opened " + clip(cleanLine(openedIn), cwdMax) + " instead — does the directory exist?"}
	}
	if gate != nil {
		if err := gate(stepAgent); err != nil {
			return at, &stepError{Step: stepAgent, Detail: err.Error(), Pane: pane}
		}
	}
	_, stderr, err = h.exec(ctx, herdrStartTimeout, spec.Machine, "agent", "start", agentName(spec.Label, pane), "--kind", spec.Kind, "--pane", pane, "--timeout", strconv.Itoa(herdrAgentReadyMs))
	if err != nil {
		return at, &stepError{Step: stepAgent, Detail: herdrDetail(stderr, err), Code: herdrCode(stderr), Pane: pane}
	}
	if spec.Prompt == "" {
		return at, nil
	}
	if gate != nil {
		if err := gate(stepPrompt); err != nil {
			return at, &stepError{Step: stepPrompt, Detail: err.Error(), Pane: pane}
		}
	}
	return at, h.PromptAgent(ctx, spec.Machine, pane, spec.Prompt)
}

func (h *Herdr) PromptAgent(ctx context.Context, machine, pane, text string) error {
	_, stderr, err := h.exec(ctx, herdrPromptTimeout, machine, "agent", "prompt", pane, text)
	if err != nil {
		return &stepError{Step: stepPrompt, Detail: herdrDetail(stderr, err), Pane: pane}
	}
	return nil
}

func parseCreatedPane(raw []byte) (pane, cwd string, ok bool) {
	var wrap struct {
		Result struct {
			RootPane struct {
				PaneID string `json:"pane_id"`
				Cwd    string `json:"cwd"`
			} `json:"root_pane"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &wrap) != nil || !validHerdrID(wrap.Result.RootPane.PaneID) {
		return "", "", false
	}
	return wrap.Result.RootPane.PaneID, wrap.Result.RootPane.Cwd, true
}

func parseCreatedHome(raw []byte) (session, window string) {
	var wrap struct {
		Result struct {
			RootPane struct {
				Session string `json:"workspace_id"`
				Window  string `json:"tab_id"`
			} `json:"root_pane"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &wrap) != nil || !validHerdrID(wrap.Result.RootPane.Session) {
		return "", ""
	}
	if session, window = wrap.Result.RootPane.Session, wrap.Result.RootPane.Window; !validHerdrID(window) {
		window = ""
	}
	return session, window
}

type herdrErrorReply struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func parseHerdrError(stderr []byte) (herdrErrorReply, bool) {
	var reply herdrErrorReply
	ok := json.Unmarshal([]byte(strings.TrimSpace(string(stderr))), &reply) == nil && herdrErrorCode.MatchString(reply.Error.Code)
	return reply, ok
}

func herdrCode(stderr []byte) string {
	reply, ok := parseHerdrError(stderr)
	if !ok {
		return ""
	}
	return reply.Error.Code
}

func herdrDetail(stderr []byte, cause error) string {
	if reply, ok := parseHerdrError(stderr); ok {
		return clip(reply.Error.Code+": "+cleanLine(reply.Error.Message), herdrDetailLimit)
	}
	return cause.Error()
}

func agentName(label, pane string) string {
	suffix := strings.Trim(nameJunk.ReplaceAllString(strings.ToLower(pane), "-"), "-")
	suffix = suffix[max(0, len(suffix)-12):]
	base := strings.Trim(nameJunk.ReplaceAllString(strings.ToLower(label), "-"), "-")
	if base == "" || base[0] < 'a' || base[0] > 'z' {
		base = "s-" + base
	}
	room := agentNameMax - 1 - len(suffix)
	base = strings.TrimRight(base[:min(len(base), room)], "-")
	return base + "-" + suffix
}
