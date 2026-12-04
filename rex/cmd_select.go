package main

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
)

const (
	iosSelectBudget  = 8 * time.Second
	iosPerformLimit  = 5 * time.Second
	codeNoIOS        = "no_ios_client"
	codeUnanswered   = "ios_unanswered"
	codeOtherIOS     = "other_ios_client"
	codeAmbiguousIOS = "ambiguous_ios_client"
)

var nodeRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func init() {
	register("ios select", commandSpec{remote: true, budget: fixedBudget(iosSelectBudget), run: runIOSSelect})
}

// runIOSSelect asks the iOS app on one Tailscale device to show a session. It
// makes one attempt and never guesses; the caller does any waiting.
func runIOSSelect(ctx context.Context, args []string, io streams) error {
	p, err := parseArgs(args, map[string]flagKind{"session": flagValue, "window": flagValue, "node": flagValue}, 0)
	if err != nil {
		return err
	}
	session, window := p.Value("session"), p.Value("window")
	node := p.Value("node")
	if !nodeRE.MatchString(node) {
		return usagef("expected --node <tailscale device name>")
	}
	if !validPrefixedID(session, "session") || (window != "" && !validPrefixedID(window, "window")) {
		return usagef("expected --session session:<id> and optionally --window window:<id>")
	}
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	var out struct {
		Clients []struct {
			ID   string `json:"client_id"`
			Info struct {
				Kind     string `json:"kind"`
				Platform string `json:"platform"`
			} `json:"info"`
			Principal struct {
				Kind string `json:"kind"`
				Node string `json:"node"`
			} `json:"principal"`
			State string `json:"connection_state"`
		} `json:"clients"`
	}
	if err := c.Call(ctx, "client.list", map[string]any{"kinds": []string{"app"}}, &out); err != nil {
		return err
	}
	var found []string
	others := 0
	for _, cl := range out.Clients {
		if cl.Info.Kind != "app" || cl.Info.Platform != "ios" || cl.State == "lost" {
			continue
		}
		if cl.Principal.Kind == "tailscale" && strings.EqualFold(cl.Principal.Node, node) {
			found = append(found, cl.ID)
		} else {
			others++
		}
	}
	switch {
	case len(found) == 0 && others > 0:
		return failf(codeOtherIOS, "an iOS app is connected to this rex server, but not from that device")
	case len(found) == 0:
		return failf(codeNoIOS, "no iOS app is connected to this rex server")
	case len(found) > 1:
		return failf(codeAmbiguousIOS, "%d iOS apps on that device are connected to this rex server", len(found))
	}
	target := map[string]string{"session_id": session}
	if window != "" {
		target["window_id"] = window
	}
	var done struct {
		By string `json:"performed_by"`
	}
	if err := c.Call(ctx, "client.perform", map[string]any{
		"client_id": found[0], "action": "session.select", "args": target, "origin": "api",
		"session_id": session, "timeout_ms": int(iosPerformLimit / time.Millisecond),
	}, &done); err != nil {
		var refused *apiError
		if !errors.As(err, &refused) {
			// Sent, and no answer: the app may still do it.
			return failf(codeUnanswered, "the iOS app did not answer")
		}
		return err
	}
	if done.By != found[0] {
		return failf("unexpected_client", "another client answered")
	}
	return emit(io.stdout, map[string]any{"id": "cli:ios:select", "result": map[string]any{"type": "ios_selected", "session_id": session}})
}
