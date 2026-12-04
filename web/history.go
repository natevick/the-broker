package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	historyLimit        = 60
	historySpan         = time.Hour
	historyMinLines     = 100
	historyMaxLines     = 5000
	historyDefaultLines = 2000
	historyTimeout      = 10 * time.Second
	historyMaxBytes     = 4 << 20
	auditHistory        = "terminal.history"
)

const historyCSIFinals = "ABCDEFGHJKdfm"

type tailBuffer struct {
	max       int
	buf       []byte
	truncated bool
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
		t.truncated = true
	}
	return len(p), nil
}

func (t *tailBuffer) bytes() []byte {
	if !t.truncated {
		return t.buf
	}
	if i := bytes.IndexByte(t.buf, '\n'); i >= 0 {
		return t.buf[i+1:]
	}
	return nil
}

func (h *Herdr) PaneHistory(ctx context.Context, machine, pane string, lines int) ([]byte, error) {
	if err := h.checked(machine, pane); err != nil || pane == "" {
		return nil, errors.New("invalid pane or machine")
	}
	out := &tailBuffer{max: historyMaxBytes}
	if _, err := h.run(ctx, historyTimeout, out, machine, "pane", "read", pane, "--source", "recent-unwrapped", "--lines", strconv.Itoa(lines), "--format", "ansi"); err != nil {
		return nil, err
	}
	return out.bytes(), nil
}

func historyLines(raw string) int {
	n, err := strconv.Atoi(raw)
	switch {
	case raw == "" || err != nil:
		return historyDefaultLines
	case n < historyMinLines:
		return historyMinLines
	case n > historyMaxLines:
		return historyMaxLines
	}
	return n
}

func stripEscapes(in []byte) []byte {
	in = []byte(strings.ToValidUTF8(string(in), ""))
	out := make([]byte, 0, len(in))
	for i := 0; i < len(in); {
		switch b := in[i]; {
		case b == 0x1b:
			i = skipEscape(in, i, &out)
		case b == 0xc2 && i+1 < len(in) && in[i+1] >= 0x80 && in[i+1] <= 0x9f:
			i += 2
		case b == '\n' || b == '\r' || b == '\t' || b >= 0x20 && b != 0x7f:
			out = append(out, b)
			i++
		default:
			i++
		}
	}
	return out
}

func skipEscape(in []byte, at int, out *[]byte) int {
	i := at + 1
	if i >= len(in) {
		return i
	}
	switch in[i] {
	case ']', 'P', '_', '^', 'X':
		return skipString(in, i+1)
	case '[':
		return keepCSI(in, at, out)
	}
	for i < len(in) && in[i] >= 0x20 && in[i] <= 0x2f {
		i++
	}
	if i < len(in) && in[i] >= 0x30 && in[i] <= 0x7e {
		i++
	}
	return i
}

func skipString(in []byte, i int) int {
	for i < len(in) {
		switch {
		case in[i] == 0x07:
			return i + 1
		case in[i] == 0x1b && i+1 < len(in) && in[i+1] == '\\':
			return i + 2
		case in[i] == '\n':
			return i
		}
		i++
	}
	return i
}

func keepCSI(in []byte, at int, out *[]byte) int {
	i := at + 2
	for i < len(in) && (in[i] >= '0' && in[i] <= '9' || in[i] == ';' || in[i] == ':') {
		i++
	}
	if i >= len(in) {
		return i
	}
	if strings.IndexByte(historyCSIFinals, in[i]) >= 0 {
		*out = append(*out, in[at:i+1]...)
		return i + 1
	}
	if in[i] >= 0x20 && in[i] <= 0x3f {
		for i < len(in) && in[i] >= 0x20 && in[i] <= 0x3f {
			i++
		}
		if i < len(in) && in[i] >= 0x40 && in[i] <= 0x7e {
			i++
		}
		return i
	}
	if in[i] >= 0x40 && in[i] <= 0x7e {
		return i + 1
	}
	return i
}

func (a *App) handleTerminalHistory(w http.ResponseWriter, r *http.Request, s Session) {
	if !a.terminalsReady() {
		writeError(w, http.StatusServiceUnavailable, "terminals are not available")
		return
	}
	q := r.URL.Query()
	machine, pane := q.Get("machine"), q.Get("pane")
	switch {
	case !a.herdr.KnownMachine(machine):
		writeError(w, http.StatusBadRequest, "unknown machine")
		return
	case !validHerdrID(pane):
		writeError(w, http.StatusBadRequest, "invalid pane id")
		return
	case !a.panes.Has(r.Context(), machine, pane):
		writeError(w, http.StatusNotFound, "no such session")
		return
	case !a.histLimit.Reserve(s.CredID):
		writeError(w, http.StatusTooManyRequests, "too many history requests; wait and retry")
		return
	}
	lines := historyLines(q.Get("lines"))
	raw, err := a.herdr.PaneHistory(r.Context(), machine, pane, lines)
	if err != nil {
		a.log.Warn("pane history failed", "machine", machine, "pane", pane, "err", err)
		writeError(w, http.StatusBadGateway, "could not read the session history")
		return
	}
	body := stripEscapes(raw)
	a.recordHistory(s, machine, pane, lines, len(body), requestBuild(r))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(body)
}

func (a *App) recordHistory(s Session, machine, pane string, lines, size int, build string) {
	err := a.termAudit.Record(AuditEntry{Event: auditHistory, Credential: s.CredID, Node: s.NodeID, Machine: machine, Pane: pane, Lines: &lines, Bytes: &size})
	if err != nil {
		a.log.Error("terminal audit failed", "err", err)
	}
	a.audit(s, auditHistory, "machine", machine, "pane", pane, "lines", lines, "bytes", size, "build", build)
}
