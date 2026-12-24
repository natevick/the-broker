package childproc

import (
	"errors"
	"strings"
	"syscall"
)

var errnoNames = map[syscall.Errno]string{
	syscall.E2BIG:        "E2BIG",
	syscall.EACCES:       "EACCES",
	syscall.EAGAIN:       "EAGAIN",
	syscall.EBADF:        "EBADF",
	syscall.EEXIST:       "EEXIST",
	syscall.EINVAL:       "EINVAL",
	syscall.EIO:          "EIO",
	syscall.EISDIR:       "EISDIR",
	syscall.ELOOP:        "ELOOP",
	syscall.EMFILE:       "EMFILE",
	syscall.ENAMETOOLONG: "ENAMETOOLONG",
	syscall.ENFILE:       "ENFILE",
	syscall.ENOENT:       "ENOENT",
	syscall.ENOEXEC:      "ENOEXEC",
	syscall.ENOMEM:       "ENOMEM",
	syscall.ENOSPC:       "ENOSPC",
	syscall.ENOTDIR:      "ENOTDIR",
	syscall.ENOTEMPTY:    "ENOTEMPTY",
	syscall.EPERM:        "EPERM",
	syscall.EROFS:        "EROFS",
	syscall.ETXTBSY:      "ETXTBSY",
}

func ErrnoName(err error) (string, bool) {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return "", false
	}
	if name, ok := errnoNames[errno]; ok {
		return name, true
	}
	return "UNKNOWN", true
}

func FSMessage(err error, syscallName, path string) string {
	var errno syscall.Errno
	if !errors.As(err, &errno) {
		return err.Error()
	}
	name, _ := ErrnoName(errno)
	return name + ": " + strings.ToLower(errno.Error()) + ", " + syscallName + " '" + path + "'"
}

type SpawnError struct {
	File string
	Code string
}

func (e *SpawnError) Error() string { return "spawn " + e.File + " " + e.Code }
