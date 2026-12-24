package main

import (
	"math"
	"os"
	"path/filepath"
	"strconv"

	"broker/internal/config"
	"broker/internal/jscompat"
	"broker/internal/platform"
)

func stringList(items []string) []any {
	out := []any{}
	for _, item := range items {
		out = append(out, item)
	}
	return out
}

func numberList(uids []uint64) []any {
	out := []any{}
	for _, uid := range uids {
		out = append(out, float64(uid))
	}
	return out
}

func statObject(stat platform.StatInfo) *jscompat.Object {
	return object("pid", float64(stat.PID), "comm", stat.Comm, "ppid", float64(stat.PPID), "starttime", float64(stat.StartTime))
}

func withRoot(write func(root string) error) (string, func(), error) {
	root, err := os.MkdirTemp("", "diff-proc-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { os.RemoveAll(root) }
	if err := write(root); err != nil {
		cleanup()
		return "", nil, err
	}
	return root, cleanup, nil
}

func writeUnder(root, rel string, data []byte) error {
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func procReadCase(args []any) (any, error) {
	pid, err := num(args, 0)
	if err != nil {
		return nil, err
	}
	stat, hasStat, err := fileBytes(args, 1)
	if err != nil {
		return nil, err
	}
	cmdline, hasCmdline, err := fileBytes(args, 2)
	if err != nil {
		return nil, err
	}
	exe, hasExe, err := optionalString(args, 3)
	if err != nil {
		return nil, err
	}
	if pid != math.Trunc(pid) || pid <= 0 || pid > 1<<53-1 {
		return jscompat.Undefined{}, nil
	}
	name := strconv.FormatFloat(pid, 'f', -1, 64)
	root, cleanup, err := withRoot(func(root string) error {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			return err
		}
		if hasStat {
			if err := writeUnder(root, name+"/stat", stat); err != nil {
				return err
			}
		}
		if hasCmdline {
			if err := writeUnder(root, name+"/cmdline", cmdline); err != nil {
				return err
			}
		}
		if hasExe {
			return os.Symlink(exe, filepath.Join(root, name, "exe"))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	defer cleanup()
	snap := platform.ReadProcFS(root, int(pid))
	if snap == nil {
		return jscompat.Undefined{}, nil
	}
	return object(
		"pid", float64(snap.PID),
		"comm", snap.Comm,
		"argv0", snap.Argv0(),
		"argv", stringList(snap.Argv),
		"exe", snap.Exe,
		"ppid", float64(snap.PPID),
		"starttime", float64(snap.StartTime),
	), nil
}

func fileCase(rel string, read func(root string) (any, error)) fn {
	return func(args []any) (any, error) {
		data, present, err := fileBytes(args, 0)
		if err != nil {
			return nil, err
		}
		root, cleanup, err := withRoot(func(root string) error {
			if present {
				return writeUnder(root, rel, data)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		defer cleanup()
		return read(root)
	}
}

func expectedUIDsCase(args []any) (any, error) {
	env, hasEnv, err := optionalString(args, 0)
	if err != nil {
		return nil, err
	}
	passwd, hasPasswd, err := fileBytes(args, 1)
	if err != nil {
		return nil, err
	}
	lookup := func(key string) (string, bool) {
		switch key {
		case "BROKER_CALLER_UIDS":
			return env, hasEnv
		case "BROKER_SITE_CONFIG":
			return "/nonexistent/site.json", true
		}
		return "", false
	}
	cfg, err := config.Load(lookup, "/", "/")
	if err != nil {
		return nil, err
	}
	text := jscompat.DecodeUTF8(passwd)
	uids := cfg.ExpectedUIDs(func(name string) (uint64, bool) {
		if !hasPasswd {
			return 0, false
		}
		return platform.ParsePasswdUID(text, name)
	})
	return numberList(uids), nil
}

func init() {
	registry["parseStat"] = func(args []any) (any, error) {
		text, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		stat, ok := platform.ParseStat(text)
		if !ok {
			return jscompat.Undefined{}, nil
		}
		return statObject(stat), nil
	}
	registry["parseUptimeTicks"] = func(args []any) (any, error) {
		text, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		ticks, ok := platform.ParseUptimeTicks(text)
		if !ok {
			return jscompat.Undefined{}, nil
		}
		return float64(ticks), nil
	}
	registry["cgroupUnit"] = func(args []any) (any, error) {
		raw, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		unit, ok := platform.CgroupUnit(raw)
		if !ok {
			return jscompat.Undefined{}, nil
		}
		return unit, nil
	}
	registry["readBootId"] = fileCase("sys/kernel/random/boot_id", func(root string) (any, error) {
		id, err := platform.ReadBootIDFS(root)
		if err != nil {
			return jscompat.Undefined{}, nil
		}
		return id, nil
	})
	registry["readUptimeTicks"] = fileCase("uptime", func(root string) (any, error) {
		ticks, err := platform.ReadUptimeTicksFS(root)
		if err != nil {
			return jscompat.Undefined{}, nil
		}
		return float64(ticks), nil
	})
	registry["readProc"] = procReadCase
	registry["loadExpectedUids"] = expectedUIDsCase
}
