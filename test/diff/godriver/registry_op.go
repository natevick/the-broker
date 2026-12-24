package main

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"broker/internal/config"
	"broker/internal/hostexec"
	"broker/internal/jscompat"
	"broker/internal/op"
)

var (
	refsDir       = regexp.MustCompile(`broker-refs-[A-Za-z0-9]+`)
	stateWarning  = regexp.MustCompile(`(?s)^(\[op\] read-count state (?:unreadable, starting empty|write failed)): .*$`)
	execScriptDir = ".diff-exec."
)

type warnings struct {
	mu    sync.Mutex
	lines []string
}

func (w *warnings) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines = append(w.lines, strings.TrimSuffix(string(p), "\n"))
	return len(p), nil
}

func copyFile(from, to string, mode os.FileMode) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	if err := os.WriteFile(to, data, mode); err != nil {
		return err
	}
	return os.Chmod(to, mode)
}

func writeScriptFiles(root string, wrapper bool) error {
	for _, dir := range []string{"bin", "ctl", "rec", "etc/curlhome", "empty-cwd", "tmp", "run"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			return err
		}
	}
	for _, dir := range []string{"etc", "etc/curlhome", "empty-cwd"} {
		if err := os.Chmod(filepath.Join(root, dir), 0o755); err != nil {
			return err
		}
	}
	for _, tool := range []string{"op", "sudo"} {
		if err := copyFile(filepath.Join("test", "diff", "fakebin", tool), filepath.Join(root, "bin", tool), 0o755); err != nil {
			return err
		}
	}
	files := []string{"etc/curlhome/.curlrc", "etc/gitconfig", "runner.py"}
	if wrapper {
		files = append(files, "umask-exec")
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(root, f), []byte("x"), 0o644); err != nil {
			return err
		}
		if err := os.Chmod(filepath.Join(root, f), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func splitNul(text string) []string {
	if text == "" {
		return []string{}
	}
	parts := strings.Split(text, "\x00")
	return parts[:len(parts)-1]
}

func collectRecords(root string, agent func(string) string) []any {
	rec := filepath.Join(root, "rec")
	entries, _ := os.ReadDir(rec)
	var ids []int
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".tool"); ok {
			n, _ := strconv.Atoi(name)
			ids = append(ids, n)
		}
	}
	sort.Ints(ids)
	read := func(n int, ext string) string {
		data, _ := os.ReadFile(filepath.Join(rec, strconv.Itoa(n)+"."+ext))
		return jscompat.DecodeUTF8(data)
	}
	out := []any{}
	for _, n := range ids {
		args := []any{}
		for _, a := range splitNul(read(n, "args")) {
			args = append(args, agent(a))
		}
		envs := []string{}
		for _, e := range splitNul(read(n, "env")) {
			envs = append(envs, agent(e))
		}
		sort.Strings(envs)
		record := object("tool", read(n, "tool"), "args", args, "env", stringList(envs), "cwd", agent(strings.TrimSpace(read(n, "cwd"))))
		if _, err := os.Stat(filepath.Join(rec, strconv.Itoa(n)+".envfile")); err == nil {
			record.Set("envfile", agent(read(n, "envfile")))
		}
		out = append(out, record)
	}
	for _, e := range entries {
		if e.Name() != "count" {
			_ = os.Remove(filepath.Join(rec, e.Name()))
		}
	}
	return out
}

func controlFiles(root string, ctl *jscompat.Object) {
	if ctl == nil {
		return
	}
	for _, key := range ctl.Keys() {
		file := filepath.Join(root, "ctl", key)
		v, _ := ctl.Get(key)
		if v == nil {
			_ = os.Remove(file)
		} else {
			_ = os.WriteFile(file, []byte(jscompat.ToString(v)), 0o644)
		}
	}
}

func fsStep(root string, args []any) {
	op, path := args[0].(string), filepath.Join(root, args[1].(string))
	arg := ""
	if len(args) > 2 {
		arg, _ = args[2].(string)
	}
	switch op {
	case "chmod":
		mode, _ := strconv.ParseUint(arg, 8, 32)
		_ = os.Chmod(path, os.FileMode(mode))
	case "rm":
		_ = os.RemoveAll(path)
	case "write":
		_ = os.WriteFile(path, []byte(arg), 0o644)
	case "mkdir":
		_ = os.MkdirAll(path, 0o755)
	case "symlink":
		_ = os.Symlink(filepath.Join(root, arg), path)
	}
}

func settleError(err error, agent func(string) string) any {
	var opErr *op.Error
	var secretErr *op.SecretResolveError
	switch {
	case errors.As(err, &opErr):
		return object("error", agent(err.Error()), "kind", "op")
	case errors.As(err, &secretErr):
		return object("error", agent(err.Error()), "kind", "secret")
	case err.Error() == "Invalid time value":
		return object("error", err.Error(), "kind", "other")
	}
	return object("error", "<engine message>", "kind", "other")
}

func orEmptyObject(o *jscompat.Object) *jscompat.Object {
	if o == nil {
		return jscompat.NewObject()
	}
	return o
}

func scriptObject(v any) *jscompat.Object {
	o, _ := v.(*jscompat.Object)
	return o
}

func textOf(v any) string {
	s, _ := v.(string)
	return s
}

func textList(v any) []string {
	list, _ := v.([]any)
	out := make([]string, len(list))
	for i, item := range list {
		out[i], _ = item.(string)
	}
	return out
}

func execScript(args []any) (any, error) {
	setup := orEmptyObject(scriptObject(args[0]))
	steps, _ := args[1].([]any)
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	raw, err := os.MkdirTemp(cwd, execScriptDir)
	if err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(raw)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(root)
	if err := os.Chmod(root, 0o755); err != nil {
		return nil, err
	}
	wrapper := true
	if v, ok := setup.Get("wrapper"); ok && v == false {
		wrapper = false
	}
	if err := writeScriptFiles(root, wrapper); err != nil {
		return nil, err
	}

	agent := func(s string) string {
		return refsDir.ReplaceAllString(strings.ReplaceAll(strings.ReplaceAll(s, root, "<root>"), repoDir(), "<repo>"), "broker-refs-<rand>")
	}
	warning := func(s string) string { return stateWarning.ReplaceAllString(agent(s), "$1: <engine message>") }
	sub := func(v any) any {
		if s, ok := v.(string); ok {
			return strings.ReplaceAll(s, "<root>", root)
		}
		return v
	}
	env := jscompat.NewObject()
	for _, kv := range [][2]string{
		{"PATH", root + "/bin:/usr/bin:/bin"}, {"HOME", root}, {"TMPDIR", root + "/tmp"}, {"OP_PATH", root + "/bin/op"},
		{"BROKER_HOST_ETC", root + "/etc"}, {"BROKER_RUNNER_PY", root + "/runner.py"}, {"BROKER_UMASK_WRAPPER", root + "/umask-exec"},
		{"BROKER_HOST_OWNER_UID", strconv.Itoa(os.Getuid())}, {"OP_READ_STATE_PATH", root + "/state.json"},
	} {
		env.Set(kv[0], kv[1])
	}
	apply := func(changes *jscompat.Object) {
		if changes == nil {
			return
		}
		for _, k := range changes.Keys() {
			v, _ := changes.Get(k)
			if v == nil {
				env.Delete(k)
			} else {
				env.Set(k, sub(v))
			}
		}
	}
	if v, ok := setup.Get("env"); ok {
		apply(scriptObject(v))
	}
	if v, ok := setup.Get("ctl"); ok {
		controlFiles(root, scriptObject(v))
	}
	clock := 1_800_000_000_000.0
	if v, ok := setup.Get("clock"); ok {
		clock, _ = v.(float64)
	}
	lookup := func(key string) (string, bool) {
		v, ok := env.Get(key)
		s, _ := v.(string)
		return s, ok
	}
	cfg, err := config.Load(lookup, cwd, root)
	if err != nil {
		return nil, err
	}
	environ := []string{}
	for _, k := range env.Keys() {
		v, _ := env.Get(k)
		environ = append(environ, k+"="+v.(string))
	}
	warned := &warnings{}
	ops := op.New(cfg, environ, warned)
	ops.Now = func() float64 { return clock }
	host := hostexec.New(cfg, ops, filepath.Join(root, "empty-cwd"))
	host.Now = ops.Now

	results := []any{}
	for _, raw := range steps {
		step := raw.([]any)
		kind, a := step[0].(string), step[1:]
		var value any
		profile := func(name string) (op.Profile, bool) { return ops.GetProfile(name) }
		switch kind {
		case "env":
			apply(scriptObject(a[0]))
		case "clock":
			clock = a[0].(float64)
		case "advance":
			clock += a[0].(float64)
		case "ctl":
			controlFiles(root, scriptObject(a[0]))
		case "fs":
			fsStep(root, a)
		case "profiles":
			var got any
			var canon any
			if len(a) > 0 {
				if p, ok := profile(textOf(a[0])); ok {
					got = object("name", p.Name, "account", p.Account, "token", p.Token, "envId", p.EnvID)
				}
				canon = op.Canon(textOf(a[0]))
			}
			value = object("list", stringList(ops.ListProfiles()), "got", got, "canon", canon)
		case "read":
			p, ok := profile(textOf(a[0]))
			if !ok {
				value = object("noProfile", true)
				break
			}
			envOut, err := ops.ReadEnvironment(p)
			if err != nil {
				value = settleError(err, agent)
			} else {
				value = object("env", envOut)
			}
		case "resolve":
			values, err := ops.ResolveSecrets(textOf(a[0]), textOf(a[1]), orEmptyObject(scriptObject(a[2])))
			if err != nil {
				value = settleError(err, agent)
			} else {
				value = object("values", values)
			}
		case "reserve":
			if err := ops.ReserveOpCall(textOf(a[0]), textOf(a[1])); err != nil {
				value = settleError(err, agent)
			} else {
				value = object("reserved", true)
			}
		case "cooldown":
			pattern := op.AnyRateLimit
			if len(a) > 2 && a[2] == "op" {
				pattern = op.ReportedByOp
			}
			ops.StartCooldownIfRateLimited(textOf(a[0]), textOf(a[1]), pattern)
		case "drop":
			value = object("dropped", float64(ops.DropHeldReads()))
		case "fallback":
			ops.NoteSecretFallback()
		case "fresh":
			value = object("fresh", ops.NeedsFreshResolve(orEmptyObject(scriptObject(a[0]))))
		case "mask":
			value = object("masked", op.MaskSecretValues(textOf(a[0]), textList(a[1])))
		case "status":
			value = ops.Status()
		case "state":
			data, err := os.ReadFile(filepath.Join(root, "state.json"))
			if err != nil {
				value = object("state", nil)
			} else {
				value = object("state", agent(jscompat.DecodeUTF8(data)))
			}
		case "exec":
			opts := orEmptyObject(nil)
			if len(a) > 1 {
				opts = orEmptyObject(scriptObject(a[1]))
			}
			get := func(key string) any { v, _ := opts.Get(key); return v }
			res, err := host.Exec(textList(a[0]), hostexec.Options{
				Refs: scriptObject(get("refs")), OpToken: textOf(get("opToken")), OpAccount: textOf(get("opAccount")),
				Env: scriptObject(get("env")), IsolatedHome: get("isolatedHome") == true,
			})
			if err != nil {
				value = object("rejected", true)
			} else {
				value = object("exitCode", float64(res.ExitCode), "stdout", agent(res.Stdout), "stderr", agent(res.Stderr))
			}
		case "execRoot":
			res := host.ExecRoot(textOf(a[0]), textList(a[1]), textList(a[2]))
			value = object("exitCode", float64(res.ExitCode), "stdout", agent(res.Stdout), "stderr", agent(res.Stderr))
		default:
			return nil, errors.New("unknown step " + kind)
		}
		calls := collectRecords(root, agent)
		if value == nil && len(calls) == 0 {
			results = append(results, nil)
		} else {
			results = append(results, object("value", value, "calls", calls))
		}
	}
	lines := []string{}
	warned.mu.Lock()
	for _, l := range warned.lines {
		lines = append(lines, warning(l))
	}
	warned.mu.Unlock()
	return object("steps", results, "warned", stringList(lines)), nil
}

func init() {
	registry["execScript"] = execScript
	registry["opCanon"] = func(args []any) (any, error) {
		s, err := str(args, 0)
		return op.Canon(s), err
	}
	registry["opLoadProfiles"] = func(args []any) (any, error) {
		env := orEmptyObject(scriptObject(args[0]))
		environ := []string{}
		for _, k := range env.Keys() {
			v, _ := env.Get(k)
			environ = append(environ, k+"="+textOf(v))
		}
		reg := op.LoadProfiles(environ)
		names := make([]string, 0, len(reg.Profiles))
		for name := range reg.Profiles {
			names = append(names, name)
		}
		sort.Slice(names, func(i, j int) bool { return less16(names[i], names[j]) })
		profiles := []any{}
		for _, name := range names {
			p := reg.Profiles[name]
			profiles = append(profiles, object("name", p.Name, "account", p.Account, "token", p.Token, "envId", p.EnvID))
		}
		return object("profiles", profiles, "warnings", stringList(reg.Warnings)), nil
	}
}

func less16(a, b string) bool {
	ua, ub := jscompat.Units(a), jscompat.Units(b)
	for i := 0; i < len(ua) && i < len(ub); i++ {
		if ua[i] != ub[i] {
			return ua[i] < ub[i]
		}
	}
	return len(ua) < len(ub)
}
