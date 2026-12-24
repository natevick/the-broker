package writeguard

import "golang.org/x/sys/unix"

const searchFolder = unix.O_PATH

func deniedRoots() []string { return denyRoots }

func fold(s string) string { return s }

func aliasPrefix(path string) bool { return false }
