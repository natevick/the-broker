package writeguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"broker/internal/jscompat"
)

const boundaryMessage = "boundary file \u2014 not writable by the agent, even with approval"

type fixture struct {
	root, broker, work, home string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := fixture{root: root, broker: filepath.Join(root, "broker"), work: filepath.Join(root, "work"), home: filepath.Join(root, "home")}
	for _, d := range []string{f.broker, f.work, f.home, filepath.Join(f.broker, "run"), filepath.Join(f.home, ".ssh")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", f.home)
	return f
}

func (f fixture) file(t *testing.T, rel, content string) string {
	t.Helper()
	p := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func (f fixture) link(t *testing.T, rel, target string) string {
	t.Helper()
	p := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBoundaryRoots(t *testing.T) {
	broker := "/srv/broker"
	for _, p := range []string{"/srv/broker", "/srv/broker/run/audit.jsonl", "/etc", "/etc/hosts", "/usr/bin/env", "/bin/ls", "/sbin/x", "/lib/x", "/lib64/x", "/boot/x", "/root/x", "/usr/local/bin/tool", "/etc/systemd/system/x.service", "/lib/systemd/system/x.service"} {
		if !TouchesBoundary(p, broker) {
			t.Errorf("%s must be a boundary", p)
		}
	}
	for _, p := range []string{"/srv/broker-extra/x", "/etcetera/x", "/srv/work/notes.txt"} {
		if TouchesBoundary(p, broker) {
			t.Errorf("%s must not be a boundary", p)
		}
	}
}

func TestBoundarySegmentsAndBasenames(t *testing.T) {
	for _, p := range []string{"/srv/u/.ssh/authorized_keys", "/srv/u/.gnupg/pubring.kbx", "/srv/u/.claude/anything", "/srv/u/.config/op/config", "/srv/u/.config/gh/hosts.yml", "/srv/u/.config/systemd/user/x.service", "/opt/app/systemd/x.service", "/srv/work/prod.env", "/srv/work/.env", "/srv/work/policy.yaml", "/srv/work/grants.json", "/srv/work/settings.json", "/srv/work/.credentials.json"} {
		if !TouchesBoundary(p, "/srv/broker") {
			t.Errorf("%s must be a boundary", p)
		}
	}
	for _, p := range []string{"/srv/u/op/x", "/srv/u/gh/x", "/srv/u/.config/other/x", "/srv/work/policy.yaml.bak", "/srv/work/env", "/srv/work/x.environment", "/srv/work/grants.jsonl", "/srv/work/my-settings.json.txt"} {
		if TouchesBoundary(p, "/srv/broker") {
			t.Errorf("%s must not be a boundary", p)
		}
	}
}

func TestWritesOutsideAllowRootsAreRefused(t *testing.T) {
	roots := []string{"/srv/work"}
	cases := []struct {
		path  string
		roots []string
		ok    bool
		error string
	}{
		{"/srv/work/a.txt", roots, true, ""},
		{"/srv/work", roots, true, ""},
		{"/srv/elsewhere/a.txt", roots, false, "path not in an allowed write root"},
		{"/srv/work2/a.txt", roots, false, "path not in an allowed write root"},
		{"/srv/work/../elsewhere/a.txt", roots, false, "path not in an allowed write root"},
		{"/srv/work/a.txt", nil, false, "no write roots configured"},
		{"/srv/work/.ssh/authorized_keys", roots, false, boundaryMessage},
		{"/srv/broker/x.txt", []string{"/srv"}, false, boundaryMessage},
		{"/etc/hosts", []string{"/etc"}, false, boundaryMessage},
		{"/srv/work/grants.json", roots, false, boundaryMessage},
		{"/etc/x", []string{"/"}, false, boundaryMessage},
		{"/srv/work/a.txt", []string{"/"}, false, "path not in an allowed write root"},
	}
	for _, c := range cases {
		got := CheckWritePath(c.path, "/srv/broker", c.roots)
		if got.OK != c.ok || got.Error != c.error || (!c.ok && got.Status != 403) {
			t.Errorf("%s with %v: got %+v", c.path, c.roots, got)
		}
	}
}

func TestSymlinkEscapesAreRefused(t *testing.T) {
	f := newFixture(t)
	f.file(t, "elsewhere/target.txt", "x")
	f.file(t, "work/exists.txt", "x")
	f.link(t, "work/out", filepath.Join(f.root, "elsewhere"))
	f.link(t, "work/out-file", filepath.Join(f.root, "elsewhere", "target.txt"))
	f.link(t, "work/ssh", filepath.Join(f.home, ".ssh"))
	f.link(t, "work/broker", f.broker)
	f.link(t, "work/usr", "/usr/bin")
	roots := ParseAllowRoots(f.work)
	for rel, want := range map[string]string{
		"work/out/new.txt":       "path not in an allowed write root",
		"work/out-file":          "path not in an allowed write root",
		"work/ssh/new":           boundaryMessage,
		"work/broker/run/x":      boundaryMessage,
		"work/usr/env":           boundaryMessage,
		"work/exists.txt":        "",
		"work/new.txt":           "",
		"work/out/../exists.txt": "",
	} {
		dest, err := ResolveDest(filepath.Join(f.root, rel))
		if err != nil {
			t.Errorf("%s: %v", rel, err)
			continue
		}
		got := CheckWritePath(dest.RealPath, f.broker, roots)
		if (want == "") != got.OK || got.Error != want {
			t.Errorf("%s resolved to %s: got %+v, want %q", rel, dest.RealPath, got, want)
		}
	}
}

func TestADanglingSymlinkIsReplacedNotFollowed(t *testing.T) {
	f := newFixture(t)
	link := f.link(t, "work/dangling", filepath.Join(f.root, "elsewhere", "nothing"))
	dest, err := ResolveDest(link)
	if err != nil || dest.Exists || dest.RealPath != link {
		t.Errorf("got %+v %v, want the link itself as a new file", dest, err)
	}
}

func TestSymlinkedAllowRootIsResolved(t *testing.T) {
	f := newFixture(t)
	link := f.link(t, "work-link", f.work)
	if got := ParseAllowRoots(link); len(got) != 1 || got[0] != f.work {
		t.Errorf("got %v", got)
	}
	dest, err := ResolveDest(filepath.Join(link, "new.txt"))
	if err != nil || dest.Exists || dest.RealPath != filepath.Join(f.work, "new.txt") {
		t.Errorf("got %+v %v", dest, err)
	}
}

func TestParseAllowRoots(t *testing.T) {
	f := newFixture(t)
	if len(ParseAllowRoots("")) != 0 {
		t.Error("an empty value parses to no roots")
	}
	if got := ParseAllowRoots(f.work + ":" + f.root); len(got) != 2 || got[0] != f.work || got[1] != f.root {
		t.Errorf("got %v", got)
	}
	if got := ParseAllowRoots(" : rel/dir :" + f.work + ":. "); len(got) != 1 || got[0] != f.work {
		t.Errorf("relative and blank entries are dropped: %v", got)
	}
	missing := filepath.Join(f.root, "not-yet")
	if got := ParseAllowRoots(missing); len(got) != 1 || got[0] != missing {
		t.Errorf("a missing root stays an absolute path: %v", got)
	}
	if got := ParseAllowRoots("\u00a0" + f.work + "\u2028"); len(got) != 1 || got[0] != f.work {
		t.Errorf("JavaScript whitespace is trimmed: %v", got)
	}
}

func TestResolveDest(t *testing.T) {
	f := newFixture(t)
	existing := f.file(t, "work/exists.txt", "x")
	if d, err := ResolveDest(existing); err != nil || !d.Exists || d.RealPath != existing {
		t.Errorf("existing: %+v %v", d, err)
	}
	if d, err := ResolveDest(filepath.Join(f.work, "new.txt")); err != nil || d.Exists || d.RealPath != filepath.Join(f.work, "new.txt") {
		t.Errorf("new: %+v %v", d, err)
	}
	if _, err := ResolveDest(filepath.Join(f.work, "no-such-dir", "x.txt")); err == nil {
		t.Error("a missing parent directory must fail")
	}
	cwd, _ := os.Getwd()
	t.Chdir(f.work)
	if d, err := ResolveDest("exists.txt"); err != nil || d.RealPath != existing {
		t.Errorf("relative: %+v %v", d, err)
	}
	t.Chdir(cwd)
	if _, err := ResolveDest(filepath.Join(f.work, "x\x00y", "z")); err == nil {
		t.Error("a NUL byte in the parent must fail")
	}
}

func TestALonePathSurrogateIsNotAFileNameButIsKeptInTheResult(t *testing.T) {
	f := newFixture(t)
	f.file(t, "work/\ufffd", "x")
	lone := jscompat.FromUnits([]uint16{0xd800})
	d, err := ResolveDest(f.work + "/" + lone)
	if err != nil || !d.Exists {
		t.Fatalf("Node encodes a lone surrogate as U+FFFD for the file system call, so the file exists: %+v %v", d, err)
	}
	fresh, err := ResolveDest(f.work + "/new" + lone)
	if err != nil || fresh.Exists || !strings.HasSuffix(fresh.RealPath, "new"+lone) {
		t.Errorf("got %+v %v", fresh, err)
	}
}

func TestCommandTouchesBoundary(t *testing.T) {
	f := newFixture(t)
	cwd := filepath.Join(f.root, "empty-cwd")
	if err := os.Mkdir(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	touch := func(argv []string, dir string) (string, bool) { return CommandTouchesBoundary(argv, dir, f.broker) }
	if _, hit := touch([]string{"ls", "-la", f.work}, cwd); hit {
		t.Error("a harmless command is clear")
	}
	env := filepath.Join(f.broker, ".env")
	if got, hit := touch([]string{"cat", env}, cwd); !hit || got != env {
		t.Errorf("broker .env: %q", got)
	}
	if got, hit := touch([]string{"cat", "../broker/policy.yaml"}, cwd); !hit || got != filepath.Join(f.broker, "policy.yaml") {
		t.Errorf("relative: %q", got)
	}
	if got, hit := touch([]string{"cat", "~/.ssh/id_ed25519"}, cwd); !hit || got != filepath.Join(f.home, ".ssh", "id_ed25519") {
		t.Errorf("tilde: %q", got)
	}
	if _, hit := touch([]string{"ls", "~"}, cwd); hit {
		t.Error("a bare ~ is HOME, which is not itself a boundary")
	}
	if got, hit := touch([]string{"cat", "~nobody/.ssh/x"}, cwd); !hit || got != "/home/nobody/.ssh/x" {
		t.Errorf("~name: %q", got)
	}
	secret := f.file(t, "broker/run/secret.txt", "s")
	decoy := f.link(t, "work/decoy.txt", secret)
	if got, hit := touch([]string{"cat", decoy}, cwd); !hit || got != decoy {
		t.Errorf("a symlink into the broker directory: %q", got)
	}
	missing := filepath.Join(f.home, ".gnupg", "missing")
	if got, hit := touch([]string{"cat", missing}, cwd); !hit || got != missing {
		t.Errorf("a missing path is judged lexically: %q", got)
	}
	if _, hit := touch([]string{"echo", ""}, cwd); hit {
		t.Error("an empty argument is ignored")
	}
	inside := filepath.Join(f.broker, "run")
	if got, hit := touch([]string{"true"}, inside); !hit || got != inside {
		t.Errorf("a cwd inside the broker directory: %q", got)
	}
	if got, hit := touch([]string{secret}, cwd); !hit || got != secret {
		t.Errorf("argv0: %q", got)
	}
	if got, hit := touch([]string{"cat", "/etc/passwd"}, cwd); !hit || got != "/etc/passwd" {
		t.Errorf("system path: %q", got)
	}
	t.Setenv("HOME", "")
	if got, hit := touch([]string{"cat", "~/x"}, cwd); !hit || got != "/root/x" {
		t.Errorf("an empty HOME falls back to /root: %q", got)
	}
}

func TestStartupCheckOfThePinnedCwd(t *testing.T) {
	f := newFixture(t)
	if _, hit := CommandTouchesBoundary(nil, filepath.Join(f.root, "run", "empty-cwd"), f.broker); hit {
		t.Error("a pinned cwd outside the broker directory is fine")
	}
	inside := filepath.Join(f.broker, "run", "empty-cwd")
	if got, hit := CommandTouchesBoundary(nil, inside, f.broker); !hit || got != inside {
		t.Errorf("a pinned cwd inside the broker directory must be caught: %q", got)
	}
}
