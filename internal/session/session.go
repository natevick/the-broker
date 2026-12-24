package session

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"broker/internal/audit"
	"broker/internal/jscompat"
	"broker/internal/platform"
)

const (
	WalkMax          = 32
	maxSafeInteger   = 1<<53 - 1
	maxIDUnits       = 128
	maxPaneUnits     = 64
	sessionIDFlag    = "--session-id"
	resumeFlag       = "--resume"
	peercredLogEvery = 100
)

type Status string

const (
	Verified   Status = "verified"
	Unverified Status = "unverified"
	Mismatch   Status = "mismatch"
)

type Identity struct {
	Pid       int
	Starttime int64
	BootID    string
}

type Match struct {
	Status   Status
	Identity *Identity
}

type Label struct {
	ID        string
	Status    Status
	HerdrPane string
	Claims    string
	Identity  *Identity
}

type Resolved struct {
	Match Match
	Label Label
	Audit audit.Session
}

type Claim struct {
	Session   any
	HerdrPane any
}

type ProcReader func(pid int) *platform.Snapshot

const semverSource = `(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?`

var (
	idRE            = mustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	bootIDRE        = mustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	sessionUUIDRE   = mustCompile(`^(?:[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|cse_[A-Za-z0-9]{8,})$`)
	paneRE          = mustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,63}$`)
	semverRE        = mustCompile(`^` + semverSource + `$`)
	versionedClaude = mustCompile(`(?:^|/)claude/versions/(?:` + semverSource + `)(?:/|$)`)
)

func mustCompile(source string) *jscompat.Regexp {
	re, err := jscompat.Compile(source, "")
	if err != nil {
		panic(err)
	}
	return re
}

func safeInteger(n int64) bool { return n >= -maxSafeInteger && n <= maxSafeInteger }

func SanitizeSessionID(value any) (string, bool) {
	text, isString := value.(string)
	if !isString || text == "" || jscompat.Len(text) > maxIDUnits || !idRE.Test(text) {
		return "", false
	}
	return text, true
}

func SanitizeHerdrPane(value any) (string, bool) {
	text, isString := value.(string)
	if !isString || text == "" || jscompat.Len(text) > maxPaneUnits || !paneRE.Test(text) {
		return "", false
	}
	return text, true
}

func ShortSessionID(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	bare := strings.TrimPrefix(id, "cse_")
	if bare == "" {
		return "", false
	}
	return jscompat.Slice(bare, 0, 8), true
}

func isSessionFlag(arg, flag string) bool {
	return arg == flag || strings.HasPrefix(arg, flag+"=")
}

func takeFlag(argv []string, flag string) (string, bool) {
	for i, arg := range argv {
		var value any
		switch {
		case arg == flag:
			if i+1 < len(argv) {
				value = argv[i+1]
			}
		case strings.HasPrefix(arg, flag+"="):
			value = arg[len(flag)+1:]
		default:
			continue
		}
		if id, ok := SanitizeSessionID(value); ok {
			return id, true
		}
	}
	return "", false
}

func SessionIDFromArgv(argv []string) (string, bool) {
	if id, ok := takeFlag(argv, sessionIDFlag); ok {
		return id, true
	}
	return takeFlag(argv, resumeFlag)
}

func AmbiguousArgv(snap *platform.Snapshot) bool {
	if snap.ArgvExact {
		return false
	}
	ids, resumes := 0, 0
	for _, arg := range snap.Argv {
		if isSessionFlag(arg, sessionIDFlag) {
			ids++
		}
		if isSessionFlag(arg, resumeFlag) {
			resumes++
		}
	}
	return ids > 1 || resumes > 1
}

func DisplayID(ownID string, rootPid int) string {
	if short, ok := ShortSessionID(ownID); ok {
		return short
	}
	return fmt.Sprintf("pid %d", rootPid)
}

func IsClaudeProcess(comm, argv0, exe string) bool {
	if comm == "claude" || semverRE.Test(comm) {
		return true
	}
	if argv0[strings.LastIndexByte(argv0, '/')+1:] == "claude" {
		return true
	}
	if versionedClaude.Test(argv0) {
		return true
	}
	return exe != "" && versionedClaude.Test(exe)
}

func SessionRoot(startPid int, read ProcReader, maxDepth int) *Identity {
	if startPid <= 1 {
		return nil
	}
	pid := startPid
	seen := map[int]bool{}
	for depth := 0; depth < maxDepth; depth++ {
		if pid <= 1 || seen[pid] {
			return nil
		}
		seen[pid] = true
		snap := read(pid)
		if snap == nil || snap.PID != pid {
			return nil
		}
		if !safeInteger(snap.StartTime) || snap.StartTime < 0 {
			return nil
		}
		if IsClaudeProcess(snap.Comm, snap.Argv0(), snap.Exe) {
			return &Identity{Pid: snap.PID, Starttime: snap.StartTime}
		}
		if !safeInteger(int64(snap.PPID)) || snap.PPID == pid {
			return nil
		}
		pid = snap.PPID
	}
	return nil
}

func ProcessAlive(pid, starttime int64, read ProcReader) bool {
	if pid <= 1 || pid > maxSafeInteger || starttime < 0 || starttime > maxSafeInteger {
		return false
	}
	snap := read(int(pid))
	return snap != nil && int64(snap.PID) == pid && snap.StartTime == starttime
}

func ConfirmProcess(pid int, read ProcReader) *platform.Snapshot {
	first := read(pid)
	if first == nil || first.PID != pid || !safeInteger(first.StartTime) {
		return nil
	}
	second := read(pid)
	if second == nil || second.PID != pid || second.StartTime != first.StartTime {
		return nil
	}
	return second
}

func AliveFunc(sys platform.System) func(pid, starttime int64) bool {
	read := readerOf(sys)
	return func(pid, starttime int64) bool { return ProcessAlive(pid, starttime, read) }
}

func readerOf(sys platform.System) ProcReader {
	return func(pid int) *platform.Snapshot {
		snap, err := sys.Snapshot(pid)
		if err != nil {
			return nil
		}
		return snap
	}
}

type ticksArrival struct{ ticks int64 }

func (a ticksArrival) Covers(startTime int64) bool { return startTime <= a.ticks }

type deniedArrival struct{}

func (deniedArrival) Covers(int64) bool { return false }

func FixedTicks(ticks float64) platform.Arrival {
	if ticks != float64(int64(ticks)) || ticks < 0 || ticks > maxSafeInteger {
		return deniedArrival{}
	}
	return ticksArrival{ticks: int64(ticks)}
}

func AssignAudit(holder *audit.Session, next audit.Session) { *holder = next }

func RequestAudit(ctx context.Context, holder *audit.Session) context.Context {
	return audit.WithSession(ctx, holder)
}

func auditSession(status Status, id, claims, pane string) audit.Session {
	out := audit.Session{Status: string(status)}
	if id != "" {
		out.ID = &id
	}
	if claims != "" {
		out.Claims = &claims
	}
	if pane != "" {
		out.HerdrPane = &pane
	}
	return out
}

func UnverifiedSession(herdrPane string) Resolved {
	return Resolved{
		Match: Match{Status: Unverified},
		Label: Label{Status: Unverified, HerdrPane: herdrPane},
		Audit: auditSession(Unverified, "", "", herdrPane),
	}
}

func WireLabel(label *Label) *jscompat.Object {
	if label == nil {
		return nil
	}
	out := jscompat.NewObject()
	out.Set("status", string(label.Status))
	if label.ID != "" {
		out.Set("id", label.ID)
	}
	if label.HerdrPane != "" {
		out.Set("herdrPane", label.HerdrPane)
	}
	if label.Claims != "" {
		out.Set("claims", label.Claims)
	}
	return out
}

type Options struct {
	ExpectedUIDs []uint64
	Read         ProcReader
	BootID       func() (string, error)
	Arrive       func() (platform.Arrival, error)
	MaxDepth     int
	Log          io.Writer
}

type Tracker struct {
	mismatches   atomic.Int64
	expected     map[uint64]bool
	read         ProcReader
	boot         func() (string, error)
	arrive       func() (platform.Arrival, error)
	maxDepth     int
	log          io.Writer
	noUIDsOnce   sync.Once
	mu           sync.Mutex
	peerFailures int
}

func NewTracker(opts Options) *Tracker {
	sys := platform.Current()
	t := &Tracker{
		expected: map[uint64]bool{},
		read:     opts.Read,
		boot:     opts.BootID,
		arrive:   opts.Arrive,
		maxDepth: opts.MaxDepth,
		log:      opts.Log,
	}
	for _, uid := range opts.ExpectedUIDs {
		t.expected[uid] = true
	}
	if t.read == nil {
		t.read = readerOf(sys)
	}
	if t.boot == nil {
		t.boot = sys.BootID
	}
	if t.arrive == nil {
		t.arrive = sys.Arrive
	}
	if t.maxDepth <= 0 {
		t.maxDepth = WalkMax
	}
	if t.log == nil {
		t.log = os.Stderr
	}
	return t
}

func (t *Tracker) IDMismatches() int64 { return t.mismatches.Load() }

func (t *Tracker) notePeercredFailure() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.peerFailures++
	if t.peerFailures == 1 || t.peerFailures%peercredLogEvery == 0 {
		fmt.Fprintf(t.log, "[session] peercred read (%d)\n", t.peerFailures)
	}
}

func (t *Tracker) Observe(peer platform.Peer, peerErr error, claimed Claim, arrived platform.Arrival) Resolved {
	claimedID, hasClaim := SanitizeSessionID(claimed.Session)
	herdrPane, _ := SanitizeHerdrPane(claimed.HerdrPane)
	unverified := func() Resolved { return UnverifiedSession(herdrPane) }
	if len(t.expected) == 0 {
		t.noUIDsOnce.Do(func() {
			fmt.Fprintln(t.log, "[session] no expected caller uid; every exec is unverified")
		})
		return unverified()
	}
	if peerErr != nil {
		t.notePeercredFailure()
		return unverified()
	}
	if !t.expected[uint64(peer.UID)] {
		return unverified()
	}
	if arrived == nil {
		var err error
		if arrived, err = t.arrive(); err != nil || arrived == nil {
			return unverified()
		}
	}
	if _, refused := arrived.(deniedArrival); refused {
		return unverified()
	}
	confirmed := ConfirmProcess(peer.PID, t.read)
	if confirmed == nil || !arrived.Covers(confirmed.StartTime) {
		return unverified()
	}
	root := SessionRoot(confirmed.PID, t.read, t.maxDepth)
	if root == nil || !arrived.Covers(root.Starttime) {
		return unverified()
	}
	still := t.read(root.Pid)
	if still == nil || still.PID != root.Pid || still.StartTime != root.Starttime {
		return unverified()
	}
	if AmbiguousArgv(still) {
		return unverified()
	}
	bootID, err := t.boot()
	if err != nil {
		return unverified()
	}
	bootID = jscompat.ToLower(bootID)
	if !bootIDRE.Test(bootID) {
		return unverified()
	}
	identity := &Identity{Pid: root.Pid, Starttime: root.Starttime, BootID: bootID}
	ownID, hasOwn := SessionIDFromArgv(still.Argv)
	claimDiffers := hasClaim && (!hasOwn || claimedID != ownID)
	contradicted := claimDiffers && hasOwn && sessionUUIDRE.Test(ownID)
	status := Verified
	if contradicted {
		status = Mismatch
		t.mismatches.Add(1)
	}
	id := DisplayID(ownID, identity.Pid)
	claims := ""
	if claimDiffers {
		claims, _ = ShortSessionID(claimedID)
	}
	return Resolved{
		Match: Match{Status: status, Identity: identity},
		Label: Label{ID: id, Status: status, HerdrPane: herdrPane, Claims: claims, Identity: identity},
		Audit: auditSession(status, id, claims, herdrPane),
	}
}
