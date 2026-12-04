package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestPushEndpointAllowlist(t *testing.T) {
	accepted := []string{
		"https://fcm.googleapis.com/fcm/send/abc:def_ghi",
		"https://updates.push.services.mozilla.com/wpush/v2/gAAAA",
		"https://web.push.apple.com/QOk1xyz",
		"https://db5p.notify.windows.com/?token=AwYAAAA",
		"https://a.b.notify.windows.com/x",
	}
	for _, raw := range accepted {
		if _, err := validatePushEndpoint(raw); err != nil {
			t.Errorf("%s was refused: %v", raw, err)
		}
	}
	refused := map[string]string{
		"http":                 "http://fcm.googleapis.com/fcm/send/x",
		"no scheme":            "//fcm.googleapis.com/x",
		"ftp":                  "ftp://fcm.googleapis.com/x",
		"javascript":           "javascript:alert(1)",
		"other host":           "https://example.com/x",
		"lookalike suffix":     "https://fcm.googleapis.com.evil.example/x",
		"lookalike prefix":     "https://evilfcm.googleapis.com/x",
		"sibling of exact":     "https://x.fcm.googleapis.com/x",
		"mozilla sibling":      "https://push.services.mozilla.com/x",
		"bare apple suffix":    "https://push.apple.com/x",
		"bare windows suffix":  "https://notify.windows.com/x",
		"dot label":            "https://.push.apple.com/x",
		"empty label":          "https://a..push.apple.com/x",
		"apple lookalike":      "https://web.push.apple.com.evil.example/x",
		"userinfo":             "https://user:pw@fcm.googleapis.com/x",
		"userinfo trick":       "https://fcm.googleapis.com@evil.example/x",
		"userinfo name only":   "https://fcm.googleapis.com:@evil.example/x",
		"port 443":             "https://fcm.googleapis.com:443/x",
		"odd port":             "https://fcm.googleapis.com:8443/x",
		"port 80":              "https://fcm.googleapis.com:80/x",
		"ipv4 literal":         "https://142.250.80.42/x",
		"loopback":             "https://127.0.0.1/x",
		"loopback port":        "https://127.0.0.1:443/x",
		"metadata":             "https://169.254.169.254/latest/meta-data",
		"private":              "https://10.0.0.5/x",
		"ipv6 literal":         "https://[::1]/x",
		"ipv6 mapped":          "https://[::ffff:127.0.0.1]/x",
		"localhost":            "https://localhost/x",
		"trailing dot":         "https://fcm.googleapis.com./x",
		"uppercase":            "https://FCM.googleapis.com/x",
		"backslash":            "https://evil.example\\@fcm.googleapis.com/x",
		"space":                "https://fcm.googleapis.com/x y",
		"newline":              "https://fcm.googleapis.com/x\nHost: evil",
		"tab":                  "https://fcm.googleapis.com/\tx",
		"fragment":             "https://fcm.googleapis.com/x#frag",
		"non ascii":            "https://fcm.googleapis.com/é",
		"unicode host":         "https://fcm.googleapis.cöm/x",
		"empty":                "",
		"too long":             "https://fcm.googleapis.com/" + strings.Repeat("a", maxEndpointLength),
		"opaque":               "https:fcm.googleapis.com/x",
		"percent encoded host": "https://fcm%2egoogleapis.com/x",
	}
	for name, raw := range refused {
		if _, err := validatePushEndpoint(raw); !errors.Is(err, errBadSubscription) {
			t.Errorf("%s: %q was accepted (err %v)", name, raw, err)
		}
	}
}

func TestPushKeysMustBeAValidP256PointAndSixteenByteSecret(t *testing.T) {
	p256dh, auth := testSubscriptionKeys(t)
	if err := validatePushKeys(p256dh, auth); err != nil {
		t.Fatal(err)
	}
	other, _ := testSubscriptionKeys(t)
	for name, pair := range map[string][2]string{
		"empty":          {"", ""},
		"short point":    {p256dh[:20], auth},
		"not on curve":   {strings.Repeat("A", 87), auth},
		"not base64":     {"!!!!", auth},
		"short auth":     {p256dh, auth[:10]},
		"long auth":      {p256dh, auth + auth},
		"empty auth":     {p256dh, ""},
		"swapped fields": {auth, p256dh},
	} {
		if err := validatePushKeys(pair[0], pair[1]); !errors.Is(err, errBadSubscription) {
			t.Errorf("%s was accepted: %v", name, err)
		}
	}
	if err := validatePushKeys(other, auth); err != nil {
		t.Fatal(err)
	}
}

func TestPushStoreBindsEachSubscriptionToCredentialAndNode(t *testing.T) {
	nf := newNotifyFixture(t)
	endpoint := nf.subscribe("credA", "nPHONE")
	subs := nf.store.All()
	if len(subs) != 1 || subs[0].CredID != "credA" || subs[0].NodeID != "nPHONE" || subs[0].Endpoint != endpoint {
		t.Fatalf("%+v", subs)
	}
	p256dh, auth := testSubscriptionKeys(t)
	if err := nf.store.Add("credB", "nPHONE", endpoint, p256dh, auth); !errors.Is(err, errEndpointTaken) {
		t.Fatalf("another credential took over an endpoint: %v", err)
	}
	if err := nf.store.Add("credA", "nTABLET", endpoint, p256dh, auth); !errors.Is(err, errEndpointTaken) {
		t.Fatalf("another node took over an endpoint: %v", err)
	}
	if got := nf.store.All()[0]; got.P256dh != subs[0].P256dh {
		t.Fatal("a refused takeover changed the stored keys")
	}
	if err := nf.store.Add("credA", "nPHONE", endpoint, p256dh, auth); err != nil {
		t.Fatalf("re-subscribing the same device: %v", err)
	}
	if all := nf.store.All(); len(all) != 1 || all[0].P256dh != p256dh {
		t.Fatalf("re-subscribe should replace the keys, not add: %+v", all)
	}
}

func TestPushStoreCapsSubscriptionsPerCredential(t *testing.T) {
	nf := newNotifyFixture(t)
	for range maxSubscriptionsPerCredential {
		nf.subscribe("credA", "nPHONE")
	}
	p256dh, auth := testSubscriptionKeys(t)
	if err := nf.store.Add("credA", "nTABLET", "https://fcm.googleapis.com/fcm/send/one-too-many", p256dh, auth); !errors.Is(err, errSubscriptionCap) {
		t.Fatalf("cap not enforced: %v", err)
	}
	nf.subscribe("credB", "nPHONE")
	if got := len(nf.store.All()); got != maxSubscriptionsPerCredential+1 {
		t.Fatalf("another credential should have its own allowance: %d", got)
	}
}

func TestPushStoreRefusesInvalidSubscriptionsAndStoresNothing(t *testing.T) {
	nf := newNotifyFixture(t)
	p256dh, auth := testSubscriptionKeys(t)
	if err := nf.store.Add("credA", "nPHONE", "https://example.com/x", p256dh, auth); !errors.Is(err, errBadSubscription) {
		t.Fatal(err)
	}
	if err := nf.store.Add("credA", "nPHONE", "https://fcm.googleapis.com/x", "bad", auth); !errors.Is(err, errBadSubscription) {
		t.Fatal(err)
	}
	if len(nf.store.All()) != 0 {
		t.Fatal("an invalid subscription was stored")
	}
	if _, err := os.Stat(nf.store.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("push.json was written for nothing: %v", err)
	}
}

func TestPushStoreRemoveNeedsTheOwningCredentialAndNode(t *testing.T) {
	nf := newNotifyFixture(t)
	endpoint := nf.subscribe("credA", "nPHONE")
	for _, who := range [][2]string{{"credB", "nPHONE"}, {"credA", "nTABLET"}, {"credB", "nTABLET"}} {
		if removed, err := nf.store.Remove(who[0], who[1], endpoint); err != nil || removed {
			t.Fatalf("%v removed a subscription it does not own: %v %v", who, removed, err)
		}
	}
	if removed, err := nf.store.Remove("credA", "nPHONE", endpoint); err != nil || !removed {
		t.Fatalf("owner could not remove: %v %v", removed, err)
	}
}

func TestPushStoreRemoveCredentialDeletesOnlyItsSubscriptions(t *testing.T) {
	nf := newNotifyFixture(t)
	nf.subscribe("credA", "nPHONE")
	nf.subscribe("credA", "nTABLET")
	keep := nf.subscribe("credB", "nPHONE")
	removed, err := nf.store.RemoveCredential("credA")
	if err != nil || removed != 2 {
		t.Fatalf("%d %v", removed, err)
	}
	if all := nf.store.All(); len(all) != 1 || all[0].Endpoint != keep {
		t.Fatalf("%+v", all)
	}
	reopened, err := openPushStore(nf.store.path, nf.clock.Now)
	if err != nil || len(reopened.All()) != 1 {
		t.Fatalf("revocation was not persisted: %v", err)
	}
}

func TestPushStoreFileIsOwnerOnlyPersistsAndLooseFilesAreRefused(t *testing.T) {
	nf := newNotifyFixture(t)
	nf.subscribe("credA", "nPHONE")
	info, err := os.Stat(nf.store.path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("push.json mode %v %v", info, err)
	}
	reopened, err := openPushStore(nf.store.path, nf.clock.Now)
	if err != nil || len(reopened.All()) != 1 {
		t.Fatalf("reopen: %v", err)
	}
	if err := os.Chmod(nf.store.path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := openPushStore(nf.store.path, nf.clock.Now); err == nil || !strings.Contains(err.Error(), "accessible to other users") {
		t.Fatalf("a group-readable push.json was accepted: %v", err)
	}
	if err := os.Chmod(nf.store.path, 0o604); err != nil {
		t.Fatal(err)
	}
	if _, err := openPushStore(nf.store.path, nf.clock.Now); err == nil {
		t.Fatal("a world-readable push.json was accepted")
	}
}

func TestVAPIDKeysAreGeneratedOnceStoredPrivatelyAndLooseFilesRefused(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "vapid.json")
	first, err := loadVAPID(path)
	if err != nil || first.Private == "" || first.Public == "" {
		t.Fatalf("%+v %v", first, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("vapid.json mode %v %v", info, err)
	}
	second, err := loadVAPID(path)
	if err != nil || second != first {
		t.Fatalf("keys changed across restarts: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadVAPID(path); err == nil || !strings.Contains(err.Error(), "accessible to other users") {
		t.Fatalf("a world-readable vapid.json was accepted: %v", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"private":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadVAPID(path); err == nil {
		t.Fatal("a vapid.json with no public key was accepted")
	}
	if err := os.WriteFile(path, []byte(`not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadVAPID(path); err == nil {
		t.Fatal("a corrupt vapid.json was accepted")
	}
}

func TestVAPIDSubjectIsAMailtoAddressOrAnHTTPSURLWithAHostAndNoUserinfo(t *testing.T) {
	for _, ok := range []string{"mailto:nate@example.com", "mailto:ops+broker@sub.example.org", "https://broker.tailnet-test.ts.net", "https://example.com/contact", "https://example.com:8443", "https://a.b-c.example"} {
		if got, err := parseVAPIDSubject(ok); err != nil || got != ok {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "nate@example.com", "http://example.com", "HTTPS://example.com", "ftp://example.com", "https:", "https://", "https:///path", "https://:443",
		"https://user@example.com", "https://user:pw@example.com", "https://@example.com", "https://exa mple.com", "https://example.com\nX: y",
		"https://example.com#frag", "https://-example.com", "https://exa_mple.com", "https://example.com\u202e", "https:example.com",
		"mailto:", "mailto:nate", "mailto:a b@example.com", "mailto:a@b", "mailto:a@example.com\nX: y", "mailto:a@b@example.com",
	} {
		if _, err := parseVAPIDSubject(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestSetupPushDefaultsToTheAppOriginKeepsAnExplicitSubjectAndIsOffOnlyWhenNothingUsable(t *testing.T) {
	nf := newNotifyFixture(t)
	dir := shortTempDir(t)
	cfg := Config{StateDir: dir}
	notifier, public, err := setupPush(cfg, "", nf.store, nil, nf.creds, nf.clock.Now, slogTo(nf.logs))
	if err != nil || notifier != nil || public != "" {
		t.Fatalf("push should be off without a subject or an origin: %v %v %q", notifier, err, public)
	}
	if !strings.Contains(nf.logs.String(), "push notifications are disabled") || !strings.Contains(nf.logs.String(), "BROKER_WEB_VAPID_SUBJECT") {
		t.Fatalf("no clear log line: %s", nf.logs.String())
	}
	if _, err := os.Stat(cfg.vapidPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("keys were generated while push is disabled")
	}
	notifier, public, err = setupPush(cfg, testOrigin, nf.store, &Broker{}, nf.creds, nf.clock.Now, slogTo(nf.logs))
	if err != nil || notifier == nil || public == "" {
		t.Fatalf("push should be on by default: %v %q", err, public)
	}
	if got := notifier.sender.(webPushSender).subject; got != testOrigin {
		t.Fatalf("default subject %q, want %q", got, testOrigin)
	}
	cfg.VAPIDSubject = "mailto:nate@example.com"
	notifier, _, err = setupPush(cfg, testOrigin, nf.store, &Broker{}, nf.creds, nf.clock.Now, slogTo(nf.logs))
	if err != nil || notifier == nil || notifier.sender.(webPushSender).subject != "mailto:nate@example.com" {
		t.Fatalf("an explicit subject must win: %v", err)
	}
	cfg.VAPIDSubject = "https://example.org/contact"
	notifier, _, err = setupPush(cfg, testOrigin, nf.store, &Broker{}, nf.creds, nf.clock.Now, slogTo(nf.logs))
	if err != nil || notifier == nil || notifier.sender.(webPushSender).subject != "https://example.org/contact" {
		t.Fatalf("an explicit https subject must win: %v", err)
	}
	keys, _ := loadVAPID(cfg.vapidPath())
	if keys.Public != public {
		t.Fatal("the advertised public key is not the stored one")
	}
	cfg.VAPIDSubject = "http://example.org"
	if notifier, _, err := setupPush(cfg, testOrigin, nf.store, &Broker{}, nf.creds, nf.clock.Now, slogTo(nf.logs)); err != nil || notifier != nil {
		t.Fatalf("a malformed explicit subject must not silently fall back to the default: %v %v", notifier, err)
	}
	cfg.VAPIDSubject = ""
	if err := os.Chmod(cfg.vapidPath(), 0o666); err != nil {
		t.Fatal(err)
	}
	if _, _, err := setupPush(cfg, testOrigin, nf.store, &Broker{}, nf.creds, nf.clock.Now, slogTo(nf.logs)); err == nil {
		t.Fatal("start-up accepted a loose vapid.json")
	}
}

type captureClient struct{ auth string }

func (c *captureClient) Do(req *http.Request) (*http.Response, error) {
	c.auth = req.Header.Get("Authorization")
	return &http.Response{StatusCode: 201, Body: io.NopCloser(strings.NewReader(""))}, nil
}

func TestVAPIDTokenCarriesAnHTTPSSubjectWholeAndAMailtoSubjectAsMailto(t *testing.T) {
	keys, err := loadVAPID(shortTempDir(t) + "/vapid.json")
	if err != nil {
		t.Fatal(err)
	}
	p256dh, authKey := testSubscriptionKeys(t)
	sub := PushSub{Endpoint: "https://fcm.googleapis.com/fcm/send/abc", P256dh: p256dh, Auth: authKey}
	for subject, want := range map[string]string{"https://broker.x.ts.net": "https://broker.x.ts.net", "mailto:a@example.com": "mailto:a@example.com"} {
		client := &captureClient{}
		sender := webPushSender{keys: keys, subject: subject, client: client}
		if status, err := sender.Send(t.Context(), sub, []byte(`{"t":"test"}`), pushOptions{TTL: 60}); err != nil || status != 201 {
			t.Fatalf("%s: %d %v", subject, status, err)
		}
		m := regexp.MustCompile(`t=([^,]+)`).FindStringSubmatch(client.auth)
		if m == nil {
			t.Fatalf("no vapid token in %q", client.auth)
		}
		payload, err := base64.RawURLEncoding.DecodeString(strings.Split(m[1], ".")[1])
		if err != nil {
			t.Fatal(err)
		}
		var claims struct {
			Sub string `json:"sub"`
		}
		if err := json.Unmarshal(payload, &claims); err != nil || claims.Sub != want {
			t.Errorf("subject %s produced sub %q (%v), want %q", subject, claims.Sub, err, want)
		}
	}
}

func TestConfigReadsTheVAPIDSubject(t *testing.T) {
	env := map[string]string{"BROKER_WEB_VAPID_SUBJECT": " mailto:nate@example.com ", "BROKER_WEB_STATE": "/s"}
	cfg, err := loadConfig(func(k string) string { return env[k] }, "/home/x")
	if err != nil || cfg.VAPIDSubject != "mailto:nate@example.com" || cfg.vapidPath() != "/s/vapid.json" || cfg.pushPath() != "/s/push.json" {
		t.Fatalf("%+v %v", cfg, err)
	}
}
