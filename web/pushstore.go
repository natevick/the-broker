package main

import (
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	maxSubscriptionsPerCredential = 5
	maxEndpointLength             = 1024
	p256dhLength                  = 65
	authSecretLength              = 16
)

var (
	errBadSubscription = errors.New("that push subscription is not acceptable")
	errSubscriptionCap = fmt.Errorf("this passkey already has %d push subscriptions; disable one first", maxSubscriptionsPerCredential)
	errEndpointTaken   = errors.New("that push endpoint belongs to another passkey or device")
)

var pushHostSuffixes = []string{".push.apple.com", ".notify.windows.com"}

var pushHostsExact = map[string]bool{
	"fcm.googleapis.com":                true,
	"updates.push.services.mozilla.com": true,
}

func validPushHost(host string) bool {
	if host == "" || host != strings.ToLower(host) || strings.HasSuffix(host, ".") {
		return false
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	for _, r := range host {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '.') {
			return false
		}
	}
	if slices.Contains(strings.Split(host, "."), "") {
		return false
	}
	if pushHostsExact[host] {
		return true
	}
	for _, suffix := range pushHostSuffixes {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

func validatePushEndpoint(raw string) (*url.URL, error) {
	if raw == "" || len(raw) > maxEndpointLength {
		return nil, errBadSubscription
	}
	for _, r := range raw {
		if r <= ' ' || r == 0x7f || r == '\\' || r > 0x7e {
			return nil, errBadSubscription
		}
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errBadSubscription
	}
	switch {
	case u.Scheme != "https",
		u.User != nil,
		u.Opaque != "",
		u.Fragment != "",
		u.Port() != "",
		u.Host != u.Hostname(),
		!validPushHost(u.Hostname()):
		return nil, errBadSubscription
	}
	return u, nil
}

func decodePushKey(s string) ([]byte, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil {
		return nil, errBadSubscription
	}
	return raw, nil
}

func validatePushKeys(p256dh, auth string) error {
	point, err := decodePushKey(p256dh)
	if err != nil || len(point) != p256dhLength {
		return errBadSubscription
	}
	if _, err := ecdh.P256().NewPublicKey(point); err != nil {
		return errBadSubscription
	}
	secret, err := decodePushKey(auth)
	if err != nil || len(secret) != authSecretLength {
		return errBadSubscription
	}
	return nil
}

type PushSub struct {
	Endpoint string    `json:"endpoint"`
	P256dh   string    `json:"p256dh"`
	Auth     string    `json:"auth"`
	CredID   string    `json:"credId"`
	NodeID   string    `json:"nodeId"`
	Created  time.Time `json:"created"`
}

func (s PushSub) host() string {
	if u, err := url.Parse(s.Endpoint); err == nil {
		return u.Hostname()
	}
	return ""
}

type pushFile struct {
	Subscriptions []PushSub `json:"subscriptions"`
}

type PushStore struct {
	mu    sync.Mutex
	path  string
	clock func() time.Time
	file  pushFile
}

func openPushStore(path string, clock func() time.Time) (*PushStore, error) {
	s := &PushStore{path: path, clock: clock}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, err
	}
	if err := refuseLooseFile(path, info); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &s.file); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

func (s *PushStore) saveLocked(next []PushSub) error {
	raw, err := json.MarshalIndent(pushFile{Subscriptions: next}, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(s.path, raw); err != nil {
		return err
	}
	s.file.Subscriptions = next
	return nil
}

func (s *PushStore) Add(credID, nodeID, endpoint, p256dh, auth string) error {
	if _, err := validatePushEndpoint(endpoint); err != nil {
		return err
	}
	if err := validatePushKeys(p256dh, auth); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make([]PushSub, 0, len(s.file.Subscriptions)+1)
	owned := 0
	for _, sub := range s.file.Subscriptions {
		if sub.Endpoint == endpoint {
			if sub.CredID != credID || sub.NodeID != nodeID {
				return errEndpointTaken
			}
			continue
		}
		if sub.CredID == credID {
			owned++
		}
		next = append(next, sub)
	}
	if owned >= maxSubscriptionsPerCredential {
		return errSubscriptionCap
	}
	next = append(next, PushSub{Endpoint: endpoint, P256dh: p256dh, Auth: auth, CredID: credID, NodeID: nodeID, Created: s.clock()})
	return s.saveLocked(next)
}

func (s *PushStore) removeWhere(drop func(PushSub) bool) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make([]PushSub, 0, len(s.file.Subscriptions))
	for _, sub := range s.file.Subscriptions {
		if !drop(sub) {
			next = append(next, sub)
		}
	}
	removed := len(s.file.Subscriptions) - len(next)
	if removed == 0 {
		return 0, nil
	}
	return removed, s.saveLocked(next)
}

func (s *PushStore) Remove(credID, nodeID, endpoint string) (bool, error) {
	n, err := s.removeWhere(func(p PushSub) bool {
		return p.Endpoint == endpoint && p.CredID == credID && p.NodeID == nodeID
	})
	return n > 0, err
}

func (s *PushStore) RemoveEndpoint(endpoint string) error {
	_, err := s.removeWhere(func(p PushSub) bool { return p.Endpoint == endpoint })
	return err
}

func (s *PushStore) RemoveCredential(credID string) (int, error) {
	return s.removeWhere(func(p PushSub) bool { return p.CredID == credID })
}

func (s *PushStore) All() []PushSub {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]PushSub(nil), s.file.Subscriptions...)
}

func (s *PushStore) For(credID, nodeID string) []PushSub {
	var out []PushSub
	for _, sub := range s.All() {
		if sub.CredID == credID && sub.NodeID == nodeID {
			out = append(out, sub)
		}
	}
	return out
}
