package writeguard

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestEtcResolvesIntoPrivateAndStaysABoundary(t *testing.T) {
	real, err := filepath.EvalSymlinks("/etc")
	if err != nil || real != "/private/etc" {
		t.Skipf("this machine does not alias /etc into /private/etc: %q %v", real, err)
	}
	for _, p := range []string{"/private/etc", "/private/etc/hosts", "/private/etc/ssh/sshd_config", "/var/root/x", "/private/var/root/x"} {
		if !TouchesBoundary(p, "/srv/broker") {
			t.Errorf("%s must be a boundary on macOS", p)
		}
	}
}

func TestAnAllowRootOfEtcCannotWriteThroughTheResolvedPath(t *testing.T) {
	roots := ParseAllowRoots("/etc")
	dest, err := ResolveDest("/etc/hosts")
	if err != nil {
		t.Fatal(err)
	}
	got := CheckWritePath(dest.RealPath, "/srv/broker", roots)
	if got.OK || got.Error != boundaryMessage {
		t.Errorf("realpath %s must stay refused as a boundary file: %+v", dest.RealPath, got)
	}
}

func TestASymlinkIntoEtcIsCaughtByItsResolvedTarget(t *testing.T) {
	f := newFixture(t)
	link := f.link(t, "work/hosts", "/etc/hosts")
	if got, hit := CommandTouchesBoundary([]string{"cat", link}, f.work, f.broker); !hit || got != link {
		t.Errorf("a link to /etc/hosts resolves to /private/etc/hosts and must be caught: %q", got)
	}
}

func TestTheBrokerDirectoryIsGuardedUnderBothItsSpellings(t *testing.T) {
	real, err := os.MkdirTemp("/tmp", "wg-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(real)
	if resolved, _ := filepath.EvalSymlinks("/tmp"); resolved != "/private/tmp" {
		t.Skipf("this machine does not alias /tmp into /private/tmp: %q", resolved)
	}
	broker := filepath.Join(real, "broker")
	if err := os.Mkdir(broker, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(broker, ".env"), filepath.Join("/private", broker, "run", "x"), filepath.Join("/private", broker)} {
		if !TouchesBoundary(p, broker) {
			t.Errorf("%s must be inside the broker directory %s", p, broker)
		}
	}
	if TouchesBoundary(filepath.Join("/private", real, "broker-extra", "x"), broker) {
		t.Error("a sibling that only shares the name prefix is not the broker directory")
	}
}

func TestCaseVariantsOfBoundaryNamesAreBoundaries(t *testing.T) {
	for _, p := range []string{"/Users/u/.SSH/id", "/Users/u/.Gnupg/x", "/Users/u/.CLAUDE/x", "/Users/u/.Config/OP/x", "/Users/u/.config/GH/hosts.yml", "/ETC/hosts", "/Usr/bin/env", "/srv/work/Policy.YAML", "/srv/work/PROD.ENV", "/srv/work/Settings.json", "/srv/Broker/x", "/Users/u/Library/systemD/x", "/Users/u/.s\u017fh/id"} {
		if !TouchesBoundary(p, "/srv/broker") {
			t.Errorf("%s names a boundary on a case-insensitive volume", p)
		}
	}
}

func TestCaseFoldingNeverWidensTheAllowRoots(t *testing.T) {
	if got := CheckWritePath("/srv/Work/a.txt", "/srv/broker", []string{"/srv/work"}); got.OK {
		t.Errorf("an allow root matches exactly, so a differently cased path is refused: %+v", got)
	}
}

func TestExistingFileThroughACaseVariantOfAnAllowedDirectoryStaysUnderItsOwnName(t *testing.T) {
	f := newFixture(t)
	f.file(t, "work/policy.yaml", "x")
	variant := filepath.Join(f.work, "POLICY.YAML")
	dest, err := ResolveDest(variant)
	if err != nil || !dest.Exists {
		t.Skipf("this volume is case sensitive: %+v %v", dest, err)
	}
	if got := CheckWritePath(dest.RealPath, f.broker, []string{f.work}); got.OK {
		t.Errorf("policy.yaml reached as POLICY.YAML must be refused: %s %+v", dest.RealPath, got)
	}
}

type target struct{ name, dir, leaf string }

func (f fixture) targets() []target {
	return []target{
		{"etc", "/private/etc", "hosts"},
		{"usr-local", "/usr/local", "brand-new"},
		{"root-home", "/private/var/root", "brand-new"},
		{"broker", f.broker, "notes.txt"},
	}
}

func volPath(t *testing.T, dir string) string {
	t.Helper()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	return fmt.Sprintf("/.vol/%d/%d", st.Dev, st.Ino)
}

func (f fixture) linkSpellings(t *testing.T, to target) map[string]string {
	t.Helper()
	direct := f.link(t, "work/to-"+to.name, to.dir)
	chain := f.link(t, "work/chain-"+to.name, direct)
	viaData := f.link(t, "work/data-"+to.name, "/System/Volumes/Data"+to.dir)
	upOne := "/../" + filepath.Base(to.dir) + "/" + to.leaf
	return map[string]string{
		"link":                      direct,
		"link to the firmlink":      viaData,
		"dotdot after a link":       direct + upOne,
		"dotdot after a link chain": chain + upOne,
		"dotdot after the firmlink": viaData + upOne,
		"missing then dotdot":       direct + "/no/../brand-new",
		"missing, dotdot, link":     f.work + "/no/../to-" + to.name + "/brand-new",
	}
}

func (f fixture) directSpellings(t *testing.T, to target) map[string]string {
	t.Helper()
	return map[string]string{
		"firmlink":                 "/System/Volumes/Data" + to.dir + "/" + to.leaf,
		"firmlink in another case": strings.ToUpper("/System/Volumes/Data"+to.dir) + "/" + to.leaf,
		"nofollow":                 "/.nofollow" + to.dir + "/" + to.leaf,
		"resolve":                  "/.resolve/1" + to.dir + "/" + to.leaf,
		"vol":                      volPath(t, to.dir) + "/" + to.leaf,
		"vol directory":            volPath(t, to.dir),
		"nofollow then vol":        "/.nofollow" + volPath(t, to.dir),
		"nofollow upper case":      "/.NOFOLLOW" + to.dir,
	}
}

func expectRefused(t *testing.T, label, spelling, broker, cwd string) {
	t.Helper()
	expectCommandRefused(t, label, spelling, broker, cwd)
	if got := CheckWritePath(spelling, broker, []string{spelling}); got.OK || got.Error != boundaryMessage {
		t.Errorf("%s: a write to %s must be refused even as its own allow root: %+v", label, spelling, got)
	}
}

func writeThrough(t *testing.T, path, broker string) Decision {
	t.Helper()
	dest, err := ResolveDest(path)
	if err != nil {
		t.Fatal(err)
	}
	return CheckWritePath(dest.RealPath, broker, []string{filepath.Dir(dest.RealPath)})
}

func TestOtherSpellingsOfABoundaryAreRefused(t *testing.T) {
	f := newFixture(t)
	for _, to := range f.targets() {
		for name, spelling := range f.directSpellings(t, to) {
			expectRefused(t, to.name+" "+name, spelling, f.broker, f.work)
		}
		for name, spelling := range f.linkSpellings(t, to) {
			expectCommandRefused(t, to.name+" "+name, spelling, f.broker, f.work)
		}
		for _, link := range []string{"to-", "chain-", "data-"} {
			if got := writeThrough(t, filepath.Join(f.work, link+to.name, "brand-new"), f.broker); got.OK || got.Error != boundaryMessage {
				t.Errorf("%s: a write through %s must be refused: %+v", to.name, link, got)
			}
		}
	}
}

func TestTheSameLinkSpellingsOfAnOrdinaryDirectoryStayAllowed(t *testing.T) {
	f := newFixture(t)
	ordinary := target{"ordinary", filepath.Join(f.root, "plain"), "notes.txt"}
	f.file(t, "plain/notes.txt", "x")
	for name, spelling := range f.linkSpellings(t, ordinary) {
		if got, hit := CommandTouchesBoundary([]string{"cat", spelling}, f.work, f.broker); hit {
			t.Errorf("%s: %s must stay allowed, refused as %q", name, spelling, got)
		}
		if got, hit := CommandTouchesBoundary(nil, spelling, f.broker); hit {
			t.Errorf("%s: cwd %s must stay allowed, refused as %q", name, spelling, got)
		}
	}
	for _, link := range []string{"to-", "chain-", "data-"} {
		if got := writeThrough(t, filepath.Join(f.work, link+ordinary.name, "brand-new"), f.broker); !got.OK {
			t.Errorf("a write through %s must stay allowed: %+v", link, got)
		}
	}
}

func TestTheKernelFormOfTildeAndRelativeArgumentsIsChecked(t *testing.T) {
	f := newFixture(t)
	for _, to := range f.targets() {
		f.link(t, "home/to-"+to.name, to.dir)
		f.link(t, "work/to-"+to.name, to.dir)
		upOne := "/../" + filepath.Base(to.dir) + "/" + to.leaf
		for name, arg := range map[string]string{
			"tilde dotdot":      "~/to-" + to.name + upOne,
			"tilde link":        "~/to-" + to.name,
			"relative dotdot":   "to-" + to.name + upOne,
			"relative link":     "./to-" + to.name,
			"parent of the cwd": "../work/to-" + to.name + upOne,
		} {
			if got, hit := CommandTouchesBoundary([]string{"cat", arg}, f.work, f.broker); !hit {
				t.Errorf("%s %s: %s must be a boundary (got %q)", to.name, name, arg, got)
			}
		}
	}
	for _, arg := range []string{"~/../work/notes.txt", "../work/notes.txt", "~/brand-new"} {
		if got, hit := CommandTouchesBoundary([]string{"cat", arg}, f.work, f.broker); hit {
			t.Errorf("%s must stay allowed, refused as %q", arg, got)
		}
	}
}

func TestTheDataVolumeCopyOfUsrIsABoundary(t *testing.T) {
	f := newFixture(t)
	for _, p := range []string{"/System/Volumes/Data/usr", "/System/Volumes/Data/usr/brand-new", "/System/Volumes/Data/usr/libexec/cups/x", "/System/Volumes/Data/usr/share/snmp/x", "/system/volumes/data/USR/share/x"} {
		expectRefused(t, "data usr", p, f.broker, f.work)
	}
	link := f.link(t, "work/data", "/System/Volumes/Data")
	for _, p := range []string{link + "/usr", link + "/private/etc/hosts", link + "/usr/local", link + "/../Data/usr/x"} {
		expectCommandRefused(t, "linked data volume", p, f.broker, f.work)
	}
	if got := writeThrough(t, link+"/usr/local/brand-new", f.broker); got.OK || got.Error != boundaryMessage {
		t.Errorf("a write through the linked data volume must be refused: %+v", got)
	}
}

func TestCaseAndUnicodeVariantsThroughALinkAreBoundaries(t *testing.T) {
	f := newFixture(t)
	link := f.link(t, "work/h", f.home)
	for _, rest := range []string{".SSH/new", ".\u017fsh/new", ".\u00dfh/new", ".\u1e9eH/new", ".con\ufb01g/op/new", ".CON\ufb01G/gh/new", "sy\ufb06emd/new", "sy\ufb05emd/new", ".GnuPG/new", "Policy.YAML", "prod.ENV"} {
		expectRefused(t, "variant", link+"/"+rest, f.broker, f.work)
	}
}

func TestANonASCIIBrokerDirectoryIsGuardedUnderItsVariants(t *testing.T) {
	f := newFixture(t)
	existing := filepath.Join(f.root, "caf\u00e9-broker")
	if err := os.Mkdir(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	link := f.link(t, "work/cafe", existing)
	for _, p := range []string{filepath.Join(f.root, "cafe\u0301-broker", "x"), filepath.Join(f.root, "CAF\u00c9-BROKER", "x")} {
		expectRefused(t, "existing", p, existing, f.work)
	}
	expectCommandRefused(t, "existing, linked", link, existing, f.work)
	absent := filepath.Join(f.root, "not-yet", "caf\u00e9")
	for _, p := range []string{filepath.Join(f.root, "NOT-YET", "cafe\u0301", "x"), "/System/Volumes/Data" + filepath.Join(f.root, "NOT-YET", "CAF\u00c9", "x")} {
		expectRefused(t, "missing", p, absent, f.work)
	}
}

func TestAPathTheDaemonCannotLookIntoIsJudgedByItsName(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can search every directory")
	}
	f := newFixture(t)
	closed := filepath.Join(f.root, "closed")
	if err := os.MkdirAll(filepath.Join(closed, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(closed, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o755) })
	shut := f.link(t, "work/shut", closed)
	loop := f.link(t, "work/loop", filepath.Join(f.work, "loop"))
	for _, p := range []string{closed, closed + "/file", closed + "/sub/file", shut, shut + "/file", loop, loop + "/x", closed + "/sub/../../work/notes.txt"} {
		if got, hit := CommandTouchesBoundary([]string{"cat", p}, f.work, f.broker); hit {
			t.Errorf("%s must stay allowed, refused as %q", p, got)
		}
	}
	for _, p := range []string{closed + "/.ssh/id", closed + "/app/.ENV", closed + "/sub/../../broker/x", shut + "/../broker/x", "/System/Volumes/Data" + closed + "/../broker/x"} {
		expectCommandRefused(t, "closed directory", p, f.broker, f.work)
	}
}

func TestOrdinaryArgumentsStayAllowed(t *testing.T) {
	f := newFixture(t)
	f.file(t, "work/src/main.go", "x")
	cwd := filepath.Join(f.root, "empty-cwd")
	if err := os.Mkdir(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	args := []string{
		"~", "~/notes.txt", f.home, "/tmp", "/tmp/x", "/private/tmp", "/private/tmp/x", "/var/tmp/x",
		"/System/Volumes/Data/Users/Shared/x", "/System/Volumes/Data" + f.work + "/src/main.go", "/Users/Shared",
		"/Library/Caches/x", "/Library/LaunchAgents", "/opt/homebrew/bin/brew", "/opt/homebrew/share/x", "/Volumes",
		"src/main.go", f.work + "/src/main.go", "/does/not/exist", "does-not-exist", ".", "..", "/", "",
		"--porcelain", "-C", "--output=/tmp/x", "https://example.com/a/b", "git@example.com:o/r.git",
		"a message with spaces", `.items[] | "\(.a)/\(.b)"`, "/^start.*end$/",
		strings.Repeat("a", 100000), strings.Repeat("fix the thing. ", 8000), strings.Repeat("a/", 50000),
		"/private/.nofollow/x", "work/.vol/x", ".vol", "/System/Volumes/Data/.resolve/x", "/.volume/x",
		"~20% faster " + strings.Repeat("x", 300), "~nobody\x00/x", "work/a\x00b",
	}
	for _, arg := range args {
		if got, hit := CommandTouchesBoundary([]string{"cat", arg}, cwd, f.broker); hit {
			t.Errorf("%.80q must stay allowed, refused as %.80q", arg, got)
		}
	}
	for _, p := range []string{f.work + "/new.txt", f.work + "/src/main.go", "/System/Volumes/Data" + f.work + "/new.txt", "/private/tmp/new.txt"} {
		if got := CheckWritePath(p, f.broker, []string{filepath.Dir(p)}); !got.OK {
			t.Errorf("%s: %+v", p, got)
		}
	}
}

func TestAnAliasSpelledAllowRootNeverWidensTheAllow(t *testing.T) {
	f := newFixture(t)
	roots := ParseAllowRoots("/System/Volumes/Data" + f.root)
	for dest, want := range map[string]string{
		"/System/Volumes/Data" + f.work + "/new.txt":   "",
		f.work + "/new.txt":                            "path not in an allowed write root",
		"/System/Volumes/Data" + f.broker + "/new.txt": boundaryMessage,
	} {
		resolved, err := ResolveDest(dest)
		if err != nil {
			t.Fatal(err)
		}
		if got := CheckWritePath(resolved.RealPath, f.broker, roots); got.Error != want || got.OK != (want == "") {
			t.Errorf("%s: got %+v, want %q", dest, got, want)
		}
	}
	if got := CheckWritePath("/System/Volumes/Data/private/etc/hosts", f.broker, ParseAllowRoots("/System/Volumes/Data")); got.Error != boundaryMessage {
		t.Errorf("a data volume allow root must not open /etc: %+v", got)
	}
}
