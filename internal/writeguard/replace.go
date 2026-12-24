package writeguard

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func openAt(dir int, name string, flags int, mode uint32) (int, error) {
	for {
		fd, err := unix.Openat(dir, fsPath(name), flags|unix.O_CLOEXEC, mode)
		if !errors.Is(err, unix.EINTR) {
			return fd, err
		}
	}
}

func openFolder(dir string) (int, error) {
	fd, err := openAt(unix.AT_FDCWD, "/", searchFolder|unix.O_DIRECTORY, 0)
	for _, name := range segments(dir) {
		if err != nil {
			break
		}
		parent := fd
		fd, err = openAt(parent, name, searchFolder|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
		_ = unix.Close(parent)
	}
	return fd, err
}

var ErrNotRegular = errors.New("not a regular file")

type TooLargeError struct{ Size int64 }

func (e *TooLargeError) Error() string { return "the file is too large to read" }

func ReadRegular(path string, limit int64) ([]byte, error) {
	folder, err := openFolder(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer unix.Close(folder)
	fd, err := openAt(folder, fsPath(baseName(path)), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, unix.ENXIO) || errors.Is(err, unix.EOPNOTSUPP) {
		return nil, ErrNotRegular
	}
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, unix.EISDIR
	}
	if !info.Mode().IsRegular() {
		return nil, ErrNotRegular
	}
	if info.Size() > limit {
		return nil, &TooLargeError{Size: info.Size()}
	}
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err == nil && int64(len(raw)) > limit {
		return nil, &TooLargeError{Size: int64(len(raw))}
	}
	return raw, err
}

func Replace(tmp, target string, content []byte, mode os.FileMode) error {
	folder, err := openFolder(filepath.Dir(target))
	if err != nil {
		return &os.PathError{Op: "open", Path: tmp, Err: err}
	}
	defer unix.Close(folder)
	from, to := fsPath(baseName(tmp)), fsPath(baseName(target))
	fd, err := openAt(folder, from, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW, uint32(mode.Perm()))
	if err != nil {
		return &os.PathError{Op: "open", Path: tmp, Err: err}
	}
	file := os.NewFile(uintptr(fd), tmp)
	_, err = file.Write(content)
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		if rerr := unix.Renameat(folder, from, folder, to); rerr != nil {
			err = &os.LinkError{Op: "rename", Old: tmp, New: target, Err: rerr}
		}
	}
	if err != nil {
		_ = unix.Unlinkat(folder, from, 0)
	}
	return err
}
