package main

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"
)

const (
	focusBudget  = 2500 * time.Millisecond
	performLimit = 1500 * time.Millisecond
)

func init() {
	register("agent focus", commandSpec{remote: true, budget: fixedBudget(focusBudget), caller: 3 * time.Second, run: runAgentFocus})
	register("agent back", commandSpec{budget: fixedBudget(focusBudget), run: runAgentBack})
}

func runAgentFocus(ctx context.Context, args []string, io streams) error {
	p, err := parseArgs(args, map[string]flagKind{"platform": flagValue}, 1)
	if err != nil {
		return err
	}
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	ref, err := c.resolveAttached(ctx, p.Positional[0])
	if err != nil {
		return err
	}
	apps, err := c.focusBlock(ctx, ref, p.Value("platform"))
	if err != nil {
		return err
	}
	return emit(io.stdout, map[string]any{"id": "cli:agent:focus", "result": map[string]any{"type": "agent_focused", "pane_id": ref.Block, "apps": apps}})
}

func (c *Client) focusBlock(ctx context.Context, ref blockRef, platform string) ([]string, error) {
	err := c.Call(ctx, "session.focus_block", map[string]string{"session_id": ref.Session, "block_id": ref.Block}, nil)
	if isAPICode(err, "not_found") {
		return nil, failf("pane_not_found", "pane is not shown in any window")
	}
	if err != nil {
		return nil, err
	}
	return c.askAppsToShow(ctx, ref, platform), nil
}

// askAppsToShow returns the apps that said they switched. An empty platform asks
// every app.
func (c *Client) askAppsToShow(ctx context.Context, ref blockRef, platform string) []string {
	action := map[string]string{"session_id": ref.Session}
	if ref.Window != "" {
		action["window_id"] = ref.Window
	}
	return c.askApps(ctx, nil, platform, map[string]any{
		"action": "session.select", "args": action, "origin": "cli", "session_id": ref.Session, "block_id": ref.Block,
	})
}

// runAgentBack asks the apps that agent focus switched to go back to the pane
// they were showing, which may be on another rex server.
func runAgentBack(ctx context.Context, args []string, io streams) error {
	p, err := parseArgs(args, map[string]flagKind{"client": flagRepeat}, 0)
	if err != nil {
		return err
	}
	only := p.Values("client")
	if len(only) == 0 || slices.ContainsFunc(only, func(id string) bool { return !validPrefixedID(id, "client") }) {
		return usagef("expected --client CLIENT_ID, at least once")
	}
	c, err := connect(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	apps := c.askApps(ctx, only, "", map[string]any{"action": "client.navigate.back", "origin": "cli"})
	if len(apps) == 0 {
		return failf("no_app", "no app went back")
	}
	return emit(io.stdout, map[string]any{"id": "cli:agent:back", "result": map[string]any{"type": "agent_back", "apps": apps}})
}

func (c *Client) askApps(ctx context.Context, only []string, platform string, request map[string]any) []string {
	var clients struct {
		Clients []struct {
			ID   string `json:"client_id"`
			Info struct {
				Kind     string `json:"kind"`
				Platform string `json:"platform"`
			} `json:"info"`
			State string `json:"connection_state"`
		} `json:"clients"`
	}
	agreed := []string{}
	if c.Call(ctx, "client.list", nil, &clients) != nil {
		return agreed
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, cl := range clients.Clients {
		if cl.Info.Kind != "app" || cl.State != "connected" || (only != nil && !slices.Contains(only, cl.ID)) {
			continue
		}
		if platform != "" && cl.Info.Platform != platform {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			pctx, cancel := context.WithTimeout(ctx, performLimit)
			defer cancel()
			req := maps.Clone(request)
			req["client_id"], req["timeout_ms"] = cl.ID, int(performLimit/time.Millisecond)
			if c.Call(pctx, "client.perform", req, nil) == nil {
				mu.Lock()
				agreed = append(agreed, cl.ID)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return agreed
}
