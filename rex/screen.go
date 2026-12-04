package main

import (
	"context"
	"strings"
)

const (
	screenTailBytes = 32 << 10
	screenTailLines = 60
)

var nativeStatusKinds = []string{"claude"}

var blockedScreenPhrases = []string{
	"is this a project you created or one you trust",
	"do you trust the files in this folder",
	"do you trust this folder",
	"trust this folder",
	"enter to confirm · esc to cancel",
	"choose the text style",
	"select login method",
	"paste code here if prompted",
}

func screenBlockedReason(text string) string {
	lower := strings.ToLower(text)
	for _, phrase := range blockedScreenPhrases {
		if strings.Contains(lower, phrase) {
			return phrase
		}
	}
	return ""
}

func lastTextLines(text string, n int) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func (c *Client) screenTail(ctx context.Context, ref blockRef) (string, error) {
	var first struct {
		Content string `json:"content"`
		ID      int    `json:"id"`
		Total   int    `json:"total"`
	}
	args := map[string]any{"format": "text", "trim": true, "max_bytes": screenTailBytes}
	if err := c.Terminal(ctx, ref.Session, ref.Block, "format", args, &first); err != nil {
		return "", err
	}
	content := first.Content
	if first.Total > len(first.Content) {
		var sb strings.Builder
		offset := max(0, first.Total-screenTailBytes)
		for {
			var chunk struct {
				Data string `json:"data"`
				EOF  bool   `json:"eof"`
			}
			args := map[string]any{"id": first.ID, "offset": offset, "max_bytes": screenTailBytes}
			if err := c.Terminal(ctx, ref.Session, ref.Block, "blob_read", args, &chunk); err != nil {
				return "", err
			}
			sb.WriteString(chunk.Data)
			offset += len(chunk.Data)
			if chunk.EOF || chunk.Data == "" {
				break
			}
		}
		content = sb.String()
	}
	return lastTextLines(content, screenTailLines), nil
}

func (c *Client) blockedScreenReason(ctx context.Context, ref blockRef) string {
	text, err := c.screenTail(ctx, ref)
	if err != nil {
		return ""
	}
	return screenBlockedReason(text)
}

func hasNativeStatus(kind string) bool {
	for _, k := range nativeStatusKinds {
		if k == kind {
			return true
		}
	}
	return false
}
