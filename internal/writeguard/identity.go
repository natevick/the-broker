package writeguard

import (
	"bytes"
	"io/fs"
	"os"
	"slices"
	"strings"
)

const maxLinks = 255

type anchor struct {
	dir  os.FileInfo
	tail []string
}

func absolute(path string) string {
	if strings.HasPrefix(path, "/") {
		return path
	}
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "/"
	}
	return cwd + "/" + path
}

func join(dir, name string) string { return strings.TrimSuffix(dir, "/") + "/" + name }

func anchorOf(root string) anchor {
	prefix, tail := "/", segments(absolute(root))
	dir, _ := os.Stat(prefix)
	for len(tail) > 0 {
		next := join(prefix, tail[0])
		info, err := os.Stat(fsPath(next))
		if err != nil {
			break
		}
		prefix, dir, tail = next, info, tail[1:]
	}
	for i := range tail {
		tail[i] = fold(tail[i])
	}
	return anchor{dir, tail}
}

func (a anchor) holds(dir os.FileInfo, rest []string) bool {
	sameName := func(want, got string) bool { return want == fold(got) }
	return os.SameFile(a.dir, dir) && len(rest) >= len(a.tail) && slices.EqualFunc(a.tail, rest[:len(a.tail)], sameName)
}

func anchored(path string, anchors []anchor) bool {
	prefix, rest := "/", segments(path)
	for {
		info, err := os.Lstat(fsPath(prefix))
		if err != nil {
			return false
		}
		if slices.ContainsFunc(anchors, func(a anchor) bool { return a.holds(info, rest) }) {
			return true
		}
		if len(rest) == 0 {
			return false
		}
		prefix, rest = join(prefix, rest[0]), rest[1:]
	}
}

func follow(path string) (string, bool) {
	done, absentFrom, links := []byte{}, -1, 0
	for rest := path; rest != ""; {
		var name string
		name, rest, _ = strings.Cut(rest, "/")
		switch name {
		case "", ".":
			continue
		case "..":
			done = done[:max(bytes.LastIndexByte(done, '/'), 0)]
			if len(done) <= absentFrom {
				absentFrom = -1
			}
			continue
		}
		parent := len(done)
		done = append(append(done, '/'), name...)
		if absentFrom >= 0 {
			continue
		}
		next := fsPath(string(done))
		info, err := os.Lstat(next)
		if err != nil {
			absentFrom = parent
			continue
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		links++
		target, err := os.Readlink(next)
		if err != nil || links > maxLinks {
			return "", false
		}
		done = done[:parent]
		if strings.HasPrefix(target, "/") {
			done = done[:0]
		}
		rest = target + "/" + rest
	}
	if len(done) == 0 {
		done = []byte{'/'}
	}
	return string(done), true
}

func anchorsOf(brokerDir string) []anchor {
	anchors := []anchor{}
	for _, root := range append(deniedRoots(), brokerDir) {
		if root != "" && resolve(root) != "/" {
			anchors = append(anchors, anchorOf(root))
		}
	}
	return anchors
}

func isBoundary(path, brokerDir string, anchors []anchor) bool {
	return aliasPrefix(path) || namesBoundary(path, brokerDir) || anchored(path, anchors)
}

func newGuard(brokerDir string) func(string) bool {
	anchors := anchorsOf(brokerDir)
	return func(path string) bool {
		raw := absolute(path)
		lexical := resolve(raw)
		if aliasPrefix(raw) || isBoundary(lexical, brokerDir, anchors) {
			return true
		}
		if real, ok := follow(lexical); ok && isBoundary(real, brokerDir, anchors) {
			return true
		}
		if !slices.Contains(segments(raw), "..") {
			return false
		}
		real, ok := follow(raw)
		return ok && isBoundary(real, brokerDir, anchors)
	}
}
