package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxDevices       = 10
	deviceIDBytes    = 12
	deviceClockSkew  = 2 * time.Minute
	deviceClockAhead = 5 * time.Second
	maxDeviceNonces  = 4096
	apnsSandbox      = "sandbox"
	apnsProduction   = "production"
	deviceSigDomain  = "broker-device v1"
	enrollSigDomain  = "broker-device enroll v1"
	maxEnrollSigSize = 128
)

type deviceKey string

const (
	keyRead  deviceKey = "read"
	keyQuick deviceKey = "quick"
	keyFull  deviceKey = "full"
)

var deviceKeys = []deviceKey{keyRead, keyQuick, keyFull}

var (
	errBadDevice    = errors.New("that device enrollment is not acceptable")
	errDeviceCap    = fmt.Errorf("%d devices are enrolled already; revoke one first", maxDevices)
	errDeviceUnsure = errors.New("device id prefix is ambiguous")
	errNoDevice     = errors.New("no such device")

	apnsTokenRE   = regexp.MustCompile(`^[0-9a-f]{64,200}$`)
	deviceNonceRE = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)
)

type Device struct {
	ID        string               `json:"id"`
	Label     string               `json:"label"`
	NodeID    string               `json:"nodeId"`
	Nodes     []string             `json:"nodeIds,omitempty"`
	Keys      map[deviceKey]string `json:"keys"`
	PushToken string               `json:"pushToken,omitempty"`
	PushEnv   string               `json:"pushEnv,omitempty"`
	Created   time.Time            `json:"created"`
}

type deviceFile struct {
	Devices []Device `json:"devices"`
}

type DeviceStore struct {
	mu    sync.Mutex
	path  string
	clock func() time.Time
	list  []Device
}

func openDeviceStore(path string, clock func() time.Time) (*DeviceStore, error) {
	s := &DeviceStore{path: path, clock: clock}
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
	var file deviceFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, d := range file.Devices {
		if err := checkNodes(d); err != nil {
			return nil, fmt.Errorf("%s: device %s: %w", path, d.ID, err)
		}
	}
	s.list = file.Devices
	return s, nil
}

func (s *DeviceStore) saveLocked(next []Device) error {
	raw, err := json.MarshalIndent(deviceFile{Devices: next}, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(s.path, raw); err != nil {
		return err
	}
	s.list = next
	return nil
}

func parseDeviceKey(s string) (*ecdsa.PublicKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || base64.RawURLEncoding.EncodeToString(raw) != s {
		return nil, errBadDevice
	}
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), raw)
	if err != nil {
		return nil, errBadDevice
	}
	return pub, nil
}

func verifyDeviceSig(key, sig string, message []byte) bool {
	pub, err := parseDeviceKey(key)
	if err != nil {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || len(raw) > maxEnrollSigSize {
		return false
	}
	sum := sha256.Sum256(message)
	return ecdsa.VerifyASN1(pub, sum[:], raw)
}

// Check reports whether Add would take these keys, so that a refusal does not
// cost an enrollment code.
func (s *DeviceStore) Check(nodeID string, keys map[deviceKey]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkLocked(nodeID, keys)
}

func (s *DeviceStore) checkLocked(nodeID string, keys map[deviceKey]string) error {
	seen := map[string]bool{}
	for _, name := range deviceKeys {
		if _, err := parseDeviceKey(keys[name]); err != nil || seen[keys[name]] {
			return errBadDevice
		}
		seen[keys[name]] = true
	}
	if nodeID == "" || len(keys) != len(deviceKeys) {
		return errBadDevice
	}
	if len(s.list) >= maxDevices {
		return errDeviceCap
	}
	for _, d := range s.list {
		for _, k := range d.Keys {
			if seen[k] {
				return errBadDevice
			}
		}
	}
	return nil
}

func (s *DeviceStore) Add(nodeID, label string, keys map[deviceKey]string) (Device, error) {
	label = cleanLine(strings.TrimSpace(label))
	if label == "" {
		label = "device"
	}
	if r := []rune(label); len(r) > labelLimit {
		label = string(r[:labelLimit])
	}
	token, err := randomToken()
	if err != nil {
		return Device{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkLocked(nodeID, keys); err != nil {
		return Device{}, err
	}
	d := Device{ID: token[:deviceIDBytes], Label: label, NodeID: nodeID, Keys: keys, Created: s.clock()}
	if err := s.saveLocked(append(slices.Clone(s.list), d)); err != nil {
		return Device{}, err
	}
	return d, nil
}

func (s *DeviceStore) Get(id string) (Device, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.list {
		if d.ID == id {
			return d, true
		}
	}
	return Device{}, false
}

func (s *DeviceStore) List() []Device {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.list)
}

func (s *DeviceStore) SetPush(id, token, env string) error {
	if token == "" {
		env = ""
	} else if !apnsTokenRE.MatchString(token) || (env != apnsSandbox && env != apnsProduction) {
		return errBadDevice
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := slices.Clone(s.list)
	found := false
	for i := range next {
		switch {
		case next[i].ID == id:
			next[i].PushToken, next[i].PushEnv = token, env
			found = true
		case token != "" && next[i].PushToken == token:
			next[i].PushToken, next[i].PushEnv = "", ""
		}
	}
	if !found {
		return errNoDevice
	}
	return s.saveLocked(next)
}

func (s *DeviceStore) DropToken(token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := slices.Clone(s.list)
	changed := false
	for i := range next {
		if next[i].PushToken == token {
			next[i].PushToken, next[i].PushEnv = "", ""
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.saveLocked(next)
}

func (s *DeviceStore) Revoke(prefix string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	match, err := s.matchLocked(prefix)
	if err != nil {
		return "", err
	}
	id := s.list[match].ID
	return id, s.saveLocked(slices.Delete(slices.Clone(s.list), match, match+1))
}

// Resolve turns an id prefix into the one device id it names.
func (s *DeviceStore) Resolve(prefix string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	match, err := s.matchLocked(prefix)
	if err != nil {
		return "", err
	}
	return s.list[match].ID, nil
}

func (s *DeviceStore) matchLocked(prefix string) (int, error) {
	if prefix == "" {
		return -1, errNoDevice
	}
	match := -1
	for i, d := range s.list {
		if !strings.HasPrefix(d.ID, prefix) {
			continue
		}
		if match >= 0 {
			return -1, errDeviceUnsure
		}
		match = i
	}
	if match < 0 {
		return -1, errNoDevice
	}
	return match, nil
}

func enrollMessage(origin, code string, keys map[deviceKey]string) []byte {
	return []byte(strings.Join([]string{enrollSigDomain, origin, normalizeCode(code), keys[keyRead], keys[keyQuick], keys[keyFull]}, "\n"))
}

func requestMessage(origin, deviceID, method, target, ts, nonce string, body []byte) []byte {
	sum := sha256.Sum256(body)
	return []byte(strings.Join([]string{deviceSigDomain, origin, deviceID, method, target, ts, nonce, hex.EncodeToString(sum[:])}, "\n"))
}

type nonceBook struct {
	mu    sync.Mutex
	clock func() time.Time
	seen  map[string]map[string]time.Time // by device
}

func newNonceBook(clock func() time.Time) *nonceBook {
	return &nonceBook{clock: clock, seen: map[string]map[string]time.Time{}}
}

// use reports whether the nonce is fresh. A full page refuses rather than
// forgetting a nonce that could still be replayed inside the clock window. Each
// device has its own page, so one cannot fill another's.
func (b *nonceBook) use(device, nonce string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.clock()
	for id, page := range b.seen {
		for k, until := range page {
			if now.After(until) {
				delete(page, k)
			}
		}
		if len(page) == 0 {
			delete(b.seen, id)
		}
	}
	page := b.seen[device]
	if page == nil {
		page = map[string]time.Time{}
		b.seen[device] = page
	}
	if _, dup := page[nonce]; dup || len(page) >= maxDeviceNonces {
		return false
	}
	page[nonce] = now.Add(2 * deviceClockSkew)
	return true
}

// freshTimestamp refuses times before the process started too, because nonces
// used before a restart are forgotten. Times ahead of the clock get little room:
// that room is all that is left of a replay across a restart.
func freshTimestamp(raw string, now, started time.Time) bool {
	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return false
	}
	at := time.UnixMilli(ms)
	return !at.Before(started) && now.Sub(at) <= deviceClockSkew && at.Sub(now) <= deviceClockAhead
}

func fixedInt(n *big.Int) []byte { return n.FillBytes(make([]byte, 32)) }
