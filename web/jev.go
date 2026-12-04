package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	jevEndpoint      = "https://api.typesafe.ai/v1/systemone"
	jevModel         = "jev-latest"
	jevQuestionID    = "effect"
	jevQuestion      = "What does running this command do to external systems?"
	jevTimeout       = 20 * time.Second
	jevMaxResponse   = 1 << 20
	jevCacheMax      = 500
	adviseLimitCount = 30
	adviseLimitSpan  = time.Hour
	adviseMaxTokens  = 40
	adviseMaxToken   = 300
	adviseMaxBytes   = 4000
)

var jevCriteria = map[string]any{
	"read-only":      "only reads or lists; changes nothing, reveals no secret",
	"writes":         "creates, changes, deletes, sends or executes",
	"reveals-secret": "prints or returns credentials, tokens, keys or secret values",
	"unsure":         "cannot be told from the command alone",
}

var errAdvisorUnavailable = errors.New("Jev is unavailable right now")

type Advice struct {
	Choice     string
	P          float64
	Confidence float64
}

type AdviceView struct {
	Choice     string  `json:"choice"`
	P          float64 `json:"p"`
	Confidence float64 `json:"confidence"`
}

type Advisor struct {
	key    string
	client *http.Client
	log    *slog.Logger
	mu     sync.Mutex
	cache  map[string]Advice
}

func newAdvisor(key string, transport http.RoundTripper, log *slog.Logger) *Advisor {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	if transport == nil {
		transport = http.DefaultTransport
	}
	return &Advisor{
		key: key,
		client: &http.Client{
			Transport:     transport,
			Timeout:       jevTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		log:   log,
		cache: map[string]Advice{},
	}
}

func adviceKey(shape string, argv []string) string {
	raw, _ := json.Marshal(argv)
	return shape + "\x00" + string(raw)
}

func (a *Advisor) Cached(shape string, argv []string) (Advice, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	advice, ok := a.cache[adviceKey(shape, argv)]
	return advice, ok
}

func (a *Advisor) store(shape string, argv []string, advice Advice) {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := adviceKey(shape, argv)
	if _, exists := a.cache[key]; !exists && len(a.cache) >= jevCacheMax {
		for k := range a.cache {
			delete(a.cache, k)
			break
		}
	}
	a.cache[key] = advice
}

func (a *Advisor) View(shape string, argv []string) *AdviceView {
	advice, ok := a.Cached(shape, argv)
	if !ok {
		return nil
	}
	return adviceView(advice)
}

func adviceView(advice Advice) *AdviceView {
	return &AdviceView{Choice: advice.Choice, P: advice.P, Confidence: advice.Confidence}
}

type jevQuestionBody struct {
	Type         string         `json:"type"`
	Instructions string         `json:"instructions"`
	Criteria     map[string]any `json:"criteria"`
}

type jevRequest struct {
	State     map[string]any             `json:"state"`
	Model     string                     `json:"model"`
	Questions map[string]jevQuestionBody `json:"questions"`
}

func jevRequestBody(argv []string) ([]byte, error) {
	return json.Marshal(jevRequest{
		State: map[string]any{"tool": path.Base(argv[0]), "argv": argv},
		Model: jevModel,
		Questions: map[string]jevQuestionBody{
			jevQuestionID: {Type: "choice", Instructions: jevQuestion, Criteria: jevCriteria},
		},
	})
}

type jevAnswer struct {
	Answers map[string]struct {
		Type          string             `json:"type"`
		Choice        string             `json:"choice"`
		Probabilities map[string]float64 `json:"probabilities"`
		Confidence    float64            `json:"confidence"`
	} `json:"answers"`
}

func parseAdvice(raw []byte) (Advice, error) {
	var out jevAnswer
	if err := json.Unmarshal(raw, &out); err != nil {
		return Advice{}, err
	}
	ans, ok := out.Answers[jevQuestionID]
	if !ok || ans.Type != "choice" {
		return Advice{}, errors.New("no choice answer")
	}
	if _, known := jevCriteria[ans.Choice]; !known {
		return Advice{}, fmt.Errorf("unknown choice %q", ans.Choice)
	}
	p, ok := ans.Probabilities[ans.Choice]
	if !ok || p < 0 || p > 1 || ans.Confidence < 0 || ans.Confidence > 1 {
		return Advice{}, errors.New("probability out of range")
	}
	return Advice{Choice: ans.Choice, P: p, Confidence: ans.Confidence}, nil
}

func (a *Advisor) Advise(ctx context.Context, shape string, argv []string) (Advice, error) {
	body, err := jevRequestBody(argv)
	if err != nil {
		return Advice{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, jevEndpoint, bytes.NewReader(body))
	if err != nil {
		return Advice{}, err
	}
	req.Header.Set("Authorization", "Bearer "+a.key)
	req.Header.Set("Content-Type", "application/json")
	res, err := a.client.Do(req)
	if err != nil {
		a.log.Warn("jev request failed", "timeout", errors.Is(err, context.DeadlineExceeded))
		return Advice{}, errAdvisorUnavailable
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, jevMaxResponse))
	if err != nil || res.StatusCode != http.StatusOK {
		a.log.Warn("jev answered badly", "status", res.StatusCode)
		return Advice{}, errAdvisorUnavailable
	}
	advice, err := parseAdvice(raw)
	if err != nil {
		a.log.Warn("jev answer unusable", "reason", err.Error())
		return Advice{}, errAdvisorUnavailable
	}
	a.store(shape, argv, advice)
	return advice, nil
}

type adviseRequest struct {
	Shape string `json:"shape"`
	Again bool   `json:"again"`
}

func adviseArgvError(argv []string) string {
	if len(argv) == 0 || len(argv) > adviseMaxTokens || argv[0] == "" {
		return "the command is empty or has too many arguments to advise on"
	}
	total := 0
	for _, token := range argv {
		total += len(token)
		if utf8.RuneCountInString(token) > adviseMaxToken || cleanLine(token) != token || total > adviseMaxBytes {
			return "the command is too long, or has a control character, so Jev was not asked"
		}
	}
	return ""
}

func (a *App) handleAdvise(w http.ResponseWriter, r *http.Request, s Session) {
	if a.advisor == nil {
		writeError(w, http.StatusNotFound, "Jev is not configured")
		return
	}
	var body adviseRequest
	if !readJSON(w, r, &body) {
		return
	}
	argv, ok := a.listing.get(body.Shape)
	if !ok {
		writeError(w, http.StatusConflict, "that shape is not in the current list; reload the Repeats list")
		return
	}
	if msg := adviseArgvError(argv); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	if !body.Again {
		if advice, ok := a.advisor.Cached(body.Shape, argv); ok {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cached": true, "advice": adviceView(advice)})
			return
		}
	}
	if !a.adviseLimit.Reserve(s.CredID) {
		writeError(w, http.StatusTooManyRequests, "too many Jev questions this hour; try again later")
		return
	}
	advice, err := a.advisor.Advise(r.Context(), body.Shape, argv)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	a.audit(s, "repeat.advise", "shape", cleanLine(body.Shape), "choice", advice.Choice, "again", body.Again)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cached": false, "advice": adviceView(advice)})
}

type repeatListing struct {
	mu    sync.Mutex
	argvs map[string][]string
}

func (l *repeatListing) set(argvs map[string][]string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.argvs = argvs
}

func (l *repeatListing) get(shape string) ([]string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	argv, ok := l.argvs[shape]
	return slices.Clone(argv), ok
}
