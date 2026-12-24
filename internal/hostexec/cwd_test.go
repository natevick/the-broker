package hostexec

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pinned(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp(repoRoot(t), ".cwd-test.")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "empty-cwd")
	if err := EnsureEmptyCwd(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestEnsureEmptyCwdSetsTheModeOutrightEvenUnderATightUmask(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "empty-cwd")
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := EnsureEmptyCwd(dir); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(dir); info.Mode().Perm() != 0o755 {
		t.Errorf("mode %o", info.Mode().Perm())
	}
}

func TestVerifyPinnedCwd(t *testing.T) {
	dir := pinned(t)
	real, _ := filepath.EvalSymlinks(dir)
	if got, problem := VerifyPinnedCwd(dir); problem != "" || got != real {
		t.Errorf("a clean directory verifies as its realpath: %q %q", got, problem)
	}
	for _, c := range []struct {
		name  string
		prep  func()
		want  string
		after func()
	}{
		{"group writable", func() { _ = os.Chmod(dir, 0o775) }, "is group- or world-writable", func() { _ = os.Chmod(dir, 0o755) }},
		{"not searchable", func() { _ = os.Chmod(dir, 0o750) }, "is not searchable by everyone (mode 750); expected 0755", func() { _ = os.Chmod(dir, 0o755) }},
		{"not empty", func() { _ = os.WriteFile(filepath.Join(dir, "x"), nil, 0o600) }, "is not empty", func() { _ = os.Remove(filepath.Join(dir, "x")) }},
	} {
		c.prep()
		if _, problem := VerifyPinnedCwd(dir); problem != "pinned cwd "+dir+" "+c.want {
			t.Errorf("%s: %q", c.name, problem)
		}
		c.after()
	}
	link := filepath.Join(filepath.Dir(dir), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, problem := VerifyPinnedCwd(link); !strings.HasSuffix(problem, "is not a directory") {
		t.Errorf("a symlink is not a directory: %q", problem)
	}
	if _, problem := VerifyPinnedCwd(filepath.Join(dir, "missing")); !strings.Contains(problem, "cannot be verified: ENOENT: no such file or directory, lstat '") {
		t.Errorf("a missing directory: %q", problem)
	}
}

func TestVerifyPinnedCwdRefusesAnAncestorThatOthersCanWrite(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o777); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "empty-cwd")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	real, _ := filepath.EvalSymlinks(root)
	if _, problem := VerifyPinnedCwd(dir); problem != "pinned cwd ancestor "+real+" is group- or world-writable" {
		t.Errorf("got %q", problem)
	}
}
