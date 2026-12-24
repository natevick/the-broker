package policy

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"syscall"

	"broker/internal/jscompat"
)

var yamlLineSeparators = map[rune]string{
	0x0085: "U+0085 NEXT LINE",
	0x2028: "U+2028 LINE SEPARATOR",
	0x2029: "U+2029 PARAGRAPH SEPARATOR",
}

func loadYAML(text string) (any, error) {
	for _, r := range text {
		if name, bad := yamlLineSeparators[r]; bad {
			return nil, fmt.Errorf("%s is refused in a policy: the YAML parsers disagree on whether it ends a line", name)
		}
	}
	if hasBareBangToken(text) {
		return nil, errors.New("a bare `!` tag is refused in a policy: the YAML parsers disagree on what it resolves to")
	}
	return jscompat.YAMLLoad(text)
}

func hasBareBangToken(text string) bool {
	runes := []rune(text)
	for i, r := range runes {
		if r != '!' {
			continue
		}
		if i > 0 && !strings.ContainsRune(" \t\r\n,[{", runes[i-1]) {
			continue
		}
		if i+1 == len(runes) || strings.ContainsRune(" \t\r\n,]}", runes[i+1]) {
			return true
		}
	}
	return false
}

var nodeErrnos = map[syscall.Errno][2]string{
	syscall.ENOENT:       {"ENOENT", "no such file or directory"},
	syscall.EACCES:       {"EACCES", "permission denied"},
	syscall.EISDIR:       {"EISDIR", "illegal operation on a directory"},
	syscall.ENOTDIR:      {"ENOTDIR", "not a directory"},
	syscall.ELOOP:        {"ELOOP", "too many symbolic links encountered"},
	syscall.EPERM:        {"EPERM", "operation not permitted"},
	syscall.ENAMETOOLONG: {"ENAMETOOLONG", "name too long"},
}

func NodeFSMessage(err error) string {
	var pathErr *fs.PathError
	if !errors.As(err, &pathErr) {
		return err.Error()
	}
	var errno syscall.Errno
	if !errors.As(pathErr.Err, &errno) {
		return err.Error()
	}
	names, known := nodeErrnos[errno]
	if !known {
		return err.Error()
	}
	if pathErr.Op == "read" {
		return names[0] + ": " + names[1] + ", read"
	}
	return names[0] + ": " + names[1] + ", " + pathErr.Op + " '" + pathErr.Path + "'"
}

func (e *Engine) Path() string { return e.path }

func JoinErrors(errs []string) string { return strings.Join(errs, "; ") }
