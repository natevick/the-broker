package daemon

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"broker/internal/alerts"
	"broker/internal/approval"
	"broker/internal/audit"
	"broker/internal/grants"
	"broker/internal/hostexec"
	"broker/internal/jscompat"
	"broker/internal/modes"
	"broker/internal/policy"
	"broker/internal/session"
)

const pcPatience = 10 * time.Second

type pcFrame struct {
	raw string
	obj *jscompat.Object
}

func (f pcFrame) get(key string) any {
	if f.obj == nil {
		return nil
	}
	v, _ := f.obj.Get(key)
	return v
}

func (f pcFrame) has(key string) bool {
	if f.obj == nil {
		return false
	}
	_, ok := f.obj.Get(key)
	return ok
}

func (f pcFrame) kind() string {
	text, _ := f.get("type").(string)
	return text
}

func (f pcFrame) sub(key string) pcFrame {
	o, _ := f.get(key).(*jscompat.Object)
	return pcFrame{f.raw, o}
}

type pcClient struct {
	t      *testing.T
	conn   net.Conn
	reader *bufio.Reader
	seen   []pcFrame
	ref    float64
}

func pcDial(t *testing.T, path string) *pcClient {
	t.Helper()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &pcClient{t: t, conn: conn, reader: bufio.NewReader(conn)}
}

func (c *pcClient) until(match func(pcFrame) bool) pcFrame {
	c.t.Helper()
	for _, f := range c.seen {
		if match(f) {
			return f
		}
	}
	_ = c.conn.SetReadDeadline(time.Now().Add(pcPatience))
	for {
		line, err := c.reader.ReadString('\n')
		if err != nil {
			c.t.Fatalf("waiting for a frame: %v after %d frames", err, len(c.seen))
		}
		parsed, err := jscompat.Parse(strings.TrimSuffix(line, "\n"))
		if err != nil {
			c.t.Fatal(err)
		}
		o, _ := parsed.(*jscompat.Object)
		f := pcFrame{strings.TrimSuffix(line, "\n"), o}
		c.seen = append(c.seen, f)
		if match(f) {
			return f
		}
	}
}

func (c *pcClient) send(o *jscompat.Object) {
	c.t.Helper()
	text, err := jscompat.Marshal(o)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.conn.Write([]byte(text + "\n")); err != nil {
		c.t.Fatal(err)
	}
}

func (c *pcClient) call(result, kind string, pairs ...any) pcFrame {
	c.t.Helper()
	c.ref++
	message := object(pairs...)
	message.Set("type", kind)
	message.Set("ref", c.ref)
	c.send(message)
	ref := c.ref
	return c.until(func(f pcFrame) bool { return f.kind() == result && f.get("ref") == ref })
}

func (c *pcClient) ping() {
	c.t.Helper()
	c.call("gcp.login.result", "gcp.ping")
}

func (c *pcClient) sawPrefix(prefix string) bool {
	for _, f := range c.seen {
		if strings.HasPrefix(f.kind(), prefix) {
			return true
		}
	}
	return false
}

func pcAdd(id float64) func(pcFrame) bool {
	return func(f pcFrame) bool { return f.kind() == "add" && f.get("requestId") == id }
}

func pcCloseListener(t *testing.T, p *Pane) {
	t.Cleanup(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.listener != nil {
			_ = p.listener.Close()
		}
	})
}

func pcPane(t *testing.T, store *grants.Store) (*Pane, string) {
	t.Helper()
	path := filepath.Join(shortDir(t), "a.sock")
	p := newPane(path, store, paneServices{}, io.Discard, io.Discard)
	p.start()
	pcCloseListener(t, p)
	return p, path
}

func TestCaseActivityAndModeOverTheApprovalSocket(t *testing.T) {
	dir := shortDir(t)
	auditFile := filepath.Join(dir, "audit.jsonl")
	socket := filepath.Join(dir, "a.sock")
	s, _ := execServer(t, map[string]string{
		"APPROVE_SOCKET": socket,
		"BROKER_SOCKET":  filepath.Join(dir, "exec.sock"),
		"AUDIT_PATH":     auditFile,
		"QUEUE_PATH":     filepath.Join(dir, "queue.jsonl"),
		"GRANTS_PATH":    filepath.Join(dir, "grants.json"),
	})
	lockdowns := 0
	s.modes.OnEnterLockdown(func() { lockdowns++ })
	s.pane.start()
	pcCloseListener(t, s.pane)
	file := func() string {
		raw, err := os.ReadFile(auditFile)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(raw))
	}
	s.stores.Audit.Log(context.Background(), audit.Plain("2026-10-16T12:00:00.000Z", 1, "git status", "allow", "Allowed by policy rule", "normal"))
	stored := file()
	if want := `{"timestamp":"2026-10-16T12:00:00.000Z","requestId":1,"action":"git status","decision":"allow","decisionReason":"Allowed by policy rule","mode":"normal"}`; stored != want {
		t.Fatalf("activity.subscribe replays the audit line byte for byte: the file holds %s", stored)
	}

	sub, other := pcDial(t, socket), pcDial(t, socket)
	other.ping()
	activity := func(line string) func(pcFrame) bool {
		return func(f pcFrame) bool { return f.kind() == "activity" && f.get("line") == line }
	}
	subscribed := sub.call("activity.result", "activity.subscribe")
	if subscribed.get("ok") != true || file() != stored {
		t.Errorf("activity.subscribe replies ok and writes nothing: %s", subscribed.raw)
	}
	sub.until(activity(stored))

	s.stores.Audit.Log(context.Background(), audit.Plain("2026-10-16T12:01:00.000Z", 2, "git push origin agent/feature", "deny", "Denied by the operator", "normal").Set("grantId", "ab12cd34"))
	second := `{"timestamp":"2026-10-16T12:01:00.000Z","requestId":2,"action":"git push origin agent/feature","decision":"deny","decisionReason":"Denied by the operator","mode":"normal","grantId":"ab12cd34"}`
	sub.until(activity(second))
	if !strings.Contains(file(), second) {
		t.Errorf("a new audit line is streamed unchanged: %s", file())
	}
	other.ping()
	if other.sawPrefix("activity") {
		t.Errorf("a client that did not subscribe gets no activity frames: %+v", other.seen)
	}

	before := file()
	cleared := sub.call("activity.result", "activity.clear", "line", second)
	if cleared.get("ok") != false || cleared.get("error") != "activity is read-only" || file() != before {
		t.Errorf("activity.clear is refused and the file is unchanged: %s", cleared.raw)
	}
	injected := sub.call("activity.result", "activity.subscribe", "line", `{"decision":"allow","injected":true}`)
	if injected.get("ok") != true || strings.Contains(file(), "injected") {
		t.Errorf("activity.subscribe ignores a client-supplied line: %s", injected.raw)
	}

	watching := sub.call("mode.result", "mode.subscribe")
	if watching.get("ok") != true || watching.get("mode") != "normal" || !watching.has("expiresAt") || watching.get("expiresAt") != nil {
		t.Errorf("mode.subscribe reports normal: %s", watching.raw)
	}
	bare := sub.call("mode.result", "mode.set", "mode", "bypass")
	if text, _ := bare.get("error").(string); bare.get("ok") != false || s.modes.Current() != modes.Normal || !strings.Contains(text, "finite duration") {
		t.Errorf("bypass without a duration is refused: %s", bare.raw)
	}
	forever := sub.call("mode.result", "mode.set", "mode", "bypass", "duration", "indefinite")
	if forever.get("ok") != false || s.modes.Current() != modes.Normal {
		t.Errorf("indefinite bypass is refused: %s", forever.raw)
	}
	unknown := sub.call("mode.result", "mode.set", "mode", "yolo")
	if unknown.get("ok") != false || s.modes.Current() != modes.Normal {
		t.Errorf("an unknown mode is refused: %s", unknown.raw)
	}
	earliest := float64(time.Now().UnixMilli())
	bypass := sub.call("mode.result", "mode.set", "mode", "bypass", "duration", "15m")
	latest := float64(time.Now().UnixMilli())
	expires, _ := bypass.get("expiresAt").(float64)
	if bypass.get("ok") != true || bypass.get("mode") != "bypass" || expires < earliest+15*60_000 || expires > latest+15*60_000 {
		t.Errorf("bypass 15m is finite and about fifteen minutes: %s", bypass.raw)
	}
	announced := sub.until(func(f pcFrame) bool { return f.kind() == "mode" && f.get("mode") == "bypass" })
	if announced.get("expiresAt") != expires {
		t.Errorf("subscribers are told about the mode change: %s", announced.raw)
	}
	other.ping()
	if other.sawPrefix("mode") {
		t.Errorf("a client that did not subscribe gets no mode frames: %+v", other.seen)
	}
	locked := sub.call("mode.result", "mode.set", "mode", "lockdown")
	if locked.get("ok") != true || locked.get("mode") != "lockdown" || !locked.has("expiresAt") || locked.get("expiresAt") != nil || lockdowns != 1 || s.modes.Current() != modes.Lockdown {
		t.Errorf("lockdown is one set and runs the lockdown hook: %s %d", locked.raw, lockdowns)
	}
	back := sub.call("mode.result", "mode.set", "mode", "normal")
	if back.get("ok") != true || back.get("mode") != "normal" || s.modes.Current() != modes.Normal {
		t.Errorf("normal reverts lockdown: %s", back.raw)
	}
	modeLine := ""
	for _, line := range strings.Split(file(), "\n") {
		if strings.Contains(line, `"decision":"mode"`) {
			modeLine = line
			break
		}
	}
	if modeLine == "" {
		t.Fatalf("a mode change is audited and that line was streamed: no mode line in %s", file())
	}
	sub.until(activity(modeLine))
}

func TestCaseApprovalFrames(t *testing.T) {
	p, socket := pcPane(t, nil)
	request := func(id int, action string, argv []string, grantable bool) approvalReq {
		return approvalReq{Request: approval.Request{RequestID: id, Action: action, Argv: argv, Grantable: grantable}, order: orderExec}
	}
	withAws := request(41, "git push", []string{"git", "push"}, true)
	withAws.AWS = &approval.AWSIdentity{Profile: "ops", AccountID: "123", RoleName: "ro"}
	withAws.Session = &session.Label{Status: session.Verified, ID: "abcd1234", HerdrPane: "w1:p1", Identity: &session.Identity{Pid: 8, Starttime: 50, BootID: "boot"}}
	earliest := float64(time.Now().UnixMilli())
	p.requestApproval(withAws, 180_000)
	p.requestApproval(request(42, "ls", []string{"ls"}, true), 60_000)
	p.requestApproval(request(43, "pwd", []string{"pwd"}, false), 0)
	latest := float64(time.Now().UnixMilli())

	first := pcDial(t, socket)
	add := first.until(pcAdd(41))
	expires, isNumber := add.get("expiresAt").(float64)
	if add.get("timeoutMs") != 180_000.0 || !isNumber || expires < earliest+180_000 || expires > latest+180_000 {
		t.Errorf("a pending add carries the countdown window: %s", add.raw)
	}
	aws := add.sub("aws")
	if aws.get("profile") != "ops" || aws.get("accountId") != "123" || aws.get("roleName") != "ro" || aws.get("stsMinted") != false {
		t.Errorf("aws identity is copied and STS is not minted yet: %s", add.raw)
	}
	label := add.sub("session")
	if label.get("id") != "abcd1234" || label.has("pid") || label.has("starttime") || label.has("bootId") || strings.Contains(add.raw, "boot") {
		t.Errorf("the frame keeps the session label and drops the pid: %s", add.raw)
	}
	bare := first.until(pcAdd(42))
	if bare.get("timeoutMs") != 60_000.0 || bare.has("aws") {
		t.Errorf("a request with no aws omits the identity and still carries the window: %s", bare.raw)
	}
	open := first.until(pcAdd(43))
	if open.has("timeoutMs") || open.has("expiresAt") {
		t.Errorf("a request with no timeout omits timeoutMs: %s", open.raw)
	}

	later := pcDial(t, socket)
	again := later.until(pcAdd(41))
	if again.get("timeoutMs") != 180_000.0 || again.sub("aws").get("stsMinted") != false {
		t.Errorf("a pane that connects later sees the same window and an unminted STS: %s", again.raw)
	}
	if replayed := later.until(pcAdd(42)); replayed.get("timeoutMs") != 60_000.0 || replayed.has("aws") {
		t.Errorf("replay of a request with no aws still has no identity: %s", replayed.raw)
	}
	if replayed := later.until(pcAdd(43)); replayed.has("timeoutMs") {
		t.Errorf("replay of an open-ended request still omits timeoutMs: %s", replayed.raw)
	}
}

func pcUmask() int {
	previous := syscall.Umask(0o022)
	syscall.Umask(previous)
	return previous
}

func pcSetUmask(t *testing.T, mask int) {
	previous := syscall.Umask(mask)
	t.Cleanup(func() { syscall.Umask(previous) })
}

type pcCloseWatch struct {
	net.Conn
	once    sync.Once
	onClose func()
}

func (w *pcCloseWatch) Close() error {
	w.once.Do(w.onClose)
	return w.Conn.Close()
}

func TestCaseApprovalSocketWhenChmodFails(t *testing.T) {
	pcSetUmask(t, 0o022)
	bound := filepath.Join(shortDir(t), "a.sock")
	nameChmodRejects := bound + "\x00rest"
	var stderr bytes.Buffer
	p := newPane(nameChmodRejects, nil, paneServices{}, io.Discard, &stderr)

	accepted, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	var modeBeforeChmod os.FileMode
	watched := &pcCloseWatch{Conn: accepted, onClose: func() {
		if info, err := os.Lstat(bound); err == nil {
			modeBeforeChmod = info.Mode()
		}
	}}
	served := make(chan struct{})
	go func() {
		defer close(served)
		p.onClient(watched)
	}()
	_ = peer.SetDeadline(time.Now().Add(pcPatience))
	if _, err := peer.Write([]byte("\n")); err != nil {
		t.Fatal(err)
	}

	p.start()
	if !strings.Contains(stderr.String(), "chmod 0600 failed") {
		t.Fatalf("the chmod did not fail: %q", stderr.String())
	}
	if modeBeforeChmod&os.ModeSocket == 0 || modeBeforeChmod.Perm() != 0o600 {
		t.Errorf("U4: the socket is 0600 at listen, before chmod: %v", modeBeforeChmod)
	}
	_, readErr := peer.Read(make([]byte, 1))
	conn, dialErr := net.Dial("unix", bound)
	if dialErr == nil {
		_ = conn.Close()
	}
	if readErr != io.EOF || dialErr == nil {
		t.Errorf("U4: a failed chmod destroys sockets already accepted: read %v, dial %v", readErr, dialErr)
	}
	if got := pcUmask(); got != 0o022 {
		t.Errorf("U4: umask is restored when chmod fails: %o", got)
	}
	<-served
}

func TestCaseApprovalSocketUmask(t *testing.T) {
	pcSetUmask(t, 0o022)
	missing := filepath.Join(shortDir(t), "missing", "a.sock")
	var stderr bytes.Buffer
	newPane(missing, nil, paneServices{}, io.Discard, &stderr).start()
	if got := pcUmask(); got != 0o022 || !strings.Contains(stderr.String(), "[pane] server error:") {
		t.Errorf("U4: umask is restored when listen fails: %o %q", got, stderr.String())
	}

	dir := shortDir(t)
	socket := filepath.Join(dir, "a.sock")
	p := newPane(socket, nil, paneServices{}, io.Discard, io.Discard)
	p.start()
	pcCloseListener(t, p)
	after := pcUmask()
	info, err := os.Stat(socket)
	if err != nil || info.Mode().Perm() != 0o600 || after != 0o022 {
		t.Errorf("U4: chmod leaves 0600 and the process umask is restored: %v %o", err, after)
	}
	if after != 0o022 {
		t.Errorf("the umask is restored as soon as start() returns: %o", after)
	}
	cwd := filepath.Join(dir, "empty-cwd")
	if err := hostexec.EnsureEmptyCwd(cwd); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(cwd); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("a pinned cwd created right after start() is 0755: %v", err)
	}
}

func TestCaseAlertLabelDropsTheClaimAndTheIdentity(t *testing.T) {
	label := alertLabel(session.Label{ID: "abcd1234", Status: session.Mismatch, HerdrPane: "w1:p1", Claims: "forged00", Identity: &session.Identity{Pid: 7, Starttime: 9, BootID: "b"}})
	text, err := jscompat.Marshal(alerts.Peer(label))
	if err != nil || text != `{"id":"abcd1234","status":"mismatch","herdrPane":"w1:p1"}` {
		t.Errorf("L1: the peer wire label drops claims, pid and starttime: %s %v", text, err)
	}
	claimed := alertLabel(session.Label{ID: "abcd1234", Status: session.Mismatch, Claims: "forged00"})
	nobody := alertLabel(session.Label{Status: session.Unverified})
	if alerts.CallerKey(claimed) != "abcd1234" || alerts.CallerKey(nobody) != "unverified" {
		t.Errorf("L2: the rate-limit key is the root's id, never a claim: %s %s", alerts.CallerKey(claimed), alerts.CallerKey(nobody))
	}
}

func TestCaseGrantsOverTheApprovalSocket(t *testing.T) {
	const now = int64(1_792_152_000_000)
	var p *Pane
	file := filepath.Join(t.TempDir(), "grants.json")
	store := grants.New(file, grants.Hooks{
		FileAction: func([]string) policy.Action { return policy.Ask },
		AwsAllowed: func(name string) bool { return name != "unlisted" },
		OnEvent: func(op string, g *jscompat.Object, _ *int64) {
			id, _ := g.Get("id")
			text, _ := id.(string)
			p.broadcastGrants(op, text)
		},
	})
	store.Clock = func() int64 { return now }
	store.Log = &bytes.Buffer{}
	var socket string
	p, socket = pcPane(t, store)
	if info, err := os.Stat(socket); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("P0: the approval socket is mode 0600: %v", err)
	}

	tui, legacy := pcDial(t, socket), pcDial(t, socket)
	legacy.ping()
	grant := func(kind string, pairs ...any) pcFrame {
		t.Helper()
		return tui.call("grant.result", kind, pairs...)
	}
	listed := grant("grant.subscribe")
	if _, isList := listed.get("grants").([]any); listed.get("ok") != true || !isList {
		t.Errorf("P1: grant.subscribe replies with the current grants: %s", listed.raw)
	}
	made := grant("grant.create", "match", "echo pane *", "duration", 1234.0, "note", "from pane")
	madeGrant := made.sub("grant")
	if made.get("ok") != true || madeGrant.get("expiresAt") != float64(now+1234) || madeGrant.get("note") != "from pane" {
		t.Fatalf("P2: grant.create over the approval socket returns the grant: %s", made.raw)
	}
	id := madeGrant.get("id")
	tui.until(func(f pcFrame) bool { return f.kind() == "grants" && f.get("op") == "create" && f.get("id") == id })
	legacy.ping()
	if legacy.sawPrefix("grant") {
		t.Errorf("P4: a client that never subscribed receives no grant traffic: %+v", legacy.seen)
	}
	edited := grant("grant.edit", "id", id, "note", "x")
	extended := grant("grant.extend", "id", id, "duration", "indefinite")
	list := grant("grant.list")
	present := false
	items, _ := list.get("grants").([]any)
	for _, item := range items {
		got, _ := item.(*jscompat.Object).Get("id")
		present = present || got == id
	}
	revoked := grant("grant.revoke", "id", id)
	if edited.get("ok") != true || extended.sub("grant").get("expiresAt") != nil || !extended.sub("grant").has("expiresAt") || !present || revoked.get("ok") != true {
		t.Errorf("P5: edit, extend, list and revoke work over the socket: %s %s %s %s", edited.raw, extended.raw, list.raw, revoked.raw)
	}
	if exploded := grant("grant.explode"); exploded.get("ok") != false {
		t.Errorf("P6: an unknown grant operation is refused: %s", exploded.raw)
	}
	question := grant("grant.create", "match", "?")
	if question.get("ok") != true || question.sub("grant").get("match") != "?" {
		t.Errorf("L4: creating a '?' grant over the socket replies instead of killing the broker: %s", question.raw)
	}

	pend := func(request approval.Request) <-chan approval.Result {
		return p.requestApproval(approvalReq{Request: request, order: orderExec}, 60_000)
	}
	stillPending := func(c <-chan approval.Result) bool {
		t.Helper()
		tui.ping()
		return len(c) == 0
	}
	decided := func(c <-chan approval.Result) approval.Decision {
		t.Helper()
		select {
		case result := <-c:
			return result.Decision
		case <-time.After(pcPatience):
			t.Fatal("the request was never decided")
			return ""
		}
	}
	grantable := pend(approval.Request{RequestID: 7, Action: "echo granted hi", Credentials: []string{"K"}, Profile: "p", Grantable: true})
	root := pend(approval.Request{RequestID: 8, Action: `ROOT ["/usr/bin/id"]`, Root: true})
	refused := grant("grant.create", "match", "ROOT *", "requestId", 8.0)
	if refused.get("ok") != false || !stillPending(root) {
		t.Errorf("T3: root can't be granted: creating from a root request is refused and the request stays pending: %s", refused.raw)
	}
	mismatch := grant("grant.create", "match", "echo nope *", "requestId", 7.0)
	if mismatch.get("ok") != false || !stillPending(grantable) {
		t.Errorf("P7: a pattern that doesn't cover the pending request is refused: %s", mismatch.raw)
	}
	approving := grant("grant.create", "match", "echo granted *", "requestId", 7.0, "profile", "evil", "creds", []any{"EVIL"}, "awsProfile", "unlisted")
	if approving.get("ok") != true {
		t.Fatalf("P8: creating from a pending request approves it: %s", approving.raw)
	}
	if got := decided(grantable); got != approval.Approved {
		t.Errorf("P8: creating from a pending request approves it: %s", got)
	}
	granted := approving.sub("grant")
	creds, _ := granted.get("creds").([]any)
	if granted.get("profile") != "p" || len(creds) != 1 || creds[0] != "K" || granted.has("awsProfile") {
		t.Errorf("P9: the grant takes its context from the pending request, never the client: %s", approving.raw)
	}
	if granted.get("uses") != 1.0 {
		t.Errorf("L3: creating from a pending request counts that run: %s", approving.raw)
	}
	tui.ping()
	taken, found := p.takeGrantID(7)
	_, twice := p.takeGrantID(7)
	if !found || taken != granted.get("id") || twice {
		t.Errorf("P10: the executed request can learn which grant approved it: %q %v %v", taken, found, twice)
	}
	if late := grant("grant.create", "match", "echo granted *", "requestId", 7.0); late.get("ok") != false {
		t.Errorf("P11: creating from an already-settled request is refused: %s", late.raw)
	}
	legacy.send(object("id", 8.0, "decision", "deny"))
	if got := decided(root); got != approval.Denied {
		t.Errorf("P12: the existing decision protocol is unchanged: %s", got)
	}

	awsPending := pend(approval.Request{RequestID: 11, Action: "echo aws hi", AWS: &approval.AWSIdentity{Profile: "rw", AccountID: "333333333333", RoleName: "Seen"}, Grantable: true})
	awsMade := grant("grant.create", "match", "echo aws *", "requestId", 11.0, "awsProfile", "other", "awsAccountId", "999", "awsRoleName", "Admin")
	seen := awsMade.sub("grant")
	if awsMade.get("ok") != true || seen.get("awsProfile") != "rw" || seen.get("awsAccountId") != "333333333333" || seen.get("awsRoleName") != "Seen" || decided(awsPending) != approval.Approved {
		t.Errorf("U3: a grant from a pending request keeps the account and role the human saw: %s", awsMade.raw)
	}

	question12 := pend(approval.Request{RequestID: 12, Action: "gh pr view 1?3", Argv: []string{"gh", "pr", "view", "1?3"}, Grantable: true})
	exact := grant("grant.create", "requestId", 12.0)
	match, _ := exact.sub("grant").get("match").(string)
	if exact.get("ok") != true || match != "gh pr view 1?3" || strings.Contains(match, `\`) {
		t.Errorf("a grant from a pending request stores the exact argv with nothing escaped: %s", exact.raw)
	}
	find := func(last string) bool {
		return store.Find([]string{"gh", "pr", "view", last}, grants.Context{}, false, nil) != nil
	}
	if !find("1?3") || find("13") || find("3") || decided(question12) != approval.Approved {
		t.Error("that literal ? matches only the same token")
	}
}
