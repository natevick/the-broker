// broker-approve — terminal approval pane for the-broker.
//
// Runs AS THE BROKER USER (operator) and connects to the 0600 approval socket
// the agent (agent) cannot open, so approvals given here cannot be forged by the
// agent.
//
// Built in Go for two reasons that bit the Node version: a static binary needs
// no runtime on operator's non-interactive PATH, and with several agents pushing
// to different repos at once you need a navigable LIST with per-repo context,
// not a one-at-a-time prompt.
//
// Keys: tab / shift-tab or 1–5 switch Approvals · Sessions · Grants · Activity · Mode; m jumps to Mode; ? lists keys.
// Approvals: ↑/↓ (or k/j) · a approve · d deny · A arm allow-always (Enter confirms) · g grant · space mark · * mark all · PgUp/PgDn.
// Marks are for batch deny only. Every confirm prompt confirms with Enter only; Esc cancels and other keys are ignored.
// Layout, safety rules and the full key map are in docs/tui.md.
package main

import (
	"bufio"
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// ── wire protocol (line-delimited JSON from paneapproval.ts) ────────────────

// Resolved AWS identity. The alias is never shown alone — a profile named
// "-ro" can sit in front of a write role, and the account id is the fact.
type awsID struct {
	Profile   string `json:"profile"`
	AccountID string `json:"accountId"`
	RoleName  string `json:"roleName"`
	// STSMinted is false on a pending request. The broker mints after approval.
	STSMinted bool `json:"stsMinted,omitempty"`
}

type event struct {
	Type        string   `json:"type"` // "add" | "remove"
	RequestID   int      `json:"requestId"`
	Action      string   `json:"action"`
	Reason      string   `json:"reason"`
	Details     string   `json:"details"`
	Credentials []string `json:"credentials"`
	Context     string   `json:"context"` // e.g. "globex/admin"
	Profile     string   `json:"profile"`
	Cwd         string   `json:"cwd"`
	AWS         *awsID   `json:"aws"`       // nil unless AWS creds are being injected
	ExpiresAt   int64    `json:"expiresAt"` // unix ms
	TimeoutMs   int64    `json:"timeoutMs"` // original window, for the countdown bar
	ID          int      `json:"id"`        // remove
	By          string   `json:"by"`        // remove
	Argv        []string `json:"argv"`
	Grantable   bool     `json:"grantable"`
	Root        bool     `json:"root"`
	// Set when Allow Always will not install a rule. Empty when it will.
	AllowAlwaysNote string `json:"allowAlwaysNote"`
	// The rule Allow Always will install. Empty when it will not.
	AllowAlwaysRule string `json:"allowAlwaysRule"`
	// Claimed session label. The broker keeps the pid.
	Session *approvalSession `json:"session,omitempty"`
}

// approvalSession is the label on an add frame. It is not the kernel identity.
type approvalSession struct {
	ID        string `json:"id,omitempty"`
	Status    string `json:"status"`
	HerdrPane string `json:"herdrPane,omitempty"`
	// Claims is the caller's claimed id, set only when it is not this session.
	Claims string `json:"claims,omitempty"`
}

type (
	addMsg    event
	removeMsg struct {
		id int
		by string
	}
	connMsg        struct{ conn net.Conn }
	errMsg         struct{ err error }
	tickMsg        time.Time
	retryMsg       struct{}
	sessionTickMsg time.Time
)

var sessionBackoff = []time.Duration{5 * time.Second, 30 * time.Second, time.Minute}

func sessionDelay(failures int) time.Duration {
	return sessionBackoff[min(failures, len(sessionBackoff)-1)]
}

func sessionTick(failures int) tea.Cmd {
	return tea.Tick(sessionDelay(failures), func(t time.Time) tea.Msg { return sessionTickMsg(t) })
}

var redialDelays = []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second}

func redialDelay(attempt int) time.Duration {
	return redialDelays[min(attempt, len(redialDelays)-1)]
}

// Styles live in style.go (One Dark). Each repo still gets a stable colour so
// concurrent pushes are distinguishable without reading every command.

func ctxStyle(s string) lipgloss.Style {
	h := fnv.New32a()
	_, _ = h.Write([]byte(s))
	return base.Foreground(lipgloss.Color(ctxPalette[int(h.Sum32())%len(ctxPalette)]))
}

// truncate clips to a VISUAL width. len() counts bytes, and these actions carry
// emoji and em-dashes — that mismatch is what pushed rows past the pane edge.
func truncate(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if n < 2 {
		return ""
	}
	if lipgloss.Width(s) <= n {
		return s
	}
	out := []rune{}
	for _, r := range s {
		if lipgloss.Width(string(out)+string(r)) > n-1 {
			break
		}
		out = append(out, r)
	}
	return string(out) + "…"
}

// truncateTail keeps the END of a string. IAM role names in one org share a
// long prefix and differ only in the suffix, so clipping the right-hand side
// turns CorpEngineeringReadOnly and CorpEngineeringAccess into the same glyphs.
func truncateTail(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if n < 2 {
		return ""
	}
	if lipgloss.Width(s) <= n {
		return s
	}
	runes := []rune(s)
	out := []rune{}
	for i := len(runes) - 1; i >= 0; i-- {
		if lipgloss.Width(string(runes[i])+string(out)) > n-1 {
			break
		}
		out = append([]rune{runes[i]}, out...)
	}
	return "…" + string(out)
}

// wrap word-wraps to a visual width (lipgloss handles wide runes correctly).
func wrap(s string, n int) string {
	if n < 4 {
		return s
	}
	return base.Width(n).Render(s)
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// ── cmux self-focus ─────────────────────────────────────────────────────────
//
// On a new request the pane reveals + focuses ITSELF in the right sidebar. It
// does this by focusing its own Dock surface: cmux's `surface.focus` detects a
// Dock target and routes to focusRightSidebarInActiveMainWindow(mode:.dock) —
// the same seam the ⇧⌘E shortcut uses. There is no "invoke named action" RPC.
//
// Runs as the broker user (operator), whose cmux session is kept alive by this
// very pane, so the relay is stable. The AGENT deliberately has no part in this:
// it must not be able to seize the operator's screen.
//
// Entirely best-effort — every failure is swallowed. Disable with CMUX_FOCUS=0.
const dockWorkspaceID = "D0CCD0CC-0000-4000-8000-000000000001" // cmux's Dock alias workspace

// dbg traces the focus round-trip to a group-readable file so the agent (which
// cannot read the broker user's home) can diagnose it. Silent if unwritable.
//
// The timestamp carries the DATE and the pid. It logged bare HH:MM:SS until
// 2026-07-29, which made the file unreadable the one morning it mattered: lines
// from three days sorted together, and with two panes alive (a crashed Mac
// leaves an orphan) there was no way to tell which process wrote what.
func dbg(format string, a ...any) {
	path := cmp.Or(os.Getenv("CMUX_FOCUS_LOG"), "/srv/agent/.broker-approve-focus.log")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o664)
	if err != nil {
		return
	}
	defer f.Close()
	stamp := fmt.Sprintf("%s [%d]", time.Now().Format("2006-01-02 15:04:05"), os.Getpid())
	fmt.Fprintf(f, "%s "+format+"\n", append([]any{stamp}, a...)...)
}

var (
	cmuxBin        = filepath.Join(os.Getenv("HOME"), ".cmux", "bin", "cmux")
	focusSurfaceID string // discovered once at startup; "" = focus disabled
	dockWindowID   string // the Dock's window — v1 needs --window= or it may target another
	targetSurface  string // where the operator was, so we can hand the keyboard back
	focusTitle     string // the Dock surface title we answer to; set at startup
	lastDiscover   time.Time
	goodRelay      string // last relay address that completed a handshake
	// focusHeld makes take/give-back idempotent. drop() runs twice per decision
	// — once from the keypress, once from the broker's remove broadcast — and
	// both see an empty queue, so without this the restore raced itself.
	focusHeld atomic.Bool
)

// discoverSelf finds this pane's own Dock surface by title. IDs are not stable
// across cmux restarts, so it must be looked up rather than configured.
//
// Returns whether it found us. Callers RE-RUN this: discovery used to be a
// one-shot at startup, so a pane that raced its own cmux — which is exactly
// what happens when the Mac reboots and the Dock reconnects within seconds —
// stayed focus-blind for its entire life while approving requests normally.
// Silent failure made that invisible; every exit here now says why.
func discoverSelf(title string) bool {
	if focusDisabled() {
		return false
	}
	out, err := cmuxCmd("--json", "rpc", "surface.list",
		`{"workspace_id":"`+dockWorkspaceID+`"}`).Output()
	if err != nil {
		dbg("discover: surface.list failed (cmux unreachable?): %v", err)
		goodRelay = "" // the pinned relay may be the reason; re-probe next time
		return false
	}
	var res struct {
		WindowID string `json:"window_id"`
		Surfaces []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"surfaces"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		dbg("discover: surface.list gave unparseable JSON: %v", err)
		return false
	}
	for _, s := range res.Surfaces {
		if strings.EqualFold(s.Title, title) {
			if s.ID != focusSurfaceID || res.WindowID != dockWindowID {
				dbg("discover: self=%s window=%s (title %q)", s.ID, res.WindowID, title)
			}
			focusSurfaceID, dockWindowID = s.ID, res.WindowID
			return true
		}
	}
	dbg("discover: no dock surface titled %q among %d surfaces", title, len(res.Surfaces))
	return false
}

func focusDisabled() bool { return os.Getenv("CMUX_FOCUS") == "0" }

// ensureDiscovered re-resolves our surface when we don't have one, throttled so
// a persistently dead cmux doesn't mean an RPC per approval.
func ensureDiscovered() bool {
	if focusDisabled() {
		return false
	}
	if focusSurfaceID != "" {
		return true
	}
	if time.Since(lastDiscover) < 15*time.Second {
		return false
	}
	lastDiscover = time.Now()
	return discoverSelf(focusTitle)
}

// rediscover forces a re-resolve after a focus call fails. cmux restarting
// rotates surface and window ids, so stale ids fail forever otherwise.
func rediscover(why string) {
	if focusDisabled() || time.Since(lastDiscover) < 15*time.Second {
		return
	}
	lastDiscover = time.Now()
	dbg("rediscover: triggered by %s", why)
	focusSurfaceID, dockWindowID = "", ""
	discoverSelf(focusTitle)
}

// takeFocus reveals + focuses this pane. The capture work happens only on the
// first request of a batch: once we hold focus, "where the operator was" is us.
func takeFocus() {
	if !ensureDiscovered() {
		return
	}
	if focusHeld.CompareAndSwap(false, true) {
		captureTarget()
	}
	if err := cmuxCmd("focus-panel", "--panel", focusSurfaceID).Run(); err != nil {
		dbg("take: focus-panel failed: %v", err)
		// Stale ids survive a cmux restart and fail forever; re-resolve them.
		rediscover("focus-panel failure")
	}
}

// focusedSurfaceIn returns the id of the focused surface in a workspace, if any.
func focusedSurfaceIn(workspaceID string) string {
	out, err := cmuxCmd("--json", "rpc", "surface.list",
		`{"workspace_id":"`+workspaceID+`"}`).Output()
	if err != nil {
		return ""
	}
	var res struct {
		Surfaces []struct {
			ID      string `json:"id"`
			Focused bool   `json:"focused"`
		} `json:"surfaces"`
	}
	if json.Unmarshal(out, &res) != nil {
		return ""
	}
	for _, s := range res.Surfaces {
		if s.Focused {
			return s.ID
		}
	}
	return ""
}

// ── v1 line protocol ────────────────────────────────────────────────────────
//
// Releasing the right sidebar's first responder is only reachable via cmux's v1
// LINE protocol (`right_sidebar hide` → restoreTerminalFocusAfterRightSidebarHidden).
// `cmux rpc` emits v2 JSON only, so we speak the relay handshake ourselves:
// read the challenge, HMAC-SHA256 it with the relay token, then write the line.
// Algorithm per daemon/remote/cmd/cmuxd-remote/cli.go:1078-1136.
type relayAuth struct {
	RelayID    string `json:"relay_id"`
	RelayToken string `json:"relay_token"`
}

// relayCandidates lists relay addresses worth trying, best first: the one that
// last worked, then the pointer, then every relay slot on disk newest-first.
//
// cmux writes ~/.cmux/socket_addr once when a relay registers and NEVER corrects
// it when that relay dies — and the listener is an SSH reverse-forward, so a
// dead relay keeps accepting and then times out rather than refusing. Trusting
// the pointer therefore fails silently forever after any cmux restart. `cmuxp`
// solved this for the agent's own CLI calls in 2026-07-26; this is the same fix
// for the pane, which I neglected to carry over at the time and which cost a
// morning when the operator's Mac crashed.
func relayCandidates() []string {
	var out []string
	seen := map[string]bool{}
	add := func(a string) {
		a = strings.TrimSpace(a)
		if a != "" && !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	add(goodRelay)
	add(os.Getenv("CMUX_SOCKET_PATH"))
	if b, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".cmux", "socket_addr")); err == nil {
		add(string(b))
	}
	dir := filepath.Join(os.Getenv("HOME"), ".cmux", "relay")
	if ents, err := os.ReadDir(dir); err == nil {
		type slot struct {
			addr string
			mod  time.Time
		}
		var slots []slot
		for _, e := range ents {
			name := e.Name()
			if !strings.HasSuffix(name, ".auth") {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			slots = append(slots, slot{"127.0.0.1:" + strings.TrimSuffix(name, ".auth"), info.ModTime()})
		}
		sort.Slice(slots, func(i, j int) bool { return slots[i].mod.After(slots[j].mod) })
		for _, s := range slots {
			add(s.addr)
		}
	}
	// Each dead candidate costs a handshake timeout, so bound the worst case.
	// Slots accumulate for every cmux surface ever opened; the live one is
	// always recent, so anything past the newest few is archaeology.
	if len(out) > maxRelayCandidates {
		out = out[:maxRelayCandidates]
	}
	return out
}

const maxRelayCandidates = 5

func relayAuthFor(addr string) (relayAuth, error) {
	var auth relayAuth
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return auth, err
	}
	b, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".cmux", "relay", port+".auth"))
	if err != nil {
		return auth, err
	}
	return auth, json.Unmarshal(b, &auth)
}

// sendV1 sends one v1 command line, trying each candidate relay until one
// completes the handshake. The winner is remembered so the next call is direct.
func sendV1(line string) (string, error) {
	cands := relayCandidates()
	if len(cands) == 0 {
		return "", fmt.Errorf("no cmux relay on disk")
	}
	var lastErr error
	for _, addr := range cands {
		out, err := sendV1To(addr, line)
		if err == nil {
			if goodRelay != addr {
				dbg("relay: now using %s", addr)
				goodRelay = addr
			}
			return out, nil
		}
		lastErr = err
		if goodRelay == addr {
			goodRelay = "" // it stopped working; stop preferring it
		}
	}
	return "", fmt.Errorf("no live relay among %d candidate(s): %w", len(cands), lastErr)
}

// liveRelay returns a relay address that completes a handshake, caching it.
// The `cmux` CLI resolves its own socket from CMUX_SOCKET_PATH / socket_addr
// and has the identical stale-pointer bug, so every CLI call has to be told
// which relay is actually alive — see cmuxCmd.
func liveRelay() string {
	if goodRelay != "" {
		return goodRelay
	}
	for _, addr := range relayCandidates() {
		conn, _, err := handshake(addr)
		if err == nil {
			conn.Close()
			dbg("relay: now using %s", addr)
			goodRelay = addr
			return addr
		}
	}
	return ""
}

// cmuxCmd builds a cmux CLI invocation pinned to a verified relay.
func cmuxCmd(args ...string) *exec.Cmd {
	c := exec.Command(cmuxBin, args...)
	if addr := liveRelay(); addr != "" {
		c.Env = append(os.Environ(), "CMUX_SOCKET_PATH="+addr)
	}
	return c
}

// handshake dials a relay and authenticates, returning the live connection.
// Callers own the conn. Errors here are how a dead relay is detected.
func handshake(addr string) (net.Conn, *bufio.Reader, error) {
	auth, err := relayAuthFor(addr)
	if err != nil {
		return nil, nil, err
	}
	if auth.RelayID == "" || auth.RelayToken == "" {
		return nil, nil, fmt.Errorf("no relay credential for %s", addr)
	}
	conn, err := net.DialTimeout("tcp", addr, 4*time.Second)
	if err != nil {
		return nil, nil, err
	}
	ok := false
	defer func() {
		if !ok {
			conn.Close()
		}
	}()
	// Short deadline for the handshake: a dead relay accepts and then hangs, so
	// this is what bounds probing several candidates. Extended once we know the
	// relay is alive, since the app itself can take a moment to answer.
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	br := bufio.NewReader(conn)

	raw, err := br.ReadString('\n')
	if err != nil {
		return nil, nil, fmt.Errorf("challenge: %w", err)
	}
	var ch struct {
		Protocol string `json:"protocol"`
		Version  int    `json:"version"`
		RelayID  string `json:"relay_id"`
		Nonce    string `json:"nonce"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &ch); err != nil {
		return nil, nil, fmt.Errorf("challenge parse: %w", err)
	}
	if ch.Protocol != "cmux-relay-auth" || ch.Version != 1 || ch.RelayID != auth.RelayID || ch.Nonce == "" {
		return nil, nil, fmt.Errorf("challenge mismatch")
	}
	key, err := hex.DecodeString(auth.RelayToken)
	if err != nil {
		return nil, nil, fmt.Errorf("bad token: %w", err)
	}
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "relay_id=%s\nnonce=%s\nversion=%d", ch.RelayID, ch.Nonce, ch.Version)
	reply, _ := json.Marshal(map[string]string{"relay_id": ch.RelayID, "mac": hex.EncodeToString(mac.Sum(nil))})
	if _, err := conn.Write(append(reply, '\n')); err != nil {
		return nil, nil, err
	}
	okLine, err := br.ReadString('\n')
	if err != nil {
		return nil, nil, fmt.Errorf("auth resp: %w", err)
	}
	var res struct {
		OK bool `json:"ok"`
	}
	_ = json.Unmarshal([]byte(strings.TrimSpace(okLine)), &res)
	if !res.OK {
		return nil, nil, fmt.Errorf("relay auth rejected")
	}
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second)) // authenticated; give the app room
	ok = true
	return conn, br, nil
}

// sendV1To authenticates to one relay and sends a single v1 command line.
func sendV1To(addr, line string) (string, error) {
	conn, br, err := handshake(addr)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if _, err := conn.Write([]byte(line + "\n")); err != nil {
		return "", err
	}
	out, _ := br.ReadString('\n')
	return strings.TrimSpace(out), nil
}

func windowArg() string {
	if dockWindowID == "" {
		return ""
	}
	return " --window=" + dockWindowID
}

// captureTarget records the surface the operator was working in, so we can hand focus
// back to it explicitly. Must run before we steal focus.
func captureTarget() {
	out, err := cmuxCmd("--json", "rpc", "workspace.current", "{}").Output()
	if err != nil {
		dbg("capture: workspace.current failed: %v", err)
		return
	}
	var ws struct {
		Workspace struct {
			ID string `json:"id"`
		} `json:"workspace"`
		WorkspaceID string `json:"workspace_id"`
		ID          string `json:"id"`
	}
	if json.Unmarshal(out, &ws) != nil {
		return
	}
	id := cmp.Or(ws.Workspace.ID, ws.WorkspaceID, ws.ID)
	if id == "" || id == dockWorkspaceID {
		return
	}
	targetSurface = focusedSurfaceIn(id)
	dbg("capture: workspace=%s target=%q", id, targetSurface)
}

// refocusTarget asks for the keyboard back. A no-op unless the sidebar intent
// has already been released — see restoreFocus.
func refocusTarget() {
	if targetSurface == "" {
		return
	}
	params := `{"surface_id":"` + targetSurface + `"`
	if dockWindowID != "" {
		params += `,"window_id":"` + dockWindowID + `"`
	}
	params += `}`
	_, err := cmuxCmd("--json", "rpc", "surface.focus", params).CombinedOutput()
	if err != nil {
		dbg("restore: refocus %s failed: %v", targetSurface, err)
	}
}

// restoreFocus hands the keyboard back to where the operator was: hide the sidebar,
// then re-take the target.
//
// Why it has to look like this, from cmux's source rather than from probing:
//   - While MainWindowFocusController.intent is .rightSidebar(.dock) the app
//     REFUSES keyboard focus to every main-area terminal — TerminalPanel.focus()
//     bails on allowsTerminalKeyboardFocus — so `surface.focus` is a silent
//     no-op. Worse, it still answers OK: controlSurfaceFocus returns
//     .focused(...) either way. An OK here proves nothing.
//   - Exactly one socket route clears that intent in a release build: v1
//     `right_sidebar hide` → restoreTerminalFocusAfterRightSidebarHiddenIfNeeded.
//     ⇧⌘E reaches a nicer non-hiding path; it is keyboard/menu only.
//   - `--window=` is required, or the app resolves whichever main window is
//     active, which need not be the one holding our Dock.
//   - We do NOT put the sidebar back. allowsTerminalFocus returns true for
//     isRightSidebarDockSurface BEFORE it looks at intent, so a Dock surface is
//     exempt from the very gate above: revealing it re-attaches its ghostty
//     surface and its automatic first-responder apply takes the keyboard
//     straight back, and nothing afterwards can hold. The pane reveals itself
//     again on the next request, so leaving it closed costs nothing.
func restoreFocus() {
	if focusSurfaceID == "" {
		return
	}
	if !focusHeld.CompareAndSwap(true, false) {
		return // we don't hold focus (or already gave it back)
	}
	defer func() { targetSurface = "" }()

	out, err := sendV1("right_sidebar hide" + windowArg())
	dbg("restore: hide%s → %q err=%v", windowArg(), out, err)
	if err != nil {
		rediscover("right_sidebar hide failure")
		return
	}
	time.Sleep(120 * time.Millisecond) // let the layout pass actually drop the Dock view
	refocusTarget()
}

// ── model ───────────────────────────────────────────────────────────────────

type model struct {
	sock     string
	conn     net.Conn
	reqs     []event
	selID    int
	marks    map[int]bool
	vp       viewport.Model
	vpID     int
	cmdFrom  int
	cmdTo    int
	w, h     int
	log      []string // recent decisions, shown when nothing is pending
	quitting bool
	herdr    *herdr

	overlay     bool
	overlayUp   bool
	seen        bool
	opened      time.Time
	armID       int
	armDecision string
	armedAt     time.Time
	holdKey     string
	holdID      int
	holdSeq     int
	reopened    bool
	take        takeover
	focused     bool
	lastInput   time.Time
	keyAt       time.Time
	heldKey     tea.KeyMsg
	rex         bool
	asked       map[int]bool
	connAt      time.Time
	guardUntil  time.Time
	lastKey     string
	lastKeyAt   time.Time

	tab               int
	grants            []grant
	gcursor           int
	gdetail           bool
	confirmRevoke     string
	editor            *editor
	activity          []string
	acursor           int
	apinned           bool
	afilter           int
	modeName          string
	modeExp           *int64
	modeArm           bool
	modeWant          string // "bypass" or "normal" while modeArm is set
	confirmQuit       bool
	confirmDenyMarked bool
	helpOn            bool
	modeInput         field
	modeReady         bool
	flash             string
	flashKind         flashKind
	flashAt           time.Time
	shownID           int
	shownRev          int
	reqRev            int
	wasVisible        bool
	offlineSince      time.Time
	redials           int
	sessions          []paneSession
	scursor           int
	sessErr           string
	sessBusy          bool
	sessTicked        bool
	sessFails         int
	runSess           sessionRunner
	ref               int
	repeats           repeatsState
}

func (m model) Init() tea.Cmd {
	if m.overlay {
		return tea.Batch(dial(m.sock), overlayTick())
	}
	return tea.Batch(dial(m.sock), tick(), m.loadSessions(), sessionTick(0))
}

func tick() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// overlayTick is faster so the buttons light up when the input guard ends.
func overlayTick() tea.Cmd {
	return tea.Tick(lockPoll, func(t time.Time) tea.Msg { return tickMsg(t) })
}

// dial connects and streams events. The read loop lives in its own goroutine
// feeding the Bubble Tea program via the returned channel-backed Cmds.
func dial(path string) tea.Cmd {
	return func() tea.Msg {
		c, err := net.Dial("unix", path)
		if err != nil {
			return errMsg{err}
		}
		return connMsg{c}
	}
}

func readNext(c net.Conn, r *bufio.Reader) tea.Cmd {
	return func() tea.Msg {
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return errMsg{err}
			}
			if msg := decodeWire(strings.TrimSpace(line)); msg != nil {
				return msg
			}
		}
	}
}

func shortID(id int, pending []event) string {
	full := strconv.Itoa(id)
	for n := 3; n < len(full); n++ {
		suffix := full[len(full)-n:]
		unique := true
		for _, r := range pending {
			if r.RequestID != id && strings.HasSuffix(strconv.Itoa(r.RequestID), suffix) {
				unique = false
				break
			}
		}
		if unique {
			return "#" + suffix
		}
	}
	return "#" + full
}

func (m model) shortID(id int) string { return shortID(id, m.reqs) }

func (m *model) selIndex() int {
	for i, r := range m.reqs {
		if r.RequestID == m.selID {
			return i
		}
	}
	return -1
}

func (m *model) selected() *event {
	if i := m.selIndex(); i >= 0 {
		return &m.reqs[i]
	}
	return nil
}

func (m *model) moveSel(delta int) {
	i := m.selIndex() + delta
	if i >= 0 && i < len(m.reqs) {
		m.clearFlash()
		m.selID = m.reqs[i].RequestID
		m.shownID = m.selID
		m.resize()
	}
}

const (
	guardFor  = 500 * time.Millisecond
	repeatGap = 150 * time.Millisecond
)

const (
	retiredKeysNote = "approve is now a, deny is d"
	offlineNote     = "✗ offline: not sent, waiting for the broker"
)

func (m *model) guard() { m.guardUntil = clock().Add(guardFor) }

func (m model) guarded() bool { return m.quiet() || clock().Before(m.guardUntil) }

func (m *model) blocked(key string) bool {
	now := clock()
	repeat := key == m.lastKey && now.Sub(m.lastKeyAt) < repeatGap
	m.lastKey, m.lastKeyAt = key, now
	if repeat {
		m.guard()
	}
	return repeat || m.guarded()
}

func (m *model) decide(decision string) tea.Cmd {
	r := m.selected()
	if r == nil {
		return nil
	}
	cp := *r
	m.send(&cp, decision)
	return nil
}

func (m *model) send(r *event, decision string) bool {
	if m.conn == nil {
		m.setFlash(flashErr, offlineNote)
		return false
	}
	if decision == "always" && !alwaysOffered(r) {
		m.setFlash(flashInfo, alwaysRefusal(r))
		return false
	}
	if decision != "deny" && m.commandCut() {
		m.setFlash(flashErr, cutRefusal)
		return false
	}
	payload, _ := json.Marshal(map[string]any{"id": r.RequestID, "decision": decision})
	if _, err := m.conn.Write(append(payload, '\n')); err != nil {
		m.setFlash(flashErr, offlineNote)
		return false
	}
	label := map[string]string{
		"approve": cGreen.Render("✓ approved"),
		"deny":    cRed.Render("✗ denied"),
		"always":  alwaysLabel(r),
	}[decision]
	id := m.shortID(r.RequestID)
	m.note(fmt.Sprintf("%s %s %s", id, label, cDim.Render(cleanLine(r.Context))))
	m.setFlash(decisionKind(decision), decisionFlash(id, r, decision))
	m.guard()
	m.drop(r.RequestID)
	return true
}

func removedBy(by string) string {
	if by == "timeout" {
		return "expired, not approved"
	}
	return "handled on " + cleanLine(by)
}

func decisionKind(decision string) flashKind {
	if decision == "deny" {
		return flashErr
	}
	return flashOK
}

func decisionFlash(id string, r *event, decision string) string {
	cmd := truncate(commandText(r), 48)
	switch decision {
	case "deny":
		return fmt.Sprintf("✗ denied %s %s", id, cmd)
	case "always":
		return fmt.Sprintf("✓ approved %s %s + always", id, cmd)
	}
	return fmt.Sprintf("✓ approved %s %s", id, cmd)
}

func alwaysOffered(r *event) bool {
	return !r.Root && len(r.Credentials) == 0 && r.AWS == nil &&
		cleanLine(r.AllowAlwaysNote) == "" && cleanLine(r.AllowAlwaysRule) != ""
}

func alwaysRefusal(r *event) string {
	switch {
	case r.Root:
		return "Always is not available for root requests"
	case cleanLine(r.AllowAlwaysNote) != "":
		return "Always refused: " + cleanLine(r.AllowAlwaysNote)
	case len(r.Credentials) > 0 || r.AWS != nil:
		return "Always is not available for credentialed or AWS requests"
	}
	return "Always is not available for this command"
}

func (m *model) armAlways() {
	r := m.selected()
	if r == nil {
		return
	}
	if !alwaysOffered(r) {
		m.setFlash(flashInfo, alwaysRefusal(r))
		return
	}
	if m.commandCut() {
		m.setFlash(flashErr, cutRefusal)
		return
	}
	m.armID, m.armDecision, m.armedAt = r.RequestID, "always", time.Now()
}

// Plain sentence for the decision log. Lipgloss wraps the colored label, so
// tests read this.
func alwaysSentence(r *event) string {
	if rule := cleanLine(r.AllowAlwaysRule); rule != "" {
		return "Allow Always installed: " + rule
	}
	return ""
}

// Shown in the detail pane and the overlay before the keypress.
func alwaysInstallsText(rule string) string {
	return "Allow Always installs: " + rule
}

// The overlay has one line for the reason. Past 60 characters the text is
// clipped, same as a refusal note.
func clipAlwaysText(s string) string {
	if len(s) > 60 {
		return s[:57] + "..."
	}
	return s
}

// The wire decision stays "always". The label names the rule.
func alwaysLabel(r *event) string {
	if cleanLine(r.AllowAlwaysRule) != "" {
		return cGreen.Render("✓ approved") + cDim.Render(" — "+alwaysSentence(r))
	}
	return cGreen.Render("✓ approved") + cDim.Render(" + allowlisted")
}

func (m *model) note(s string) {
	m.log = append(m.log, fmt.Sprintf("%s %s", cDim.Render(time.Now().Format("15:04")), s))
	if len(m.log) > 8 {
		m.log = m.log[len(m.log)-8:]
	}
}

func (m *model) drop(id int) {
	at := -1
	for i, r := range m.reqs {
		if r.RequestID == id {
			at = i
			m.reqs = append(m.reqs[:i], m.reqs[i+1:]...)
			m.reqRev++
			break
		}
	}
	if id == m.armID {
		m.disarm()
	}
	if m.marks[id] {
		m.unmark(id)
	}
	if len(m.marks) == 0 {
		m.confirmDenyMarked = false
	}
	if at >= 0 && id == m.selID {
		m.guard()
		m.selID = 0
		if len(m.reqs) > 0 {
			m.selID = m.reqs[min(at, len(m.reqs)-1)].RequestID
		}
	}
	m.herdr.sync(m.reqs)
	if len(m.reqs) == 0 {
		spawnFocus(restoreFocus) // queue drained — hand focus back where it came from
	} else if m.overlay || m.take.active {
		m.opened = time.Now()
	}
	m.resize()
}

// Box geometry: the whole pane is wrapped in a border (2 cols/rows) plus one
// column of padding each side. Everything inside is sized off innerW/innerH so
// a resized sidebar reflows instead of overflowing.
func (m model) innerW() int { return max(16, m.w-4) }
func (m model) innerH() int { return max(6, m.h-2) }

// resize recomputes the detail viewport for the current terminal + queue depth
// (the list grows downward, so the viewport has to give ground).
func (m *model) resize() {
	m.sizeEditor()
	m.syncDetail()
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	shown := next.(model)
	shown.syncShown()
	shown.syncDetail()
	if back := shown.settle(); back != nil {
		cmd = tea.Batch(cmd, back)
	}
	return shown, cmd
}

func (m *model) setSessions(rows []paneSession) {
	var keep *paneSession
	if p := m.selectedSession(); p != nil {
		cp := *p
		keep = &cp
	}
	m.sessions = groupSessions(rows)
	for i, p := range m.sessions {
		if keep != nil && p.Machine == keep.Machine && p.PaneID == keep.PaneID {
			m.scursor = i
		}
	}
	m.clampSessions()
}

var spawnFocus = func(f func()) { go f() }

func (m *model) syncShown() {
	visible := m.tab == tabApprovals && m.editor == nil && !m.helpOn
	if visible {
		if m.selID != m.shownID || (!m.wasVisible && m.reqRev != m.shownRev) {
			m.guard()
		}
		m.shownID, m.shownRev = m.selID, m.reqRev
	}
	m.wasVisible = visible
}

func (m model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := focusReport(msg).(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.resize()

	case tea.KeyMsg:
		if m.overlay {
			return m.overlayKey(msg)
		}
		if m.rex {
			return m.rexKey(msg)
		}
		return m.handleKey(msg)

	case connMsg:
		m.conn, m.connAt = msg.conn, time.Now()
		m.offlineSince, m.redials = time.Time{}, 0
		m.reqs, m.selID, m.marks = nil, 0, nil
		m.reqRev++
		m.activity, m.acursor, m.apinned = nil, 0, false
		m.clearPrompts()
		m.herdr.sync(m.reqs)
		m.resize()
		// ONE reader for the life of the connection — a second bufio.Reader on the
		// same conn would strand whatever the first had already buffered.
		reader = bufio.NewReader(msg.conn)
		m.note(cDim.Render("connected"))
		m.repeats.busy = false
		if !m.overlay {
			m.subscribe()
			if m.repeatsVisible() {
				m.requestRepeats()
			}
		}
		return m, readNextFrom(msg.conn)

	case addMsg:
		m.reqs = append(m.reqs, event(msg))
		m.reqRev++
		if m.selIndex() < 0 {
			m.selID = msg.RequestID
			m.guard()
		}
		m.resize()
		m.seen = true
		if m.herdr == nil && !m.overlay {
			spawnFocus(takeFocus) // best-effort; never block the UI loop on an RPC
		}
		m.herdr.sync(m.reqs)
		m.reopened = false
		if m.holdKey == "q" {
			m.holdKey = ""
		}
		return m, tea.Batch(readNextFrom(m.conn), bell(), m.openOverlay(), m.takeOver(msg.RequestID))

	case overlayClosedMsg:
		m.overlayUp = false
		if msg.started && !m.reopened && m.undismissed(msg.dismissed) {
			m.reopened = true
			return m, m.openOverlay()
		}
		return m, nil

	case holdMsg:
		return m.releaseHold(msg)

	case tea.FocusMsg:
		if m.overlay {
			m.requireQuiet()
		} else {
			m.focusIn()
		}
		return m, nil

	case tea.BlurMsg:
		m.focusOut()
		return m, nil

	case shownMsg:
		m.shown(msg)
		return m, nil

	case removeMsg:
		if msg.by != "pane" {
			m.note(fmt.Sprintf("%s %s", m.shortID(msg.id), cDim.Render(removedBy(msg.by))))
		}
		m.decidedElsewhere(msg.id, msg.by)
		m.drop(msg.id)
		if m.overlayDone() {
			return m, tea.Quit
		}
		return m, readNextFrom(m.conn)

	case errMsg:
		if m.overlay {
			return m, tea.Quit
		}
		if m.conn != nil {
			_ = m.conn.Close()
		}
		m.conn, reader = nil, nil
		if m.offlineSince.IsZero() {
			m.offlineSince = clock()
		}
		delay := redialDelay(m.redials)
		m.redials++
		return m, tea.Tick(delay, func(time.Time) tea.Msg { return retryMsg{} })

	case retryMsg:
		return m, dial(m.sock)

	case grantResultMsg:
		m.applyGrantResult(msg)
		return m, readNextFrom(m.conn)

	case grantsBroadcastMsg:
		m.setGrants(msg.Grants)
		return m, readNextFrom(m.conn)

	case activityLineMsg:
		m.activity = append(m.activity, msg.line)
		if len(m.activity) > 500 {
			m.activity = m.activity[len(m.activity)-500:]
		}
		return m, readNextFrom(m.conn)

	case repeatsResultMsg:
		m.applyRepeats(msg)
		return m, readNextFrom(m.conn)

	case modeStatusMsg:
		m.applyMode(msg)
		return m, readNextFrom(m.conn)

	case flashMsg:
		m.setFlash(flashErr, msg.text)
		return m, readNextFrom(m.conn)

	case sessionTickMsg:
		load := m.loadSessions()
		if m.sessBusy || load == nil {
			return m, sessionTick(m.sessFails)
		}
		m.sessBusy, m.sessTicked = true, true
		return m, load

	case sessionsMsg:
		m.sessBusy = false
		if msg.err != nil {
			m.sessFails++
			m.sessErr = msg.err.Error()
		} else {
			m.sessFails = 0
			m.sessErr = ""
			m.setSessions(msg.rows)
		}
		if m.sessTicked {
			m.sessTicked = false
			return m, sessionTick(m.sessFails)
		}
		return m, nil

	case focusDoneMsg:
		if msg.err != nil {
			m.setFlash(flashErr, msg.err.Error())
		} else {
			m.setFlash(flashOK, "✓ focused "+cleanLine(msg.pane))
		}
		return m, nil

	case tickMsg:
		if m.flash != "" && clock().Sub(m.flashAt) >= flashFor {
			m.clearFlash()
		}
		if m.herdr.takeFailure() {
			m.note(cDim.Render("herdr signal failed"))
		}
		// expire anything past its deadline so the list can't go stale
		for _, r := range append([]event{}, m.reqs...) {
			if r.ExpiresAt > 0 && clock().UnixMilli() > r.ExpiresAt {
				m.note(fmt.Sprintf("%s %s", m.shortID(r.RequestID), cDim.Render("expired")))
				m.drop(r.RequestID)
			}
		}
		if m.modeName == "bypass" && m.modeExp != nil && clock().UnixMilli() > *m.modeExp {
			m.modeName = "normal"
			m.modeExp = nil
			if !m.overlay && m.conn != nil {
				m.writeJSON(map[string]any{"type": "mode.get", "ref": m.nextRef()})
			}
		}
		if m.overlayDone() {
			return m, tea.Quit
		}
		if m.overlay {
			return m, overlayTick()
		}
		return m, tick()
	}
	return m, nil
}

// reader is the single bufio.Reader for the current connection (set in connMsg).
// readNextFrom re-arms the read after each event so the stream keeps flowing.
var reader *bufio.Reader

func readNextFrom(c net.Conn) tea.Cmd {
	if c == nil || reader == nil {
		return nil
	}
	return readNext(c, reader)
}

func bell() tea.Cmd {
	return func() tea.Msg { fmt.Print("\a"); return nil }
}

func (m model) View() string {
	if m.quitting {
		return ""
	}
	if m.overlay {
		return m.overlayView()
	}
	return m.paint(m.screen())
}

// paint fills the whole window with the One Dark background so nothing of the
// terminal's own theme shows around or between the frame's cells.
func (m model) paint(s string) string {
	if m.w <= 0 || m.h <= 0 {
		return s
	}
	return lipgloss.Place(m.w, m.h, lipgloss.Left, lipgloss.Top, s,
		lipgloss.WithWhitespaceBackground(colBg))
}

func newApp(sock string, overlay bool, h *herdr) model {
	m := model{sock: sock, vp: viewport.New(60, 10), w: 60, h: 20, herdr: h, overlay: overlay, opened: time.Now(), runSess: newSessions(),
		rex: inRex() && !overlay, asked: map[int]bool{}}
	m.guard()
	return m
}

func programOptions(overlay bool) []tea.ProgramOption {
	opts := []tea.ProgramOption{tea.WithAltScreen()}
	if overlay || inRex() {
		opts = append(opts, tea.WithReportFocus())
	}
	return opts
}

func main() {
	sock := os.Getenv("BROKER_APPROVE_SOCKET")
	if sock == "" {
		sock = "/run/the-broker/approve.sock"
	}
	// Discovery can lose a race with cmux (the Dock reconnects within seconds of
	// a Mac reboot, before the relay is up). It is retried on demand, so a miss
	// here is recoverable rather than fatal for the pane's lifetime.
	overlay := len(os.Args) > 1 && os.Args[1] == "--overlay"
	var h *herdr
	if !overlay {
		h = newHerdr()
		focusTitle = cmp.Or(os.Getenv("CMUX_FOCUS_TITLE"), "Approvals")
		go func() {
			lastDiscover = time.Now()
			discoverSelf(focusTitle)
		}()
	}
	if overlay && !holdLiveLock() {
		return
	}
	if !overlay {
		startTakeLog()
	}
	prog := tea.NewProgram(newApp(sock, overlay, h), programOptions(overlay)...)
	if overlay {
		hup := make(chan os.Signal, 1)
		signal.Notify(hup, syscall.SIGHUP)
		go func() {
			<-hup
			endOverlays()
			os.Exit(0)
		}()
	}
	_, err := prog.Run()
	if overlay {
		endOverlays()
	}
	h.close()
	if err != nil {
		fmt.Fprintln(os.Stderr, "broker-approve:", err)
		os.Exit(1)
	}
}
