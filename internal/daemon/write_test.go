package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"broker/internal/session"
)

func writeServer(t *testing.T) (*Server, string, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out, victim := filepath.Join(root, "out"), filepath.Join(root, "victim")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(victim, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, _ := execServer(t, map[string]string{"WRITE_ALLOW_ROOTS": out})
	s.modes.Bypass(60_000)
	return s, out, victim
}

func postWrite(t *testing.T, s *Server, path, content string) (int, string) {
	t.Helper()
	code, body, _ := do(t, s, "POST", "/exec", fmt.Sprintf(`{"writeFile":{"path":%q,"content":%q},"reason":"test"}`, path, content))
	return code, body
}

func TestAnApprovedWriteNeverLandsThroughAPlantedTempFile(t *testing.T) {
	s, out, victim := writeServer(t)
	_, first := postWrite(t, s, filepath.Join(out, "first.txt"), "x")
	_, tail, _ := strings.Cut(first, `"requestId":`)
	last, err := strconv.ParseInt(strings.TrimRight(tail, "}"), 10, 64)
	if err != nil {
		t.Fatalf("every reply names its request id: %s", first)
	}
	for next := range int64(8) {
		link := fmt.Sprintf(".broker-write.%d.%d.tmp", os.Getpid(), last+1+next)
		if err := os.Symlink(victim, filepath.Join(out, link)); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(out, "new.txt")
	if code, body := postWrite(t, s, target, "approved"); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if got, _ := os.ReadFile(victim); string(got) != "untouched" {
		t.Errorf("the write landed in the file a planted link points at: %q", got)
	}
	info, err := os.Lstat(target)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("the destination must be a regular file: %v %v", info, err)
	}
	if got, _ := os.ReadFile(target); string(got) != "approved" {
		t.Errorf("%q", got)
	}
}

func TestATempNameThatIsTakenFailsTheWriteAndTouchesNothing(t *testing.T) {
	_, out, victim := writeServer(t)
	target := filepath.Join(out, "new.txt")
	link, file := filepath.Join(out, "link.tmp"), filepath.Join(out, "file.tmp")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("someone else's"), 0o644); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{link: "untouched", file: "someone else's"} {
		if err := writeAtomically(path, target, "approved", 0o644); err == nil {
			t.Errorf("%s: a taken name must fail", path)
		}
		if got, _ := os.ReadFile(path); string(got) != want {
			t.Errorf("%s changed: %q", path, got)
		}
	}
	if _, err := os.Lstat(target); err == nil {
		t.Error("nothing was written, so the destination must not exist")
	}
}

func TestAWriteKeepsTheModeAndLeavesNoTempFile(t *testing.T) {
	s, out, _ := writeServer(t)
	kept := filepath.Join(out, "kept.txt")
	if err := os.WriteFile(kept, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body := postWrite(t, s, kept, "new"); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if info, err := os.Stat(kept); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", info, err)
	}
	entries, _ := os.ReadDir(out)
	if len(entries) != 1 {
		t.Errorf("left behind: %v", entries)
	}
}

func TestAnApprovedWriteIsRefusedWhenItsPathLeadsSomewhereElse(t *testing.T) {
	s, out, _ := writeServer(t)
	shown, other := filepath.Join(out, "shown"), filepath.Join(out, "other")
	for _, d := range []string{shown, other} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(out, "link")
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(link, "a.txt")
	req := newRequest(object("writeFile", object("path", target, "content", "approved")))
	c := &call{s: s, logCtx: context.Background(), sess: session.UnverifiedSession("")}
	res := s.commitWrite(c, 1, target, filepath.Join(shown, "a.txt"), "approved", req, "normal", "Approved by the operator", 8, "sha")
	if res.status != 403 {
		t.Errorf("got %d", res.status)
	}
	for _, d := range []string{shown, other} {
		if entries, _ := os.ReadDir(d); len(entries) != 0 {
			t.Errorf("%s: nothing may be written: %v", d, entries)
		}
	}
	if res := s.commitWrite(c, 2, target, filepath.Join(other, "a.txt"), "approved", req, "normal", "Approved by the operator", 8, "sha"); res.status != 200 {
		t.Errorf("an unchanged path must be written: %d", res.status)
	}
}

func TestAQueuedWriteIsRefusedWhenItsFolderBecameALink(t *testing.T) {
	s, out, _ := writeServer(t)
	s.modes.Revert()
	dir, other := filepath.Join(out, "dir"), filepath.Join(out, "other")
	for _, d := range []string{dir, other} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	queued := func(name string) int64 {
		t.Helper()
		code, body, _ := do(t, s, "POST", "/exec", fmt.Sprintf(`{"writeFile":{"path":%q,"content":"approved"},"autonomous":true,"reason":"test"}`, filepath.Join(dir, name)))
		if code != 202 {
			t.Fatalf("%d %s", code, body)
		}
		_, tail, _ := strings.Cut(body, `"requestId":`)
		digits, _, _ := strings.Cut(tail, ",")
		id, err := strconv.ParseInt(digits, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	kept, moved := queued("kept.txt"), queued("moved.txt")
	if res := s.replayQueued(kept); res.status != 200 {
		t.Errorf("an unchanged folder must be written: %d", res.status)
	}
	if err := os.Rename(dir, dir+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, dir); err != nil {
		t.Fatal(err)
	}
	if res := s.replayQueued(moved); res.status != 403 {
		t.Errorf("got %d", res.status)
	}
	if entries, _ := os.ReadDir(other); len(entries) != 0 {
		t.Errorf("nothing may be written: %v", entries)
	}
}
