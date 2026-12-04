package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func newShowFixture(t *testing.T) (*termFixture, *softDevice) {
	t.Helper()
	tf, d := newDeviceSessionFixture(t)
	tf.app.showWait, tf.app.showEvery = 400*time.Millisecond, 10*time.Millisecond
	tf.herdr.WithMux(muxRex, "broker-rex")
	tf.start(d, nil)
	return tf, d
}

func (tf *termFixture) start(d *softDevice, overrides map[string]any) {
	tf.t.Helper()
	if rec := d.do(keyFull, "POST", "/api/device/session/new", alertSession(overrides)); rec.Code != 200 {
		tf.t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func (d *softDevice) show(key deviceKey, session string) *httptest.ResponseRecorder {
	return d.do(key, "POST", "/api/device/session/show", map[string]string{"session": session})
}

func (tf *termFixture) iosCalls() (out [][]string) {
	for _, a := range tf.argvs() {
		if slices.Contains(a, "ios") {
			out = append(out, a)
		}
	}
	return out
}

func TestShowWaitsForRexThenAsksOnce(t *testing.T) {
	tf, d := newShowFixture(t)
	tf.dir.write("ios.txt", "no_ios_client no_ios_client ok")
	rec := d.show(keyFull, "w7")
	if body := decodeBody(t, rec); rec.Code != 200 || body["ok"] != true || body["result"] != showDone {
		t.Fatalf("%d %v", rec.Code, body)
	}
	calls := tf.iosCalls()
	if len(calls) != 3 || !slices.Equal(calls[2], []string{"ios", "select", "--session", "w7", "--node", "nates-iphone", "--window", "w7:t1"}) {
		t.Fatalf("%q", calls)
	}
}

func TestShowReportsEachOutcomeAndRetriesOnlyAMissingClient(t *testing.T) {
	for code, want := range map[string]struct {
		status int
		result string
		many   bool
	}{
		"no_ios_client":          {504, showNoClient, true},
		"ambiguous_ios_client":   {409, showAmbiguous, false},
		"other_ios_client":       {504, showNoClient, true},
		"rex_client_unavailable": {504, showUnknown, true},
		"machine_unreachable":    {504, showUnknown, true},
		"silent":                 {504, showUnknown, true},
		"rex_not_found":          {504, showNoClient, true},
		"rex_timeout":            {504, showUnknown, true},
		"machine_timeout":        {504, showUnknown, true},
		"rex_refused":            {502, showRefused, false},
		"usage":                  {503, showNoAdapter, false},
	} {
		tf, d := newShowFixture(t)
		tf.dir.write("ios.txt", code)
		rec := d.show(keyFull, "w7")
		body := decodeBody(t, rec)
		if rec.Code != want.status || body["result"] != want.result || body["ok"] != false || body["error"] == "" {
			t.Errorf("%s: %d %v", code, rec.Code, body)
		}
		if n := len(tf.iosCalls()); (n > 1) != want.many {
			t.Errorf("%s: asked %d times", code, n)
		}
	}
}

func TestShowSteersOnlyToThisDevicesRecentSessions(t *testing.T) {
	tf, d := newShowFixture(t)
	for _, key := range []deviceKey{keyRead, keyQuick} {
		if rec := d.show(key, "w7"); rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d", key, rec.Code)
		}
	}
	if rec := tf.serve("POST", "/api/device/session/show", map[string]string{"session": "w7"}, d.unlock()); rec.Code != http.StatusUnauthorized {
		t.Errorf("bearer: %d", rec.Code)
	}
	other := newSoftDevice(t, tf.fixture).enroll()
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"another device": other.show(keyFull, "w7"), "unknown": d.show(keyFull, "w8"), "empty": d.show(keyFull, ""),
	} {
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	tf.clock.Advance(recentSessionTTL)
	if rec := d.show(keyFull, "w7"); rec.Code != http.StatusNotFound {
		t.Errorf("old: %d", rec.Code)
	}
	if len(tf.iosCalls()) != 0 {
		t.Fatalf("%q", tf.iosCalls())
	}
}

func TestShowStaysOnTheSessionsMachineAndSurvivesADroppedConnection(t *testing.T) {
	tf, d := newShowFixture(t)
	tf.start(d, map[string]any{"machine": "agent"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s, busy := tf.app.recent.claim(d.id, "w7")
	if busy || s.machine != "agent" {
		t.Fatalf("%+v %v", s, busy)
	}
	tf.app.recent.release(s)
	if rec := d.do(keyFull, "POST", "/api/device/session/show", map[string]string{"session": "w7"}, func(r *http.Request) { *r = *r.WithContext(ctx) }); rec.Code != 200 {
		t.Fatalf("a dropped connection ended the wait: %d %s", rec.Code, rec.Body)
	}
	if got := tf.iosCalls(); len(got) != 1 || !slices.Equal(got[0][:4], []string{"--machine", "agent", "ios", "select"}) {
		t.Fatalf("%q", got)
	}
}

func TestShowRunsOneAtATimeAndStopsForARevokedDevice(t *testing.T) {
	tf, d := newShowFixture(t)
	s, _ := tf.app.recent.claim(d.id, "w7")
	if rec := d.show(keyFull, "w7"); rec.Code != http.StatusTooManyRequests || decodeBody(t, rec)["code"] != "waiting" {
		t.Fatal(rec.Code, rec.Body)
	}
	if _, err := tf.app.devices.Revoke(d.id); err != nil {
		t.Fatal(err)
	}
	if result, code := tf.app.showOnIOS(t.Context(), s, "n"); result != showRefused || code != "revoked" || len(tf.iosCalls()) != 0 {
		t.Fatalf("%s %s", result, code)
	}
}

func TestShowNeedsRex(t *testing.T) {
	tf, d := newShowFixture(t)
	tf.herdr.WithMux(muxHerdr, "herdr")
	if rec := d.show(keyFull, "w7"); rec.Code != http.StatusServiceUnavailable || len(tf.iosCalls()) != 0 {
		t.Fatal(rec.Code)
	}
}

func TestRecentSessionsAreBounded(t *testing.T) {
	b := newRecentSessions(newFakeClock().Now)
	for range maxRecentSession + 5 {
		b.add("d", "", startedPane{Session: "s"})
	}
	if len(b.list) != maxRecentSession {
		t.Fatal(len(b.list))
	}
}

func TestASessionWithoutAnIDIsNeverRemembered(t *testing.T) {
	b := newRecentSessions(newFakeClock().Now)
	b.add("d", "", startedPane{Pane: "p"})
	if s, _ := b.claim("d", ""); s != nil {
		t.Fatal("an empty id matched")
	}
}

func TestShowCanBeAskedAgainOnceItEnds(t *testing.T) {
	_, d := newShowFixture(t)
	for range 2 {
		if rec := d.show(keyFull, "w7"); rec.Code != 200 {
			t.Fatal(rec.Code)
		}
	}
}

func TestAMissingClientNamesTheServerThatWasAsked(t *testing.T) {
	for machine, want := range map[string]string{"agent": "Rex on this device is not connected to agent's Rex server", "local": "Rex on this device is not connected to this machine's Rex server"} {
		tf, d := newDeviceSessionFixture(t)
		tf.app.showWait, tf.app.showEvery = 50*time.Millisecond, 10*time.Millisecond
		tf.herdr.WithMux(muxRex, "broker-rex")
		tf.start(d, map[string]any{"machine": machine})
		tf.dir.write("ios.txt", "no_ios_client")
		if body := decodeBody(t, d.show(keyFull, "w7")); body["error"] != want || body["result"] != showNoClient {
			t.Errorf("%s: %v", machine, body)
		}
	}
}

func TestAnUnansweredAskIsUnknownEvenIfRexThenLeavesButDoneWins(t *testing.T) {
	for script, want := range map[string]string{"rex_timeout no_ios_client": showUnknown, "rex_timeout ok": showDone, "no_ios_client rex_refused": showRefused, "ios_unanswered ambiguous_ios_client": showUnknown, "rex_timeout rex_refused": showUnknown} {
		tf, d := newShowFixture(t)
		tf.dir.write("ios.txt", script)
		if body := decodeBody(t, d.show(keyFull, "w7")); body["result"] != want {
			t.Errorf("%s: %v", script, body)
		}
	}
}

func TestShowSaysWhenAnotherDevicesRexIsThere(t *testing.T) {
	tf, d := newShowFixture(t)
	tf.dir.write("ios.txt", "other_ios_client")
	if body := decodeBody(t, d.show(keyFull, "w7")); body["error"] != "Rex is connected to this machine's Rex server from another device, not this one" {
		t.Fatal(body)
	}
}

func TestShowStopsForAShutdownAndSaysSo(t *testing.T) {
	tf, d := newShowFixture(t)
	tf.app.showWait = time.Minute
	tf.dir.write("ios.txt", "no_ios_client")
	tf.app.Close()
	began := time.Now()
	rec := d.show(keyFull, "w7")
	if body := decodeBody(t, rec); rec.Code != 503 || body["result"] != showStopped || time.Since(began) > 20*time.Second {
		t.Fatalf("%d %v", rec.Code, body)
	}
}

func TestShowNeedsADeviceName(t *testing.T) {
	tf, d := newShowFixture(t)
	s, _ := tf.app.recent.claim(d.id, "w7")
	if result, code := tf.app.showOnIOS(t.Context(), s, ""); result != showRefused || code != "no-device-name" || len(tf.iosCalls()) != 0 {
		t.Fatal(result, code)
	}
}

func TestNodeLabelIsTheFirstPlainLabel(t *testing.T) {
	for in, want := range map[string]string{"Nates-iPhone.tail1.ts.net.": "nates-iphone", "x": "x", "": "", "-x.y": "", "a b.c": "", "--node.x": ""} {
		if got := nodeLabel(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

func TestShowStopsAfterAFewUnansweredAsks(t *testing.T) {
	tf, d := newShowFixture(t)
	tf.app.showWait = time.Minute
	tf.dir.write("ios.txt", "ios_unanswered")
	if body := decodeBody(t, d.show(keyFull, "w7")); body["result"] != showUnknown || len(tf.iosCalls()) != maxUnanswered {
		t.Fatalf("%v after %d asks", body, len(tf.iosCalls()))
	}
}

func TestShowUsesTheNameThePhoneHasNow(t *testing.T) {
	tf, d := newShowFixture(t)
	tf.who.set(phoneAddr, Identity{StableID: "nPHONE", Name: "renamed", LoginName: testOwner, Addrs: []netip.Addr{netip.MustParseAddr("100.64.0.7")}})
	tf.clock.Advance(time.Minute)
	d.show(keyFull, "w7")
	if got := tf.iosCalls(); len(got) != 1 || got[0][5] != "renamed" {
		t.Fatalf("%q", got)
	}
}

func TestShowNeedsAUsableAdapter(t *testing.T) {
	tf, d := newShowFixture(t)
	tf.herdr.Disable(errors.New("mismatch"))
	if rec := d.show(keyFull, "w7"); rec.Code != http.StatusServiceUnavailable || len(tf.iosCalls()) != 0 {
		t.Fatal(rec.Code)
	}
}

func TestShowSaysWhenTheAdapterCannotRun(t *testing.T) {
	for script, want := range map[string]string{"": showNoAdapter, "denied": showNoAdapter, "rex_timeout": showUnknown} {
		tf, d := newShowFixture(t)
		tf.app.showWait, tf.app.showEvery = time.Minute, 300*time.Millisecond
		bin := tf.herdr.bin
		t.Cleanup(func() { tf.herdr.bin = bin })
		switch script {
		case "":
			tf.herdr.bin = bin + ".gone"
		case "denied":
			tf.herdr.bin = filepath.Join(t.TempDir(), "adapter")
			if err := os.WriteFile(tf.herdr.bin, []byte("#!/bin/sh\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		default:
			// Asked once, then the binary goes away.
			tf.dir.write("ios.txt", script)
			link := filepath.Join(t.TempDir(), "adapter")
			if err := os.Symlink(bin, link); err != nil {
				t.Fatal(err)
			}
			tf.herdr.bin = link
			go func() {
				for len(tf.iosCalls()) == 0 {
					time.Sleep(5 * time.Millisecond)
				}
				_ = os.Remove(link)
			}()
		}
		body := decodeBody(t, d.show(keyFull, "w7"))
		if body["result"] != want || body["code"] != "adapter_missing" {
			t.Errorf("%q: %v", script, body)
		}
	}
}

func TestABusyDeviceLeavesItsOtherSessionsFree(t *testing.T) {
	b := newRecentSessions(newFakeClock().Now)
	b.add("d", "", startedPane{Session: "one"})
	b.add("d", "", startedPane{Session: "two"})
	one, _ := b.claim("d", "one")
	if _, busy := b.claim("d", "two"); !busy {
		t.Fatal("two waits at once")
	}
	b.release(one)
	if two, busy := b.claim("d", "two"); two == nil || busy {
		t.Fatal("a refused claim left the session busy for good")
	}
}

func TestShowIsLimitedPerDeviceAndReleasesWhatItRefuses(t *testing.T) {
	tf, d := newShowFixture(t)
	for range showLimit {
		d.show(keyFull, "w8") // unknown sessions are not charged
	}
	for i := range showLimit {
		if rec := d.show(keyFull, "w7"); rec.Code != 200 {
			t.Fatalf("%d: %d", i, rec.Code)
		}
	}
	for range 2 {
		if rec := d.show(keyFull, "w7"); rec.Code != http.StatusTooManyRequests || decodeBody(t, rec)["code"] != "limited" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	if n := len(tf.iosCalls()); n != showLimit {
		t.Fatal(n)
	}
	if tf.app.showLimit.Allow(d.id) || !tf.app.showLimit.Allow("another device") {
		t.Fatal("the limit is not this device's own")
	}
	tf.clock.Advance(showSpan)
	if rec := d.show(keyFull, "w7"); rec.Code != 200 {
		t.Fatal(rec.Code)
	}
}

func TestADroppedClientIsAskedForTheWholeWait(t *testing.T) {
	for script, want := range map[string]string{"": showUnknown, " no_ios_client": showUnknown, " ok": showDone} {
		tf, d := newShowFixture(t)
		tf.app.showWait = 3 * time.Second
		const drops = "rex_client_unavailable rex_client_unavailable rex_client_unavailable rex_client_unavailable"
		if script == " ok" {
			tf.app.showWait = time.Minute
		}
		tf.dir.write("ios.txt", drops+script)
		if body := decodeBody(t, d.show(keyFull, "w7")); body["result"] != want || len(tf.iosCalls()) <= maxUnanswered {
			t.Errorf("%q: %v after %d asks", script, body, len(tf.iosCalls()))
		}
	}
}

func TestAnAdapterThatCannotStartIsTriedAgain(t *testing.T) {
	for _, fixed := range []bool{true, false} {
		tf, d := newShowFixture(t)
		bin, link := tf.herdr.bin, filepath.Join(t.TempDir(), "adapter")
		t.Cleanup(func() { tf.herdr.bin = bin })
		if err := os.WriteFile(link, []byte{0, 1, 2, 3}, 0o700); err != nil {
			t.Fatal(err)
		}
		tf.herdr.bin = link
		want := showNoAdapter
		if fixed {
			want, tf.app.showWait = showDone, time.Minute
			time.AfterFunc(100*time.Millisecond, func() {
				_ = os.Symlink(bin, link+".new")
				_ = os.Rename(link+".new", link)
			})
		}
		body := decodeBody(t, d.show(keyFull, "w7"))
		if body["result"] != want || !fixed && body["code"] != "adapter_not_run" {
			t.Errorf("fixed %v: %v", fixed, body)
		}
	}
}

func TestADropDoesNotCountAsAnUnansweredAsk(t *testing.T) {
	tf, d := newShowFixture(t)
	tf.app.showWait = time.Minute
	tf.dir.write("ios.txt", "rex_client_unavailable rex_client_unavailable rex_client_unavailable rex_client_unavailable ios_unanswered")
	if body := decodeBody(t, d.show(keyFull, "w7")); body["result"] != showUnknown || len(tf.iosCalls()) != 4+maxUnanswered {
		t.Fatalf("%v after %d asks", body, len(tf.iosCalls()))
	}
}

func TestShowOutlastsManyDrops(t *testing.T) {
	tf, d := newShowFixture(t)
	tf.app.showWait = time.Minute
	tf.dir.write("ios.txt", strings.Repeat("rex_client_unavailable ", 12)+"ok")
	if body := decodeBody(t, d.show(keyFull, "w7")); body["result"] != showDone || len(tf.iosCalls()) != 13 {
		t.Fatalf("%v after %d asks", body, len(tf.iosCalls()))
	}
}

func TestAFailedStartDoesNotHideWhatRexSaid(t *testing.T) {
	tf, d := newShowFixture(t)
	tf.app.showWait = 3 * time.Second
	tf.app.showEvery = 200 * time.Millisecond
	tf.dir.write("ios.txt", "other_ios_client")
	bin, link := tf.herdr.bin, filepath.Join(t.TempDir(), "adapter")
	t.Cleanup(func() { tf.herdr.bin = bin })
	if err := os.Symlink(bin, link); err != nil {
		t.Fatal(err)
	}
	tf.herdr.bin = link
	go func() {
		for len(tf.iosCalls()) == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		_ = os.WriteFile(link+".new", []byte{0, 1, 2, 3}, 0o700)
		_ = os.Rename(link+".new", link)
	}()
	if body := decodeBody(t, d.show(keyFull, "w7")); body["result"] != showNoClient || body["code"] != "other_ios_client" {
		t.Fatal(body)
	}
}
