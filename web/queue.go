package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

const queueApproveTimeout = 10 * time.Minute

var errNotQueued = errors.New("that queued item is not in the list you were shown")

type queueItem struct {
	ID          int      `json:"id"`
	Command     string   `json:"command"`
	Args        []string `json:"args"`
	Profile     string   `json:"profile"`
	AWSProfile  string   `json:"awsProfile"`
	Credentials []string `json:"credentials"`
	Cwd         string   `json:"cwd"`
	FullCommand string   `json:"fullCommand"`
	Reason      string   `json:"reason"`
	QueuedAt    string   `json:"queuedAt"`
	WriteFile   *struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	} `json:"writeFile"`
}

type QueueView struct {
	ID         int      `json:"id"`
	Kind       string   `json:"kind"`
	Action     string   `json:"action"`
	Cwd        string   `json:"cwd"`
	Profile    string   `json:"profile"`
	AWSProfile string   `json:"awsProfile"`
	Creds      []string `json:"creds"`
	Reason     string   `json:"reason"`
	QueuedAt   int64    `json:"queuedAt"`
	Path       string   `json:"path"`
	Bytes      int      `json:"bytes"`
	Content    string   `json:"content"`
}

func queueView(q queueItem) QueueView {
	v := QueueView{
		ID: q.ID, Kind: kindCommand, Action: cleanLine(q.FullCommand), Cwd: cleanLine(q.Cwd), Profile: cleanLine(q.Profile),
		AWSProfile: cleanLine(q.AWSProfile), Creds: nonEmpty(cleanLines(q.Credentials)), Reason: cleanLine(q.Reason),
	}
	if at, err := time.Parse(time.RFC3339, q.QueuedAt); err == nil {
		v.QueuedAt = at.UnixMilli()
	}
	if q.WriteFile != nil {
		v.Kind, v.Path, v.Bytes, v.Content = kindWrite, cleanLine(q.WriteFile.Path), len(q.WriteFile.Content), cleanBlock(q.WriteFile.Content)
	}
	return v
}

func (b *Broker) setQueueLocked(raw json.RawMessage) {
	if len(raw) == 0 || string(raw) == "null" {
		return
	}
	var items []queueItem
	if json.Unmarshal(raw, &items) != nil {
		return
	}
	b.queue = items
	b.queueReady = true
}

func (b *Broker) QueueDecide(ctx context.Context, id int, op string) (reply, error) {
	b.mu.Lock()
	shown := false
	for _, q := range b.queue {
		shown = shown || q.ID == id
	}
	b.mu.Unlock()
	if !shown {
		return reply{}, errNotQueued
	}
	r, err := b.callWithin(ctx, map[string]any{"type": "queue." + op, "id": id}, 0, queueApproveTimeout)
	r.Error = cleanLine(r.Error)
	return r, err
}

func (a *App) queueDecide(ctx context.Context, s Session, id int, op string, kv ...any) (reply, error) {
	res, err := a.broker.QueueDecide(ctx, id, op)
	if err == nil && res.OK {
		a.audit(s, "queue."+op, append([]any{"request", id}, kv...)...)
	}
	return res, err
}

func (a *App) queueHandler(op string) func(http.ResponseWriter, *http.Request, Session) {
	return func(w http.ResponseWriter, r *http.Request, s Session) {
		var body struct {
			ID int `json:"id"`
		}
		if !readJSON(w, r, &body) {
			return
		}
		res, err := a.queueDecide(r.Context(), s, body.ID, op)
		if err != nil {
			a.brokerFailure(w, err)
			return
		}
		if !res.OK {
			writeError(w, http.StatusUnprocessableEntity, res.Error)
			return
		}
		var done struct {
			ExitCode *int `json:"exitCode"`
		}
		_ = json.Unmarshal([]byte(res.Raw), &done)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "exitCode": done.ExitCode})
	}
}

func validQueueIDs(ids []int) bool {
	if len(ids) == 0 || len(ids) > denyBatchLimit {
		return false
	}
	seen := make(map[int]bool, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func (a *App) handleQueueDenyBatch(w http.ResponseWriter, r *http.Request, s Session) {
	var body struct {
		IDs []int `json:"ids"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if !validQueueIDs(body.IDs) {
		writeError(w, http.StatusBadRequest, "bad request")
		return
	}
	results := make([]batchResult, 0, len(body.IDs))
	for _, id := range body.IDs {
		res, err := a.queueDecide(r.Context(), s, id, "deny", "batch", len(body.IDs))
		switch {
		case err != nil:
			results = append(results, batchResult{ID: id, Error: cleanLine(err.Error())})
		case !res.OK:
			results = append(results, batchResult{ID: id, Error: res.Error})
		default:
			results = append(results, batchResult{ID: id, OK: true})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "results": results})
}
