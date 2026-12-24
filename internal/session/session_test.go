package session

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"broker/internal/config"
	"broker/internal/grants"
	"broker/internal/jscompat"
	"broker/internal/platform"
	"broker/internal/policy"
)

func TestShortSessionID(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"", "", false},
		{"cse_", "", false},
		{"abc", "abc", true},
		{"cse_abcdefghijkl", "abcdefgh", true},
		{"0123abcd-4567", "0123abcd", true},
		{"cse_cse_abcdefghi", "cse_abcd", true},
	}
	for _, c := range cases {
		got, ok := ShortSessionID(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("ShortSessionID(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

const (
	testBoot  = "11111111-1111-4111-8111-111111111111"
	caller    = uint32(1000)
	uuidA     = "abcd1234-dead-beef"
	uuidOther = "e284de28-22a2-48b7-9646-41894bf077e5"
)

func snap(pid int, comm string, ppid int, start int64, argv ...string) *platform.Snapshot {
	if len(argv) == 0 {
		argv = []string{comm}
	}
	return &platform.Snapshot{PID: pid, Comm: comm, Argv: argv, ArgvExact: true, PPID: ppid, StartTime: start}
}

func tree(rows ...*platform.Snapshot) ProcReader {
	byPid := map[int]*platform.Snapshot{}
	for _, row := range rows {
		byPid[row.PID] = row
	}
	return func(pid int) *platform.Snapshot { return byPid[pid] }
}

func ticks(n float64) func() (platform.Arrival, error) {
	return func() (platform.Arrival, error) { return FixedTicks(n), nil }
}

func newTracker(read ProcReader, mutate ...func(*Options)) (*Tracker, *bytes.Buffer) {
	log := &bytes.Buffer{}
	opts := Options{
		ExpectedUIDs: []uint64{uint64(caller)},
		Read:         read,
		BootID:       func() (string, error) { return testBoot, nil },
		Arrive:       ticks(1_000_000),
		Log:          log,
	}
	for _, m := range mutate {
		m(&opts)
	}
	return NewTracker(opts), log
}

func peerOf(pid int) platform.Peer { return platform.Peer{PID: pid, UID: caller, GID: 1000} }

var (
	claude  = snap(8, "claude", 1, 50, "/home/agent/.local/bin/claude")
	version = snap(7, "2.1.296", 8, 60,
		"/home/agent/.local/share/claude/versions/2.1.296", "--print", "--session-id", "abcd1234-dead-beef",
		"--resume=https://api.anthropic.com/v1/code/sessions/abcd1234-dead-beef")
	shell = snap(6, "zsh", 7, 70)
	curl  = snap(5, "curl", 6, 80)
)

func TestTheVersionedBinaryIsASessionRoot(t *testing.T) {
	if !IsClaudeProcess(version.Comm, version.Argv0(), "") || !IsClaudeProcess(claude.Comm, claude.Argv0(), "") {
		t.Fatal("claude and its versioned child are roots")
	}
}

func TestIsClaudeProcessMatrix(t *testing.T) {
	cases := []struct {
		name             string
		comm, argv0, exe string
		want             bool
	}{
		{"a semver comm is a session root when argv0 was rewritten", "2.1.296", "node", "", true},
		{"an exe path under claude/versions/<semver> is a session root", "node", "node", "/home/agent/.local/share/claude/versions/2.1.296", true},
		{"a shell is not the CLI", "zsh", "zsh", "", false},
		{"a shell by path is not the CLI", "zsh", "/usr/bin/zsh", "", false},
		{"argv0 basename claude counts when comm was rewritten", "node", "/home/agent/.local/bin/claude", "", true},
		{"a path component named claude is not enough", "node", "/home/agent/.local/share/claude/local/node", "", false},
		{"a versions directory that is not a semver is not a session root", "node", "/home/agent/.local/share/claude/versions/latest", "", false},
		{"a partial version is not a semver comm", "2.1", "/tmp/2.1", "", false},
	}
	for _, c := range cases {
		if got := IsClaudeProcess(c.comm, c.argv0, c.exe); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}

func TestTheWalkStopsAtTheVersionedChildNotTheRemoteControlParent(t *testing.T) {
	chain := tree(claude, version, shell, curl)
	root := SessionRoot(5, chain, WalkMax)
	if root == nil || root.Pid != 7 || root.Starttime != 60 {
		t.Fatalf("root %+v", root)
	}
	if parent := SessionRoot(8, chain, WalkMax); parent == nil || parent.Pid != 8 {
		t.Fatal("the remote-control parent is its own session")
	}
}

func TestOneRemoteControlParentWithTwoVersionedChildrenIsTwoSessions(t *testing.T) {
	versions := "/home/agent/.local/share/claude/versions/2.1.296"
	remoteTree := tree(
		snap(100, "claude", 1, 10, "/home/agent/.local/bin/claude"),
		snap(101, "2.1.296", 100, 11, versions), snap(102, "2.1.296", 100, 12, versions),
		snap(201, "curl", 101, 21), snap(202, "curl", 102, 22),
	)
	a, b := SessionRoot(201, remoteTree, WalkMax), SessionRoot(202, remoteTree, WalkMax)
	if a == nil || a.Pid != 101 || a.Starttime != 11 || b == nil || b.Pid != 102 || b.Starttime != 12 {
		t.Fatalf("a %+v b %+v", a, b)
	}
	if p := SessionRoot(100, remoteTree, WalkMax); p == nil || p.Pid != 100 {
		t.Fatalf("parent %+v", p)
	}
}

func TestAProcessWithNoClaudeAncestorIsNotASession(t *testing.T) {
	if SessionRoot(5, tree(curl, snap(6, "zsh", 1, 70)), WalkMax) != nil {
		t.Fatal("no claude above it")
	}
}

func TestACycleDoesNotWalkForever(t *testing.T) {
	if SessionRoot(3, tree(snap(3, "curl", 4, 3), snap(4, "zsh", 3, 4)), WalkMax) != nil {
		t.Fatal("a cycle has no root")
	}
}

func TestPid1IsNotASession(t *testing.T) {
	if SessionRoot(1, tree(snap(1, "claude", 0, 1)), WalkMax) != nil {
		t.Fatal("pid 1 is never a session")
	}
}

func TestTheWalkDepthCapIs32(t *testing.T) {
	deep := []*platform.Snapshot{}
	for pid := 2; pid <= 34; pid++ {
		deep = append(deep, snap(pid, "sh", pid-1, int64(pid)))
	}
	deep[0] = snap(2, "claude", 1, 2)
	if got := SessionRoot(33, tree(deep...), WalkMax); got == nil || got.Pid != 2 {
		t.Fatalf("a claude at depth 32 is the session, got %+v", got)
	}
	if SessionRoot(34, tree(deep...), WalkMax) != nil {
		t.Fatal("a claude past the depth cap is not")
	}
}

func TestStatCommMayContainSpacesAndStarttimeIsField22(t *testing.T) {
	spaced := "12 (claude (agent)) S 9 " + strings.Repeat("0 ", 17) + "4242 0"
	parsed, ok := platform.ParseStat(spaced)
	if !ok || parsed.PID != 12 || parsed.Comm != "claude (agent)" || parsed.PPID != 9 || parsed.StartTime != 4242 {
		t.Fatalf("%+v %v", parsed, ok)
	}
	if _, ok := platform.ParseStat("12 (claude) S 1"); ok {
		t.Fatal("a truncated stat is not a process")
	}
}

func TestReadProcUsesStatAndCmdlineArgv0(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "42")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	stat := "42 (claude) S 7 " + strings.Repeat("1 ", 17) + "99 0\n"
	os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644)
	os.WriteFile(filepath.Join(dir, "cmdline"), []byte("/home/agent/.local/bin/claude\x00--resume\x00"), 0o644)
	got := platform.ReadProcFS(root, 42)
	if got == nil || got.PID != 42 || got.Comm != "claude" || got.PPID != 7 || got.StartTime != 99 || got.Argv0() != "/home/agent/.local/bin/claude" || got.Argv[1] != "--resume" {
		t.Fatalf("%+v", got)
	}
	if platform.ReadProcFS(root, 99) != nil || platform.ReadProcFS(root, 0) != nil {
		t.Fatal("a missing pid is nothing")
	}
}

func TestTheLiveSnapshotOfThisProcessParsesAndTheStarttimeIsStable(t *testing.T) {
	sys := platform.Current()
	first, err := sys.Snapshot(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	again, _ := sys.Snapshot(os.Getpid())
	if first.PID != os.Getpid() || first.Comm == "" || again == nil || first.StartTime != again.StartTime {
		t.Fatalf("%+v", first)
	}
}

func TestAPidWhoseStarttimeChangesBetweenReadsIsNotConfirmed(t *testing.T) {
	reads := 0
	flipping := func(pid int) *platform.Snapshot {
		reads++
		start := int64(10)
		if reads > 1 {
			start = 11
		}
		return snap(pid, "curl", 1, start)
	}
	if ConfirmProcess(4, flipping) != nil {
		t.Fatal("two reads must agree")
	}
	if got := ConfirmProcess(4, func(pid int) *platform.Snapshot { return snap(4, "curl", 1, 10) }); got == nil || got.StartTime != 10 {
		t.Fatal("a stable starttime is the same process")
	}
}

func TestProcessAliveRequiresTheSameStarttime(t *testing.T) {
	read := func(int) *platform.Snapshot { return snap(4, "curl", 1, 10) }
	if !ProcessAlive(4, 10, read) || ProcessAlive(4, 11, read) || ProcessAlive(4, 10, func(int) *platform.Snapshot { return nil }) {
		t.Fatal("pid and starttime must both agree")
	}
	if ProcessAlive(1, 10, read) || ProcessAlive(4, -1, read) {
		t.Fatal("pid 1 and a negative starttime are never alive")
	}
}

func observe(t *Tracker, pid int, claim Claim) Resolved {
	return t.Observe(peerOf(pid), nil, claim, nil)
}

func claimOf(id string) Claim { return Claim{Session: id} }

func TestAClaimThatMatchesTheRootCmdlineIsThatSession(t *testing.T) {
	live := map[int]*platform.Snapshot{5: curl, 6: shell, 7: version, 8: claude}
	sessions, _ := newTracker(func(pid int) *platform.Snapshot { return live[pid] })
	first := observe(sessions, 5, Claim{Session: uuidA, HerdrPane: "w1:p1"})
	id := first.Match.Identity
	if first.Match.Status != Verified || id == nil || id.Pid != 7 || id.Starttime != 60 || id.BootID != testBoot ||
		first.Label.ID != "abcd1234" || first.Label.Claims != "" || first.Label.HerdrPane != "w1:p1" || first.Label.Identity.Pid != 7 || sessions.IDMismatches() != 0 {
		t.Fatalf("%+v", first)
	}
	again := observe(sessions, 5, claimOf(uuidA))
	if again.Match.Status != Verified || again.Label.ID != "abcd1234" || sessions.IDMismatches() != 0 {
		t.Fatalf("%+v", again)
	}

	live[18] = snap(18, "claude", 1, 90, "claude", "--resume", uuidOther)
	live[15] = snap(15, "curl", 18, 91)
	mismatch := observe(sessions, 15, Claim{Session: uuidA, HerdrPane: "w9:p2"})
	if mismatch.Match.Status != Mismatch || mismatch.Match.Identity.Pid != 18 || mismatch.Label.ID != "e284de28" || mismatch.Label.Claims != "abcd1234" || sessions.IDMismatches() != 1 {
		t.Fatalf("a process that claims another id is labeled as itself: %+v", mismatch)
	}
	counted := observe(sessions, 15, claimOf(uuidA))
	if counted.Match.Status != Mismatch || counted.Label.ID != "e284de28" || counted.Label.Claims != "abcd1234" || sessions.IDMismatches() != 2 {
		t.Fatalf("each mismatched claim is counted: %+v", counted)
	}
	owner := observe(sessions, 5, claimOf(uuidA))
	if owner.Match.Status != Verified || owner.Label.ID != "abcd1234" || owner.Label.Claims != "" || owner.Match.Identity.Pid != 7 || sessions.IDMismatches() != 2 {
		t.Fatalf("the owner stays verified after the other process claimed its id: %+v", owner)
	}

	delete(live, 7)
	rebound := observe(sessions, 15, claimOf(uuidA))
	if rebound.Match.Status != Mismatch || rebound.Label.ID != "e284de28" || rebound.Label.Claims != "abcd1234" || rebound.Match.Identity.Pid != 18 || sessions.IDMismatches() != 3 {
		t.Fatalf("a dead session does not hand its label to the next claimer: %+v", rebound)
	}

	junk := observe(sessions, 15, Claim{Session: "not a session\nid", HerdrPane: "-rf"})
	if junk.Label.ID != "e284de28" || junk.Label.Claims != "" || junk.Label.HerdrPane != "" || junk.Match.Status != Verified || junk.Match.Identity.Pid != 18 {
		t.Fatalf("a claimed id or pane that is not a label is dropped: %+v", junk)
	}
}

func TestNoSessionRootIsUnverifiedAndTheClaimIsNotTheLabel(t *testing.T) {
	sessions, _ := newTracker(tree(snap(5, "curl", 1, 5)))
	got := observe(sessions, 5, claimOf(uuidA))
	if got.Match.Status != Unverified || got.Match.Identity != nil || got.Label.ID != "" || got.Label.Claims != "" || sessions.IDMismatches() != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestABareClaudeRootWithAClaimIsVerifiedNotAMismatch(t *testing.T) {
	sessions, _ := newTracker(tree(snap(5, "curl", 40, 80), snap(40, "claude", 1, 30, "claude")))
	got := observe(sessions, 5, claimOf("8025e2f9-4ac9-49fe-a795-0ace7db14144"))
	if got.Match.Status != Verified || got.Label.ID != "pid 40" || got.Label.Claims != "8025e2f9" || sessions.IDMismatches() != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestANamedResumeWithAClaimIsVerifiedNotAMismatch(t *testing.T) {
	sessions, _ := newTracker(tree(snap(5, "curl", 41, 80), snap(41, "claude", 1, 30, "claude", "--resume", "classic-modernization")))
	got := observe(sessions, 5, claimOf("11111111-2222-4333-8444-555555555555"))
	if got.Match.Status != Verified || got.Label.Claims != "11111111" || sessions.IDMismatches() != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestAUidThatIsNotAnExpectedCallerIsUnverified(t *testing.T) {
	live := tree(curl, shell, version, claude)
	sessions, _ := newTracker(live)
	got := sessions.Observe(platform.Peer{PID: 5, UID: 9}, nil, claimOf("abcd1234-other"), nil)
	if got.Match.Status != Unverified || sessions.IDMismatches() != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestAPeercredFailureIsUnverifiedAndLoggedOnceThenEveryHundredth(t *testing.T) {
	sessions, log := newTracker(tree(curl, shell, version, claude))
	for i := 0; i < 101; i++ {
		if got := sessions.Observe(platform.Peer{}, platform.ErrNoPeer, claimOf(uuidA), nil); got.Match.Status != Unverified {
			t.Fatal("a peercred failure is unverified")
		}
	}
	want := "[session] peercred read (1)\n[session] peercred read (100)\n"
	if log.String() != want {
		t.Fatalf("log %q", log.String())
	}
}

func TestNoExpectedUidIsUnverifiedAndLoggedOnce(t *testing.T) {
	sessions, log := newTracker(tree(curl, shell, version, claude), func(o *Options) { o.ExpectedUIDs = nil })
	for i := 0; i < 3; i++ {
		if observe(sessions, 5, claimOf(uuidA)).Match.Status != Unverified {
			t.Fatal("no expected uid, no verified caller")
		}
	}
	if log.String() != "[session] no expected caller uid; every exec is unverified\n" {
		t.Fatalf("log %q", log.String())
	}
}

func TestAClaimIsDroppedFromAnUnverifiedLabelButThePaneKept(t *testing.T) {
	got := UnverifiedSession("w9:p9")
	if got.Label.Status != Unverified || got.Label.ID != "" || got.Label.HerdrPane != "w9:p9" || got.Audit.HerdrPane == nil || *got.Audit.HerdrPane != "w9:p9" || got.Match.Identity != nil {
		t.Fatalf("%+v", got)
	}
}

func TestARexBlockSessionAndWindowIdIsAUsablePaneLabel(t *testing.T) {
	block := "block:0123abcd-4567-89ab-cdef-0123456789ab"
	for _, label := range []string{block, strings.Replace(block, "block", "session", 1), strings.Replace(block, "block", "window", 1)} {
		if got, ok := SanitizeHerdrPane(label); !ok || got != label {
			t.Errorf("%q is a pane label", label)
		}
	}
	if _, ok := SanitizeHerdrPane("-" + block); ok {
		t.Error("a leading dash is not a pane label")
	}
	if _, ok := SanitizeHerdrPane(strings.Repeat("b", 65)); ok {
		t.Error("a 65th character is not a pane label")
	}
}

func TestSessionFlagWinsOverAResumeURLAndAResumeURLAloneIsNotAnID(t *testing.T) {
	const cse = "cse_01P665miuGHfSMxhJiTvwQDg"
	url := "--resume=https://api.anthropic.com/v1/code/sessions/" + cse
	if got, ok := SessionIDFromArgv([]string{"bin", url, "--session-id", cse}); !ok || got != cse {
		t.Errorf("--session-id wins: %q", got)
	}
	if _, ok := SessionIDFromArgv([]string{"bin", url}); ok {
		t.Error("a resume URL alone is not an id")
	}
	if got, ok := SessionIDFromArgv([]string{"claude", "--resume", "53e0c4dc-f72c-4b77-8237-248c91096c1f"}); !ok || got != "53e0c4dc-f72c-4b77-8237-248c91096c1f" {
		t.Errorf("a resume id is an id: %q", got)
	}
	if DisplayID("", 18) != "pid 18" || DisplayID(cse, 18) != "01P665mi" {
		t.Error("display id")
	}
}

func TestAnInvalidValueFallsThroughToTheNextOccurrence(t *testing.T) {
	got, ok := SessionIDFromArgv([]string{"c", "--session-id", "bad value!", "--session-id=good-1"})
	if !ok || got != "good-1" {
		t.Fatalf("%q %v", got, ok)
	}
}

func TestShortIDIsTheFirst8CharactersAfterACsePrefix(t *testing.T) {
	cases := map[string]string{"abcd1234-dead-beef": "abcd1234", "cse_01P665miuGHfSMxhJiTvwQDg": "01P665mi", "cse_01F5q762gjvN39ivVEoUDNVW": "01F5q762"}
	for in, want := range cases {
		if got, ok := ShortSessionID(in); !ok || got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	if _, ok := ShortSessionID("cse_"); ok {
		t.Error("an id that is only the prefix has no label")
	}
}

func bootTracker(boot func() (string, error)) *Tracker {
	lone := snap(4, "claude", 1, 40, "claude", "--resume", uuidA)
	sessions, _ := newTracker(tree(lone), func(o *Options) { o.BootID = boot })
	return sessions
}

func TestABootIDThatIsMissingMalformedOrUnreadableIsUnverified(t *testing.T) {
	cases := map[string]func() (string, error){
		"missing":    func() (string, error) { return "", nil },
		"malformed":  func() (string, error) { return "not-a-boot", nil },
		"unreadable": func() (string, error) { return "", platform.ErrBadBootID },
	}
	for name, boot := range cases {
		sessions := bootTracker(boot)
		got := observe(sessions, 4, claimOf(uuidA))
		if got.Match.Status != Unverified || got.Match.Identity != nil || got.Label.ID != "" || sessions.IDMismatches() != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestObserveStoresTheBootIDLowercase(t *testing.T) {
	got := observe(bootTracker(func() (string, error) { return strings.ToUpper(testBoot), nil }), 4, Claim{})
	if got.Match.Status != Verified || got.Match.Identity.BootID != testBoot || got.Label.Identity.BootID != testBoot {
		t.Fatalf("%+v", got.Match)
	}
}

func TestTheDefaultBootIDIsThisBoot(t *testing.T) {
	boot, err := platform.Current().BootID()
	if err != nil {
		t.Skip("no boot id on this system")
	}
	lone := snap(4, "claude", 1, 40, "claude", "--resume", uuidA)
	sessions, _ := newTracker(tree(lone), func(o *Options) { o.BootID = nil })
	got := observe(sessions, 4, Claim{})
	if got.Match.Status != Verified || got.Match.Identity.BootID != boot {
		t.Fatalf("%+v", got.Match)
	}
}

func TestUptimeTicksAreCentisecondsFloored(t *testing.T) {
	cases := map[string]int64{"2865125.81 100.00\n": 286512581, "10": 1000, "0.5 1\n": 50, "1.999": 199}
	for in, want := range cases {
		if got, ok := platform.ParseUptimeTicks(in); !ok || got != want {
			t.Errorf("%q: %d", in, got)
		}
	}
	for _, in := range []string{"nope", ""} {
		if _, ok := platform.ParseUptimeTicks(in); ok {
			t.Errorf("%q is not a tick count", in)
		}
	}
}

func TestTheLiveArrivalCoversAProcessThatIsAlreadyRunning(t *testing.T) {
	sys := platform.Current()
	arrival, err := sys.Arrive()
	if err != nil {
		t.Fatal(err)
	}
	self, err := sys.Snapshot(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if !arrival.Covers(self.StartTime) {
		t.Fatal("this process started before now")
	}
}

func ageTracker(rows []*platform.Snapshot, mutate ...func(*Options)) *Tracker {
	sessions, _ := newTracker(tree(rows...), mutate...)
	return sessions
}

func observeAt(t *Tracker, pid int, arrived float64) Resolved {
	return t.Observe(peerOf(pid), nil, claimOf(uuidA), FixedTicks(arrived))
}

func TestAPeerThatStartsAfterTheRequestIsUnverified(t *testing.T) {
	root := snap(30, "claude", 1, 400, "claude", "--resume", uuidA)
	sessions := ageTracker([]*platform.Snapshot{root, snap(31, "curl", 30, 500)})
	if observeAt(sessions, 31, 450).Match.Status != Unverified || sessions.IDMismatches() != 0 {
		t.Fatal("a peer that starts after the request is not that request")
	}
}

func TestARootThatStartsAfterTheRequestIsUnverified(t *testing.T) {
	sessions := ageTracker([]*platform.Snapshot{snap(30, "claude", 1, 200, "claude", "--resume", uuidA), snap(31, "curl", 30, 100)})
	if observeAt(sessions, 31, 150).Match.Status != Unverified {
		t.Fatal("a reused root pid is not the session")
	}
}

func TestAStarttimeEqualToTheArrivalTicksIsVerifiedAndOneTickLaterIsNot(t *testing.T) {
	born := snap(32, "claude", 1, 200, "claude", "--resume", uuidA)
	sessions := ageTracker([]*platform.Snapshot{born})
	if got := observeAt(sessions, 32, 200); got.Match.Status != Verified || got.Match.Identity.Pid != 32 {
		t.Fatalf("%+v", got.Match)
	}
	if observeAt(sessions, 32, 199).Match.Status != Unverified {
		t.Fatal("one tick later is unverified")
	}
}

func TestAnUnreadableUptimeIsUnverified(t *testing.T) {
	born := snap(32, "claude", 1, 200, "claude", "--resume", uuidA)
	sessions := ageTracker([]*platform.Snapshot{born}, func(o *Options) {
		o.Arrive = func() (platform.Arrival, error) { return nil, platform.ErrNoClock }
	})
	if observe(sessions, 32, claimOf(uuidA)).Match.Status != Unverified {
		t.Fatal("no clock, no verification")
	}
}

func TestANonIntegerOrNegativeArrivalCountIsNotAnArrival(t *testing.T) {
	for _, n := range []float64{200.5, -1, math.NaN(), math.Inf(1), 1 << 60} {
		if FixedTicks(n).Covers(0) {
			t.Errorf("%v is not a tick count, so it covers nothing", n)
		}
	}
	if !FixedTicks(0).Covers(0) || FixedTicks(0).Covers(1) {
		t.Error("zero is a tick count")
	}
	born := snap(32, "claude", 1, 200, "claude", "--resume", uuidA)
	sessions := ageTracker([]*platform.Snapshot{born})
	for _, n := range []float64{200.5, -1, math.NaN()} {
		if observeAt(sessions, 32, n).Match.Status != Unverified {
			t.Errorf("an arrival count of %v is unverified", n)
		}
	}
}

func TestTheArrivalSnapshotWinsOverALaterUptimeRead(t *testing.T) {
	born := snap(32, "claude", 1, 200, "claude", "--resume", uuidA)
	sessions := ageTracker([]*platform.Snapshot{born}, func(o *Options) { o.Arrive = ticks(1_000_000) })
	if observeAt(sessions, 32, 150).Match.Status != Unverified {
		t.Fatal("a later uptime read must not admit a new process")
	}
}

func TestTheDefaultCallerUidIsTheAgentUserAndTheListReplacesIt(t *testing.T) {
	passwd := "root:x:0:0::/root:/bin/bash\nagent:x:1000:1000::/home/agent:/bin/bash\n"
	if uid, ok := platform.ParsePasswdUID(passwd, "agent"); !ok || uid != 1000 {
		t.Fatalf("%d %v", uid, ok)
	}
	list := "1000,1002"
	got := (&config.Config{CallerUIDs: &list}).ExpectedUIDs(nil)
	if len(got) != 2 || got[0] != 1000 || got[1] != 1002 {
		t.Fatalf("%v", got)
	}
	for _, bad := range []string{"1000,nope", ""} {
		bad := bad
		if len((&config.Config{CallerUIDs: &bad}).ExpectedUIDs(nil)) != 0 {
			t.Errorf("%q matches nobody", bad)
		}
	}
}

const macOSRoot = "/Users/agent/.local/bin/claude"

func inexact(pid int, argv ...string) *platform.Snapshot {
	s := snap(pid, "claude", 1, 50, argv...)
	s.ArgvExact = false
	return s
}

func resolveRoot(root *platform.Snapshot) Resolved {
	child := snap(99, "curl", root.PID, 60)
	sessions, _ := newTracker(tree(root, child))
	return sessions.Observe(peerOf(99), nil, Claim{}, nil)
}

func TestMacOSArgvCountsSessionFlagsAndResumeFlagsSeparately(t *testing.T) {
	cases := []struct {
		name string
		argv []string
		want string
	}{
		{"two --session-id", []string{macOSRoot, "--session-id", "VICTIM", "--session-id", "real-1"}, ""},
		{"two --session-id= forms", []string{macOSRoot, "--session-id=aaaa1111", "--session-id=bbbb2222"}, ""},
		{"a spaced flag then the real one", []string{macOSRoot, "note", "--session-id", "VICTIM", "--session-id", "real-1"}, ""},
		{"--session-id then --session-id=", []string{macOSRoot, "--session-id", "aaaa1111", "--session-id=bbbb2222"}, ""},
		{"two --resume", []string{macOSRoot, "--resume", "aaaa1111", "--resume", "bbbb2222"}, ""},
		{"two --resume= forms", []string{macOSRoot, "--resume=aaaa1111", "--resume=bbbb2222"}, ""},
		{"--resume then --resume=", []string{macOSRoot, "--resume", "aaaa1111", "--resume=bbbb2222"}, ""},
		{"one --session-id and one --resume are allowed and --session-id wins", []string{macOSRoot, "--resume", "aaaa1111", "--fork-session", "--session-id", "bbbb2222"}, "bbbb2222"},
		{"the = forms of both are allowed", []string{macOSRoot, "--resume=aaaa1111", "--session-id=bbbb2222"}, "bbbb2222"},
		{"one --session-id", []string{macOSRoot, "--session-id", "bbbb2222"}, "bbbb2222"},
		{"one --session-id=", []string{macOSRoot, "--session-id=bbbb2222"}, "bbbb2222"},
		{"one --resume", []string{macOSRoot, "--resume", "aaaa1111"}, "aaaa1111"},
		{"no flag", []string{macOSRoot, "--print"}, "pid"},
	}
	for _, c := range cases {
		got := resolveRoot(inexact(50, c.argv...))
		switch c.want {
		case "":
			if got.Match.Status != Unverified || got.Match.Identity != nil || !reflect.DeepEqual(got, UnverifiedSession("")) {
				t.Errorf("%s: want exactly the unverified session, got %+v", c.name, got)
			}
		case "pid":
			if got.Match.Status != Verified || got.Label.ID != "pid 50" {
				t.Errorf("%s: %+v", c.name, got)
			}
		default:
			if got.Match.Status != Verified || got.Label.ID != c.want {
				t.Errorf("%s: %+v", c.name, got)
			}
		}
	}
}

func TestTheSameAmbiguousArgvWithExactArgvIsParsedAsTypeScriptDoes(t *testing.T) {
	cases := []struct {
		argv []string
		want string
	}{
		{[]string{macOSRoot, "--session-id", "VICTIM", "--session-id", "real-1"}, "VICTIM"},
		{[]string{macOSRoot, "note --session-id VICTIM", "--session-id", "real-1"}, "real-1"},
		{[]string{macOSRoot, "--resume", "aaaa1111", "--resume", "bbbb2222"}, "aaaa1111"},
		{[]string{macOSRoot, "--session-id=aaaa1111", "--session-id=bbbb2222"}, "aaaa1111"},
	}
	for _, c := range cases {
		root := snap(50, "claude", 1, 50, c.argv...)
		got := resolveRoot(root)
		if got.Match.Status != Verified || got.Label.ID != DisplayID(c.want, 50) {
			t.Errorf("%v: %+v", c.argv, got.Label)
		}
	}
}

func TestMacOSVersionedChildWithOneSessionFlagAndOneResumeURLStaysVerified(t *testing.T) {
	versioned := *version
	versioned.ArgvExact = false
	child := snap(99, "curl", 7, 90)
	sessions, _ := newTracker(tree(&versioned, child))
	got := sessions.Observe(peerOf(99), nil, claimOf(uuidA), nil)
	if got.Match.Status != Verified || got.Label.ID != "abcd1234" || sessions.IDMismatches() != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestMacOSArgv0TokensAreNeverLooserThanAnArgv0TheCallerCouldPassOnLinux(t *testing.T) {
	cases := []struct {
		name string
		argv []string
		root bool
	}{
		{"a path with a space is cut at the space and no longer matches", []string{"/Applications/Claude", "Code.app/Contents/MacOS/claude"}, false},
		{"a trailing argument glued to argv0 by a space is dropped from it", []string{"/tmp/claude", "--print"}, true},
		{"an unrelated first token is not a root", []string{"evil", "claude"}, false},
	}
	for _, c := range cases {
		s := &platform.Snapshot{PID: 5, Comm: "node", Argv: c.argv, StartTime: 1}
		if got := IsClaudeProcess(s.Comm, s.Argv0(), s.Exe); got != c.root {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

func TestAmbiguousArgvIsNeverTrueForExactArgv(t *testing.T) {
	exact := snap(1, "claude", 1, 1, "claude", "--session-id", "a", "--session-id", "b", "--resume", "c", "--resume", "d")
	if AmbiguousArgv(exact) {
		t.Fatal("exact argv keeps the TypeScript parse")
	}
	exact.ArgvExact = false
	if !AmbiguousArgv(exact) {
		t.Fatal("inexact argv with two flags of a kind is ambiguous")
	}
}

func TestWireLabelDropsPidAndStarttimeAndKeepsTheOrder(t *testing.T) {
	if WireLabel(nil) != nil {
		t.Fatal("no label, no wire label")
	}
	label := Label{ID: "abcd1234", Status: Verified, HerdrPane: "w1:p1", Claims: "e284de28", Identity: &Identity{Pid: 8, Starttime: 50, BootID: testBoot}}
	text, _ := jscompat.Marshal(WireLabel(&label))
	if text != `{"status":"verified","id":"abcd1234","herdrPane":"w1:p1","claims":"e284de28"}` {
		t.Fatalf("%s", text)
	}
	text, _ = jscompat.Marshal(WireLabel(&Label{Status: Unverified}))
	if text != `{"status":"unverified"}` {
		t.Fatalf("%s", text)
	}
}

func TestAGrantFromOneVersionedChildDoesNotMatchTheOther(t *testing.T) {
	versions := "/home/agent/.local/share/claude/versions/2.1.296"
	remoteTree := tree(
		snap(100, "claude", 1, 10, "/home/agent/.local/bin/claude"),
		snap(101, "2.1.296", 100, 11, versions), snap(102, "2.1.296", 100, 12, versions),
		snap(201, "curl", 101, 21), snap(202, "curl", 102, 22),
	)
	sessions, _ := newTracker(remoteTree)
	a, b := observe(sessions, 201, Claim{}), observe(sessions, 202, Claim{})
	alive := func(pid, start int64) bool { return (pid == 101 && start == 11) || (pid == 102 && start == 12) }
	store := grants.New(filepath.Join(t.TempDir(), "grants.json"), grants.Hooks{
		FileAction:   func([]string) policy.Action { return policy.Ask },
		AwsAllowed:   func(string) bool { return true },
		SessionAlive: alive,
	})
	store.BootID = func() string { return testBoot }
	store.Log = &bytes.Buffer{}
	identityOf := func(r Resolved) *grants.Identity {
		boot := r.Match.Identity.BootID
		return &grants.Identity{Pid: float64(r.Match.Identity.Pid), Starttime: float64(r.Match.Identity.Starttime), BootID: &boot}
	}
	made := store.Apply("create", jscompat.NewObject(), &grants.Source{
		Action: "git status", Argv: []string{"git", "status"},
		Session: &grants.RequestSession{Status: "verified", ShortID: "01P665mi", Identity: identityOf(a)},
	}, nil)
	if !made.OK {
		t.Fatalf("%+v", made)
	}
	pin, _ := made.Grant.Get("session")
	pinned, _ := pin.(*jscompat.Object)
	if pid, _ := pinned.Get("pid"); pid != float64(101) {
		t.Fatalf("pinned to %v", pid)
	}
	find := func(r Resolved) *jscompat.Object {
		return store.Find([]string{"git", "status"}, grants.Context{}, false, &grants.SessionMatch{Status: string(r.Match.Status), Identity: identityOf(r)})
	}
	if find(a) == nil {
		t.Fatal("the owning child matches its own grant")
	}
	if find(b) != nil {
		t.Fatal("a grant from one versioned child does not match the other")
	}
}

func TestAnInvalidArrivalCountIsRefusedBeforeAnyProcessRead(t *testing.T) {
	reads := 0
	sessions, _ := newTracker(func(pid int) *platform.Snapshot {
		reads++
		return snap(pid, "claude", 1, 10, "claude", "--resume", uuidA)
	})
	if observeAt(sessions, 32, 200.5).Match.Status != Unverified || reads != 0 {
		t.Fatalf("reads %d", reads)
	}
}
