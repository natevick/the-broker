package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func typeInto(t *testing.T, c *Client, ctx context.Context, b createdBlock, text string) {
	t.Helper()
	if err := c.Terminal(ctx, b.Session, b.Block, "write", map[string]string{"data": text}, nil); err != nil {
		t.Fatal(err)
	}
}

func screenText(t *testing.T, c *Client, ctx context.Context, b createdBlock) string {
	t.Helper()
	var out struct {
		Content string `json:"content"`
	}
	if err := c.Terminal(ctx, b.Session, b.Block, "format", map[string]any{"format": "text", "trim": true}, &out); err != nil {
		t.Fatal(err)
	}
	return out.Content
}

func waitScreen(t *testing.T, c *Client, ctx context.Context, b createdBlock, want string) {
	t.Helper()
	var last string
	waitFor(t, 10*time.Second, "screen to contain "+want, func() bool {
		last = screenText(t, c, ctx, b)
		return strings.Contains(last, want)
	})
}

func startFakeAgentIn(t *testing.T, s *rexServer, f fakeAgentInstall, b createdBlock, mode string, extra ...string) {
	t.Helper()
	c, ctx := s.client(t)
	typeInto(t, c, ctx, b, f.command(mode, extra...)+"\r")
}
