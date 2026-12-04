package main

import "os"

func statPath(p string) (os.FileInfo, error) { return os.Stat(p) }

func mkShortDir(t interface {
	Helper()
	Cleanup(func())
}) (string, error) {
	t.Helper()
	dir, err := os.MkdirTemp("/var/tmp", "brxd")
	if err != nil {
		return "", err
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir, nil
}
