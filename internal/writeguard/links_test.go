package writeguard

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func expectCommandRefused(t *testing.T, label, spelling, broker, cwd string) {
	t.Helper()
	if got, hit := CommandTouchesBoundary([]string{"cat", spelling}, cwd, broker); !hit {
		t.Errorf("%s: argument %s must be a boundary (got %q)", label, spelling, got)
	}
	if got, hit := CommandTouchesBoundary(nil, spelling, broker); !hit || got != spelling {
		t.Errorf("%s: cwd %s must be a boundary (got %q)", label, spelling, got)
	}
}

func (f fixture) formsThroughLinks(t *testing.T, name, dir, leaf string) map[string]string {
	t.Helper()
	link := f.link(t, "work/"+name, dir)
	rel, err := filepath.Rel(f.work, dir)
	if err != nil {
		t.Fatal(err)
	}
	long := link
	for i := range 38 {
		long = f.link(t, fmt.Sprintf("work/%s-hop-%d", name, i), long)
	}
	up := "/../" + filepath.Base(dir) + "/"
	return map[string]string{
		"existing file":                   link + "/" + leaf,
		"missing file":                    link + "/brand-new",
		"missing folder":                  link + "/no/such/folder",
		"missing file, link in a link":    f.link(t, "work/"+name+"-chain", link) + "/brand-new",
		"missing file, relative link":     f.link(t, "work/"+name+"-rel", rel) + "/brand-new",
		"missing file, 39 links":          long + "/brand-new",
		"link to a missing file":          f.link(t, "work/"+name+"-dangling", dir+"/brand-new"),
		"dotdot after a link":             link + up + leaf,
		"dotdot after a link, missing":    link + up + "brand-new",
		"dotdot after a missing folder":   link + "/no/../brand-new",
		"dotdot after a link, long chain": long + up + "brand-new",
	}
}

func TestALinkIntoAProtectedFolderIsRefusedInEveryForm(t *testing.T) {
	f := newFixture(t)
	f.file(t, "broker/notes.txt", "x")
	f.file(t, "home/.ssh/id", "x")
	for name, at := range map[string][2]string{"etc": {"/etc", "hosts"}, "broker": {f.broker, "notes.txt"}, "ssh": {f.home + "/.ssh", "id"}} {
		for form, spelling := range f.formsThroughLinks(t, name, at[0], at[1]) {
			expectCommandRefused(t, name+", "+form, spelling, f.broker, f.work)
		}
		for _, arg := range []string{name + "/brand-new", "./" + name + "/brand-new", "~/../work/" + name + "/brand-new"} {
			if got, hit := CommandTouchesBoundary([]string{"cat", arg}, f.work, f.broker); !hit {
				t.Errorf("%s: %s must be a boundary (got %q)", name, arg, got)
			}
		}
	}
}

func TestTheSameFormsIntoAnOrdinaryFolderStayAllowed(t *testing.T) {
	f := newFixture(t)
	f.file(t, "plain/notes.txt", "x")
	for form, spelling := range f.formsThroughLinks(t, "plain", filepath.Join(f.root, "plain"), "notes.txt") {
		if got, hit := CommandTouchesBoundary([]string{"cat", spelling}, f.work, f.broker); hit {
			t.Errorf("%s: %s must stay allowed, refused as %q", form, spelling, got)
		}
		if got, hit := CommandTouchesBoundary(nil, spelling, f.broker); hit {
			t.Errorf("%s: cwd %s must stay allowed, refused as %q", form, spelling, got)
		}
	}
}

func TestABrokerDirectoryNamedThroughALinkIsGuardedUnderItsRealName(t *testing.T) {
	f := newFixture(t)
	f.file(t, "broker/notes.txt", "x")
	alias := f.link(t, "alias", f.broker)
	work := f.link(t, "work/there", f.broker)
	for _, p := range []string{f.broker + "/notes.txt", f.broker + "/brand-new", work + "/notes.txt", work + "/brand-new", alias + "/notes.txt"} {
		expectCommandRefused(t, "broker behind a link", p, alias, f.work)
	}
	dest, err := ResolveDest(work + "/brand-new")
	if err != nil {
		t.Fatal(err)
	}
	if got := CheckWritePath(dest.RealPath, alias, []string{f.root}); got.OK || got.Error != boundaryMessage {
		t.Errorf("a write to %s must be refused: %+v", dest.RealPath, got)
	}
	if got := CheckWritePath(f.work+"/new.txt", alias, []string{f.root}); !got.OK {
		t.Errorf("an ordinary write must stay allowed: %+v", got)
	}
}

func TestReplaceWritesOnlyInsideTheFolderItWasGiven(t *testing.T) {
	f := newFixture(t)
	f.file(t, "work/sub/deep/kept.txt", "old")
	f.link(t, "work/swapped", f.broker)
	f.link(t, "work/sub/swapped", filepath.Join(f.root, "home"))
	for _, dir := range []string{"work/swapped", "work/swapped/run", "work/sub/swapped", "work/sub/swapped/.ssh"} {
		at := filepath.Join(f.root, dir)
		if err := Replace(at+"/x.tmp", at+"/planted", []byte("approved"), 0o644); err == nil {
			t.Errorf("%s: a link anywhere in the folder's path must fail the write", dir)
		}
	}
	for _, p := range []string{f.broker, f.broker + "/run", f.home, f.home + "/.ssh"} {
		entries, err := os.ReadDir(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if !e.IsDir() {
				t.Errorf("%s was left in %s", e.Name(), p)
			}
		}
	}
	deep := filepath.Join(f.work, "sub", "deep")
	if err := os.Chmod(deep, 0o333); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(deep, 0o755) })
	if err := Replace(deep+"/x.tmp", deep+"/kept.txt", []byte("approved"), 0o640); err != nil {
		t.Fatalf("a folder that can be entered but not listed must work: %v", err)
	}
	if got, _ := os.ReadFile(deep + "/kept.txt"); string(got) != "approved" {
		t.Errorf("%q", got)
	}
	if info, err := os.Lstat(deep + "/kept.txt"); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("%v %v", info, err)
	}
	if _, err := os.Lstat(deep + "/x.tmp"); err == nil {
		t.Error("the temp file must be gone")
	}
}
