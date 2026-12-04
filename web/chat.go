package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	chatMaxText     = 1 << 20
	chatBodyMax     = 6<<20 + 4<<10
	chatTurnTimeout = 30 * time.Minute
	chatKillTimeout = 5 * time.Second
	chatViewRetries = 3
	chatMaxTurns    = 3
	chatSubBuffer   = 256
	chatStopped     = "stopped"
	chatTruncated   = "\n\n[reply truncated at 1 MB]"
	auditChatNew    = "chat-new"
	auditChatSend   = "chat-send"
	auditChatStop   = "chat-stop"
	auditChatDelete = "chat-delete"
	auditChatEnd    = "chat-turn-end"
)

var (
	errChatBusy     = errors.New("this chat is already answering")
	errChatFull     = errors.New("too many chats are answering; wait for one to finish")
	errChatIdle     = errors.New("this chat is not answering")
	errChatStopped  = errors.New(chatStopped)
	errChatTimeout  = errors.New("agent took longer than 30 minutes")
	errChatShutdown = errors.New("broker-web restarted")
)

type chatEvent struct {
	Name string
	Data any
}

type chatPartial struct {
	Text       string         `json:"text"`
	Activities []ChatActivity `json:"activities"`
}

type chatState struct {
	chatPartial
	Running bool `json:"running"`
}

type ChatView struct {
	Chat     ChatInfo      `json:"chat"`
	Messages []ChatMessage `json:"messages"`
	Running  bool          `json:"running"`
	Partial  chatPartial   `json:"partial"`
}

type chatEnd struct {
	ID       string
	Cred     string
	Result   string
	Reason   string
	Duration time.Duration
}

type chatTurn struct {
	cred       string
	ctx        context.Context
	cancel     context.CancelCauseFunc
	release    context.CancelFunc
	started    time.Time
	live       strings.Builder
	open       bool
	truncated  bool
	reply      []string
	replyLen   int
	activities []ChatActivity
	sawOutput  bool
	result     *chatLine
}

type chatSub struct {
	ch     chan chatEvent
	closed bool
}

type Chat struct {
	store  *ChatStore
	runner ChatRunner
	clock  func() time.Time
	log    *slog.Logger
	onEnd  func(chatEnd)
	limit  time.Duration
	killIn time.Duration
	base   context.Context
	stop   context.CancelCauseFunc
	wg     sync.WaitGroup
	mu     sync.Mutex
	turns  map[string]*chatTurn
	subs   map[string]map[*chatSub]struct{}
}

func newChat(store *ChatStore, runner ChatRunner, clock func() time.Time, log *slog.Logger) *Chat {
	base, stop := context.WithCancelCause(context.Background())
	return &Chat{store: store, runner: runner, clock: clock, log: log, limit: chatTurnTimeout, killIn: chatKillTimeout, base: base, stop: stop, turns: map[string]*chatTurn{}, subs: map[string]map[*chatSub]struct{}{}}
}

func (c *Chat) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stop(errChatShutdown)
}

func (c *Chat) Wait(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		c.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func (c *Chat) List() []ChatInfo {
	return c.store.List()
}

func (c *Chat) Running() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	ids := make([]string, 0, len(c.turns))
	for id := range c.turns {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (c *Chat) New() (ChatInfo, error) { return c.store.Create() }

func (c *Chat) partialLocked(id string) chatPartial {
	t := c.turns[id]
	if t == nil {
		return chatPartial{Activities: []ChatActivity{}}
	}
	return chatPartial{Text: t.live.String(), Activities: append([]ChatActivity{}, t.activities...)}
}

func (c *Chat) stateLocked(id string) chatState {
	return chatState{chatPartial: c.partialLocked(id), Running: c.turns[id] != nil}
}

func (c *Chat) View(id string) (ChatView, error) {
	for attempt := 1; ; attempt++ {
		c.mu.Lock()
		info, ok := c.store.Get(id)
		before := c.turns[id]
		c.mu.Unlock()
		if !ok {
			return ChatView{}, errChatNotFound
		}
		messages, err := c.store.Messages(id)
		if err != nil {
			return ChatView{}, err
		}
		c.mu.Lock()
		if c.turns[id] == before || attempt >= chatViewRetries {
			view := ChatView{Chat: info, Messages: messages, Running: c.turns[id] != nil, Partial: c.partialLocked(id)}
			c.mu.Unlock()
			return view, nil
		}
		c.mu.Unlock()
	}
}

func (c *Chat) Subscribe(id string) (chatState, <-chan chatEvent, func(), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.store.Get(id); !ok {
		return chatState{}, nil, nil, errChatNotFound
	}
	sub := &chatSub{ch: make(chan chatEvent, chatSubBuffer)}
	if c.subs[id] == nil {
		c.subs[id] = map[*chatSub]struct{}{}
	}
	c.subs[id][sub] = struct{}{}
	cancel := func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.dropLocked(id, sub)
	}
	return c.stateLocked(id), sub.ch, cancel, nil
}

func (c *Chat) dropLocked(id string, sub *chatSub) {
	if sub.closed {
		return
	}
	sub.closed = true
	close(sub.ch)
	delete(c.subs[id], sub)
	if len(c.subs[id]) == 0 {
		delete(c.subs, id)
	}
}

func (c *Chat) broadcastLocked(id, name string, data any) {
	for sub := range c.subs[id] {
		select {
		case sub.ch <- chatEvent{Name: name, Data: data}:
		default:
			c.dropLocked(id, sub)
		}
	}
}

func (c *Chat) Send(id, text, cred string, attachments []ChatAttachment) error {
	c.mu.Lock()
	info, ok := c.store.Get(id)
	switch {
	case c.base.Err() != nil:
		c.mu.Unlock()
		return errChatShutdown
	case !ok:
		c.mu.Unlock()
		return errChatNotFound
	case c.store.Full(id):
		c.mu.Unlock()
		return errChatFileFull
	case c.turns[id] != nil:
		c.mu.Unlock()
		return errChatBusy
	case len(c.turns) >= chatMaxTurns:
		c.mu.Unlock()
		return errChatFull
	}
	outer, cancel := context.WithCancelCause(c.base)
	ctx, release := context.WithTimeoutCause(outer, c.limit, errChatTimeout)
	t := &chatTurn{cred: cred, ctx: ctx, cancel: cancel, release: release, started: c.clock()}
	c.turns[id] = t
	c.wg.Add(1)
	c.mu.Unlock()
	if err := c.store.Append(id, ChatMessage{Role: chatRoleUser, Text: text, At: t.started, Attachments: attachments}); err != nil {
		c.mu.Lock()
		delete(c.turns, id)
		c.mu.Unlock()
		release()
		cancel(nil)
		c.wg.Done()
		return err
	}
	c.mu.Lock()
	c.broadcastLocked(id, "state", c.stateLocked(id))
	c.mu.Unlock()
	go c.run(id, t, ChatSpec{SessionID: id, Resume: info.Started, Prompt: promptWithAttachments(text, attachments)})
	return nil
}

func (c *Chat) Stop(id string) error {
	c.mu.Lock()
	t := c.turns[id]
	c.mu.Unlock()
	if t == nil {
		return errChatIdle
	}
	t.cancel(errChatStopped)
	return nil
}

func (c *Chat) Delete(id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.turns[id] != nil {
		return errChatBusy
	}
	return c.store.Delete(id)
}

type chatExit struct {
	stderr string
	err    error
}

func (c *Chat) attempt(id string, t *chatTurn, spec ChatSpec) chatExit {
	pr, pw := io.Pipe()
	done := make(chan chatExit, 1)
	go func() {
		stderr, err := c.runner.Run(t.ctx, spec, pw)
		pw.Close()
		done <- chatExit{stderr, err}
	}()
	_ = scanLines(pr, chatLineMax, func(line []byte) { c.onLine(id, t, line) })
	pr.Close()
	return <-done
}

func (c *Chat) sessionMismatch(id string, t *chatTurn, spec ChatSpec, ex chatExit) (ChatSpec, bool) {
	if ex.err == nil || context.Cause(t.ctx) != nil {
		return spec, false
	}
	c.mu.Lock()
	untouched := t.live.Len() == 0 && len(t.reply) == 0 && len(t.activities) == 0 && (t.result == nil || t.result.IsError)
	c.mu.Unlock()
	var err error
	switch {
	case !untouched:
		return spec, false
	case !spec.Resume && strings.Contains(ex.stderr, "is already in use"):
		err = c.store.MarkStarted(id)
	case spec.Resume && strings.Contains(ex.stderr, "No conversation found"):
		err = c.store.ClearStarted(id)
	default:
		return spec, false
	}
	if err != nil {
		c.log.Warn("chat session state could not be corrected", "chat", id, "err", err.Error())
		return spec, false
	}
	c.mu.Lock()
	t.result, t.sawOutput = nil, false
	c.mu.Unlock()
	spec.Resume = !spec.Resume
	return spec, true
}

func (c *Chat) killRemote(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), c.killIn)
	defer cancel()
	if err := c.runner.Kill(ctx, id); err != nil {
		c.log.Warn("chat session could not be stopped on the far side", "chat", id, "err", oneLine(err.Error()))
	}
}

func (c *Chat) run(id string, t *chatTurn, spec ChatSpec) {
	defer c.wg.Done()
	ex := c.attempt(id, t, spec)
	if retry, again := c.sessionMismatch(id, t, spec, ex); again {
		ex = c.attempt(id, t, retry)
	}
	if context.Cause(t.ctx) != nil {
		c.killRemote(id)
	}
	c.finish(id, t, ex.stderr, ex.err)
}

func (c *Chat) onLine(id string, t *chatTurn, line []byte) {
	l, ok := parseChatLine(line)
	if !ok {
		return
	}
	if !t.sawOutput {
		t.sawOutput = true
		if err := c.store.MarkStarted(id); err != nil {
			c.log.Warn("chat session could not be marked started", "chat", id, "err", err.Error())
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch l.Kind {
	case lineDelta:
		c.streamLocked(id, t, l.Text)
	case lineAssistant:
		streamed := t.open
		t.open = false
		for _, b := range l.Blocks {
			switch {
			case b.Tool != nil:
				if len(t.activities) < chatActivitiesMax {
					t.activities = append(t.activities, *b.Tool)
					c.broadcastLocked(id, "activity", *b.Tool)
				}
			case b.Text != "":
				t.addReply(b.Text)
				if !streamed {
					c.streamLocked(id, t, b.Text)
				}
			}
		}
		t.open = false
	case lineResult:
		t.result = &l
	}
}

func (c *Chat) streamLocked(id string, t *chatTurn, text string) {
	if text == "" {
		return
	}
	if !t.open && t.live.Len() > 0 {
		text = "\n\n" + text
	}
	t.open = true
	room := chatMaxText - t.live.Len()
	if len(text) > room {
		t.truncated = true
		text = clipBytes(text, max(room, 0))
	}
	if text == "" {
		return
	}
	t.live.WriteString(text)
	c.broadcastLocked(id, "delta", map[string]string{"text": text})
}

func (t *chatTurn) addReply(text string) {
	room := chatMaxText - t.replyLen
	if len(text) > room {
		t.truncated = true
		text = clipBytes(text, max(room, 0))
	}
	if text == "" {
		return
	}
	t.reply = append(t.reply, text)
	t.replyLen += len(text)
}

func (c *Chat) outcome(t *chatTurn, stderr string, runErr error) (text, errText, reason string) {
	text = strings.Join(t.reply, "\n\n")
	cause := context.Cause(t.ctx)
	switch {
	case t.result != nil && !t.result.IsError:
		if text == "" {
			text = clipBytes(t.result.Result, chatMaxText)
		}
	case t.result != nil:
		if text == "" {
			text = t.live.String()
		}
		errText, reason = clip(oneLine(t.result.Result), chatErrorMax), "failed"
		if errText == "" {
			errText = chatNoAnswer
		}
	default:
		text = t.live.String()
		switch {
		case errors.Is(cause, errChatStopped):
			errText, reason = chatStopped, chatStopped
		case errors.Is(cause, errChatTimeout):
			errText, reason = cause.Error(), "timeout"
		case errors.Is(cause, errChatShutdown):
			errText, reason = cause.Error(), "shutdown"
		default:
			errText, reason = chatErrorText(stderr), "failed"
			if oneLine(stderr) == "" && runErr != nil {
				errText = chatNoAnswer + " (" + clip(oneLine(runErr.Error()), 80) + ")"
			}
		}
	}
	if t.truncated {
		text += chatTruncated
	}
	return text, errText, reason
}

func (c *Chat) finish(id string, t *chatTurn, stderr string, runErr error) {
	text, errText, reason := c.outcome(t, stderr, runErr)
	took := c.clock().Sub(t.started)
	ms := took.Milliseconds()
	if t.result != nil && t.result.DurationMs > 0 {
		ms = t.result.DurationMs
	}
	msg := ChatMessage{Role: chatRoleAgent, Text: text, At: c.clock(), Activities: slices.Clone(t.activities), Error: errText, DurationMs: ms}
	c.mu.Lock()
	appendErr := c.store.Append(id, msg)
	delete(c.turns, id)
	if appendErr != nil {
		c.log.Error("chat reply could not be saved", "chat", id, "err", appendErr.Error())
		c.broadcastLocked(id, "error", map[string]string{"error": "could not save the reply"})
	} else {
		if errText != "" {
			c.broadcastLocked(id, "error", map[string]string{"error": errText})
		}
		c.broadcastLocked(id, "message", msg)
	}
	c.broadcastLocked(id, "done", map[string]string{})
	c.mu.Unlock()
	t.release()
	t.cancel(nil)
	result := "ok"
	if errText != "" || appendErr != nil {
		result = "error"
	}
	if c.onEnd != nil {
		c.onEnd(chatEnd{ID: id, Cred: t.cred, Result: result, Reason: reason, Duration: took})
	}
}

func (a *App) chatRoute(h func(http.ResponseWriter, *http.Request, Session)) http.HandlerFunc {
	return a.authed(func(w http.ResponseWriter, r *http.Request, s Session) {
		if a.chat == nil {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		h(w, r, s)
	})
}

func (a *App) auditChatEnd(e chatEnd) {
	a.audit(Session{CredID: e.Cred}, auditChatEnd, "chat", e.ID, "result", e.Result, "reason", e.Reason, "durationMs", e.Duration.Milliseconds())
}

func (a *App) chatFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errChatNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, errChatBadID):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errChatBusy), errors.Is(err, errChatIdle), errors.Is(err, errChatFileFull):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, errChatShutdown):
		writeError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, errChatFull):
		writeError(w, http.StatusTooManyRequests, err.Error())
	default:
		a.log.Error("chat storage failed", "err", err.Error())
		writeError(w, http.StatusInternalServerError, "chat storage failed")
	}
}

func chatIDQuery(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.URL.Query().Get("id")
	if !validChatID(id) {
		writeError(w, http.StatusBadRequest, errChatBadID.Error())
		return "", false
	}
	return id, true
}

func chatIDBody(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct {
		ID string `json:"id"`
	}
	if !readJSON(w, r, &body) {
		return "", false
	}
	if !validChatID(body.ID) {
		writeError(w, http.StatusBadRequest, errChatBadID.Error())
		return "", false
	}
	return body.ID, true
}

func (a *App) handleChatList(w http.ResponseWriter, r *http.Request, s Session) {
	if a.chat == nil {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "chats": a.chat.List(), "running": a.chat.Running()})
}

func (a *App) handleChatNew(w http.ResponseWriter, r *http.Request, s Session) {
	info, err := a.chat.New()
	if err != nil {
		a.chatFailure(w, err)
		return
	}
	a.audit(s, auditChatNew, "chat", info.ID)
	writeJSON(w, http.StatusOK, map[string]any{"chat": info})
}

func (a *App) handleChatMessages(w http.ResponseWriter, r *http.Request, s Session) {
	id, ok := chatIDQuery(w, r)
	if !ok {
		return
	}
	view, err := a.chat.View(id)
	if err != nil {
		a.chatFailure(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) handleChatSend(w http.ResponseWriter, r *http.Request, s Session) {
	var body struct {
		ID          string `json:"id"`
		Text        string `json:"text"`
		Attachments []struct {
			Path string `json:"path"`
			Name string `json:"name"`
			Size int64  `json:"size"`
			Type string `json:"type"`
		} `json:"attachments"`
	}
	if !readJSONLimit(w, r, &body, chatBodyMax) {
		return
	}
	text := strings.ReplaceAll(body.Text, "\r\n", "\n")
	attachments := make([]ChatAttachment, 0, len(body.Attachments))
	for _, in := range body.Attachments {
		att, ok := cleanAttachment(ChatAttachment(in))
		if !ok {
			writeError(w, http.StatusBadRequest, "bad attachment")
			return
		}
		attachments = append(attachments, att)
	}
	switch {
	case !validChatID(body.ID), !utf8.ValidString(text):
		writeError(w, http.StatusBadRequest, "bad request")
		return
	case len(attachments) > attachmentsMax:
		writeError(w, http.StatusBadRequest, "at most 10 files can be attached to a message")
		return
	case strings.TrimSpace(text) == "" && len(attachments) == 0:
		writeError(w, http.StatusBadRequest, "message is empty")
		return
	case len(text) > chatMaxText:
		writeError(w, http.StatusRequestEntityTooLarge, "message is longer than 1 MB")
		return
	}
	if len(attachments) == 0 {
		attachments = nil
	}
	if err := a.chat.Send(body.ID, text, s.CredID, attachments); err != nil {
		a.chatFailure(w, err)
		return
	}
	a.audit(s, auditChatSend, "chat", body.ID, "length", utf8.RuneCountInString(text), "attachments", len(attachments))
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (a *App) handleChatStop(w http.ResponseWriter, r *http.Request, s Session) {
	id, ok := chatIDBody(w, r)
	if !ok {
		return
	}
	if _, found := a.chat.store.Get(id); !found {
		a.chatFailure(w, errChatNotFound)
		return
	}
	if err := a.chat.Stop(id); err != nil {
		a.chatFailure(w, err)
		return
	}
	a.audit(s, auditChatStop, "chat", id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *App) handleChatDelete(w http.ResponseWriter, r *http.Request, s Session) {
	id, ok := chatIDBody(w, r)
	if !ok {
		return
	}
	if err := a.chat.Delete(id); err != nil {
		a.chatFailure(w, err)
		return
	}
	a.audit(s, auditChatDelete, "chat", id)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *App) handleChatEvents(w http.ResponseWriter, r *http.Request, s Session) {
	id, ok := chatIDQuery(w, r)
	if !ok {
		return
	}
	state, events, cancel, err := a.chat.Subscribe(id)
	if err != nil {
		a.chatFailure(w, err)
		return
	}
	defer cancel()
	write, ok := startSSE(w)
	if !ok {
		return
	}
	node := identityFrom(r).StableID
	unlocked := func() bool {
		_, fault := a.sessions.Get(s.ID, node, false)
		return fault == faultNone
	}
	if !write("state", state) {
		return
	}
	ticker := time.NewTicker(a.heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-a.done:
			return
		case ev, open := <-events:
			if !open || !write(ev.Name, ev.Data) {
				return
			}
		case <-ticker.C:
			if !unlocked() {
				write("locked", map[string]bool{"locked": true})
				return
			}
			if !write("ping", map[string]any{}) {
				return
			}
		}
	}
}
