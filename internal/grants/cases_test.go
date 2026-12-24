package grants

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"broker/internal/jscompat"
	"broker/internal/policy"
)

const (
	gcMinute       = int64(60_000)
	gcStar         = "*"
	gcPendingError = "pending argv is not a pattern (a token contains `*`, `\"`, whitespace, or is empty). Type the pattern explicitly."
)

type gcEnv struct {
	t      *testing.T
	dir    string
	file   string
	now    int64
	events []string
}

func newGcEnv(t *testing.T) *gcEnv {
	dir := t.TempDir()
	return &gcEnv{t: t, dir: dir, file: filepath.Join(dir, "grants.json"), now: time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC).UnixMilli()}
}

func (h *gcEnv) unloaded(path string) *Store {
	s := New(path, Hooks{
		FileAction: func([]string) policy.Action { return policy.Ask },
		AwsAllowed: func(name string) bool { return name != "unlisted" },
		AwsIdentity: func(name string) (string, string, bool) {
			if name == "rw" {
				return "111111111111", "ReadWrite", true
			}
			return "", "", false
		},
		OnEvent: func(op string, g *jscompat.Object, _ *int64) {
			h.events = append(h.events, op+":"+str(g, "id"))
		},
	})
	s.Clock = func() int64 { return h.now }
	s.Log = &bytes.Buffer{}
	return s
}

func (h *gcEnv) open(path string) *Store {
	s := h.unloaded(path)
	s.Load()
	return s
}

func (h *gcEnv) store() *Store { return h.open(h.file) }

func (h *gcEnv) write(name, body string, mode os.FileMode) string {
	h.t.Helper()
	path := filepath.Join(h.dir, name)
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		h.t.Fatal(err)
	}
	h.chmod(path, mode)
	return path
}

func (h *gcEnv) chmod(path string, mode os.FileMode) {
	h.t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		h.t.Fatal(err)
	}
}

func (h *gcEnv) folder(name string) (string, string) {
	h.t.Helper()
	dir := filepath.Join(h.dir, name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	return dir, filepath.Join(dir, "grants.json")
}

func (h *gcEnv) made(r Reply) *jscompat.Object {
	h.t.Helper()
	if !r.OK || r.Grant == nil {
		h.t.Fatalf("create failed: %+v", r)
	}
	return r.Grant
}

func (h *gcEnv) disk(path string) (grants, revoked []string) {
	h.t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		h.t.Fatal(err)
	}
	parsed, err := jscompat.Parse(string(raw))
	if err != nil {
		h.t.Fatal(err)
	}
	doc := parsed.(*jscompat.Object)
	list, _ := doc.Get("grants")
	for _, g := range list.([]any) {
		grants = append(grants, str(g.(*jscompat.Object), "id"))
	}
	if gone, ok := doc.Get("revoked"); ok {
		for _, id := range gone.([]any) {
			revoked = append(revoked, id.(string))
		}
	}
	return grants, revoked
}

func gcListed(s *Store) []string {
	out := []string{}
	for _, g := range s.List() {
		out = append(out, str(g, "id"))
	}
	return out
}

func gcByID(s *Store, id string) *jscompat.Object {
	for _, g := range s.List() {
		if str(g, "id") == id {
			return g
		}
	}
	return jscompat.NewObject()
}

func gcHas(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func gcValue(o *jscompat.Object, key string) any {
	v, _ := o.Get(key)
	return v
}

func gcFind(s *Store, command string, ctx Context, autonomous ...bool) bool {
	return s.Find(strings.Fields(command), ctx, len(autonomous) > 0 && autonomous[0], nil) != nil
}

func gcContext(profile, awsProfile string, creds ...string) Context {
	ctx := Context{Creds: creds}
	if profile != "" {
		ctx.Profile = bp(profile)
	}
	if awsProfile != "" {
		ctx.AwsProfile, ctx.AwsAccountID, ctx.AwsRoleName = bp(awsProfile), bp("111111111111"), bp("ReadWrite")
	}
	return ctx
}

func gcGood(kv ...any) *jscompat.Object {
	o := obj("match", "echo granted *", "profile", "personal", "awsProfile", "rw", "awsAccountId", "111111111111", "awsRoleName", "ReadWrite", "creds", []any{"Y", "X"})
	for i := 0; i < len(kv); i += 2 {
		o.Set(kv[i].(string), kv[i+1])
	}
	return o
}

func gcStored(id, match string, kv ...any) string {
	o := obj("id", id, "match", match, "creds", []any{}, "expiresAt", nil, "uses", 0.0, "createdAt", 1.0, "note", "")
	for i := 0; i < len(kv); i += 2 {
		o.Set(kv[i].(string), kv[i+1])
	}
	text, _ := jscompat.Marshal(o)
	return text
}

func gcDoc(grants ...string) string { return `{"grants":[` + strings.Join(grants, ",") + `]}` }

func gcTombstoned(revoked []string, grants ...string) string {
	return `{"grants":[` + strings.Join(grants, ",") + `],"revoked":["` + strings.Join(revoked, `","`) + `"]}`
}

func TestCaseGrantDurations(t *testing.T) {
	h := newGcEnv(t)
	s := h.store()
	grant := h.made(s.Apply("create", gcGood(), nil, nil))
	quarter := float64(h.now + 15*gcMinute)
	if gcValue(grant, "expiresAt") != quarter {
		t.Errorf("D1: create without a duration field defaults to 15 minutes: %v", gcValue(grant, "expiresAt"))
	}
	if gcValue(grant, "awsProfile") != "rw" || gcValue(grant, "expiresAt") != quarter {
		t.Errorf("D2: the default is 15 minutes for an AWS profile too: %v %v", gcValue(grant, "awsProfile"), gcValue(grant, "expiresAt"))
	}
	now := float64(h.now)
	if ExpiryFor("1h", now) != (Expiry{Valid: true, At: now + 3_600_000}) || ExpiryFor("8h", now) != (Expiry{Valid: true, At: now + 8*3_600_000}) || ExpiryFor("indefinite", now) != (Expiry{Valid: true, Never: true}) {
		t.Errorf("D3: the presets resolve to 1h, 8h and indefinite: %+v %+v %+v", ExpiryFor("1h", now), ExpiryFor("8h", now), ExpiryFor("indefinite", now))
	}
	local := time.UnixMilli(h.now)
	midnight := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, time.Local).UnixMilli()
	if got := ExpiryFor("until-midnight", now); got != (Expiry{Valid: true, At: float64(midnight)}) {
		t.Errorf("D4: until-midnight is the next broker-local midnight: %+v want %d", got, midnight)
	}
	if ExpiryFor(5000.0, now) != (Expiry{Valid: true, At: now + 5000}) || ExpiryFor(1e12, now) != (Expiry{Valid: true, At: now + 1e12}) {
		t.Errorf("D5: custom milliseconds are accepted with no cap: %+v %+v", ExpiryFor(5000.0, now), ExpiryFor(1e12, now))
	}
	for _, d := range []any{0.0, -5.0, 1.5, "forever", "toString", math.NaN(), jscompat.NewObject()} {
		if got := ExpiryFor(d, now); got.Valid {
			t.Errorf("D6: nonsense durations are refused: %v gave %+v", d, got)
		}
	}
	forever := h.made(s.Apply("create", gcGood("match", "echo forever *", "duration", "indefinite"), nil, nil))
	if v, has := forever.Get("expiresAt"); !has || v != nil {
		t.Errorf("D7: an indefinite grant is stored with a null expiry: %v", v)
	}
}

func TestCaseGrantProfilesAutonomyAndAws(t *testing.T) {
	h := newGcEnv(t)
	s := h.store()
	personal := h.made(s.Apply("create", obj("match", "echo personal *", "profile", "Personal", "creds", []any{"GH_TOKEN"}, "duration", "indefinite"), nil, nil))
	if gcValue(personal, "profile") != "personal" || !gcFind(s, "echo personal x", gcContext("personal", "", "GH_TOKEN")) || gcFind(s, "echo personal x", gcContext("Personal", "", "GH_TOKEN")) {
		t.Errorf("G5: a direct grant stores the canonical 1Password profile and matches it: %v", gcValue(personal, "profile"))
	}
	dashed := h.made(s.Apply("create", obj("match", "echo dashed *", "profile", "My-Profile", "creds", []any{"K"}, "duration", "indefinite"), nil, nil))
	if gcValue(dashed, "profile") != "my_profile" || !gcFind(s, "echo dashed x", gcContext("my_profile", "", "K")) {
		t.Errorf("G5: hyphens in a profile name become underscores: %v", gcValue(dashed, "profile"))
	}
	cred := gcContext("personal", "", "GH_TOKEN")
	if gcFind(s, "echo personal x", cred, true) || !gcFind(s, "echo personal x", cred, false) {
		t.Error("U2: an autonomous request skips a credential grant and a watched one does not")
	}
	h.made(s.Apply("create", obj("match", "echo awsauto *", "awsProfile", "rw", "duration", "indefinite"), nil, nil))
	aws := gcContext("", "rw")
	if gcFind(s, "echo awsauto x", aws, true) || !gcFind(s, "echo awsauto x", aws) {
		t.Error("U2: an autonomous request skips an AWS grant")
	}
	h.made(s.Apply("create", obj("match", "echo plainauto *", "duration", "indefinite"), nil, nil))
	if !gcFind(s, "echo plainauto x", Context{}, true) {
		t.Error("U2: an autonomous request still uses a credential-free grant")
	}
	if !SkippedForAutonomous(Context{Creds: []string{"A"}}, true) || !SkippedForAutonomous(Context{AwsProfile: bp("rw")}, true) || SkippedForAutonomous(Context{}, true) || SkippedForAutonomous(Context{Creds: []string{"A"}}, false) {
		t.Error("U2: the helper flags cred and aws grants only when autonomous")
	}

	spoofed := h.made(s.Apply("create", obj("match", "echo spoof *", "awsProfile", "rw", "awsAccountId", "999", "awsRoleName", "Admin", "duration", "indefinite"), nil, nil))
	otherAccount, otherRole := gcContext("", "rw"), gcContext("", "rw")
	otherAccount.AwsAccountID, otherRole.AwsRoleName = bp("222222222222"), bp("Other")
	if gcValue(spoofed, "awsAccountId") != "111111111111" || gcValue(spoofed, "awsRoleName") != "ReadWrite" || !gcFind(s, "echo spoof x", aws) || gcFind(s, "echo spoof x", otherAccount) || gcFind(s, "echo spoof x", otherRole) {
		t.Errorf("U3: a direct AWS grant stores the resolved account and role, not the client's: %v %v", gcValue(spoofed, "awsAccountId"), gcValue(spoofed, "awsRoleName"))
	}
	old := h.open(h.write("aws.json", gcDoc(
		gcStored("old", "echo old *", "awsProfile", "rw"),
		gcStored("kept", "echo kept *", "awsProfile", "rw", "awsAccountId", "111111111111", "awsRoleName", "ReadWrite"),
	), 0o600))
	if strings.Join(gcListed(old), ",") != "kept" || gcFind(old, "echo old x", Context{AwsProfile: bp("rw")}) || !gcFind(old, "echo kept x", aws) {
		t.Errorf("U3: an AWS grant without an account and role is dropped on load: %v", gcListed(old))
	}
}

func TestCaseGrantRefusedPatternsAndEdits(t *testing.T) {
	h := newGcEnv(t)
	s := h.store()
	id := str(h.made(s.Apply("create", gcGood(), nil, nil)), "id")
	match := func() any { return gcValue(gcByID(s, id), "match") }
	if r := s.Apply("create", obj("match", "git submodule **", "duration", "indefinite"), nil, nil); r.OK || !strings.Contains(r.Error, "git submodule foreach x") {
		t.Errorf("a grant pattern the submodule canary matches is refused: %+v", r)
	}
	if r := s.Apply("edit", obj("id", id, "match", "git submodule **"), nil, nil); r.OK || !strings.Contains(r.Error, "git submodule foreach x") || match() != "echo granted *" {
		t.Errorf("editing a grant onto a submodule canary is refused and the grant stays: %+v", r)
	}
	for _, bad := range []string{"bash *", "*", "sudo *", "curl *", "rm -rf *"} {
		if r := s.Apply("create", obj("match", bad), nil, nil); r.OK || !strings.Contains(r.Error, "canar") {
			t.Errorf("T4: create refuses the canary-opening pattern '%s': %+v", bad, r)
		}
	}
	if r := s.Apply("edit", obj("id", id, "match", "*"), nil, nil); r.OK || match() != "echo granted *" {
		t.Errorf("T4: edit refuses a canary-opening pattern and leaves the grant unchanged: %+v", r)
	}
	clean := s.Apply("edit", obj("id", id, "match", "echo edited *", "note", "n", "profile", "evil", "creds", []any{}), nil, nil)
	if !clean.OK || gcValue(clean.Grant, "match") != "echo edited *" || gcValue(clean.Grant, "note") != "n" || gcValue(clean.Grant, "profile") != "personal" || len(gcValue(clean.Grant, "creds").([]any)) != 2 {
		t.Errorf("T4: a clean edit changes match and note only, never the context: %+v", clean)
	}
	if r := s.Apply("create", obj("match", "echo ** hi", "duration", "indefinite"), nil, nil); r.OK || !strings.Contains(r.Error, "final token") {
		t.Errorf("** is rejected unless it is the last token: %+v", r)
	}
	if r := s.Apply("edit", obj("id", id, "match", "echo ** hi"), nil, nil); r.OK || match() != "echo edited *" {
		t.Errorf("edit rejects a mid-pattern ** and leaves the grant: %+v", r)
	}
	if s.Apply("create", gcGood("root", true), nil, nil).OK || s.Apply("create", gcGood("sudo", true), nil, nil).OK {
		t.Error("C1: root is refused on create")
	}
	for _, m := range []*jscompat.Object{gcGood("creds", []any{"X*"}), obj("match", "echo a *", "profile", "p"), gcGood("awsProfile", "unlisted")} {
		if r := s.Apply("create", m, nil, nil); r.OK {
			t.Errorf("C2: wildcard creds, a profile without creds, and an unlisted AWS profile are refused: %+v", r)
		}
	}
	bare := s.Apply("extend", obj("id", id), nil, nil)
	extended := s.Apply("extend", obj("id", id, "duration", "1h"), nil, nil)
	if bare.OK || !extended.OK || gcValue(extended.Grant, "expiresAt") != float64(h.now+60*gcMinute) {
		t.Errorf("C3: extend needs an explicit duration and counts from now: %+v %+v", bare, extended)
	}
}

func TestCaseGrantLifecycle(t *testing.T) {
	h := newGcEnv(t)
	s := h.store()
	context := gcContext("personal", "rw", "Y", "X")
	id := str(h.made(s.Apply("create", gcGood(), nil, nil)), "id")
	h.made(s.Apply("create", gcGood("match", "echo forever *", "duration", "indefinite"), nil, nil))

	if info, err := os.Stat(h.file); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("M1: grants.json is mode 0600: %v", err)
	}
	entries, err := os.ReadDir(h.dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "grants.json" {
		t.Errorf("M2: the atomic write leaves no temp file behind: %v %v", entries, err)
	}

	granted := func(change func(*Context)) bool {
		ctx := context
		change(&ctx)
		return gcFind(s, "echo granted hi", ctx)
	}
	creds := func(names ...string) bool { return granted(func(c *Context) { c.Creds = names }) }
	if !creds("Y", "X") || !creds("X", "Y", "X") {
		t.Error("T8: a grant matches in its exact creation context, creds in any order")
	}
	if granted(func(c *Context) { c.Profile = bp("oss") }) {
		t.Error("T8: a grant doesn't match under a different 1P profile")
	}
	if granted(func(c *Context) { c.AwsProfile = bp("ro") }) || granted(func(c *Context) { c.AwsProfile = nil }) {
		t.Error("T8: a grant doesn't match under a different AWS profile")
	}
	if creds("X") || creds("X", "Y", "Z") || creds() {
		t.Error("T8: a grant doesn't match under a different creds set (subset, superset, none)")
	}
	if gcFind(s, "echo other hi", context) {
		t.Error("T8: a grant doesn't match a different command")
	}
	if SameContext(Context{Creds: []string{"A\nB"}}, Context{Creds: []string{"A", "B"}}) || !SameContext(Context{Creds: []string{"B", "A", "A"}}, Context{Creds: []string{"A", "B"}}) {
		t.Error(`L1: ["A\nB"] is not the same cred set as ["A","B"]`)
	}
	refused := s.Apply("create", obj("match", "echo cred *", "profile", "p", "creds", []any{"A\nB"}), nil, nil)
	if ValidCredList([]any{"A\nB"}) || ValidCredList([]any{"1bad"}) || ValidCredList([]any{"HAS-DASH"}) || !ValidCredList([]any{"GH_TOKEN"}) || refused.OK {
		t.Errorf("L1: a cred name that is not an identifier is rejected: %+v", refused)
	}

	h.made(s.Apply("edit", obj("id", id, "match", "echo edited *"), nil, nil))
	h.made(s.Apply("extend", obj("id", id, "duration", "1h"), nil, nil))
	s.Use(id, 1)
	if uses := gcValue(gcByID(s, id), "uses"); uses != 1.0 {
		t.Errorf("C4: use counts: %v", uses)
	}
	onDisk, _ := h.disk(h.file)
	reloaded := h.store()
	if len(onDisk) != 2 || len(reloaded.List()) != len(onDisk) || !gcFind(reloaded, "echo edited hi", context) {
		t.Errorf("T6: grants survive a broker restart (reload from file): %d on disk, %d loaded", len(onDisk), len(reloaded.List()))
	}
	again := gcByID(reloaded, id)
	if gcValue(again, "uses") != 1.0 || gcValue(again, "expiresAt") != float64(h.now+60*gcMinute) {
		t.Errorf("T6: uses and expiry survive the restart: %v %v", gcValue(again, "uses"), gcValue(again, "expiresAt"))
	}

	h.now += 61 * gcMinute
	if gcFind(s, "echo edited hi", context) || gcHas(gcListed(s), id) {
		t.Error("T5: an expired grant stops matching")
	}
	raw, _ := os.ReadFile(h.file)
	if strings.Contains(string(raw), id) || !gcHas(h.events, "expire:"+id) {
		t.Errorf("T5: an expired grant is pruned from the file and audited as expired: %v", h.events)
	}
	for _, g := range h.store().List() {
		if gcValue(g, "expiresAt") != nil {
			t.Errorf("T5: expired grants are pruned on load: %v", gcValue(g, "expiresAt"))
		}
	}
	revokee := gcListed(s)[0]
	if !s.Apply("revoke", obj("id", revokee), nil, nil).OK || gcHas(gcListed(s), revokee) {
		t.Error("C5: revoke removes the grant")
	}
	for _, op := range []string{"create", "edit", "extend", "use", "expire", "revoke"} {
		seen := false
		for _, e := range h.events {
			seen = seen || strings.HasPrefix(e, op+":")
		}
		if !seen {
			t.Errorf("C6: every operation was audited: no %s in %v", op, h.events)
		}
	}
}

func TestCaseGrantFilesOnLoad(t *testing.T) {
	h := newGcEnv(t)
	wide := h.write("wide.json", gcDoc(gcStored("wide", "echo wide *")), 0o644)
	refused := h.open(wide)
	raw, _ := os.ReadFile(wide)
	if len(refused.List()) != 0 || !strings.Contains(string(raw), "wide") {
		t.Errorf("U5: a grants file that is not mode 0600 is refused: %v", gcListed(refused))
	}
	h.chmod(wide, 0o600)
	if !gcHas(gcListed(h.open(wide)), "wide") {
		t.Error("U5: mode 0600 owned by the broker uid is loaded")
	}
	note := h.write("note.json", gcDoc(gcStored("long", "echo long *", "note", strings.Repeat("n", 201))), 0o600)
	if got := gcListed(h.open(note)); len(got) != 0 {
		t.Errorf("U5: sound() drops a grant that textError rejects: %v", got)
	}
	mixed := h.write("mixed.json", gcDoc(gcStored("aa", "bash *"), gcStored("bb", "echo granted *")), 0o600)
	if got := strings.Join(gcListed(h.open(mixed)), ","); got != "bb" {
		t.Errorf("C7: a hand-edited canary grant is dropped on load: %q", got)
	}
	midstar := h.write("midstar.json", gcDoc(gcStored("mid", "echo ** hi"), gcStored("okm", "echo ok *")), 0o600)
	if got := strings.Join(gcListed(h.open(midstar)), ","); got != "okm" {
		t.Errorf("sound() drops a grant whose ** is not last: %q", got)
	}
	newline := h.write("newline-cred.json", gcDoc(
		gcStored("nl", "echo nl *", "creds", []any{"A\nB"}, "profile", "p"),
		gcStored("okc", "echo ok *", "creds", []any{"GH_TOKEN"}, "profile", "p"),
	), 0o600)
	if got := strings.Join(gcListed(h.open(newline)), ","); got != "okc" {
		t.Errorf("L1: sound() drops a grant whose cred name is not an identifier: %q", got)
	}
	bad := h.write("bad.json", "{nope", 0o600)
	corrupt := h.open(bad)
	if _, err := os.Stat(bad + ".corrupt"); err != nil || len(corrupt.List()) != 0 {
		t.Errorf("C8: a corrupt file is quarantined and the store starts empty: %v", err)
	}
	unwritable := h.unloaded(filepath.Join(h.dir, "missing", "g.json"))
	if r := unwritable.Apply("create", gcGood(), nil, nil); r.OK || len(unwritable.List()) != 0 {
		t.Errorf("C9: a failed write refuses the create and changes nothing: %+v", r)
	}
}

func TestCaseGrantFailedWrites(t *testing.T) {
	h := newGcEnv(t)
	forever := func(s *Store, match string) string {
		return str(h.made(s.Apply("create", obj("match", match, "duration", "indefinite"), nil, nil)), "id")
	}

	dir, file := h.folder("lock")
	locked := h.open(file)
	a, b := forever(locked, "echo locka *"), forever(locked, "echo lockb *")
	h.chmod(dir, 0o500)
	first, found := locked.Revoke(a)
	second := locked.Apply("revoke", obj("id", b), nil, nil)
	still, _ := h.disk(file)
	if !found || gcFind(locked, "echo locka hi", Context{}) || gcFind(locked, "echo lockb hi", Context{}) {
		t.Error("M1: revoke with an unwritable dir leaves find() empty")
	}
	if !found || first.Persisted || second.OK || second.Error != "revoked in memory; NOT persisted" {
		t.Errorf("M1: a failed save is not reported as not-found: %+v %+v", first, second)
	}
	_, again := locked.Revoke(a)
	repeat := locked.Apply("revoke", obj("id", b), nil, nil)
	if again || repeat.Error != "no such grant" || len(still) != 2 || !gcHas(still, a) || !gcHas(still, b) {
		t.Errorf("M1: a second revoke of the same id is not-found, and disk still has both: %v %+v %v", again, repeat, still)
	}
	if !gcHas(h.events, "revoke:"+a) || !gcHas(h.events, "revoke:"+b) {
		t.Errorf("M1: the revoke is audited even when the write failed: %v", h.events)
	}
	h.chmod(dir, 0o700)
	locked.Prune()
	left, revoked := h.disk(file)
	if len(left) != 0 || !gcHas(revoked, a) || !gcHas(revoked, b) {
		t.Errorf("M1: the next prune retries the write and records tombstones: %v %v", left, revoked)
	}
	h.write(filepath.Join("lock", "grants.json"), gcTombstoned(revoked, gcStored(a, "echo locka *")), 0o600)
	resurrected := h.open(file)
	if gcFind(resurrected, "echo locka hi", Context{}) || gcHas(gcListed(resurrected), a) {
		t.Errorf("M1: a tombstoned id cannot come back from disk: %v", gcListed(resurrected))
	}

	dir, file = h.folder("exp")
	expiring := h.open(file)
	made := expiring.Apply("create", obj("match", "echo exp *", "duration", 1000.0), nil, nil)
	id := str(h.made(made), "id")
	h.chmod(dir, 0o500)
	h.now += 1000
	if !made.OK || gcFind(expiring, "echo exp hi", Context{}) {
		t.Error("U1: a failed expiry save still drops the grant from memory")
	}
	if disk, _ := h.disk(file); !gcHas(disk, id) {
		t.Errorf("U1: the expired grant is still on disk after the failed save: %v", disk)
	}
	h.chmod(dir, 0o700)
	expiring.Prune()
	if disk, _ := h.disk(file); gcHas(disk, id) {
		t.Errorf("U1: the next prune retries the expiry write: %v", disk)
	}

	dir, file = h.folder("use")
	using := h.open(file)
	used := forever(using, "echo use *")
	h.chmod(dir, 0o500)
	using.Use(used, 42)
	if uses := gcValue(gcByID(using, used), "uses"); uses != 1.0 || !gcHas(h.events, "use:"+used) {
		t.Errorf("L3: a failed use save still increments memory and emits the use event: %v", uses)
	}
	h.chmod(dir, 0o700)
	using.Prune()
	if raw, _ := os.ReadFile(file); !strings.Contains(string(raw), `"uses": 1`) {
		t.Errorf("L3: the next prune persists the use count: %s", raw)
	}
}

func TestCaseGrantQuestionMarkIsLiteral(t *testing.T) {
	if !policy.GlobMatches("?", "?") || policy.GlobMatches("x", "?") {
		t.Error("L4: match '?' does not throw and matches only itself")
	}
	if !policy.GlobMatches("https://x/?q=1", "https://x/?q=1") || policy.GlobMatches("https://x/q=1", "https://x/?q=1") {
		t.Error("L4: '?' in a URL is literal")
	}
	if policy.GlobMatches("3", "1?3") || policy.GlobMatches("gh pr merge 3", "gh pr merge 1?3") || !policy.GlobMatches("gh pr merge 1?3", "gh pr merge 1?3") {
		t.Error("L4: '1?3' does not match '3'")
	}
	strict := func(url string) bool { return policy.StrictArgvMatches([]string{url}, "https://x/?q="+gcStar, false) }
	if !strict("https://x/?q=1") || strict("https://x/q=1") || strict("https://x/Xq=1") {
		t.Error("L4: inside a * token, ? is literal")
	}
}

func TestCaseGrantFromPendingArgv(t *testing.T) {
	h := newGcEnv(t)
	s := h.store()
	pending := func(argv []string, match ...string) Reply {
		m := obj()
		if len(match) > 0 {
			m.Set("match", match[0])
		}
		return s.Apply("create", m, &Source{Action: strings.Join(argv, " "), Argv: argv, Creds: []string{}}, nil)
	}
	for _, c := range []struct {
		label string
		argv  []string
	}{
		{"bare star", []string{"git", "push", "origin", gcStar}},
		{"double star", []string{"gh", "pr", "merge", "**"}},
		{"branch glob", []string{"git", "push", "origin", "agent/" + gcStar}},
		{"star path", []string{gcStar, "/srv/agent/repo/evil.sh"}},
		{"format star", []string{"git", "-C", "/srv/agent/repo", "log", "--format=*"}},
		{"rm star", []string{"rm", "/srv/agent/repo/" + gcStar}},
		{"space in a token", []string{"git", "commit", "-m", "fix bug"}},
		{"empty token", []string{"git", "status", ""}},
	} {
		if r := pending(c.argv); r.OK || r.Error != gcPendingError {
			t.Errorf("pending %s is not stored as a pattern: %+v", c.label, r)
		}
	}
	star := []string{"git", "push", "origin", gcStar}
	if r := pending(star, "git push origin *"); r.OK || !strings.Contains(r.Error, "Type the pattern explicitly") {
		t.Errorf("a match pre-filled with the joined argv is the same refusal when a token contains *: %+v", r)
	}
	for _, spaced := range []string{"git push origin  *", "git push origin * ", " git push origin *", "git\tpush origin *"} {
		if r := pending(star, spaced); r.OK || !strings.Contains(r.Error, "Type the pattern explicitly") {
			t.Errorf("a pre-fill differing only in whitespace is refused: %q: %+v", spaced, r)
		}
	}
	find := func(command string) bool { return gcFind(s, command, Context{}) }
	clean := pending([]string{"git", "commit", "-m", "fix"})
	if !clean.OK || gcValue(clean.Grant, "match") != "git commit -m fix" || !find("git commit -m fix") || find("git commit -m fix2") || find("git commit -m fix extra") || find("git commit -m fi") {
		t.Errorf("a clean pending argv becomes an exact grant: %+v", clean)
	}
	branches := "git push origin agent/" + gcStar
	explicit := pending([]string{"git", "push", "origin", "agent/foo"}, branches)
	if !explicit.OK || gcValue(explicit.Grant, "match") != branches || !find("git push origin agent/foo") || !find("git push origin agent/bar") || find("git push origin main") {
		t.Errorf("an explicit pattern that is not the joined argv is stored and matches only what it says: %+v", explicit)
	}
}

func TestCaseGrantTombstoneCap(t *testing.T) {
	h := newGcEnv(t)
	create := func(s *Store, n int) []string {
		ids := []string{}
		for i := 0; i < n; i++ {
			ids = append(ids, str(h.made(s.Apply("create", obj("match", "echo cap", "duration", "indefinite"), nil, nil)), "id"))
		}
		return ids
	}
	file := filepath.Join(h.dir, "cap.json")
	s := h.open(file)
	ids := create(s, 258)
	for _, id := range ids {
		s.Revoke(id)
	}
	left, revoked := h.disk(file)
	oldest, newest := ids[0], ids[len(ids)-1]
	if len(ids) != 258 || len(left) != 0 || len(revoked) != 256 || !gcHas(revoked, newest) || gcHas(revoked, oldest) {
		t.Errorf("cap: extra revokes keep the newest tombstones and drop the oldest: %d kept", len(revoked))
	}
	back := func(name, id string) []string {
		return gcListed(h.open(h.write(name, gcTombstoned(revoked, gcStored(id, "echo cap")), 0o600)))
	}
	if got := back("newest.json", newest); gcHas(got, newest) {
		t.Errorf("cap: an id still inside the cap cannot be written back: %v", got)
	}
	if got := back("oldest.json", oldest); !gcHas(got, oldest) {
		t.Errorf("cap: an id trimmed past the cap can be written back: %v", got)
	}

	resident := make([]string, 257)
	for i := range resident {
		resident[i] = fmt.Sprintf("b%07x", i)
	}
	path := h.write("resident.json", gcTombstoned(resident, gcStored(resident[0], "echo cap"), gcStored("live0001", "echo cap")), 0o600)
	loaded := h.open(path)
	disk, gone := h.disk(path)
	if gcHas(gcListed(loaded), resident[0]) || !gcHas(gcListed(loaded), "live0001") || !gcHas(gone, resident[0]) || !gcHas(gone, resident[256]) || gcHas(gone, resident[1]) || gcHas(disk, resident[0]) || len(gone) != 256 {
		t.Errorf("cap: a tombstone whose grant is still on disk is kept and the grant is dropped: %d kept, %v on disk", len(gone), disk)
	}

	dir, file := h.folder("fail")
	failing := h.open(file)
	ids = create(failing, 257)
	h.chmod(dir, 0o500)
	for _, id := range ids {
		failing.Revoke(id)
	}
	h.chmod(dir, 0o700)
	failing.Prune()
	left, revoked = h.disk(file)
	if len(ids) != 257 || len(left) != 0 || len(revoked) != 257 || !gcHas(revoked, ids[0]) || !gcHas(revoked, ids[256]) {
		t.Errorf("cap: a revoke that has not been persisted is kept past the cap: %d kept", len(revoked))
	}
}

func TestCaseGrantExecSocketBlock(t *testing.T) {
	body := func(text string) any {
		t.Helper()
		parsed, err := jscompat.Parse(text)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	refusal := func(text string) string {
		message, _ := ExecSocketRefusal(body(text))
		return message
	}
	if !IsGrantWrite(body(`{"type":"grant.create","match":"echo evil *"}`)) || !IsGrantWrite(body(`{"grant":{"create":{"match":"echo evil *"}}}`)) || !IsGrantWrite(body(`{"grantCreate":"x","command":"echo"}`)) || IsGrantWrite(body(`{"command":"echo","args":["hi"]}`)) || IsGrantWrite(nil) {
		t.Error("U6: a grant.create body and a grant* key are grant writes; an exec body is not")
	}
	for _, text := range []string{`{"type":"grant.create"}`, `{"type":"grant."}`, `{"grant":{"create":{"match":"echo"}}}`} {
		if got := ExecSocketBlock(body(text)); got != "grant" {
			t.Errorf("U6: exec.sock refuses grant writes with the approval-socket error: %s gave %q", text, got)
		}
	}
	if got := refusal(`{"type":"grant.create","command":"true"}`); got != "Grants can only be created, edited, extended or revoked by a human on the approval socket." {
		t.Errorf("U6: exec.sock refuses grant writes with the approval-socket error: %q", got)
	}
	for _, text := range []string{`{"type":"mode.set","command":"true"}`, `{"type":"mode.subscribe"}`, `{"type":"activity.subscribe"}`, `{"type":"activity.tail","command":"true"}`} {
		if got := ExecSocketBlock(body(text)); got != "approval" {
			t.Errorf("U6: exec.sock refuses mode.* and activity.* even with a command: %s gave %q", text, got)
		}
	}
	if got := refusal(`{"type":"mode.set","command":"true"}`); got != "Mode and activity operations are only accepted on the approval socket." {
		t.Errorf("U6: exec.sock refuses mode.* and activity.* even with a command: %q", got)
	}
	for _, text := range []string{`{"command":"echo","args":["hi"]}`, `{"type":"mode"}`, `{"type":"activity"}`, `null`, `{"command":"true"}`} {
		if got, refused := ExecSocketRefusal(body(text)); refused || ExecSocketBlock(body(text)) != "" {
			t.Errorf("U6: a plain exec and a type without the dot are not an exec-socket block: %s gave %q", text, got)
		}
	}
}
