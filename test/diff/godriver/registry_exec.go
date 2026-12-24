package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"broker/internal/approval"
	"broker/internal/config"
	"broker/internal/execdecision"
	"broker/internal/isolation"
	"broker/internal/jscompat"
	"broker/internal/policy"
	"broker/internal/readclass"
	"broker/internal/sudo"
	"broker/internal/writeguard"
)

func objectArg(args []any, i int) (*jscompat.Object, error) {
	if i < len(args) {
		if o, ok := args[i].(*jscompat.Object); ok {
			return o, nil
		}
	}
	return nil, errArgs
}

func stringField(o *jscompat.Object, key string) string {
	if v, ok := o.Get(key); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return "\x00not-a-string"
}

func boolField(o *jscompat.Object, key string) bool {
	v, _ := o.Get(key)
	return v == true
}

func optionalStrings(o *jscompat.Object, key string) ([]string, error) {
	v, ok := o.Get(key)
	if !ok || v == nil {
		return nil, nil
	}
	return stringSlice(v)
}

func execInput(args []any) (execdecision.Input, error) {
	o, err := objectArg(args, 0)
	if err != nil {
		return execdecision.Input{}, err
	}
	return execdecision.Input{
		FileAction:              stringField(o, "fileAction"),
		AwsAction:               stringField(o, "awsAction"),
		Gate:                    stringField(o, "gate"),
		GrantMatch:              boolField(o, "grantMatch"),
		RuntimeAction:           stringField(o, "runtimeAction"),
		Autonomous:              boolField(o, "autonomous"),
		Bypass:                  boolField(o, "bypass"),
		CredentialsNeedApproval: boolField(o, "credentialsNeedApproval"),
		HasApprovalChannel:      boolField(o, "hasApprovalChannel"),
		AutoRead:                boolField(o, "autoRead"),
	}, nil
}

func readRequest(args []any, i int) (readclass.Request, error) {
	var req readclass.Request
	if i >= len(args) || args[i] == nil {
		return req, nil
	}
	o, ok := args[i].(*jscompat.Object)
	if !ok {
		return req, errArgs
	}
	creds, err := optionalStrings(o, "credentials")
	if err != nil {
		return req, err
	}
	req.Credentials = creds
	if v, ok := o.Get("profile"); ok {
		s, isString := v.(string)
		if !isString {
			return req, errArgs
		}
		req.Profile = &s
	}
	if v, ok := o.Get("awsProfile"); ok {
		s, isString := v.(string)
		if !isString {
			return req, errArgs
		}
		req.AwsProfile = s
	}
	req.Root = boolField(o, "root")
	req.PolicyTrustsBare = boolField(o, "policyTrustsBare")
	return req, nil
}

func classObject(c readclass.Class) *jscompat.Object {
	if c.IsRefused() {
		return object("refused", c.Refused)
	}
	return object("prefix", c.Prefix)
}

func site() config.Site {
	s, err := config.LoadSite("test/fixtures/site.json")
	if err != nil {
		fatal("cannot load test/fixtures/site.json: %v", err)
	}
	return s
}

var classifier = readclass.New(site())

func toolObject(t readclass.ToolRule) *jscompat.Object {
	o := object("why", t.Why)
	if t.Refuse {
		o.Set("refuse", true)
	}
	for _, f := range []struct {
		key   string
		value []string
	}{{"creds", t.Creds}, {"profiles", t.Profiles}, {"long", t.Long}, {"start", t.Start}} {
		if f.value != nil {
			o.Set(f.key, stringList(f.value))
		}
	}
	if t.Short != "" {
		o.Set("short", t.Short)
	}
	if t.OutputIsFormat {
		o.Set("outputIsFormat", true)
	}
	if t.OutputFormats != nil {
		o.Set("outputFormats", stringList(t.OutputFormats))
	}
	if t.SingleDashLong {
		o.Set("singleDashLong", true)
	}
	return o
}

func approvalRequest(o *jscompat.Object) (approval.Request, error) {
	var req approval.Request
	req.Root = boolField(o, "root")
	creds, err := optionalStrings(o, "credentials")
	if err != nil {
		return req, err
	}
	req.Credentials = creds
	argv, err := optionalStrings(o, "argv")
	if err != nil {
		return req, err
	}
	req.Argv = argv
	if v, ok := o.Get("aws"); ok {
		if _, isObject := v.(*jscompat.Object); isObject {
			req.AWS = &approval.AWSIdentity{}
		}
	}
	if v, ok := o.Get("allowAlwaysNote"); ok {
		req.AllowAlwaysNote, _ = v.(string)
	}
	if v, ok := o.Get("allowAlwaysRule"); ok {
		req.AllowAlwaysRule, _ = v.(string)
	}
	return req, nil
}

func hostEtc() string {
	if v := os.Getenv("BROKER_HOST_ETC"); v != "" {
		return v
	}
	return "/etc/the-broker"
}

func autoReadScript(args []any) (any, error) {
	if len(args) < 3 {
		return nil, errArgs
	}
	steps, ok := args[0].([]any)
	if !ok {
		return nil, errArgs
	}
	argv, err := stringSlice(args[1])
	if err != nil {
		return nil, err
	}
	req, err := readRequest(args, 2)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "diff-autoread-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "policy.yaml")
	engine := policy.NewEngine(file, nil)
	writes := 0
	for _, raw := range steps {
		step, ok := raw.([]any)
		if !ok {
			return nil, errArgs
		}
		if _, err := scriptStep(engine, file, &writes, step); err != nil {
			return nil, err
		}
	}
	return normalizeResult(classObject(classifier.AutoReadFor(engine, argv, req)), file), nil
}

func unrooted(v any, root string) any {
	switch x := v.(type) {
	case string:
		return jscompat.DecodeUTF8(jscompat.ToUTF8(strings.ReplaceAll(x, root, "@")))
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = unrooted(item, root)
		}
		return out
	case *jscompat.Object:
		out := jscompat.NewObject()
		for _, k := range x.Keys() {
			item, _ := x.Get(k)
			out.Set(k, unrooted(item, root))
		}
		return out
	}
	return v
}

func rooted(v any, root string) any {
	switch x := v.(type) {
	case string:
		if x == "@" {
			return root
		}
		if strings.HasPrefix(x, "@/") {
			return root + x[1:]
		}
		return x
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = rooted(item, root)
		}
		return out
	}
	return v
}

func buildTree(root string, tree []any) error {
	for _, raw := range tree {
		entry, ok := raw.([]any)
		if !ok || len(entry) < 2 {
			return errArgs
		}
		kind, _ := entry[0].(string)
		rel, ok := entry[1].(string)
		if !ok {
			return errArgs
		}
		target := string(jscompat.ToUTF8(root + "/" + rel))
		switch kind {
		case "dir":
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case "file":
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			content := ""
			if len(entry) > 2 {
				content, _ = entry[2].(string)
			}
			if err := os.WriteFile(target, jscompat.ToUTF8(content), 0o644); err != nil {
				return err
			}
		case "link":
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			dest, _ := rooted(entry[2], root).(string)
			if err := os.Symlink(string(jscompat.ToUTF8(dest)), target); err != nil {
				return err
			}
		default:
			return errArgs
		}
	}
	return nil
}

func decisionObject(d writeguard.Decision) *jscompat.Object {
	if d.OK {
		return object("ok", true)
	}
	return object("ok", false, "status", float64(d.Status), "error", d.Error)
}

func guardCall(call []any) (any, error) {
	if len(call) == 0 {
		return nil, errArgs
	}
	fn, _ := call[0].(string)
	args := call[1:]
	switch fn {
	case "resolveDest":
		p, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		d, err := writeguard.ResolveDest(p)
		if err != nil {
			return nil, err
		}
		return object("realPath", d.RealPath, "exists", d.Exists), nil
	case "commandTouchesBoundary":
		argv, err := argvArg(args, 0)
		if err != nil {
			return nil, err
		}
		cwd, err := str(args, 1)
		if err != nil {
			return nil, err
		}
		brokerDir, err := str(args, 2)
		if err != nil {
			return nil, err
		}
		hit, found := writeguard.CommandTouchesBoundary(argv, cwd, brokerDir)
		return nullableString(hit, found), nil
	case "parseAllowRoots":
		raw := ""
		if len(args) > 0 && args[0] != nil {
			s, err := str(args, 0)
			if err != nil {
				return nil, err
			}
			raw = s
		}
		return stringList(writeguard.ParseAllowRoots(raw)), nil
	case "touchesBoundary":
		p, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		brokerDir, err := str(args, 1)
		return writeguard.TouchesBoundary(p, brokerDir), err
	case "checkWritePath":
		return checkWritePath(args)
	}
	return nil, errArgs
}

func checkWritePath(args []any) (any, error) {
	realPath, err := str(args, 0)
	if err != nil {
		return nil, err
	}
	brokerDir, err := str(args, 1)
	if err != nil {
		return nil, err
	}
	roots, err := argvArg(args, 2)
	if err != nil {
		return nil, err
	}
	return decisionObject(writeguard.CheckWritePath(realPath, brokerDir, roots)), nil
}

func guardTree(args []any) (any, error) {
	if len(args) < 3 {
		return nil, errArgs
	}
	tree, ok := args[0].([]any)
	if !ok {
		return nil, errArgs
	}
	calls, ok := args[2].([]any)
	if !ok {
		return nil, errArgs
	}
	made, err := os.MkdirTemp("", "diff-guard-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(made)
	root, err := filepath.EvalSymlinks(made)
	if err != nil {
		return nil, err
	}
	if err := buildTree(root, tree); err != nil {
		return nil, err
	}
	savedHome, hadHome := os.LookupEnv("HOME")
	savedCwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = os.Chdir(savedCwd)
		if hadHome {
			os.Setenv("HOME", savedHome)
		} else {
			os.Unsetenv("HOME")
		}
	}()
	if home, isString := args[1].(string); isString {
		os.Setenv("HOME", rooted(home, root).(string))
	} else {
		os.Unsetenv("HOME")
	}
	if err := os.Chdir(root); err != nil {
		return nil, err
	}
	results := []any{}
	for _, raw := range calls {
		call, ok := raw.([]any)
		if !ok {
			return nil, errArgs
		}
		call = rooted(call, root).([]any)
		result, err := guardCall(call)
		if err != nil {
			result = object("threw", true)
		}
		results = append(results, result)
	}
	return unrooted(results, root), nil
}

func init() {
	registry["decideExec"] = func(args []any) (any, error) {
		in, err := execInput(args)
		if err != nil {
			return nil, err
		}
		d := execdecision.Decide(in)
		if d.Via == "" {
			return object("outcome", d.Outcome), nil
		}
		return object("outcome", d.Outcome, "via", d.Via), nil
	}
	registry["execConsultsGrant"] = func(args []any) (any, error) {
		in, err := execInput(args)
		return execdecision.ConsultsGrant(in), err
	}

	registry["execControlCharError"] = func(args []any) (any, error) {
		argv, err := argvArg(args, 0)
		if err != nil {
			return nil, err
		}
		reason, refused := sudo.ExecControlCharError(argv)
		return nullableString(reason, refused), nil
	}
	registry["execIntakeError"] = func(args []any) (any, error) {
		req, err := objectArg(args, 0)
		if err != nil {
			return nil, err
		}
		reason, refused := sudo.ExecIntakeError(req)
		return nullableString(reason, refused), nil
	}
	registry["sudoRequestError"] = func(args []any) (any, error) {
		req, err := objectArg(args, 0)
		if err != nil {
			return nil, err
		}
		reason, refused := sudo.RequestError(req)
		return nullableString(reason, refused), nil
	}
	registry["sudoGate"] = func(args []any) (any, error) {
		o, err := objectArg(args, 0)
		if err != nil {
			return nil, err
		}
		g := sudo.Gate(sudo.GateInput{
			Mode:         stringField(o, "mode"),
			Autonomous:   boolField(o, "autonomous"),
			PolicyAction: stringField(o, "policyAction"),
			HasChannel:   boolField(o, "hasChannel"),
		})
		if g.Next == "ask" {
			return object("next", g.Next), nil
		}
		return object("next", g.Next, "status", float64(g.Status), "error", g.Error, "decision", g.Decision), nil
	}
	registry["resolvedPolicyForms"] = func(args []any) (any, error) {
		resolved, err := argvArg(args, 0)
		if err != nil {
			return nil, err
		}
		out := []any{}
		for _, form := range sudo.ResolvedPolicyForms(resolved) {
			out = append(out, stringList(form))
		}
		return out, nil
	}
	registry["parseResolvedArgv"] = func(args []any) (any, error) {
		stdout, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		argv := sudo.ParseResolvedArgv(stdout)
		return tokensOrNull(argv), nil
	}

	registry["allowAlwaysRefusedMessage"] = func(args []any) (any, error) {
		detail, err := str(args, 0)
		return approval.AllowAlwaysRefusedMessage(detail), err
	}
	registry["offersAllowAlways"] = func(args []any) (any, error) {
		o, err := objectArg(args, 0)
		if err != nil {
			return nil, err
		}
		req, err := approvalRequest(o)
		return approval.OffersAllowAlways(req), err
	}
	registry["annotateAllowAlways"] = func(args []any) (any, error) {
		o, err := objectArg(args, 0)
		if err != nil {
			return nil, err
		}
		mode, err := str(args, 1)
		if err != nil {
			return nil, err
		}
		req, err := approvalRequest(o)
		if err != nil {
			return nil, err
		}
		out := approval.AnnotateAllowAlways(req, func(argv []string) policy.Commit {
			return policy.CommitAllowAlways(argv, installerFor(mode))
		})
		return object(
			"allowAlwaysNote", nullableString(out.AllowAlwaysNote, out.AllowAlwaysNote != ""),
			"allowAlwaysRule", nullableString(out.AllowAlwaysRule, out.AllowAlwaysRule != ""),
		), nil
	}
	registry["decisionFor"] = func(args []any) (any, error) {
		decision := ""
		if len(args) > 0 && args[0] != nil {
			s, err := str(args, 0)
			if err != nil {
				return nil, err
			}
			decision = s
		}
		d, ok := approval.DecisionFor(decision, len(args) > 1 && args[1] == true)
		return nullableString(string(d), ok), nil
	}

	registry["isolationMode"] = func(args []any) (any, error) {
		ref, err := num(args, 0)
		if err != nil {
			return nil, err
		}
		injected, err := num(args, 1)
		if err != nil {
			return nil, err
		}
		return string(isolation.ModeFor(int(ref), int(injected), len(args) > 2 && args[2] == true)), nil
	}
	registry["runnerIsolation"] = func(args []any) (any, error) {
		cmd, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		emptyDir, err := str(args, 1)
		if err != nil {
			return nil, err
		}
		mode, err := str(args, 2)
		if err != nil {
			return nil, err
		}
		runnerHome, err := str(args, 3)
		if err != nil {
			return nil, err
		}
		r := isolation.RunnerIsolation(cmd, emptyDir, isolation.Mode(mode), runnerHome, hostEtc())
		return object("freshDirs", stringList(r.FreshDirs), "env", stringList(r.Env)), nil
	}

	registry["runnerArgv"] = func(args []any) (any, error) {
		wrapper, err := argvArg(args, 0)
		if err != nil {
			return nil, err
		}
		iso, err := objectArg(args, 1)
		if err != nil {
			return nil, err
		}
		cmd, err := str(args, 2)
		if err != nil {
			return nil, err
		}
		rest, err := argvArg(args, 3)
		if err != nil {
			return nil, err
		}
		fresh, _ := iso.Get("freshDirs")
		env, _ := iso.Get("env")
		runner := isolation.Runner{FreshDirs: textSlice(fresh), Env: textSlice(env)}
		return stringList(isolation.RunnerArgv(wrapper, runner, cmd, rest)), nil
	}
	registry["hostFilesFor"] = func(args []any) (any, error) {
		mode, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		frontEnd, err := str(args, 1)
		if err != nil {
			return nil, err
		}
		runnerPy, err := str(args, 2)
		if err != nil {
			return nil, err
		}
		return stringList(isolation.HostFilesFor(isolation.Mode(mode), frontEnd, runnerPy, hostEtc())), nil
	}
	registry["hostIsolationProblem"] = hostIsolationProblemProbe

	registry["readOnlyReason"] = func(args []any) (any, error) {
		argv, err := argvArg(args, 0)
		if err != nil {
			return nil, err
		}
		req, err := readRequest(args, 1)
		if err != nil {
			return nil, err
		}
		return classObject(classifier.ReadOnlyReason(argv, req)), nil
	}
	registry["autoReadScript"] = autoReadScript
	registry["optionFreeArgv"] = func(args []any) (any, error) {
		argv, err := argvArg(args, 0)
		return stringList(readclass.OptionFreeArgv(argv)), err
	}
	registry["awsAllowlistRefusal"] = func(args []any) (any, error) {
		service, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		op, err := str(args, 1)
		if err != nil {
			return nil, err
		}
		reason, refused := readclass.AWSAllowlistRefusal(service, op)
		return nullableString(reason, refused), nil
	}
	registry["readTools"] = func(args []any) (any, error) {
		out := []any{}
		for _, t := range classifier.Tools() {
			out = append(out, []any{t.Name, toolObject(t)})
		}
		return out, nil
	}
	registry["awsAutoReadVerbs"] = func(args []any) (any, error) {
		out := []any{}
		for _, v := range readclass.AWSAutoReadVerbs() {
			out = append(out, []any{v.Service, stringList(v.Verbs)})
		}
		return out, nil
	}

	registry["touchesBoundary"] = func(args []any) (any, error) { return guardCall(append([]any{"touchesBoundary"}, args...)) }
	registry["checkWritePath"] = checkWritePath
	registry["guardTree"] = guardTree
}

func textSlice(v any) []string {
	list, _ := v.([]any)
	out := make([]string, len(list))
	for i, item := range list {
		out[i], _ = item.(string)
	}
	return out
}

var uidText = regexp.MustCompile(`uid \d+, not \d+`)

func hostIsolationProblemProbe(args []any) (any, error) {
	entries, _ := args[0].([]any)
	offset, err := num(args, 1)
	if err != nil {
		return nil, err
	}
	raw, err := os.MkdirTemp("", "diff-hostfiles-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(raw)
	dir, err := filepath.EvalSymlinks(raw)
	if err != nil {
		return nil, err
	}
	files := []string{}
	for _, e := range entries {
		entry := e.([]any)
		name, kind := entry[0].(string), entry[1].(string)
		mode := ""
		if len(entry) > 2 {
			mode, _ = entry[2].(string)
		}
		target := filepath.Join(dir, name)
		switch kind {
		case "file":
			if mode == "" {
				mode = "644"
			}
			parsed, _ := strconv.ParseUint(mode, 8, 32)
			if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
				return nil, err
			}
			if err := os.Chmod(target, os.FileMode(parsed)); err != nil {
				return nil, err
			}
		case "dir":
			if err := os.Mkdir(target, 0o755); err != nil {
				return nil, err
			}
		case "symlink":
			if mode == "" {
				mode = "f"
			}
			if err := os.Symlink(filepath.Join(dir, mode), target); err != nil {
				return nil, err
			}
		}
		files = append(files, target)
	}
	problem, found := isolation.HostIsolationProblem(files, float64(os.Getuid())+offset)
	if !found {
		return nil, nil
	}
	problem = strings.ReplaceAll(problem, dir, "<dir>")
	return uidText.ReplaceAllString(problem, "uid <uid>, not <owner>"), nil
}
