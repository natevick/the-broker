package main

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
)

const (
	termTicketTTL   = 60 * time.Second
	termReplaceWait = 5 * time.Second
	termModeView    = "view"
	termModeInput   = "input"
	inputAction     = "input"
	maxTermTickets  = 256
)

var (
	errOccupied = errors.New("that session is already attached")
	errReplaced = errors.New("replaced by a newer attach")
)

type attachKey struct{ machine, pane string }

type inputCeremony struct {
	data  webauthn.SessionData
	nonce []byte
}

type termTicket struct {
	sessionID string
	credID    string
	nodeID    string
	key       attachKey
	mode      string
	replace   bool
	wheel     bool
	build     string
	expires   time.Time
}

type attachment struct {
	key       attachKey
	sessionID string
	stop      context.CancelCauseFunc
	done      chan struct{}
	doneOnce  sync.Once
}

type Terminals struct {
	mu         sync.Mutex
	clock      func() time.Time
	ceremonies ceremonyBook[inputCeremony]
	tickets    map[string]termTicket
	attached   map[attachKey]*attachment
	relays     sync.WaitGroup
}

func newTerminals(clock func() time.Time) *Terminals {
	return &Terminals{
		clock:      clock,
		ceremonies: newCeremonyBook[inputCeremony](),
		tickets:    map[string]termTicket{},
		attached:   map[attachKey]*attachment{},
	}
}

func (t *Terminals) putCeremony(sessionID string, c inputCeremony) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.clock()
	t.ceremonies.put(sessionID, c.data.Challenge, c, now, now.Add(ceremonyTTL))
}

func (t *Terminals) takeCeremony(sessionID, challenge string) (inputCeremony, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ceremonies.take(sessionID, challenge, t.clock(), nil)
}

func (t *Terminals) issue(tk termTicket) (string, error) {
	token, err := randomToken()
	if err != nil {
		return "", err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.clock()
	for k, old := range t.tickets {
		if !old.expires.After(now) {
			delete(t.tickets, k)
		}
	}
	if len(t.tickets) >= maxTermTickets {
		return "", errors.New("too many outstanding terminal tickets")
	}
	tk.expires = now.Add(termTicketTTL)
	t.tickets[token] = tk
	return token, nil
}

func (t *Terminals) redeem(token string) (termTicket, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tk, ok := t.tickets[token]
	delete(t.tickets, token)
	if !ok || !tk.expires.After(t.clock()) {
		return termTicket{}, false
	}
	return tk, true
}

func (t *Terminals) occupied(key attachKey) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.attached[key] != nil
}

func (t *Terminals) claim(att *attachment, replace bool) error {
	for {
		t.mu.Lock()
		old := t.attached[att.key]
		if old == nil {
			t.attached[att.key] = att
			t.mu.Unlock()
			return nil
		}
		t.mu.Unlock()
		if !replace {
			return errOccupied
		}
		old.stop(errReplaced)
		select {
		case <-old.done:
		case <-time.After(termReplaceWait):
			return errors.New("the previous attach did not end in time")
		}
	}
}

func (t *Terminals) release(att *attachment) {
	t.mu.Lock()
	if t.attached[att.key] == att {
		delete(t.attached, att.key)
	}
	t.mu.Unlock()
	att.doneOnce.Do(func() { close(att.done) })
}

func (t *Terminals) closeSession(sessionID string, cause error) {
	t.mu.Lock()
	var held []*attachment
	for _, att := range t.attached {
		if att.sessionID == sessionID {
			held = append(held, att)
		}
	}
	t.ceremonies.clear(sessionID)
	t.mu.Unlock()
	for _, att := range held {
		att.stop(cause)
	}
}

func (t *Terminals) Wait(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		t.relays.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}
