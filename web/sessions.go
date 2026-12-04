package main

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

const (
	sessionCookie  = "__Host-bw"
	sessionIdle    = time.Hour
	sessionMaximum = 12 * time.Hour
)

type Session struct {
	ID           string
	CredID       string
	NodeID       string
	Created      time.Time
	LastSeen     time.Time
	InputGranted bool
	Native       bool
}

type Sessions struct {
	mu    sync.Mutex
	clock func() time.Time
	byID  map[string]*Session
}

func newSessions(clock func() time.Time) *Sessions {
	return &Sessions{clock: clock, byID: map[string]*Session{}}
}

func randomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (s *Sessions) Create(credID, nodeID string) (Session, error) {
	return s.create(credID, nodeID, false)
}

func (s *Sessions) CreateNative(credID, nodeID string) (Session, error) {
	return s.create(credID, nodeID, true)
}

func (s *Sessions) create(credID, nodeID string, native bool) (Session, error) {
	id, err := randomToken()
	if err != nil {
		return Session{}, err
	}
	now := s.clock()
	sess := &Session{ID: id, CredID: credID, NodeID: nodeID, Created: now, LastSeen: now, Native: native}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byID[id] = sess
	return *sess, nil
}

type sessionFault string

const (
	faultNone      sessionFault = ""
	faultUnknown   sessionFault = "unknown session"
	faultExpired   sessionFault = "session expired"
	faultWrongNode sessionFault = "session presented from another node"
)

func (s *Sessions) lookupLocked(id, nodeID string) (*Session, sessionFault) {
	sess, ok := s.byID[id]
	if !ok {
		return nil, faultUnknown
	}
	now := s.clock()
	if now.Sub(sess.LastSeen) > sessionIdle || now.Sub(sess.Created) > sessionMaximum {
		delete(s.byID, id)
		return nil, faultExpired
	}
	if sess.NodeID != nodeID {
		delete(s.byID, id)
		return nil, faultWrongNode
	}
	return sess, faultNone
}

func (s *Sessions) Get(id, nodeID string, touch bool) (Session, sessionFault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, fault := s.lookupLocked(id, nodeID)
	if fault != faultNone {
		return Session{}, fault
	}
	if touch {
		sess.LastSeen = s.clock()
	}
	return *sess, faultNone
}

func (s *Sessions) GrantInput(id, nodeID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, fault := s.lookupLocked(id, nodeID)
	if fault != faultNone {
		return false
	}
	sess.InputGranted = true
	return true
}

func (s *Sessions) Revoke(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.byID, id)
}

// RevokeNode ends a credential's sessions that started on one node.
func (s *Sessions) RevokeNode(credID, nodeID string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var revoked []string
	for id, sess := range s.byID {
		if sess.CredID == credID && sess.NodeID == nodeID {
			delete(s.byID, id)
			revoked = append(revoked, id)
		}
	}
	return revoked
}

func (s *Sessions) RevokeCredential(credID string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var revoked []string
	for id, sess := range s.byID {
		if sess.CredID == credID {
			delete(s.byID, id)
			revoked = append(revoked, id)
		}
	}
	return revoked
}
