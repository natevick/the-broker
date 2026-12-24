package grants

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"broker/internal/jscompat"
	"broker/internal/policy"
)

const sessionOtherBoot = "00000000-0000-4000-8000-000000000000"

type sessionEnv struct {
	t     *testing.T
	dir   string
	now   int64
	alive map[[2]int64]bool
}

func newSessionEnv(t *testing.T) *sessionEnv {
	return &sessionEnv{t: t, dir: t.TempDir(), now: 1_000_000, alive: map[[2]int64]bool{{8, 50}: true, {18, 90}: true}}
}

func (e *sessionEnv) store(name string, alive func(pid, start int64) bool) *Store {
	hooks := Hooks{
		FileAction:   func([]string) policy.Action { return policy.Ask },
		AwsAllowed:   func(string) bool { return true },
		SessionAlive: alive,
	}
	s := New(filepath.Join(e.dir, name), hooks)
	s.Clock = func() int64 { return e.now }
	s.BootID = func() string { return bootA }
	s.Log = &bytes.Buffer{}
	return s
}

func (e *sessionEnv) tracked(name string) *Store {
	return e.store(name, func(pid, start int64) bool { return e.alive[[2]int64{pid, start}] })
}

func pinOf(pid, start float64, status, short string) *Source {
	return &Source{Session: &RequestSession{Status: status, ShortID: short, Identity: &Identity{Pid: pid, Starttime: start, BootID: bp(bootA)}}}
}

func fromCmd(argv []string, s *Source) *Source {
	s.Action = strings.Join(argv, " ")
	s.Argv = argv
	return s
}

func reqOf(pid, start float64, status string) *SessionMatch {
	return &SessionMatch{Status: status, Identity: &Identity{Pid: pid, Starttime: start, BootID: bp(bootA)}}
}

func sessionPinOf(g *jscompat.Object) *jscompat.Object {
	v, _ := g.Get("session")
	o, _ := v.(*jscompat.Object)
	return o
}

func listed(s *Store, id string) *jscompat.Object {
	for _, g := range s.List() {
		if got, _ := g.Get("id"); got == id {
			return g
		}
	}
	return nil
}

func isAll(g *jscompat.Object) bool {
	v, _ := g.Get("session")
	return v == "*"
}

func flag(o *jscompat.Object, key string) any {
	if o == nil {
		return nil
	}
	v, _ := o.Get(key)
	return v
}

func gitStatus() []string { return []string{"git", "status"} }

func TestSessionGrantPinsAndMatches(t *testing.T) {
	e := newSessionEnv(t)
	s := e.tracked("grants.json")
	s.Load()
	created := s.Apply("create", obj(), fromCmd(gitStatus(), pinOf(8, 50, "verified", "abcd1234")), nil)
	pin := sessionPinOf(created.Grant)
	if !created.OK || pin == nil || flag(pin, "pid") != float64(8) || flag(pin, "starttime") != float64(50) || flag(pin, "bootId") != bootA || flag(pin, "label") != "abcd1234" || flag(pin, "mismatch") != nil {
		t.Fatalf("create-from-pending defaults to the requesting session: %+v", created)
	}
	id := idOf(t, created)
	if got := s.Find(gitStatus(), Context{}, false, reqOf(8, 50, "verified")); got == nil || flag(got, "id") != id {
		t.Fatal("that grant matches the same live identity")
	}
	if s.Find(gitStatus(), Context{}, false, reqOf(18, 90, "verified")) != nil || s.Find(gitStatus(), Context{}, false, &SessionMatch{Status: "unverified"}) != nil || s.Find(gitStatus(), Context{}, false, nil) != nil {
		t.Fatal("and no other identity")
	}

	explicit := s.Apply("create", obj("scope", "all"), fromCmd([]string{"git", "diff"}, pinOf(8, 50, "verified", "abcd1234")), nil)
	if !explicit.OK || !isAll(explicit.Grant) || s.Find([]string{"git", "diff"}, Context{}, false, &SessionMatch{Status: "unverified"}) == nil {
		t.Fatalf("an explicit all-sessions choice is stored as *: %+v", explicit)
	}
	star := s.Apply("create", obj("scope", "*"), fromCmd([]string{"git", "log"}, pinOf(8, 50, "verified", "")), nil)
	if !star.OK || !isAll(star.Grant) {
		t.Fatal("scope * is the same all-sessions grant")
	}
	unverified := s.Apply("create", obj(), fromCmd([]string{"git", "fetch"}, &Source{Session: &RequestSession{Status: "unverified", ShortID: "abcd1234"}}), nil)
	if unverified.OK || unverified.Error != "requesting session is unverified; choose all sessions explicitly" {
		t.Fatalf("an unverified request is not pinned unless all sessions is explicit: %+v", unverified)
	}
	unverifiedAll := s.Apply("create", obj("scope", "all"), fromCmd([]string{"git", "fetch"}, &Source{Session: &RequestSession{Status: "unverified"}}), nil)
	if !unverifiedAll.OK || !isAll(unverifiedAll.Grant) {
		t.Fatal("all sessions is allowed for an unverified request")
	}
	if direct := s.Apply("create", obj("match", "echo direct"), nil, nil); !direct.OK || !isAll(direct.Grant) {
		t.Fatal("a direct create with no session selected is all sessions")
	}
	if r := s.Apply("create", obj("match", "echo nope", "scope", "request"), nil, nil); r.OK || r.Error != "no session selected" {
		t.Fatalf("a direct create cannot ask for this session: %+v", r)
	}
	if r := s.Apply("create", obj("match", "echo pid", "scope", "all", "pid", float64(8), "starttime", float64(50)), nil, nil); r.OK || r.Error != "session scope cannot be set by the client" {
		t.Fatalf("a client pid is refused on the approval socket: %+v", r)
	}
	clientSession := obj("pid", float64(8), "starttime", float64(50))
	if r := s.Apply("create", obj("match", "echo sess", "session", clientSession), fromCmd([]string{"echo", "sess"}, pinOf(8, 50, "verified", "")), nil); r.OK || r.Error != "session scope cannot be set by the client" {
		t.Fatalf("a client session object is refused: %+v", r)
	}
}

func TestAMismatchedCallerIsPinnedToItsOwnIdentityAndDoesNotWidenMatching(t *testing.T) {
	e := newSessionEnv(t)
	s := e.tracked("grants.json")
	s.Load()
	own := s.Apply("create", obj(), fromCmd(gitStatus(), pinOf(8, 50, "verified", "abcd1234")), nil)
	made := s.Apply("create", obj(), fromCmd([]string{"git", "show"}, pinOf(18, 90, "mismatch", "abcd1234")), nil)
	pin := sessionPinOf(made.Grant)
	if !made.OK || pin == nil || flag(pin, "pid") != float64(18) || flag(pin, "mismatch") != true || flag(pin, "label") != "abcd1234" {
		t.Fatalf("a mismatched caller is pinned to its own identity, not the id it claimed: %+v", made)
	}
	got := func(argv []string, pid, start float64, status string) any {
		if g := s.Find(argv, Context{}, false, reqOf(pid, start, status)); g != nil {
			return flag(g, "id")
		}
		return nil
	}
	if got(gitStatus(), 18, 90, "mismatch") == flag(own.Grant, "id") || got([]string{"git", "show"}, 18, 90, "mismatch") != flag(made.Grant, "id") || got(gitStatus(), 8, 50, "mismatch") != flag(own.Grant, "id") {
		t.Fatal("mismatch does not widen matching, and the caller's own grant still matches")
	}
}

func TestSessionScopeCannotBeChangedAfterCreation(t *testing.T) {
	e := newSessionEnv(t)
	s := e.tracked("grants.json")
	s.Load()
	id := idOf(t, s.Apply("create", obj(), fromCmd(gitStatus(), pinOf(8, 50, "verified", "abcd1234")), nil))
	before := listed(s, id)
	edited := s.Apply("edit", obj("id", id, "match", "git status --short", "scope", "all"), nil, nil)
	after := listed(s, id)
	if edited.OK || edited.Error != "session scope cannot be changed" || flag(after, "match") != flag(before, "match") || isAll(after) || flag(sessionPinOf(after), "pid") != float64(8) {
		t.Fatalf("edit cannot change session scope and leaves the grant untouched: %+v", edited)
	}
	expires := flag(before, "expiresAt")
	extended := s.Apply("extend", obj("id", id, "duration", "1h", "session", obj("pid", float64(18), "starttime", float64(90))), nil, nil)
	if extended.OK || extended.Error != "session scope cannot be changed" || flag(listed(s, id), "expiresAt") != expires {
		t.Fatalf("extend cannot change session scope: %+v", extended)
	}
}

func TestADeadSessionGrantStaysListedAsEndedAndDoesNotMatchAndRevives(t *testing.T) {
	e := newSessionEnv(t)
	s := e.tracked("grants.json")
	s.Load()
	created := s.Apply("create", obj(), fromCmd(gitStatus(), pinOf(8, 50, "verified", "abcd1234")), nil)
	id := idOf(t, created)
	expires := flag(created.Grant, "expiresAt").(float64)

	delete(e.alive, [2]int64{8, 50})
	dead := listed(s, id)
	if dead == nil || isAll(dead) || flag(sessionPinOf(dead), "ended") != true || s.Find(gitStatus(), Context{}, false, reqOf(8, 50, "verified")) != nil {
		t.Fatalf("a dead session grant stays listed as session ended and does not match: %v", dead)
	}
	s.Prune()
	if listed(s, id) == nil {
		t.Fatal("prune does not delete a session grant just because the process is gone")
	}
	raw, _ := os.ReadFile(filepath.Join(e.dir, "grants.json"))
	if strings.Contains(string(raw), `"ended"`) || !strings.Contains(string(raw), `"bootId": "`+bootA+`"`) {
		t.Fatalf("ended is not written to grants.json: %s", raw)
	}

	e.alive[[2]int64{8, 50}] = true
	revived := listed(s, id)
	if flag(sessionPinOf(revived), "ended") != false || s.Find(gitStatus(), Context{}, false, reqOf(8, 50, "verified")) == nil {
		t.Fatal("the same pid and starttime matching again clears session ended")
	}

	e.now = int64(expires) + 1
	s.Prune()
	if listed(s, id) != nil {
		t.Fatal("expiry still removes a session grant")
	}
}

func writeGrants(t *testing.T, path string, grants ...string) {
	t.Helper()
	body := `{"grants":[` + strings.Join(grants, ",") + `]}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func fileGrant(id, match, session string) string {
	text := `{"id":"` + id + `","match":"` + match + `","creds":[],"expiresAt":null,"uses":0,"createdAt":1,"note":""`
	if session != "" {
		text += `,"session":` + session
	}
	return text + `}`
}

func TestAStoreWithNoLivenessHookStillCreatesAnAllSessionsGrantAndFailsClosedForAPin(t *testing.T) {
	e := newSessionEnv(t)
	noHook := e.store("nohook.json", nil)
	if seeded := noHook.Apply("create", obj("match", "echo global"), nil, nil); !seeded.OK || !isAll(seeded.Grant) {
		t.Fatal("a store with no liveness hook still creates an all-sessions grant")
	}
	path := filepath.Join(e.dir, "closed.json")
	writeGrants(t, path, fileGrant("c1", "echo closed", `{"pid":8,"starttime":50,"bootId":"`+bootA+`"}`))
	closed := e.store("closed.json", nil)
	closed.Load()
	if g := listed(closed, "c1"); g == nil || isAll(g) || flag(sessionPinOf(g), "ended") != true || closed.Find([]string{"echo", "closed"}, Context{}, false, reqOf(8, 50, "verified")) != nil {
		t.Fatal("a missing liveness hook fails closed for a session grant")
	}
}

func TestAReloadedFileDropsMalformedSessionsKeepsLegacyGrantsAndEndsUnpinnableOnes(t *testing.T) {
	e := newSessionEnv(t)
	path := filepath.Join(e.dir, "restart.json")
	writeGrants(t, path,
		fileGrant("pinned", "echo pin", `{"pid":8,"starttime":50,"bootId":"`+bootA+`","label":"abcd1234"}`),
		fileGrant("noboot", "echo noboot", `{"pid":8,"starttime":50,"label":"abcd1234"}`),
		fileGrant("legacy", "echo old", ""),
		fileGrant("badall", "echo bad", `"all"`),
		fileGrant("empty", "echo empty", `{}`),
		fileGrant("pid1", "echo pid1", `{"pid":1,"starttime":0}`),
		fileGrant("badboot", "echo badboot", `{"pid":8,"starttime":50,"bootId":"nope"}`),
		fileGrant("kept", "echo kept", `"*"`),
	)
	restarted := e.store("restart.json", func(int64, int64) bool { return true })
	restarted.Load()
	ids := []string{}
	for _, g := range restarted.List() {
		ids = append(ids, flag(g, "id").(string))
	}
	sort.Strings(ids)
	if strings.Join(ids, ",") != "kept,legacy,noboot,pinned" {
		t.Fatalf("a malformed session is dropped and a legacy grant stays global: %v", ids)
	}
	if restarted.Find([]string{"echo", "pin"}, Context{}, false, reqOf(8, 50, "verified")) == nil || restarted.Find([]string{"echo", "pin"}, Context{}, false, reqOf(8, 51, "verified")) != nil {
		t.Fatal("with the hook the reloaded pin matches its own identity only")
	}
	noBoot := listed(restarted, "noboot")
	if flag(sessionPinOf(noBoot), "ended") != true || restarted.Find([]string{"echo", "noboot"}, Context{}, false, reqOf(8, 50, "verified")) != nil {
		t.Fatalf("a pin with no boot id is ended and does not match: %v", noBoot)
	}

	dead := e.store("restart.json", func(int64, int64) bool { return false })
	dead.Load()
	if g := listed(dead, "pinned"); flag(sessionPinOf(g), "ended") != true || dead.Find([]string{"echo", "pin"}, Context{}, false, reqOf(8, 50, "verified")) != nil || dead.Find([]string{"echo", "old"}, Context{}, false, &SessionMatch{Status: "unverified"}) == nil {
		t.Fatal("after restart a dead process is session ended and does not match")
	}
}

func TestAPersistedEndedFlagIsIgnoredAndTheNextSaveDropsIt(t *testing.T) {
	e := newSessionEnv(t)
	path := filepath.Join(e.dir, "ended.json")
	writeGrants(t, path, fileGrant("lie", "echo lie", `{"pid":8,"starttime":50,"bootId":"`+bootA+`","ended":true,"label":"abcd1234"}`))
	trusted := e.store("ended.json", func(int64, int64) bool { return true })
	trusted.Load()
	lie := listed(trusted, "lie")
	if flag(sessionPinOf(lie), "ended") != false || trusted.Find([]string{"echo", "lie"}, Context{}, false, reqOf(8, 50, "verified")) == nil {
		t.Fatalf("a persisted ended flag is ignored when the process is alive: %v", lie)
	}
	trusted.Apply("edit", obj("id", "lie", "note", "kept"), nil, nil)
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), `"note": "kept"`) || strings.Contains(string(raw), `"ended"`) {
		t.Fatalf("the next save drops the ended flag: %s", raw)
	}
}

func TestAnIndefiniteGrantWhoseProcessIsGoneStaysListedAndDoesNotMatch(t *testing.T) {
	e := newSessionEnv(t)
	s := e.tracked("indef.json")
	s.Load()
	made := s.Apply("create", obj("match", "echo stay", "duration", "indefinite"), fromCmd([]string{"echo", "stay"}, pinOf(9, 1, "verified", "pid 9")), nil)
	id := idOf(t, made)
	got := listed(s, id)
	if got == nil || isAll(got) || flag(sessionPinOf(got), "ended") != true || s.Find([]string{"echo", "stay"}, Context{}, false, reqOf(9, 1, "verified")) != nil {
		t.Fatalf("an indefinite grant whose process is gone stays listed and does not match: %v", got)
	}
	s.Prune()
	if listed(s, id) == nil {
		t.Fatal("prune does not delete an ended indefinite grant")
	}
}

func TestADifferentBootIsEndedAndDoesNotMatchEvenWhenThePidIsAlive(t *testing.T) {
	e := newSessionEnv(t)
	path := filepath.Join(e.dir, "other-boot.json")
	writeGrants(t, path, fileGrant("oldboot", "echo oldboot", `{"pid":8,"starttime":50,"bootId":"`+sessionOtherBoot+`","label":"abcd1234"}`))
	s := e.store("other-boot.json", func(int64, int64) bool { return true })
	s.Load()
	old := listed(s, "oldboot")
	onOther := &SessionMatch{Status: "verified", Identity: &Identity{Pid: 8, Starttime: 50, BootID: bp(sessionOtherBoot)}}
	if flag(sessionPinOf(old), "ended") != true || s.Find([]string{"echo", "oldboot"}, Context{}, false, onOther) != nil || s.Find([]string{"echo", "oldboot"}, Context{}, false, reqOf(8, 50, "verified")) != nil || listed(s, "oldboot") == nil {
		t.Fatalf("a different boot is ended and does not match even when the pid is alive: %v", old)
	}
}

func TestExecSocketStillRefusesAGrantCreateWithAScopeButAllowsASessionLabel(t *testing.T) {
	create := obj("type", "grant.create", "scope", "all", "match", "id")
	if got, refused := ExecSocketRefusal(create); !refused || got != WriteRefused {
		t.Fatal("grant.create with a scope is still refused on exec.sock")
	}
	command := obj("command", "id", "session", "abcd1234", "herdrPane", "w1:p1", "scope", "all")
	if _, refused := ExecSocketRefusal(command); refused {
		t.Fatal("a command may carry a session label and a scope field")
	}
}
