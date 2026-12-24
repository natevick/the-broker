package isolation

import (
	"os"
	"strconv"
	"strings"
	"syscall"

	"broker/internal/childproc"
	"broker/internal/jscompat"
)

func RunnerArgv(wrapper []string, isolation Runner, cmd string, args []string) []string {
	flags := []string{}
	for _, entry := range isolation.Env {
		flags = append(flags, "--setenv", entry)
	}
	if len(isolation.FreshDirs) > 0 {
		flags = append(flags, "--fresh-dir", strings.Join(isolation.FreshDirs, ","))
	}
	out := append([]string{}, wrapper...)
	if len(flags) == 0 {
		out = append(out, cmd)
		return append(out, args...)
	}
	out = append(out, flags...)
	out = append(out, "--", cmd)
	return append(out, args...)
}

func HostFilesFor(mode Mode, frontEnd, runnerPy, hostEtc string) []string {
	if mode == None {
		return []string{}
	}
	runner := []string{frontEnd, runnerPy}
	if mode == Home {
		return runner
	}
	return append(runner, hostEtc+"/curlhome/.curlrc", hostEtc+"/gitconfig")
}

func HostIsolationProblem(files []string, ownerUID float64) (string, bool) {
	for _, file := range files {
		reason := ""
		info, err := os.Lstat(file)
		if err != nil {
			code, ok := childproc.ErrnoName(err)
			if !ok {
				code = "error"
			}
			reason = "cannot be read (" + code + ")"
		} else if !info.Mode().IsRegular() {
			reason = "is not a regular file"
		} else if uid := info.Sys().(*syscall.Stat_t).Uid; float64(uid) != ownerUID {
			reason = "is owned by uid " + strconv.FormatUint(uint64(uid), 10) + ", not " + jscompat.FormatNumber(ownerUID)
		} else if info.Mode().Perm()&0o022 != 0 {
			reason = "is group- or world-writable"
		}
		if reason != "" {
			return "host isolation not installed: run deploy/install-isolation.sh (" + file + " " + reason + ")", true
		}
	}
	return "", false
}
