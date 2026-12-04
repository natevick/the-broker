package main

import (
	"context"
	"strconv"
	"strings"
	"time"
)

const (
	readBudget      = 8 * time.Second
	readDefaultLine = 200
	readMaxLines    = 100000

	readChunkBytes = 900 << 10
)

var (
	readTailBytes  = 3 << 20
	readFirstBytes = 900 << 10
)

func init() {
	register("pane read", commandSpec{remote: true, budget: fixedBudget(readBudget), caller: 10 * time.Second, run: runPaneRead})
}

func runPaneRead(ctx context.Context, args []string, io streams) error {
	p, err := parseArgs(args, map[string]flagKind{"source": flagValue, "lines": flagValue, "format": flagValue, "ansi": flagBool}, 1)
	if err != nil {
		return err
	}
	unwrap := false
	switch p.Value("source") {
	case "recent-unwrapped":
		unwrap = true
	case "", "recent":
	default:
		return usagef("--source %q is not supported by broker-rex (use recent or recent-unwrapped)", cleanText(p.Value("source")))
	}
	lines := readDefaultLine
	if raw := p.Value("lines"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > readMaxLines {
			return usagef("--lines must be an integer from 1 to %d", readMaxLines)
		}
		lines = n
	}
	ansi := p.Has("ansi")
	switch p.Value("format") {
	case "ansi":
		ansi = true
	case "", "text":
	default:
		return usagef("--format must be text or ansi")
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
	raw, err := c.readScrollback(ctx, ref, unwrap, ansi)
	if err != nil {
		if isAPICode(err, "not_found") {
			return failf("pane_not_found", "pane not found")
		}
		return err
	}
	_, err = io.stdout.Write([]byte(lastLines(raw, lines, ansi)))
	return err
}

func (c *Client) readScrollback(ctx context.Context, ref blockRef, unwrap, ansi bool) (string, error) {
	format := "text"
	if ansi {
		format = "vt"
	}
	var first struct {
		Content string `json:"content"`
		ID      int    `json:"id"`
		Total   int    `json:"total"`
		EOF     *bool  `json:"eof"`
	}
	args := map[string]any{"format": format, "unwrap": unwrap, "trim": true, "max_bytes": readFirstBytes}
	if err := c.Terminal(ctx, ref.Session, ref.Block, "format", args, &first); err != nil {
		return "", err
	}
	if first.Total <= len(first.Content) || (first.EOF != nil && *first.EOF) {
		return first.Content, nil
	}
	var sb strings.Builder
	offset := max(0, first.Total-readTailBytes)
	for {
		var chunk struct {
			Data string `json:"data"`
			EOF  bool   `json:"eof"`
		}
		err := c.Terminal(ctx, ref.Session, ref.Block, "blob_read", map[string]any{"id": first.ID, "offset": offset, "max_bytes": readChunkBytes}, &chunk)
		if err != nil {
			return "", err
		}
		sb.WriteString(chunk.Data)
		offset += len(chunk.Data)
		if chunk.EOF || len(chunk.Data) == 0 {
			break
		}
	}
	out := sb.String()
	if first.Total > readTailBytes {
		if i := strings.IndexByte(out, '\n'); i >= 0 {
			out = out[i+1:]
		}
	}
	return out, nil
}

func lastLines(raw string, n int, ansi bool) string {
	raw = strings.ToValidUTF8(raw, "")
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(raw, "\n")
	for len(lines) > 0 && strings.TrimRight(stripSGR(lines[len(lines)-1]), " ") == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	if len(lines) == 0 {
		return ""
	}
	sep := "\n"
	if ansi {
		sep = "\r\n"
	}
	return strings.Join(lines, sep) + sep
}

func stripSGR(s string) string {
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] >= '0' && s[j] <= '9' || s[j] == ';' || s[j] == ':') {
				j++
			}
			if j < len(s) && s[j] == 'm' {
				i = j
				continue
			}
		}
		sb.WriteByte(s[i])
	}
	return sb.String()
}
