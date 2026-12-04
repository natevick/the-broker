package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"sync"
	"time"
)

const (
	apnsTokenLife   = 40 * time.Minute
	categoryPending = "BROKER_PENDING"
	categoryAlert   = "BROKER_ALERT"
	categoryCode    = "BROKER_DEVICECODE"
)

var (
	appleIDRE   = regexp.MustCompile(`^[A-Z0-9]{10}$`)
	apnsTopicRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{2,127}$`)
)

var apnsHosts = map[string]string{
	apnsSandbox:    "https://api.sandbox.push.apple.com",
	apnsProduction: "https://api.push.apple.com",
}

type APNsConfig struct {
	KeyPath string
	KeyID   string
	TeamID  string
	Topic   string
}

func (c APNsConfig) enabled() bool { return c.KeyPath != "" }

var clearTypes = map[string]string{pushApproval: "clear", pushAlert: "alert-clear", pushDeviceCode: "devicecode-clear"}

type devicePush struct {
	Kind    string
	ID      string
	Count   int
	Expires time.Time
	Clear   bool
}

type DeviceSender interface {
	Send(ctx context.Context, d Device, p devicePush) (status int, reason string, err error)
}

type apnsSender struct {
	cfg    APNsConfig
	key    *ecdsa.PrivateKey
	client *http.Client
	clock  func() time.Time
	hosts  map[string]string

	mu     sync.Mutex
	token  string
	issued time.Time
}

func loadAPNs(cfg APNsConfig, client *http.Client, clock func() time.Time) (*apnsSender, error) {
	info, err := os.Stat(cfg.KeyPath)
	if err != nil {
		return nil, err
	}
	if err := refuseLooseFile(cfg.KeyPath, info); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(cfg.KeyPath)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, fmt.Errorf("%s is not a PEM file", cfg.KeyPath)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s is not a PKCS#8 key", cfg.KeyPath)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, fmt.Errorf("%s is not a P-256 key", cfg.KeyPath)
	}
	return &apnsSender{cfg: cfg, key: key, client: client, clock: clock, hosts: apnsHosts}, nil
}

func (s *apnsSender) bearer() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock()
	if s.token != "" && now.Sub(s.issued) < apnsTokenLife {
		return s.token, nil
	}
	enc := base64.RawURLEncoding
	head, _ := json.Marshal(map[string]string{"alg": "ES256", "kid": s.cfg.KeyID})
	claims, _ := json.Marshal(map[string]any{"iss": s.cfg.TeamID, "iat": now.Unix()})
	signing := enc.EncodeToString(head) + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	r, sv, err := ecdsa.Sign(rand.Reader, s.key, sum[:])
	if err != nil {
		return "", err
	}
	s.token = signing + "." + enc.EncodeToString(append(fixedInt(r), fixedInt(sv)...))
	s.issued = now
	return s.token, nil
}

// apnsPayload carries an event type, an id and sometimes a count. The command,
// cwd, session, alert text and device code never leave the tailnet. Clears for
// alerts and codes have their own type because their ids can be all digits too.
func apnsPayload(p devicePush) []byte {
	body := map[string]any{"t": p.Kind, "id": p.ID}
	if p.Clear {
		body["t"] = clearTypes[p.Kind]
		body["aps"] = map[string]any{"content-available": 1}
		raw, _ := json.Marshal(body)
		return raw
	}
	title, text, category, level := "Approval waiting", "A request needs a decision. Open the app to review it.", categoryPending, "time-sensitive"
	switch p.Kind {
	case pushAlert:
		title, text, category, level = "New alert", "Open the app to read it.", categoryAlert, "active"
		if p.Count > 1 {
			title, text = strconv.Itoa(p.Count)+" new alerts", "Open the app to read them."
			body["n"] = p.Count
		}
	case pushDeviceCode:
		title, text, category = "Sign-in code waiting", "Open the app to see it.", categoryCode
	}
	body["aps"] = map[string]any{
		"alert":              map[string]string{"title": title, "body": text},
		"mutable-content":    1,
		"category":           category,
		"sound":              "default",
		"interruption-level": level,
	}
	raw, _ := json.Marshal(body)
	return raw
}

func (s *apnsSender) Send(ctx context.Context, d Device, p devicePush) (int, string, error) {
	host, ok := s.hosts[d.PushEnv]
	if !ok || !apnsTokenRE.MatchString(d.PushToken) {
		return 0, "", errBadDevice
	}
	bearer, err := s.bearer()
	if err != nil {
		return 0, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, host+"/3/device/"+d.PushToken, bytes.NewReader(apnsPayload(p)))
	if err != nil {
		return 0, "", errors.New("could not build the push request")
	}
	req.Header.Set("Authorization", "bearer "+bearer)
	req.Header.Set("apns-topic", s.cfg.Topic)
	req.Header.Set("apns-expiration", strconv.FormatInt(p.Expires.Unix(), 10))
	if p.Clear {
		req.Header.Set("apns-push-type", "background")
		req.Header.Set("apns-priority", "5")
	} else {
		req.Header.Set("apns-push-type", "alert")
		req.Header.Set("apns-priority", "10")
		req.Header.Set("apns-collapse-id", p.Kind+"-"+p.ID)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	var out struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out)
	if resp.StatusCode == http.StatusForbidden && out.Reason == "ExpiredProviderToken" {
		s.mu.Lock()
		if s.token == bearer {
			s.token = ""
		}
		s.mu.Unlock()
	}
	return resp.StatusCode, cleanLine(out.Reason), nil
}
