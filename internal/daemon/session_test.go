package daemon

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"broker/internal/grants"
	"broker/internal/platform"
	"broker/internal/policy"
	"broker/internal/session"
)

const (
	fakeBoot  = "11111111-1111-4111-8111-111111111111"
	claimedID = "abcd1234-dead-beef"
	ownID     = "e284de28-22a2-48b7-9646-41894bf077e5"
)

func fakeTree(peerPid int) session.ProcReader {
	rows := map[int]*platform.Snapshot{
		peerPid: {PID: peerPid, Comm: "curl", Argv: []string{"curl"}, ArgvExact: true, PPID: 4000, StartTime: 20},
		4000:    {PID: 4000, Comm: "claude", Argv: []string{"claude", "--session-id", ownID}, ArgvExact: true, PPID: 1, StartTime: 10},
	}
	return func(pid int) *platform.Snapshot { return rows[pid] }
}

func trackerOver(peerPid int) *session.Tracker {
	return session.NewTracker(session.Options{
		ExpectedUIDs: []uint64{uint64(os.Getuid())},
		Read:         fakeTree(peerPid),
		BootID:       func() (string, error) { return fakeBoot, nil },
		Arrive:       func() (platform.Arrival, error) { return session.FixedTicks(1_000_000), nil },
		Log:          &bytes.Buffer{},
	})
}

func TestTheSessionIsResolvedFromThePeerReadAtAccept(t *testing.T) {
	s := newServer(t)
	s.sessions = trackerOver(os.Getpid())
	var got session.Resolved
	client := serveOverUnix(t, platform.Current(), func(w http.ResponseWriter, r *http.Request) {
		got = s.observeSession(r.Context(), session.Claim{Session: claimedID, HerdrPane: "w1:p1"}, nil)
		io.WriteString(w, "ok")
	})
	resp, err := client.Get("http://unix/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got.Match.Status != session.Mismatch || got.Match.Identity == nil || got.Match.Identity.Pid != 4000 || got.Label.ID != "e284de28" || got.Label.Claims != "abcd1234" || got.Label.HerdrPane != "w1:p1" {
		t.Fatalf("%+v", got)
	}
	_, body, _ := do(t, s, "GET", "/status", "")
	if !strings.HasSuffix(body, `"idMismatches":1}`) {
		t.Fatalf("status %s", body)
	}
}

func TestARequestWithNoCallerContextIsUnverifiedAndKeepsItsPane(t *testing.T) {
	s := newServer(t)
	got := s.observeSession(t.Context(), session.Claim{Session: claimedID, HerdrPane: "w1:p1"}, nil)
	if got.Match.Status != session.Unverified || got.Label.ID != "" || got.Label.HerdrPane != "w1:p1" {
		t.Fatalf("%+v", got)
	}
}

func TestAPinnedGrantIsLiveOnlyWhileItsProcessRuns(t *testing.T) {
	cfg, _ := storesConfig(t)
	os.MkdirAll(filepath.Dir(cfg.PolicyPath), 0o755)
	os.WriteFile(cfg.PolicyPath, []byte("default: ask\nrules: []\n"), 0o600)
	os.MkdirAll(filepath.Dir(cfg.GrantsPath), 0o700)
	stores := NewStores(cfg, policy.NewEngine(cfg.PolicyPath, &bytes.Buffer{}), NewServer(cfg).modes, &bytes.Buffer{})
	stores.Start(cfg)
	boot, err := platform.Current().BootID()
	if err != nil {
		t.Skip("no boot id on this system")
	}
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := false
	t.Cleanup(func() {
		if !reaped {
			child.Process.Kill()
			child.Wait()
		}
	})
	snap, err := platform.Current().Snapshot(child.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	identity := &grants.Identity{Pid: float64(snap.PID), Starttime: float64(snap.StartTime), BootID: &boot}
	made := stores.Grants.Apply("create", object("match", "echo pinned", "duration", "indefinite"), &grants.Source{Action: "echo pinned", Argv: []string{"echo", "pinned"}, Session: &grants.RequestSession{Status: "verified", Identity: identity}}, nil)
	if !made.OK {
		t.Fatalf("%+v", made)
	}
	request := &grants.SessionMatch{Status: "verified", Identity: identity}
	if stores.Grants.Find([]string{"echo", "pinned"}, grants.Context{}, false, request) == nil {
		t.Fatal("a pinned grant is live while its process runs")
	}
	child.Process.Kill()
	child.Wait()
	reaped = true
	if stores.Grants.Find([]string{"echo", "pinned"}, grants.Context{}, false, request) != nil {
		t.Fatal("a pinned grant is not live once its process has exited")
	}
}
