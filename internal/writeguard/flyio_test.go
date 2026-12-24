package writeguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOnlyThePlainRemoteCommandOfAFlyioConsoleIsSkipped(t *testing.T) {
	const remote = "/usr/bin/env PATH=/usr/local/bin:/usr/bin:/bin HOME=/home/svc setpriv --reuid=svc /usr/local/bin/tool status /data/monitor"
	console := func(rest ...string) []string {
		return append([]string{"flyio", "ssh", "console", "-a", "app-one"}, rest...)
	}
	broker, cwd := filepath.Join(t.TempDir(), "broker"), t.TempDir()
	for name, argv := range map[string][]string{
		"-C value":             console("-C", remote),
		"--command value":      console("--command", remote),
		"--command=value":      console("--command=" + remote),
		"-C before -a":         {"flyio", "ssh", "console", "-C", remote, "-a", "app-one"},
		"-C as the first flag": {"flyio", "ssh", "console", "-C", remote},
	} {
		if hit, touched := CommandTouchesBoundary(argv, cwd, broker); touched {
			t.Errorf("%s: refused for %s", name, hit)
		}
	}
	for name, argv := range map[string][]string{
		"a boundary path beside it":        console("--config", "/etc/x", "-C", remote),
		"a boundary path after it":         console("-C", remote, "/usr/x"),
		"the broker folder after it":       console("-C", remote, broker+"/.env"),
		"a boundary path as the app":       {"flyio", "ssh", "console", "-a", "/etc/x", "-C", remote},
		"another command":                  {"cat", "-C", remote},
		"another program's ssh console":    {"fly", "ssh", "console", "-C", remote},
		"sftp":                             {"flyio", "ssh", "sftp", "get", "-C", remote},
		"logs":                             {"flyio", "logs", "-C", remote},
		"flyio by path":                    {"/usr/local/bin/flyio", "ssh", "console", "-C", remote},
		"ssh console later in the line":    {"flyio", "-a", "app-one", "ssh", "console", "-C", remote},
		"consoles":                         {"flyio", "ssh", "consoles", "-C", remote},
		"attached -C beside -C":            console("-C/usr/x", "-C", remote),
		"attached -C":                      console("-C"+remote, remote),
		"two -C":                           console("-C", remote, "-C", remote),
		"a second -C with a plain value":   console("-C", "/etc/x", "-C", "echo hi"),
		"-C and --command":                 console("-C", remote, "--command", remote),
		"--command= and --command":         console("--command="+remote, "--command", remote),
		"-C with nothing after it":         console("/usr/x", "-C"),
		"--command with nothing after it":  console("/usr/x", "--command"),
		"-aC":                              {"flyio", "ssh", "console", "-aC", remote},
		"a value that looks like a flag":   console("-C", "-x", "/usr/x"),
		"such a value that leaves the cwd": console("-C", "-/"+strings.Repeat("../", 40)+"etc/x"),
		"-xC beside -C":                    console("-xC", "v", "-C", remote),
		"--comm":                           console("--comm", remote),
		"--commands":                       console("--commands", remote),
		"-- before":                        console("--", "-C", remote),
		"-- after":                         console("-C", remote, "--"),
		"a flag that could own -C":         {"flyio", "ssh", "console", "-a", "-C", remote},
		"no command flag":                  console("/usr/x"),
	} {
		if _, touched := CommandTouchesBoundary(argv, cwd, broker); !touched {
			t.Errorf("%s: allowed %q", name, argv)
		}
	}
	for _, argv := range [][]string{nil, {"flyio"}, {"flyio", "ssh"}, console("-C", "-a"), console("-C")} {
		if hit, touched := CommandTouchesBoundary(argv, cwd, broker); touched {
			t.Errorf("%q: refused for %s", argv, hit)
		}
	}
	if hit, touched := CommandTouchesBoundary(console("-C", remote), "/etc", broker); !touched || hit != "/etc" {
		t.Errorf("the cwd is still checked: %q %v", hit, touched)
	}
}

func TestOnlyTheExecGateAndTheStartupCheckUseTheConsoleException(t *testing.T) {
	var callers []string
	err := filepath.WalkDir("..", func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for range strings.Count(string(text), "writeguard.CommandTouchesBoundary(") {
			callers = append(callers, filepath.ToSlash(path))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(callers, " ") != "../daemon/daemon.go ../daemon/daemon.go ../daemon/exec.go" {
		t.Errorf("callers of CommandTouchesBoundary: %q", callers)
	}
}
