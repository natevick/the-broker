package writeguard

import (
	"os"
	"path/filepath"
	"strings"

	"broker/internal/jscompat"
)

const boundaryError = "boundary file \u2014 not writable by the agent, even with approval"

var denyRoots = []string{
	"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib64", "/boot", "/root", "/usr/local/bin", "/etc/systemd", "/lib/systemd",
}

var homeTilde = mustCompile(`^~([^/]+)(\/.*)?$`)

func mustCompile(source string) *jscompat.Regexp {
	re, err := jscompat.Compile(source, "")
	if err != nil {
		panic(err)
	}
	return re
}

type Dest struct {
	RealPath string
	Exists   bool
}

type Decision struct {
	OK     bool
	Status int
	Error  string
}

func fsPath(p string) string { return string(jscompat.ToUTF8(p)) }

func resolve(parts ...string) string {
	resolved := ""
	absolute := false
	for i := len(parts) - 1; i >= 0 && !absolute; i-- {
		p := parts[i]
		if p == "" {
			continue
		}
		if resolved == "" {
			resolved = p
		} else {
			resolved = p + "/" + resolved
		}
		absolute = p[0] == '/'
	}
	if !absolute {
		cwd, err := os.Getwd()
		if err != nil {
			cwd = "/"
		}
		if resolved == "" {
			resolved = cwd
		} else {
			resolved = cwd + "/" + resolved
		}
	}
	return filepath.Clean(resolved)
}

func baseName(abs string) string { return abs[strings.LastIndexByte(abs, '/')+1:] }

func isUnderOrEqual(t, root string) bool {
	r := fold(resolve(root))
	return t == r || strings.HasPrefix(t, r+"/")
}

func segments(p string) []string {
	out := []string{}
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func isBoundaryBasename(base string) bool {
	return strings.HasSuffix(base, ".env") || base == "policy.yaml" || base == "grants.json" || base == "settings.json" || base == ".credentials.json"
}

func ResolveDest(destPath string) (Dest, error) {
	abs := resolve(destPath)
	if _, err := os.Stat(fsPath(abs)); err == nil {
		real, err := filepath.EvalSymlinks(fsPath(abs))
		if err != nil {
			return Dest{}, err
		}
		return Dest{RealPath: real, Exists: true}, nil
	}
	realDir, err := filepath.EvalSymlinks(fsPath(filepath.Dir(abs)))
	if err != nil {
		return Dest{}, err
	}
	return Dest{RealPath: filepath.Join(realDir, baseName(abs)), Exists: false}, nil
}

func TouchesBoundary(p, brokerDir string) bool {
	return isBoundary(resolve(p), brokerDir, anchorsOf(brokerDir))
}

func namesBoundary(p, brokerDir string) bool {
	folded := fold(resolve(p))
	roots := append([]string{brokerDir}, deniedRoots()...)
	for _, root := range roots {
		if root != "" && isUnderOrEqual(folded, root) {
			return true
		}
	}
	segs := segments(folded)
	for i, seg := range segs {
		switch seg {
		case ".ssh", ".gnupg", ".claude", "systemd":
			return true
		case "op", "gh":
			if i > 0 && segs[i-1] == ".config" {
				return true
			}
		}
	}
	return isBoundaryBasename(baseName(folded))
}

func CheckWritePath(realPath, brokerDir string, allowRoots []string) Decision {
	if TouchesBoundary(realPath, brokerDir) {
		return Decision{Status: 403, Error: boundaryError}
	}
	if len(allowRoots) == 0 {
		return Decision{Status: 403, Error: "no write roots configured"}
	}
	for _, root := range allowRoots {
		if exactlyUnderOrEqual(realPath, root) {
			return Decision{OK: true}
		}
	}
	return Decision{Status: 403, Error: "path not in an allowed write root"}
}

func exactlyUnderOrEqual(target, root string) bool {
	t, r := resolve(target), resolve(root)
	return t == r || strings.HasPrefix(t, r+"/")
}

func homeOrRoot() string {
	if home := os.Getenv("HOME"); home != "" {
		return home
	}
	return "/root"
}

type candidate struct{ path, raw string }

func resolveCandidate(arg, cwd string) (candidate, bool) {
	if arg == "" {
		return candidate{}, false
	}
	p, raw := arg, arg
	switch {
	case p == "~":
		p = homeOrRoot()
		raw = p
	case strings.HasPrefix(p, "~/"):
		p, raw = filepath.Join(homeOrRoot(), arg[2:]), homeOrRoot()+"/"+arg[2:]
	case strings.HasPrefix(p, "~"):
		if m := homeTilde.Exec(p); m != nil {
			p = filepath.Join("/home", *m.Groups[1], groupOrEmpty(m.Groups[2]))
			raw = "/home/" + *m.Groups[1] + groupOrEmpty(m.Groups[2])
		}
	}
	if cwd != "" && !strings.HasPrefix(raw, "/") {
		raw = cwd + "/" + raw
	}
	if strings.HasPrefix(p, "/") {
		return candidate{resolve(p), raw}, true
	}
	return candidate{resolve(cwd, p), raw}, true
}

func groupOrEmpty(g *string) string {
	if g == nil {
		return ""
	}
	return *g
}

func CommandTouchesBoundary(argv []string, cwd, brokerDir string) (string, bool) {
	candidates := []candidate{{cwd, cwd}}
	remote := flyioRemoteCommandIndex(argv)
	for i, a := range argv {
		if i == remote {
			continue
		}
		if c, ok := resolveCandidate(a, cwd); ok {
			candidates = append(candidates, c)
		}
	}
	touches := newGuard(brokerDir)
	for _, c := range candidates {
		if touches(c.raw) {
			return c.path, true
		}
	}
	return "", false
}

func ParseAllowRoots(raw string) []string {
	out := []string{}
	if raw == "" {
		return out
	}
	for _, s := range strings.Split(raw, ":") {
		s = jscompat.Trim(s)
		if len(s) == 0 || s[0] != '/' {
			continue
		}
		if real, err := filepath.EvalSymlinks(fsPath(s)); err == nil {
			out = append(out, real)
		} else {
			out = append(out, resolve(s))
		}
	}
	return out
}
