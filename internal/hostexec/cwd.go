package hostexec

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"broker/internal/childproc"
)

const emptyCwdMode = 0o755

func EnsureEmptyCwd(dir string) error {
	if err := os.MkdirAll(dir, emptyCwdMode); err != nil {
		return err
	}
	return os.Chmod(dir, emptyCwdMode)
}

func fsFailure(dir string, err error, call, path string) string {
	return "pinned cwd " + dir + " cannot be verified: " + childproc.FSMessage(err, call, path)
}

func unwritable(mode os.FileMode) bool { return mode.Perm()&0o022 != 0 }

func VerifyPinnedCwd(dir string) (string, string) {
	brokerUID := uint32(os.Getuid())
	info, err := os.Lstat(dir)
	if err != nil {
		return "", fsFailure(dir, err, "lstat", dir)
	}
	if !info.IsDir() {
		return "", "pinned cwd " + dir + " is not a directory"
	}
	if info.Sys().(*syscall.Stat_t).Uid != brokerUID {
		return "", "pinned cwd " + dir + " is not owned by the broker user"
	}
	if unwritable(info.Mode()) {
		return "", "pinned cwd " + dir + " is group- or world-writable"
	}
	if info.Mode().Perm()&0o111 != 0o111 {
		return "", "pinned cwd " + dir + " is not searchable by everyone (mode " + strconv.FormatUint(uint64(info.Mode().Perm()), 8) + "); expected 0755"
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fsFailure(dir, err, "scandir", dir)
	}
	if len(entries) > 0 {
		return "", "pinned cwd " + dir + " is not empty"
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", fsFailure(dir, err, "lstat", dir)
	}
	for ancestor := filepath.Dir(real); ; ancestor = filepath.Dir(ancestor) {
		a, err := os.Stat(ancestor)
		if err != nil {
			return "", fsFailure(dir, err, "stat", ancestor)
		}
		uid := a.Sys().(*syscall.Stat_t).Uid
		if uid != 0 && uid != brokerUID {
			return "", "pinned cwd ancestor " + ancestor + " is owned by uid " + strconv.FormatUint(uint64(uid), 10) + ", not root or the broker user"
		}
		if unwritable(a.Mode()) {
			return "", "pinned cwd ancestor " + ancestor + " is group- or world-writable"
		}
		if ancestor == "/" {
			break
		}
	}
	return real, ""
}
