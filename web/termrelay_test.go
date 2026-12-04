package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func (tf *termFixture) fastWatch() {
	tf.app.termWatch = 20 * time.Millisecond
}

type liveView struct {
	tf   *termFixture
	conn *websocket.Conn
	info fakeAttachInfo
}

func (tf *termFixture) openView(machine, pane string) liveView {
	tf.t.Helper()
	tf.fastWatch()
	n := len(tf.dir.attaches())
	conn := tf.mustDial(tf.ticket(machine, pane, "view", false))
	readUntil(tf.t, conn, fakeOutput)
	return liveView{tf, conn, tf.dir.waitAttaches(n + 1)[n]}
}

func (tf *termFixture) openInput(machine, pane string) liveView {
	tf.t.Helper()
	tf.fastWatch()
	n := len(tf.dir.attaches())
	conn := tf.mustDial(tf.ticket(machine, pane, "input", false))
	readUntil(tf.t, conn, fakeOutput)
	return liveView{tf, conn, tf.dir.waitAttaches(n + 1)[n]}
}

func (v liveView) waitGone() {
	v.tf.t.Helper()
	waitDead(v.tf.t, "the attach and its child", v.info.PID, v.info.Child)
}

func (tf *termFixture) waitFree(machine, pane string) {
	tf.t.Helper()
	waitFor(tf.t, "the pane to be released", func() bool { return !tf.app.terms.occupied(attachKey{machine, pane}) })
}

func TestUpgradeIsRefusedWithoutEveryRequiredCheck(t *testing.T) {
	tf := newTermFixture(t)
	cases := []struct {
		name      string
		overrides map[string]string
		want      int
	}{
		{"foreign origin", map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		{"origin with another scheme", map[string]string{"Origin": "http://" + testFQDN}, http.StatusForbidden},
		{"origin with a port", map[string]string{"Origin": testOrigin + ":8443"}, http.StatusForbidden},
		{"origin that only starts like ours", map[string]string{"Origin": testOrigin + ".evil.example"}, http.StatusForbidden},
		{"origin that only ends like ours", map[string]string{"Origin": "https://evil." + testFQDN}, http.StatusForbidden},
		{"origin with a path", map[string]string{"Origin": testOrigin + "/"}, http.StatusForbidden},
		{"no origin", map[string]string{"Origin": ""}, http.StatusForbidden},
		{"cross-site fetch", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"same-site fetch", map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"user-initiated fetch", map[string]string{"Sec-Fetch-Site": "none"}, http.StatusForbidden},
		{"no origin and no fetch metadata", map[string]string{"Origin": "", "Sec-Fetch-Site": ""}, http.StatusForbidden},
		{"wrong origin and no fetch metadata", map[string]string{"Origin": "https://evil.example", "Sec-Fetch-Site": ""}, http.StatusForbidden},
		{"no cookie", map[string]string{"Cookie": ""}, http.StatusUnauthorized},
		{"garbage cookie", map[string]string{"Cookie": sessionCookie + "=garbage"}, http.StatusUnauthorized},
		{"subprotocol offered", map[string]string{"Sec-WebSocket-Protocol": "terminal"}, http.StatusBadRequest},
		{"the host box", map[string]string{"X-Test-Remote": hostAddr}, http.StatusForbidden},
		{"an unknown node", map[string]string{"X-Test-Remote": "100.64.9.9:1"}, http.StatusForbidden},
	}
	for _, tc := range cases {
		if got := tf.refusedStatus(tf.ticket("", "w1:p1", "view", false), tc.overrides); got != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, got, tc.want)
		}
	}
	if got := tf.refusedStatus("", nil); got != http.StatusForbidden {
		t.Errorf("no ticket: %d", got)
	}
	for _, bad := range []string{"unknown", "AAAA", strings.Repeat("a", 300)} {
		if got := tf.refusedStatus(bad, nil); got != http.StatusForbidden {
			t.Errorf("ticket %q: %d", bad, got)
		}
	}
	if len(tf.dir.attaches()) != 0 {
		t.Fatalf("a refused upgrade started herdr: %v", tf.dir.attaches())
	}
}

func TestChromeUpgradeWithoutFetchMetadataIsAcceptedOnItsOriginAndTicket(t *testing.T) {
	tf := newTermFixture(t)
	conn, resp, err := tf.dial(tf.ticket("", "w1:p1", "view", false), map[string]string{"Sec-Fetch-Site": ""})
	if err != nil {
		t.Fatalf("a handshake with Origin and no Sec-Fetch-Site was refused: %v %v", err, resp)
	}
	t.Cleanup(func() { conn.CloseNow() })
	readUntil(t, conn, fakeOutput)
	if got := tf.refusedStatus(tf.ticket("", "w1:p1", "view", true), map[string]string{"Sec-Fetch-Site": "cross-site"}); got != http.StatusForbidden {
		t.Fatalf("cross-site upgrade: %d", got)
	}
}

func TestACookieFromAnotherNodeCannotUpgradeAndIsBurned(t *testing.T) {
	tf := newTermFixture(t)
	ticket := tf.ticket("", "w1:p1", "view", false)
	if got := tf.refusedStatus(ticket, map[string]string{"X-Test-Remote": tabletAddr}); got != http.StatusUnauthorized {
		t.Fatalf("status %d", got)
	}
	if got := tf.refusedStatus(ticket, nil); got != http.StatusUnauthorized {
		t.Fatalf("the cookie survived being seen on another node: %d", got)
	}
}

func TestTicketWorksOnceAndOnlyOnce(t *testing.T) {
	tf := newTermFixture(t)
	ticket := tf.ticket("", "w1:p1", "view", false)
	conn := tf.mustDial(ticket)
	readUntil(t, conn, fakeOutput)
	conn.Close(websocket.StatusNormalClosure, "bye")
	tf.waitFree("", "w1:p1")
	if got := tf.refusedStatus(ticket, nil); got != http.StatusForbidden {
		t.Fatalf("a used ticket upgraded again: %d", got)
	}
	if len(tf.dir.attaches()) != 1 {
		t.Fatalf("attaches %v", tf.dir.attaches())
	}
}

func TestTicketsExpireAfterSixtySeconds(t *testing.T) {
	tf := newTermFixture(t)
	ticket := tf.ticket("", "w1:p1", "view", false)
	tf.clock.Advance(termTicketTTL - time.Second)
	if _, ok := tf.app.terms.tickets[ticket]; !ok {
		t.Fatal("ticket vanished early")
	}
	tf.clock.Advance(2 * time.Second)
	if got := tf.refusedStatus(ticket, nil); got != http.StatusForbidden {
		t.Fatalf("an expired ticket upgraded: %d", got)
	}
}

func TestTicketIsBoundToSessionCredentialNodeAndInputGrant(t *testing.T) {
	tf := newTermFixture(t)
	session := tf.sessionOf(tf.cookie)
	base := termTicket{sessionID: session.ID, credID: tf.cred, nodeID: "nPHONE", key: attachKey{"", "w1:p1"}, mode: "view"}
	mutations := map[string]func(*termTicket){
		"another session":                  func(tk *termTicket) { tk.sessionID = "someone-else" },
		"another credential":               func(tk *termTicket) { tk.credID = "other-credential" },
		"another node":                     func(tk *termTicket) { tk.nodeID = "nTABLET" },
		"input on a session with no grant": func(tk *termTicket) { tk.mode = "input" },
	}
	for name, mutate := range mutations {
		tk := base
		mutate(&tk)
		token, err := tf.app.terms.issue(tk)
		if err != nil {
			t.Fatal(err)
		}
		if got := tf.refusedStatus(token, nil); got != http.StatusForbidden {
			t.Errorf("%s: %d", name, got)
		}
	}
	if len(tf.dir.attaches()) != 0 {
		t.Fatal("herdr ran for a mismatched ticket")
	}
	token, _ := tf.app.terms.issue(base)
	conn := tf.mustDial(token)
	readUntil(t, conn, fakeOutput)
}

func TestTheTicketDecidesPaneMachineAndModeNotTheURL(t *testing.T) {
	tf := newTermFixture(t)
	conn := tf.mustDial(tf.ticket("agent", "w1:p1", "view", false) + "&pane=w1:p2&machine=&mode=input")
	readUntil(t, conn, fakeOutput)
	info := tf.dir.waitAttaches(1)[0]
	want := []string{"-tt", "-o", "BatchMode=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "ClearAllForwardings=yes",
		"-o", "PermitLocalCommand=no", "agent-target", "--", "env", "COLORTERM=truecolor", "herdr", "agent", "attach", "w1:p1", "--takeover"}
	if !slices.Equal(info.Args, want) {
		t.Fatalf("herdr was run with %q", info.Args)
	}
	send(t, conn, websocket.MessageBinary, "typed-into-the-wrong-mode")
	send(t, conn, websocket.MessageText, `{"t":"resize","cols":90,"rows":30}`)
	readUntil(t, conn, "SIZE 30 90")
	if got := tf.dir.stdin(info.PID); got != "" {
		t.Fatalf("a view ticket carrying ?mode=input forwarded %q", got)
	}
}

func TestViewOnlyDropsEveryKeystrokeAndOnlyResizePasses(t *testing.T) {
	tf := newTermFixture(t)
	v := tf.openView("", "w1:p1")
	send(t, v.conn, websocket.MessageBinary, "KEYSTROKE-SECRET\n")
	send(t, v.conn, websocket.MessageBinary, "\x03")
	send(t, v.conn, websocket.MessageBinary, strings.Repeat("A", 20000))
	send(t, v.conn, websocket.MessageText, `{"t":"resize","cols":100,"rows":30}`)
	seen := readUntil(t, v.conn, "SIZE 30 100")
	send(t, v.conn, websocket.MessageBinary, "more keys")
	send(t, v.conn, websocket.MessageText, `{"t":"resize","cols":120,"rows":40}`)
	seen += readUntil(t, v.conn, "SIZE 40 120")
	if strings.Contains(seen, "GOT:") {
		t.Fatalf("the pty received keystrokes in view-only mode: %q", seen)
	}
	v.conn.Close(websocket.StatusNormalClosure, "")
	v.waitGone()
	if got := tf.dir.stdin(v.info.PID); got != "" {
		t.Fatalf("the child's stdin received %q", got)
	}
}

func (tf *termFixture) setForeground(pane string, names ...string) {
	tf.t.Helper()
	body := fakeForeground(names...)
	if len(names) == 1 && names[0] == "FAIL" {
		body = "FAIL"
	}
	tf.dir.write("procinfo."+strings.ReplaceAll(pane, ":", "_")+".json", body)
	tf.app.fg.entry(attachKey{"", pane}).mu.Lock()
	tf.app.fg.entry(attachKey{"", pane}).at = time.Time{}
	tf.app.fg.entry(attachKey{"", pane}).mu.Unlock()
}

func (tf *termFixture) fastWheel() {
	tf.app.wheelEvery = 20 * time.Millisecond
	tf.app.fg.ttl = 5 * time.Millisecond
}

func TestViewModeWheelIsIgnoredWhileTheForegroundIsNotClaudeAndTheSessionSurvives(t *testing.T) {
	tf := newTermFixture(t)
	tf.fastWheel()
	tf.setForeground("w1:p2", "codex")
	v := tf.openView("", "w1:p2")
	send(t, v.conn, websocket.MessageText, `{"t":"wheel","dir":"up","n":3}`)
	send(t, v.conn, websocket.MessageText, `{"t":"resize","cols":100,"rows":30}`)
	readUntil(t, v.conn, "SIZE 30 100")
	v.conn.Close(websocket.StatusNormalClosure, "")
	v.waitGone()
	if got := tf.dir.stdin(v.info.PID); got != "" {
		t.Fatalf("a view-mode wheel frame for a codex foreground reached the pty: %q", got)
	}
}

func TestViewModeWheelFollowsTheForegroundProcessWhileTheSocketStaysOpen(t *testing.T) {
	tf := newTermFixture(t)
	tf.fastWheel()
	up := `{"t":"wheel","dir":"up","n":1}`
	notch := "\x1b[<64;1;1M"
	v := tf.openView("", "w1:p1")
	send(t, v.conn, websocket.MessageText, up)
	waitFor(t, "the first wheel bytes", func() bool { return tf.dir.stdin(v.info.PID) == notch })

	tf.setForeground("w1:p1", "vim")
	readUntil(t, v.conn, `{"t":"wheel","ok":false}`)
	send(t, v.conn, websocket.MessageText, up)

	tf.setForeground("w1:p1", "claude", "node")
	send(t, v.conn, websocket.MessageText, up)

	tf.setForeground("w1:p1", "claude")
	readUntil(t, v.conn, `{"t":"wheel","ok":true}`)
	send(t, v.conn, websocket.MessageText, up)
	waitFor(t, "the second wheel bytes", func() bool { return tf.dir.stdin(v.info.PID) == notch+notch })
	v.conn.Close(websocket.StatusNormalClosure, "")
	v.waitGone()
	if got := tf.dir.stdin(v.info.PID); got != notch+notch {
		t.Fatalf("stdin %q: frames sent while the foreground was not claude got through", got)
	}
}

func TestViewModeWheelFailsClosedWhenTheProcessProbeFails(t *testing.T) {
	tf := newTermFixture(t)
	tf.fastWheel()
	v := tf.openView("", "w1:p1")
	tf.setForeground("w1:p1", "FAIL")
	readUntil(t, v.conn, `{"t":"wheel","ok":false}`)
	send(t, v.conn, websocket.MessageText, `{"t":"wheel","dir":"up","n":1}`)
	tf.setForeground("w1:p1", "claude")
	readUntil(t, v.conn, `{"t":"wheel","ok":true}`)
	v.conn.Close(websocket.StatusNormalClosure, "")
	v.waitGone()
	if got := tf.dir.stdin(v.info.PID); got != "" {
		t.Fatalf("a frame got through while the probe failed: %q", got)
	}
}

func TestTicketsCarryTheWheelFlagForClaudeForegroundViewsAndEveryInputSession(t *testing.T) {
	tf := newTermFixture(t)
	tf.setForeground("w1:p2", "less")
	for _, c := range []struct {
		pane, mode string
		want       bool
	}{{"w1:p1", "view", true}, {"w1:p2", "view", false}, {"w1:p2", "input", true}} {
		if c.mode == "input" {
			tf.grantInput()
		}
		body := decodeBody(t, tf.requestTicket("", c.pane, c.mode, true))
		if body["wheel"] != c.want || tf.app.terms.tickets[body["ticket"].(string)].wheel != c.want {
			t.Errorf("%s %s: ticket wheel %v, want %v", c.pane, c.mode, body["wheel"], c.want)
		}
	}
}

func TestAStaleGateDropsAndAsksForARefreshWithoutBlocking(t *testing.T) {
	g := newWheelGate(false, true, time.Hour)
	if !g.allow() {
		t.Fatal("a fresh allowed gate refused")
	}
	g.checked.Store(time.Now().Add(-2 * time.Hour).UnixNano())
	if g.allow() {
		t.Fatal("a stale gate allowed a frame")
	}
	select {
	case <-g.kick:
	default:
		t.Fatal("a stale gate did not ask for a refresh")
	}
	if !newWheelGate(true, false, time.Nanosecond).allow() {
		t.Fatal("input mode refused")
	}
}

func TestOnlyAnExactlyClaudeForegroundCounts(t *testing.T) {
	for names, want := range map[string]bool{"claude": true, "claude,claude": true, "": false, "claude,vim": false, "node": false, "Claude": false} {
		var in []string
		if names != "" {
			in = strings.Split(names, ",")
		}
		if onlyClaude(in) != want {
			t.Errorf("%q -> %v", names, !want)
		}
	}
}

func TestWheelFramesAreRateLimitedPerConnectionAndTheExcessIsDropped(t *testing.T) {
	tf := newTermFixture(t)
	v := tf.openView("", "w1:p1")
	for range 3 * termWheelRate {
		send(t, v.conn, websocket.MessageText, `{"t":"wheel","dir":"down","n":1}`)
	}
	want := strings.Repeat("\x1b[<65;1;1M", termWheelRate)
	waitFor(t, "the allowed wheel bytes", func() bool { return len(tf.dir.stdin(v.info.PID)) >= len(want) })
	v.conn.Close(websocket.StatusNormalClosure, "")
	v.waitGone()
	if got := tf.dir.stdin(v.info.PID); got != want {
		t.Fatalf("pty got %d bytes, want %d", len(got), len(want))
	}
}

func TestViewModeWritesOnlyTheFixedWheelBytesAndStillDropsBinaryFrames(t *testing.T) {
	tf := newTermFixture(t)
	v := tf.openView("", "w1:p1")
	send(t, v.conn, websocket.MessageBinary, "KEYSTROKE-SECRET\n")
	send(t, v.conn, websocket.MessageText, `{"t":"wheel","dir":"up","n":2}`)
	send(t, v.conn, websocket.MessageBinary, "\x1b[<64;5;5M")
	send(t, v.conn, websocket.MessageText, `{"t":"wheel","dir":"down","n":1}`)
	want := "\x1b[<64;1;1M\x1b[<64;1;1M\x1b[<65;1;1M"
	waitFor(t, "the wheel bytes", func() bool { return len(tf.dir.stdin(v.info.PID)) >= len(want) })
	v.conn.Close(websocket.StatusNormalClosure, "")
	v.waitGone()
	if got := tf.dir.stdin(v.info.PID); got != want {
		t.Fatalf("stdin %q, want %q", got, want)
	}
}

func TestInputModeForwardsWheelFramesForAnyAgentAsTheSameFixedBytes(t *testing.T) {
	tf := newTermFixture(t)
	v := tf.openInput("", "w1:p2")
	send(t, v.conn, websocket.MessageText, `{"t":"wheel","dir":"up","n":1}`)
	send(t, v.conn, websocket.MessageBinary, "ls\n")
	want := "\x1b[<64;1;1Mls\n"
	waitFor(t, "the wheel and keystroke bytes", func() bool { return len(tf.dir.stdin(v.info.PID)) >= len(want) })
	v.conn.Close(websocket.StatusNormalClosure, "")
	v.waitGone()
	if got := tf.dir.stdin(v.info.PID); got != want {
		t.Fatalf("stdin %q", got)
	}
}

func TestInputModeForwardsKeystrokesAndResize(t *testing.T) {
	tf := newTermFixture(t)
	v := tf.openInput("", "w1:p1")
	send(t, v.conn, websocket.MessageBinary, "ls -la\n")
	seen := readUntil(t, v.conn, `GOT:"ls -la\n"`)
	send(t, v.conn, websocket.MessageText, `{"t":"resize","cols":100,"rows":30}`)
	seen += readUntil(t, v.conn, "SIZE 30 100")
	_ = seen
	v.conn.Close(websocket.StatusNormalClosure, "")
	v.waitGone()
	if got := tf.dir.stdin(v.info.PID); got != "ls -la\n" {
		t.Fatalf("stdin %q", got)
	}
}

func TestMalformedControlFramesCloseTheConnectionAndKillTheChild(t *testing.T) {
	tf := newTermFixture(t)
	frames := []string{
		"hello", `{"t":"input","data":"ls\n"}`, `{"t":"resize","cols":0,"rows":10}`, `{"t":"resize","cols":10,"rows":1}`,
		`{"t":"resize","cols":501,"rows":24}`, `{"t":"resize","cols":80,"rows":201}`, `{"t":"resize","cols":-5,"rows":24}`,
		`{"t":"resize","cols":80,"rows":24,"extra":1}`, `{"t":"resize","cols":80,"rows":24} {"t":"resize"}`,
		`{"t":"wheel","dir":"left","n":1}`,
		`{"t":"resize","cols":"80","rows":24}`, `{"t":"resize","cols":80,"rows":24,"pad":"` + strings.Repeat("x", 200) + `"}`,
	}
	for _, frame := range frames {
		v := tf.openView("", "w1:p1")
		send(t, v.conn, websocket.MessageText, frame)
		code, reason := closedWith(t, v.conn)
		if code != websocket.StatusPolicyViolation || reason != "protocol error" {
			t.Errorf("frame %.40q closed with %d %q", frame, code, reason)
		}
		v.waitGone()
		tf.waitFree("", "w1:p1")
		tf.ticket("", "w1:p1", "view", false)
	}
}

func TestOversizeFramesCloseTheConnection(t *testing.T) {
	tf := newTermFixture(t)
	v := tf.openInput("", "w1:p1")
	send(t, v.conn, websocket.MessageBinary, strings.Repeat("A", termReadLimit+1))
	code, _ := closedWith(t, v.conn)
	if code != websocket.StatusMessageTooBig {
		t.Fatalf("code %d", code)
	}
	v.waitGone()
	if got := tf.dir.stdin(v.info.PID); got != "" {
		t.Fatalf("an oversize frame reached the pty: %d bytes", len(got))
	}
}

func TestChildProcessGroupDiesWhenTheClientCloses(t *testing.T) {
	tf := newTermFixture(t)
	v := tf.openView("", "w1:p1")
	if !processAlive(v.info.PID) || !processAlive(v.info.Child) {
		t.Fatal("the fake attach and its grandchild should be running")
	}
	v.conn.Close(websocket.StatusNormalClosure, "bye")
	v.waitGone()
	tf.waitFree("", "w1:p1")
}

func TestChildProcessGroupDiesWhenTheClientVanishes(t *testing.T) {
	tf := newTermFixture(t)
	v := tf.openInput("", "w1:p1")
	v.conn.CloseNow()
	v.waitGone()
}

func TestChildAlsoDiesWhenItIgnoresSIGTERM(t *testing.T) {
	tf := newTermFixture(t)
	tf.dir.setEnv(tf.herdr, "BW_FAKE_IGNORE_TERM=1")
	v := tf.openView("", "w1:p1")
	v.conn.Close(websocket.StatusNormalClosure, "bye")
	start := time.Now()
	v.waitGone()
	if time.Since(start) < termKillGrace/2 {
		t.Log("exited before the grace period; the SIGKILL sweep was not needed")
	}
}

func TestSessionEndsAndChildDiesWhenTheAppIsLockedOrExpiresOrIsRevoked(t *testing.T) {
	cases := []struct {
		name   string
		cut    func(tf *termFixture)
		reason string
	}{
		{"lock", func(tf *termFixture) {
			if rec := tf.post("/api/lock", map[string]any{}, withCookie(tf.cookie)); rec.Code != http.StatusOK {
				tf.t.Fatalf("lock %d", rec.Code)
			}
		}, "locked"},
		{"idle expiry", func(tf *termFixture) { tf.clock.Advance(sessionIdle + time.Minute) }, "unlock expired"},
		{"credential revoked", func(tf *termFixture) {
			tf.sessions.RevokeCredential(tf.cred)
			if _, err := tf.creds.Revoke(tf.cred); err != nil {
				tf.t.Fatal(err)
			}
		}, "locked"},
		{"server shutdown", func(tf *termFixture) { tf.app.Close() }, "server stopping"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tf := newTermFixture(t)
			v := tf.openInput("", "w1:p1")
			tc.cut(tf)
			code, reason := closedWith(t, v.conn)
			if code != websocket.StatusGoingAway || reason != tc.reason {
				t.Fatalf("closed with %d %q, want %q", code, reason, tc.reason)
			}
			v.waitGone()
			if tc.name == "server shutdown" && !tf.app.terms.Wait(5*time.Second) {
				t.Fatal("relays did not finish")
			}
		})
	}
}

func TestNewUpgradesAreRefusedOnceShutdownBegins(t *testing.T) {
	tf := newTermFixture(t)
	ticket := tf.ticket("", "w1:p1", "view", false)
	tf.app.Close()
	if got := tf.refusedStatus(ticket, nil); got != http.StatusServiceUnavailable {
		t.Fatalf("status %d", got)
	}
}

func TestOnePaneAttachesOnceAtATimeAndAReplaceKillsTheFirst(t *testing.T) {
	tf := newTermFixture(t)
	first := tf.openView("", "w1:p1")
	occupied := tf.requestTicket("", "w1:p1", "view", false)
	if occupied.Code != http.StatusConflict || decodeBody(t, occupied)["occupied"] != true {
		t.Fatalf("a ticket request on an occupied pane: %d %s", occupied.Code, occupied.Body)
	}
	otherPane := tf.mustDial(tf.ticket("", "w1:p2", "view", false))
	readUntil(t, otherPane, fakeOutput)
	if len(tf.dir.waitAttaches(2)) != 2 {
		t.Fatal("two different panes must attach independently")
	}
	forged, _ := tf.app.terms.issue(termTicket{sessionID: tf.sessionOf(tf.cookie).ID, credID: tf.cred, nodeID: "nPHONE", key: attachKey{"", "w1:p1"}, mode: "view"})
	if got := tf.refusedStatus(forged, nil); got != http.StatusConflict {
		t.Fatalf("an upgrade without replace on an occupied pane: %d", got)
	}
	if !processAlive(first.info.PID) {
		t.Fatal("the refused upgrade killed the existing attach")
	}
	firstClosed := make(chan [2]any, 1)
	go func() {
		code, reason := closedWith(t, first.conn)
		firstClosed <- [2]any{code, reason}
	}()
	replacement := tf.mustDial(tf.ticket("", "w1:p1", "view", true))
	got := <-firstClosed
	code, reason := got[0].(websocket.StatusCode), got[1].(string)
	if code != websocket.StatusGoingAway || reason != "replaced by a newer attach" {
		t.Fatalf("first attach closed with %d %q", code, reason)
	}
	first.waitGone()
	readUntil(t, replacement, fakeOutput)
}

func TestUpgradeNegotiatesNeitherSubprotocolsNorCompression(t *testing.T) {
	tf := newTermFixture(t)
	srv := tf.wsServer()
	header := http.Header{}
	header.Set("Origin", testOrigin)
	header.Set("Sec-Fetch-Site", "same-origin")
	header.Set("Cookie", sessionCookie+"="+tf.cookie)
	header.Set("X-Test-Remote", phoneAddr)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/terminal?ticket="+tf.ticket("", "w1:p1", "view", false),
		&websocket.DialOptions{HTTPHeader: header, CompressionMode: websocket.CompressionContextTakeover})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if got := resp.Header.Get("Sec-WebSocket-Extensions"); got != "" {
		t.Fatalf("compression negotiated: %q", got)
	}
	if conn.Subprotocol() != "" {
		t.Fatalf("subprotocol %q", conn.Subprotocol())
	}
}

func TestResponsiveClientsSurvivePingsAndUnresponsiveOnesAreDropped(t *testing.T) {
	tf := newTermFixture(t)
	tf.app.termPing = 40 * time.Millisecond
	tf.app.termPingGap = 100 * time.Millisecond
	live := tf.openView("", "w1:p1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	readerErr := make(chan error, 1)
	go func() {
		for {
			if _, _, err := live.conn.Read(ctx); err != nil {
				readerErr <- err
				return
			}
		}
	}()
	time.Sleep(400 * time.Millisecond)
	select {
	case err := <-readerErr:
		t.Fatalf("a client that answers pings was dropped: %v", err)
	default:
	}
	cancel()
	live.conn.CloseNow()
	live.waitGone()
	tf.waitFree("", "w1:p1")

	silent := tf.openView("", "w1:p1")
	_ = silent
	waitDead(t, "the unresponsive client's attach", tf.dir.waitAttaches(2)[1].PID)
}

func TestAuditRecordsOpenInputEnableAndCloseButNeverKeystrokesOrOutput(t *testing.T) {
	tf := newTermFixture(t)
	v := tf.openInput("agent", "w1:p1")
	send(t, v.conn, websocket.MessageBinary, "KEYSTROKE-SECRET\n")
	readUntil(t, v.conn, "GOT:")
	tf.clock.Advance(3 * time.Second)
	v.conn.Close(websocket.StatusNormalClosure, "")
	v.waitGone()
	waitFor(t, "the close audit line", func() bool { return len(tf.auditLines()) == 3 })
	lines := tf.auditLines()
	var events []string
	for _, l := range lines {
		events = append(events, l["event"].(string))
		if l["credential"] != tf.cred || l["node"] != "nPHONE" || l["machine"] != "agent" || l["pane"] != "w1:p1" || l["mode"] != "input" {
			t.Errorf("line %v lacks the identifying fields", l)
		}
	}
	if !slices.Equal(events, []string{"open", "input-enable", "close"}) {
		t.Fatalf("events %v", events)
	}
	if lines[2]["durationMs"] != float64(3000) || lines[2]["reason"] != "client closed" && lines[2]["reason"] != "session ended" {
		t.Fatalf("close line %v", lines[2])
	}
	raw, _ := os.ReadFile(tf.auditPath)
	for _, secret := range []string{"KEYSTROKE-SECRET", fakeOutput, "GOT:"} {
		if strings.Contains(string(raw), secret) || strings.Contains(tf.logs.String(), secret) {
			t.Errorf("%q leaked into the audit file or the log", secret)
		}
	}
	info, err := os.Stat(tf.auditPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("audit file %v %v", info, err)
	}
}

func TestViewSessionsAuditOpenAndCloseOnly(t *testing.T) {
	tf := newTermFixture(t)
	v := tf.openView("", "w1:p1")
	v.conn.Close(websocket.StatusNormalClosure, "")
	v.waitGone()
	waitFor(t, "the close line", func() bool { return len(tf.auditLines()) == 2 })
	lines := tf.auditLines()
	if lines[0]["event"] != "open" || lines[0]["mode"] != "view" || lines[1]["event"] != "close" || lines[1]["machine"] != "" {
		t.Fatalf("%v", lines)
	}
}

func TestASessionWithoutAnAuditRecordNeverStarts(t *testing.T) {
	tf := newTermFixture(t)
	tf.fastWatch()
	ticket := tf.ticket("", "w1:p1", "view", false)
	tf.audit.Close()
	conn := tf.mustDial(ticket)
	code, reason := closedWith(t, conn)
	if code != websocket.StatusInternalError || reason != "audit log unavailable" {
		t.Fatalf("closed with %d %q", code, reason)
	}
	time.Sleep(100 * time.Millisecond)
	if len(tf.dir.attaches()) != 0 {
		t.Fatal("herdr started without an audit record")
	}
	tf.waitFree("", "w1:p1")
}

func TestAuditFileIsOwnerOnlyAndAppendedToAndALooseOneIsRefused(t *testing.T) {
	dir := shortTempDir(t)
	path := dir + "/terminal-audit.jsonl"
	clock := newFakeClock()
	a, err := openTerminalAudit(path, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Record(AuditEntry{Event: "open", Reason: "x\u001b[2J"}); err != nil {
		t.Fatal(err)
	}
	a.Close()
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o", info.Mode().Perm())
	}
	b, err := openTerminalAudit(path, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	_ = b.Record(AuditEntry{Event: "close"})
	b.Close()
	raw, _ := os.ReadFile(path)
	if strings.Count(string(raw), "\n") != 2 || strings.Contains(string(raw), "\x1b") {
		t.Fatalf("%q", raw)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openTerminalAudit(path, clock.Now); err == nil {
		t.Fatal("a world-readable audit file was accepted")
	}
}

func TestParseResizeAcceptsOnlyBoundedResizeFrames(t *testing.T) {
	if c, r, ok := parseResize([]byte(`{"t":"resize","cols":80,"rows":24}`)); !ok || c != 80 || r != 24 {
		t.Fatal("a valid frame was refused")
	}
	for _, edge := range []string{`{"t":"resize","cols":2,"rows":2}`, `{"t":"resize","cols":500,"rows":200}`} {
		if _, _, ok := parseResize([]byte(edge)); !ok {
			t.Errorf("%s refused", edge)
		}
	}
	for _, bad := range []string{``, `null`, `[]`, `{}`, `{"t":"resize"}`, `{"t":"Resize","cols":80,"rows":24}`, `{"t":"resize","cols":1,"rows":24}`, `{"t":"resize","cols":80,"rows":1}`, `{"t":"resize","cols":501,"rows":24}`, `{"t":"resize","cols":80.5,"rows":24}`, `{"t":"resize","cols":80,"rows":24}}`, `{"t":"resize","cols":80,"rows":24}]`, `{"t":"resize","Cols":80,"rows":24}`, `{"T":"resize","cols":80,"rows":24}`, `{"t":"resize","cols":80,"cols":80}`, `{"t":"resize","cols":80,"rows":24,"rows":24}`} {
		if _, _, ok := parseResize([]byte(bad)); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestParseWheelAcceptsOnlyBoundedWheelFrames(t *testing.T) {
	up := "\x1b[<64;1;1M"
	down := "\x1b[<65;1;1M"
	good := map[string]string{
		`{"t":"wheel","dir":"up","n":1}`:   up,
		`{"t":"wheel","dir":"down","n":1}`: down,
		`{"t":"wheel","dir":"up","n":20}`:  strings.Repeat(up, 20),
		`{"n":3,"dir":"down","t":"wheel"}`: strings.Repeat(down, 3),
	}
	for frame, want := range good {
		if got, ok := parseWheel([]byte(frame)); !ok || string(got) != want {
			t.Errorf("%s gave %q ok=%v", frame, got, ok)
		}
	}
	bad := []string{
		``, `null`, `[]`, `{}`, `{"t":"wheel"}`, `{"t":"Wheel","dir":"up","n":1}`,
		`{"t":"wheel","dir":"Up","n":1}`, `{"t":"wheel","dir":"left","n":1}`, `{"t":"wheel","dir":"","n":1}`,
		`{"t":"wheel","dir":"up","n":0}`, `{"t":"wheel","dir":"up","n":-1}`, `{"t":"wheel","dir":"up","n":21}`,
		`{"t":"wheel","dir":"up","n":1.5}`, `{"t":"wheel","dir":"up","n":"2"}`, `{"t":"wheel","dir":"up"}`,
		`{"t":"wheel","dir":"up","n":1,"x":1}`, `{"t":"wheel","dir":"up","n":1} {"t":"wheel","dir":"up","n":1}`,
		`{"t":"wheel","dir":"up","n":1,"pad":"` + strings.Repeat("x", 200) + `"}`,
		`{"t":"resize","cols":80,"rows":24}`,
		`{"t":"wheel","dir":"up","n":1}}`, `{"t":"wheel","dir":"up","n":1}]`, `{"T":"wheel","dir":"up","n":1}`, `{"t":"wheel","Dir":"up","n":1}`, `{"t":"wheel","dir":"up","N":1}`, `{"t":"wheel","dir":"up","dir":"up","n":1}`, `{"t":"wheel","dir":"up","n":1,"n":1}`, `[]`, `"wheel"`,
	}
	for _, frame := range bad {
		if got, ok := parseWheel([]byte(frame)); ok {
			t.Errorf("%.60q accepted as %q", frame, got)
		}
	}
}

func TestLockClosesTheTerminalAtOnceNotOnTheNextWatchdogTick(t *testing.T) {
	tf := newTermFixture(t)
	tf.app.termWatch = time.Hour
	n := len(tf.dir.attaches())
	conn := tf.mustDial(tf.ticket("", "w1:p1", "input", false))
	readUntil(t, conn, fakeOutput)
	info := tf.dir.waitAttaches(n + 1)[n]
	if rec := tf.post("/api/lock", map[string]any{}, withCookie(tf.cookie)); rec.Code != http.StatusOK {
		t.Fatalf("lock %d", rec.Code)
	}
	if code, reason := closedWith(t, conn); code != websocket.StatusGoingAway || reason != "locked" {
		t.Fatalf("closed with %d %q", code, reason)
	}
	waitDead(t, "the attach", info.PID, info.Child)
}

func TestCloseFrameArrivesWhenTheSessionIsCutWhileTheLastOutputWriteIsStillReturning(t *testing.T) {
	tf := newTermFixture(t)
	tf.lingerAfterOutput = 500 * time.Millisecond
	v := tf.openView("", "w1:p1")
	if rec := tf.post("/api/lock", map[string]any{}, withCookie(tf.cookie)); rec.Code != http.StatusOK {
		t.Fatalf("lock %d", rec.Code)
	}
	if code, reason := closedWith(t, v.conn); code != websocket.StatusGoingAway || reason != "locked" {
		t.Fatalf("closed with %d %q", code, reason)
	}
	v.waitGone()
}

func TestATerminalStaysOpenPastTheOldFiveMinuteCutoff(t *testing.T) {
	tf := newTermFixture(t)
	v := tf.openInput("", "w1:p1")
	tf.clock.Advance(10 * time.Minute)
	time.Sleep(10 * tf.app.termWatch)
	send(t, v.conn, websocket.MessageBinary, "still-typing\n")
	readUntil(t, v.conn, `GOT:"still-typing\n"`)
	send(t, v.conn, websocket.MessageText, `{"t":"resize","cols":101,"rows":31}`)
	readUntil(t, v.conn, "SIZE 31 101")
}

func TestTerminalTrafficCountsAsActivityAndKeepsTheSessionFromIdlingOut(t *testing.T) {
	tf := newTermFixture(t)
	v := tf.openView("", "w1:p1")
	step := sessionIdle - 10*time.Minute
	for i, cols := range []int{91, 92, 93} {
		tf.clock.Advance(step)
		send(t, v.conn, websocket.MessageText, fmt.Sprintf(`{"t":"resize","cols":%d,"rows":30}`, cols))
		readUntil(t, v.conn, fmt.Sprintf("SIZE 30 %d", cols))
		want := tf.clock.Now()
		waitFor(t, fmt.Sprintf("round %d to touch the session", i), func() bool { return tf.sessionOf(tf.cookie).LastSeen.Equal(want) })
	}
	if tf.clock.Now().Sub(tf.sessionOf(tf.cookie).Created) <= sessionIdle {
		t.Fatal("the test never went past one idle window")
	}
	send(t, v.conn, websocket.MessageText, `{"t":"resize","cols":94,"rows":30}`)
	readUntil(t, v.conn, "SIZE 30 94")
}

func TestPaneOutputAloneDoesNotKeepTheSessionAlive(t *testing.T) {
	tf := newTermFixture(t)
	v := tf.openView("agent", "w1:p1")
	touched := tf.sessionOf(tf.cookie).LastSeen
	tf.clock.Advance(30 * time.Minute)
	if err := syscall.Kill(v.info.PID, syscall.SIGWINCH); err != nil {
		t.Fatal(err)
	}
	readUntil(t, v.conn, "SIZE")
	time.Sleep(10 * tf.app.termWatch)
	if got := tf.sessionOf(tf.cookie).LastSeen; !got.Equal(touched) {
		t.Fatalf("output moved LastSeen from %s to %s", touched, got)
	}
}

func TestTerminalOpenLogLineCarriesModeAndPane(t *testing.T) {
	tf := newTermFixture(t)
	tf.openView("agent", "w1:p1")
	waitFor(t, "the open line", func() bool { return strings.Contains(tf.logs.String(), "action=terminal.open") })
	containsAll(t, tf.logs.String(), "machine=agent", "pane=w1:p1", "mode=view")
}

func (tf *termFixture) wantClosedAsLocked(v liveView) {
	tf.t.Helper()
	if code, reason := closedWith(tf.t, v.conn); code != websocket.StatusGoingAway || reason != "locked" {
		tf.t.Fatalf("closed with %d %q", code, reason)
	}
	v.waitGone()
}

func TestRevokingTheCredentialClosesItsTerminalsAtOnce(t *testing.T) {
	tf := newTermFixture(t)
	tf.app.termWatch = time.Hour
	conn := tf.mustDial(tf.ticket("", "w1:p1", "input", false))
	readUntil(t, conn, fakeOutput)
	info := tf.dir.waitAttaches(1)[0]
	api := &adminAPI{codes: tf.codes, creds: tf.creds, sessions: tf.sessions, terms: tf.app.terms, push: tf.push, origin: testOrigin, log: tf.app.log}
	req := httptest.NewRequest("POST", "/credentials/revoke", strings.NewReader(`{"id":"`+tf.cred[:10]+`"}`))
	rec := httptest.NewRecorder()
	api.handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("revoke %d %s", rec.Code, rec.Body)
	}
	tf.wantClosedAsLocked(liveView{tf, conn, info})
}

func TestUnlockingAgainClosesTheTerminalsOfTheSessionItReplaces(t *testing.T) {
	tf := newTermFixture(t)
	tf.app.termWatch = time.Hour
	conn := tf.mustDial(tf.ticket("", "w1:p1", "input", false))
	readUntil(t, conn, fakeOutput)
	v := liveView{tf, conn, tf.dir.waitAttaches(1)[0]}
	begin := tf.post("/api/auth/login/begin", map[string]any{}, withNode(phoneAddr))
	finish := tf.post("/api/auth/login/finish", tf.auth.assert(t, begin.Body.Bytes(), flagUV|flagUP, testOrigin), withNode(phoneAddr), withCookie(tf.cookie))
	if finish.Code != http.StatusOK {
		t.Fatalf("unlock %d %s", finish.Code, finish.Body)
	}
	tf.wantClosedAsLocked(v)
}
