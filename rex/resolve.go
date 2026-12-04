package main

import (
	"context"
	"sync"
)

type blockRef struct {
	Session string
	Window  string
	Block   string
}

func (c *Client) resolveBlock(ctx context.Context, block string) (blockRef, error) {
	if !validPrefixedID(block, "block") {
		return blockRef{}, failf("invalid_pane", "invalid pane id")
	}
	var out struct {
		Results []struct {
			Status string `json:"status"`
			Target *struct {
				Kind      string `json:"kind"`
				SessionID string `json:"session_id"`
				WindowID  string `json:"window_id"`
				BlockID   string `json:"block_id"`
			} `json:"target"`
		} `json:"results"`
	}
	err := c.Call(ctx, "target.resolve", map[string]any{"kinds": []string{"block"}, "queries": []string{block}}, &out)
	if err != nil {
		return blockRef{}, err
	}
	if len(out.Results) != 1 || out.Results[0].Status != "resolved" || out.Results[0].Target == nil {
		return blockRef{}, failf("pane_not_found", "pane not found")
	}
	t := out.Results[0].Target
	if t.Kind != "block" || t.BlockID != block || !validPrefixedID(t.SessionID, "session") {
		return blockRef{}, failf("pane_not_found", "pane not found")
	}
	return blockRef{Session: t.SessionID, Window: t.WindowID, Block: t.BlockID}, nil
}

func (c *Client) resolveAttached(ctx context.Context, block string) (blockRef, error) {
	ref, err := c.resolveBlock(ctx, block)
	if err != nil {
		return ref, err
	}
	return ref, c.attachAll(ctx)
}

type sessionInfo struct {
	ID    string `json:"session_id"`
	Label string `json:"label"`
}

func (c *Client) listSessions(ctx context.Context) ([]sessionInfo, error) {
	var out struct {
		Sessions []sessionInfo `json:"sessions"`
	}
	if err := c.Call(ctx, "session.list", nil, &out); err != nil {
		return nil, err
	}
	return out.Sessions, nil
}

func parallel[T any](limit int, items []T, fn func(int, T)) {
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i, item := range items {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			fn(i, item)
		}()
	}
	wg.Wait()
}
