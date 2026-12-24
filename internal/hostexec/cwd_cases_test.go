package hostexec

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestCaseEnsureEmptyCwdGives0755UnderUmask0177(t *testing.T) {
	cwd := filepath.Join(t.TempDir(), "empty-cwd")
	previous := syscall.Umask(0o177)
	err := EnsureEmptyCwd(cwd)
	syscall.Umask(previous)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(cwd); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("ensureEmptyCwd gives 0755 even under umask 0177: %v", err)
	}
}
