package main

import (
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"broker/internal/aws"
	"broker/internal/config"
	"broker/internal/jscompat"
	"broker/internal/policy"
)

var (
	tmpSuffix    = regexp.MustCompile(`\.tmp\.\d+`)
	awsScriptDir = ".diff-aws."
)

type awsLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *awsLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range strings.Split(strings.TrimSuffix(string(p), "\n"), "\n") {
		l.lines = append(l.lines, line)
	}
	return len(p), nil
}

func (l *awsLines) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.lines
	l.lines = nil
	return out
}

type awsStub struct {
	mu       sync.Mutex
	root     string
	raw      bool
	answer   *jscompat.Object
	requests []any
	mints    []any
}

func (s *awsStub) control(name string) string {
	data, _ := os.ReadFile(filepath.Join(s.root, "ctl", name))
	return jscompat.DecodeUTF8(data)
}

func (s *awsStub) portal(req *http.Request) (*http.Response, error) {
	query := req.URL.Query()
	token := jscompat.DecodeUTF8([]byte(req.Header.Get("x-amz-sso_bearer_token")))
	region := strings.TrimSuffix(strings.TrimPrefix(req.URL.Host, "portal.sso."), ".amazonaws.com")
	record := object(
		"tool", "aws-mint", "roleName", jscompat.DecodeUTF8([]byte(query.Get("role_name"))), "accountId", jscompat.DecodeUTF8([]byte(query.Get("account_id"))),
		"ssoRegion", region, "accessToken", token,
	)
	if s.raw {
		record = object("tool", "portal", "method", req.Method, "url", strings.ReplaceAll(req.URL.String(), s.root, "<root>"), "headers", object("x-amz-sso_bearer_token", token))
	}
	s.mu.Lock()
	s.mints = append(s.mints, record)
	s.mu.Unlock()
	if rc := strings.TrimSpace(s.control("rc")); rc != "" && rc != "0" {
		failure, _ := jscompat.Marshal(object("message", s.control("err")))
		return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader(failure)), Header: http.Header{}}, nil
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(s.control("out"))), Header: http.Header{}}, nil
}

func (s *awsStub) takeMints() []any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.mints
	s.mints = nil
	return out
}

func (s *awsStub) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.HasPrefix(req.URL.Host, "portal.sso.") {
		return s.portal(req)
	}
	body, _ := io.ReadAll(req.Body)
	s.mu.Lock()
	s.requests = append(s.requests, object(
		"url", req.URL.String(), "method", req.Method, "contentType", req.Header.Get("Content-Type"), "body", string(body),
	))
	answer := s.answer
	s.mu.Unlock()
	if thrown, ok := answer.Get("throw"); ok {
		return nil, errors.New(jscompat.ToString(thrown))
	}
	status, _ := answer.Get("status")
	text, _ := answer.Get("text")
	code, _ := status.(float64)
	return &http.Response{StatusCode: int(code), Body: io.NopCloser(strings.NewReader(textOf(text))), Header: http.Header{}}, nil
}

func (s *awsStub) take() []any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.requests
	s.requests = nil
	if out == nil {
		return []any{}
	}
	return out
}

func awsSha1Name(s string) string {
	sum := sha1.Sum(jscompat.ToUTF8(s))
	return hex.EncodeToString(sum[:]) + ".json"
}

func awsCacheName(name string) string {
	if rest, ok := strings.CutPrefix(name, "sha1:"); ok {
		return awsSha1Name(rest)
	}
	return name
}

func awsRecords(root string, agent func(string) string) []any {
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
		record := object("tool", read(n, "tool"), "args", args, "env", stringList(envs))
		if _, err := os.Stat(filepath.Join(rec, strconv.Itoa(n)+".stdin")); err == nil {
			record.Set("stdin", strings.TrimSpace(read(n, "stdin")))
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

func awsProfileObject(p *aws.Profile) any {
	if p == nil {
		return nil
	}
	o := object("name", p.Name, "accountId", p.AccountID, "roleName", p.RoleName)
	if p.Region != nil {
		o.Set("region", *p.Region)
	}
	o.Set("sessionName", p.SessionName)
	if p.StartURL != nil {
		o.Set("startUrl", *p.StartURL)
	}
	o.Set("ssoRegion", p.SSORegion)
	return o
}

func awsSessionObject(s *aws.SSOSession) any {
	if s == nil {
		return nil
	}
	o := object("name", s.Name)
	if s.StartURL != nil {
		o.Set("startUrl", *s.StartURL)
	}
	if s.SSORegion != nil {
		o.Set("ssoRegion", *s.SSORegion)
	}
	return o
}

func awsDeviceCodeObject(dc *aws.DeviceCode) any {
	if dc == nil {
		return nil
	}
	return object("verificationUrl", dc.VerificationURL, "userCode", dc.UserCode)
}

func awsWrite(path, content string, mode os.FileMode) error {
	if err := os.WriteFile(path, jscompat.ToUTF8(content), mode); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

const randomAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

func awsTempDir(cwd string) (string, error) {
	for {
		suffix := make([]byte, 6)
		random := make([]byte, 6)
		if _, err := rand.Read(random); err != nil {
			return "", err
		}
		for i, b := range random {
			suffix[i] = randomAlphabet[int(b)%len(randomAlphabet)]
		}
		dir := filepath.Join(cwd, awsScriptDir+string(suffix))
		err := os.Mkdir(dir, 0o755)
		if err == nil {
			return dir, nil
		}
		if !os.IsExist(err) {
			return "", err
		}
	}
}

func awsControl(root string, ctl *jscompat.Object) {
	if ctl == nil {
		return
	}
	for _, key := range ctl.Keys() {
		file := filepath.Join(root, "ctl", key)
		v, _ := ctl.Get(key)
		if v == nil {
			_ = os.Remove(file)
		} else {
			_ = os.WriteFile(file, jscompat.ToUTF8(jscompat.ToString(v)), 0o644)
		}
	}
}

func awsScript(args []any) (any, error) {
	setup := orEmptyObject(scriptObject(args[0]))
	steps, _ := args[1].([]any)
	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	raw, err := awsTempDir(cwd)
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
	for _, dir := range []string{"bin", "ctl", "rec", "aws/sso/cache", "run"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			return nil, err
		}
	}
	if err := copyFile(filepath.Join("test", "diff", "fakebin", "aws"), filepath.Join(root, "bin", "aws"), 0o755); err != nil {
		return nil, err
	}

	agent := func(s string) string {
		return tmpSuffix.ReplaceAllString(strings.ReplaceAll(strings.ReplaceAll(s, root, "<root>"), repoDir(), "<repo>"), ".tmp.<pid>")
	}
	env := map[string]string{
		"PATH": root + "/bin:/usr/bin:/bin", "HOME": root, "AWS_HOME": root + "/aws", "AWS_CONFIG_FILE": root + "/aws/config",
		"AWS_SSO_CACHE_DIR": root + "/aws/sso/cache", "AWS_BIN": root + "/bin/aws",
	}
	if v, ok := setup.Get("env"); ok {
		changes := scriptObject(v)
		for _, k := range changes.Keys() {
			value, _ := changes.Get(k)
			if value == nil {
				delete(env, k)
			} else {
				env[k] = strings.ReplaceAll(jscompat.ToString(value), "<root>", root)
			}
		}
	}
	cfg, err := config.Load(func(k string) (string, bool) { v, ok := env[k]; return v, ok }, root, root)
	if err != nil {
		return nil, err
	}

	cacheDir := root + "/aws/sso/cache"
	configPath := root + "/aws/config"
	putConfig := func(v any) error {
		if text, ok := v.(string); ok {
			return awsWrite(configPath, text, 0o644)
		}
		_ = os.Remove(configPath)
		return nil
	}
	putCache := func(name string, content any) error {
		file := filepath.Join(cacheDir, awsCacheName(name))
		text, isText := content.(string)
		switch {
		case !isText:
			return os.RemoveAll(file)
		case text == "<dir>":
			return os.MkdirAll(file, 0o755)
		}
		return awsWrite(file, text, 0o600)
	}
	if v, ok := setup.Get("config"); ok {
		if err := putConfig(v); err != nil {
			return nil, err
		}
	}
	if v, ok := setup.Get("files"); ok {
		files := scriptObject(v)
		for _, name := range files.Keys() {
			content, _ := files.Get(name)
			if err := putCache(name, content); err != nil {
				return nil, err
			}
		}
	}
	if v, ok := setup.Get("ctl"); ok {
		awsControl(root, scriptObject(v))
	}

	clock := 1_800_000_000_000.0
	if v, ok := setup.Get("clock"); ok {
		clock, _ = v.(float64)
	}
	logs := &awsLines{}
	rawTransport, _ := setup.Get("rawTransport")
	stub := &awsStub{root: root, raw: rawTransport == true, answer: object("status", 500.0, "text", "{}")}
	mgr := aws.New(aws.Options{
		ConfigFile:     cfg.AwsConfigFile,
		SSOCacheDir:    cfg.AwsSSOCacheDir,
		Bin:            cfg.AwsBin,
		TimeoutMs:      cfg.AwsTimeoutMs,
		LoginTimeoutMs: cfg.AwsLoginTimeout,
		Getenv:         func(k string) string { return env[k] },
		Home:           func() string { return root },
		Now:            func() float64 { return clock },
		Stderr:         logs,
		HTTP:           &http.Client{Transport: stub},
	})

	var engine *policy.Engine
	policySeq := 0
	results := []any{}
	for _, raw := range steps {
		step, _ := raw.([]any)
		kind, _ := step[0].(string)
		arg := func(i int) any { return stepArg(step, i+1) }
		var value any
		switch kind {
		case "config":
			if err := putConfig(arg(0)); err != nil {
				return nil, err
			}
		case "cache":
			if err := putCache(textOf(arg(0)), arg(1)); err != nil {
				return nil, err
			}
		case "ctl":
			awsControl(root, scriptObject(arg(0)))
		case "clock":
			clock, _ = arg(0).(float64)
		case "advance":
			delta, _ := arg(0).(float64)
			clock += delta
		case "fetch":
			stub.mu.Lock()
			stub.answer = scriptObject(arg(0))
			stub.mu.Unlock()
		case "loginToken":
			control := jscompat.NewObject()
			control.Set("login.token", arg(1))
			control.Set("login.tokenpath", filepath.Join(cacheDir, awsSha1Name(textOf(arg(0)))))
			awsControl(root, control)
		case "policy":
			file := filepath.Join(root, "run", "policy-"+strconv.Itoa(policySeq)+".yaml")
			policySeq++
			if err := awsWrite(file, textOf(arg(0)), 0o644); err != nil {
				return nil, err
			}
			engine = policy.NewEngine(file, logs)
			value = object("lint", float64(len(engine.LintErrors())))
		case "gate":
			command := engine.Evaluate(policy.Line(textOf(arg(0))), policy.CredentialRequest{})
			tier := policy.Allow
			if profile, ok := arg(1).(string); ok {
				tier = engine.EvaluateAwsProfile(profile)
			}
			value = object("command", string(command), "tier", string(tier), "effective", string(policy.Strictest(command, tier)))
		case "profiles":
			list := []any{}
			for _, p := range mgr.ListProfiles() {
				list = append(list, awsProfileObject(p))
			}
			value = list
		case "resolve":
			value = awsProfileObject(mgr.ResolveProfile(textOf(arg(0))))
		case "identity":
			if account, role, ok := aws.Identity(cfg.AwsConfigFile)(textOf(arg(0))); ok {
				value = object("accountId", account, "roleName", role)
			}
		case "session":
			value = awsSessionObject(mgr.ResolveSSOSession(textOf(arg(0))))
		case "sessions":
			value = stringList(mgr.ListSSOSessions())
		case "describe":
			if p := mgr.ResolveProfile(textOf(arg(0))); p != nil {
				value = aws.Describe(p)
			} else {
				value = object("unresolved", true)
			}
		case "mint":
			profile := mgr.ResolveProfile(textOf(arg(0)))
			if profile == nil {
				value = object("unresolved", true)
				break
			}
			creds, mintErr := mgr.MintFor(profile)
			if mintErr == nil {
				value = object("creds", creds)
				break
			}
			var awsErr *aws.Error
			if errors.As(mintErr, &awsErr) {
				message := agent(awsErr.Message)
				if prefix := "aws sso get-role-credentials failed for '" + profile.Name + "': "; !stub.raw && strings.HasPrefix(message, prefix) {
					message = prefix + "<transport failure>"
				}
				result := object("error", message, "kind", "aws")
				if awsErr.Profile != nil {
					result.Set("profile", *awsErr.Profile)
				}
				value = result
			} else {
				value = object("error", agent(mintErr.Error()), "kind", "other")
			}
		case "flush":
			value = object("dropped", float64(mgr.FlushCache()))
		case "expiry":
			session := mgr.ResolveSSOSession(textOf(arg(0)))
			if session == nil {
				value = object("unresolved", true)
			} else if at := mgr.SessionExpiry(session); at != nil {
				value = *at
			}
		case "login":
			session := mgr.ResolveSSOSession(textOf(arg(0)))
			if session == nil {
				value = object("unresolved", true)
				break
			}
			delivered := []any{}
			refuse := arg(1) == "throw"
			res := mgr.SSOLogin(session, func(dc aws.DeviceCode) error {
				if refuse {
					return errors.New("delivery refused")
				}
				delivered = append(delivered, awsDeviceCodeObject(&dc))
				return nil
			})
			result := object("refreshed", res.Refreshed, "exitCode", float64(res.ExitCode), "message", agent(res.Message))
			if res.ExpiresAt != nil {
				result.Set("expiresAt", *res.ExpiresAt)
			}
			value = object("result", result, "delivered", delivered)
		case "cachefile":
			if data, readErr := os.ReadFile(filepath.Join(cacheDir, awsCacheName(textOf(arg(0))))); readErr == nil {
				value = agent(jscompat.DecodeUTF8(data))
			}
		case "stat":
			if info, statErr := os.Stat(filepath.Join(cacheDir, awsCacheName(textOf(arg(0))))); statErr == nil {
				value = strconv.FormatInt(int64(info.Mode().Perm()), 8)
			}
		case "lscache":
			entries, _ := os.ReadDir(cacheDir)
			names := []string{}
			for _, e := range entries {
				names = append(names, e.Name())
			}
			sort.Strings(names)
			value = stringList(names)
		default:
			return nil, errors.New("unknown step " + kind)
		}
		calls := append(awsRecords(root, agent), stub.takeMints()...)
		lines := []any{}
		for _, line := range logs.take() {
			lines = append(lines, agent(line))
		}
		results = append(results, object("value", value, "calls", calls, "requests", stub.take(), "logs", lines))
	}
	return results, nil
}

func init() {
	registry["awsScript"] = awsScript
	registry["awsParseDeviceCode"] = func(args []any) (any, error) {
		text, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		return awsDeviceCodeObject(aws.ParseDeviceCode(text)), nil
	}
	registry["awsRedactDeviceCode"] = func(args []any) (any, error) {
		text, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		return aws.RedactDeviceCode(text), nil
	}
}
