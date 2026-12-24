package hostexec

import (
	"errors"
	"os"
	"strings"
	"sync"
	"time"

	"broker/internal/childproc"
	"broker/internal/config"
	"broker/internal/isolation"
	"broker/internal/jscompat"
	"broker/internal/op"
)

const hostCheckTTLMs = 5_000

type Result struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

type Options struct {
	Refs         *jscompat.Object
	OpToken      string
	OpAccount    string
	Env          *jscompat.Object
	IsolatedHome bool
	NoInput      bool
	Timeout      time.Duration
}

type hostCheck struct {
	at      float64
	problem string
}

type HostExec struct {
	Now func() float64

	cfg      *config.Config
	ops      *op.Manager
	emptyCwd string
	prefix   []string

	mu     sync.Mutex
	checks map[isolation.Mode]hostCheck
}

func New(cfg *config.Config, ops *op.Manager, emptyCwd string) *HostExec {
	h := &HostExec{
		Now:      func() float64 { return float64(time.Now().UnixMilli()) },
		cfg:      cfg,
		ops:      ops,
		emptyCwd: emptyCwd,
		prefix:   []string{},
		checks:   map[isolation.Mode]hostCheck{},
	}
	if _, err := os.Stat(cfg.UmaskWrapper); err == nil {
		h.prefix = []string{cfg.UmaskWrapper}
	}
	return h
}

func (h *HostExec) Prefix() []string { return h.prefix }

func (h *HostExec) hostProblem(mode isolation.Mode) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.Now()
	if cached, ok := h.checks[mode]; ok && now-cached.at < hostCheckTTLMs {
		return cached.problem
	}
	problem, _ := isolation.HostIsolationProblem(isolation.HostFilesFor(mode, h.cfg.UmaskWrapper, h.cfg.RunnerPy, h.cfg.HostEtc), h.cfg.HostOwnerUID)
	h.checks[mode] = hostCheck{at: now, problem: problem}
	return problem
}

func (h *HostExec) baseEnv() *jscompat.Object {
	env := jscompat.NewObject()
	env.Set("PATH", h.cfg.Base.Path)
	env.Set("HOME", h.cfg.Base.Home)
	return env
}

func mergeEnv(layers ...*jscompat.Object) *jscompat.Object {
	out := jscompat.NewObject()
	for _, layer := range layers {
		if layer == nil {
			continue
		}
		for _, key := range layer.Keys() {
			v, _ := layer.Get(key)
			out.Set(key, v)
		}
	}
	return out
}

func envList(env *jscompat.Object) []string {
	list := make([]string, 0, env.Len())
	for _, key := range env.Keys() {
		v, _ := env.Get(key)
		text, _ := v.(string)
		list = append(list, string(jscompat.ToUTF8(key+"="+text)))
	}
	return list
}

func argList(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = string(jscompat.ToUTF8(a))
	}
	return out
}

func hasNul(values []string) bool {
	for _, v := range values {
		if strings.IndexByte(v, 0) >= 0 {
			return true
		}
	}
	return false
}

func (h *HostExec) spawn(file string, args []string, env *jscompat.Object, cwd string, stdin childproc.Stdin, timeout time.Duration) Result {
	res := childproc.Run(childproc.Spec{File: file, Args: argList(args), Env: envList(env), Dir: cwd, Stdin: stdin, Timeout: timeout})
	if res.SpawnErr != nil {
		return Result{ExitCode: 127, Stderr: res.Message}
	}
	return Result{ExitCode: res.ExitCode, Stdout: res.Stdout, Stderr: res.Stderr}
}

func refused(message string) Result {
	return Result{ExitCode: 126, Stderr: "refused to spawn: " + message}
}

func orEmpty(o *jscompat.Object) *jscompat.Object {
	if o == nil {
		return jscompat.NewObject()
	}
	return o
}

func (h *HostExec) Exec(argv []string, opts Options) (Result, error) {
	if len(argv) == 0 || argv[0] == "" {
		return Result{ExitCode: 127, Stderr: "empty command"}, nil
	}
	cmd, args := argv[0], argv[1:]
	cwd, problem := VerifyPinnedCwd(h.emptyCwd)
	if problem != "" {
		return refused(problem), nil
	}
	refs := orEmpty(opts.Refs)
	injected := orEmpty(opts.Env)
	refKeys, injectedKeys := refs.Keys(), injected.Keys()
	mode := isolation.ModeFor(len(refKeys), len(injectedKeys), opts.IsolatedHome)
	if missing := h.hostProblem(mode); missing != "" {
		return refused(missing), nil
	}
	iso := isolation.RunnerIsolation(cmd, cwd, mode, h.cfg.RunnerHome, h.cfg.HostEtc)
	runnerCommand := isolation.RunnerArgv(h.prefix, iso, cmd, args)
	if hasNul(argv) || hasNul(runnerCommand) || hasNul(envList(mergeEnv(h.baseEnv(), injected))) {
		return Result{}, errors.New("The argument must be a string without null bytes")
	}
	credKeys := strings.Join(append(append([]string{}, refKeys...), injectedKeys...), ",")
	if hasNul([]string{credKeys}) {
		return Result{}, errors.New("The argument must be a string without null bytes")
	}

	if len(refKeys) > 0 && opts.OpToken != "" {
		if h.ops.SecretHoldTTL() == 0 || h.ops.NeedsFreshResolve(refs) {
			return h.runUnderOp(refs, injected, opts, cwd, runnerCommand, credKeys)
		}
		secrets, err := h.ops.ResolveSecrets(opts.OpAccount, opts.OpToken, refs)
		if err != nil {
			var fallback *op.SecretResolveError
			if errors.As(err, &fallback) {
				h.ops.NoteSecretFallback()
				h.ops.Warn("[op] held-secret resolve failed, falling back to op run: " + fallback.Message)
				return h.runUnderOp(refs, injected, opts, cwd, runnerCommand, credKeys)
			}
			return refused(err.Error()), nil
		}
		values := []string{}
		for _, key := range secrets.Keys() {
			v, _ := secrets.Get(key)
			text, _ := v.(string)
			values = append(values, text)
		}
		sudoArgs := append([]string{"-n", "--preserve-env=" + credKeys, "-u", h.cfg.RunnerUser, "--"}, runnerCommand...)
		res := h.spawn("sudo", sudoArgs, mergeEnv(h.baseEnv(), injected, secrets), cwd, childproc.StdinOpenPipe, opts.Timeout)
		res.Stdout = op.MaskSecretValues(res.Stdout, values)
		res.Stderr = op.MaskSecretValues(res.Stderr, values)
		return res, nil
	}

	sudoArgs := []string{"-n", "-u", h.cfg.RunnerUser, "--"}
	if len(injectedKeys) > 0 {
		sudoArgs = []string{"-n", "--preserve-env=" + strings.Join(injectedKeys, ","), "-u", h.cfg.RunnerUser, "--"}
	}
	stdin := childproc.StdinOpenPipe
	if opts.NoInput {
		stdin = childproc.StdinIgnore
	}
	return h.spawn("sudo", append(sudoArgs, runnerCommand...), mergeEnv(h.baseEnv(), injected), cwd, stdin, opts.Timeout), nil
}

func (h *HostExec) runUnderOp(refs, injected *jscompat.Object, opts Options, cwd string, runnerCommand []string, credKeys string) (Result, error) {
	if err := h.ops.ReserveOpCall(opts.OpAccount, "this credentialed command"); err != nil {
		return refused(err.Error()), nil
	}
	dir, envFile, err := h.ops.MakeRefsDir()
	if err != nil {
		return Result{ExitCode: 127, Stderr: "temp env-file dir failed: " + childproc.FSMessage(err, "mkdtemp", dir)}, nil
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(envFile, jscompat.ToUTF8(op.RefsFileText(refs)), 0o600); err != nil {
		return Result{ExitCode: 127, Stderr: "temp env-file write failed: " + childproc.FSMessage(err, "open", envFile)}, nil
	}
	opArgv := append([]string{"run", "--env-file=" + envFile, "--", "sudo", "-n", "--preserve-env=" + credKeys, "-u", h.cfg.RunnerUser, "--"}, runnerCommand...)
	tokenEnv := jscompat.NewObject()
	tokenEnv.Set("OP_SERVICE_ACCOUNT_TOKEN", opts.OpToken)
	res := h.spawn(h.cfg.OpPath, opArgv, mergeEnv(h.baseEnv(), injected, tokenEnv), cwd, childproc.StdinOpenPipe, opts.Timeout)
	if res.ExitCode != 0 {
		h.ops.StartCooldownIfRateLimited(opts.OpAccount, res.Stderr, op.ReportedByOp)
	}
	return res, nil
}

func (h *HostExec) ExecRoot(wrapper string, wrapperArgs, argv []string) Result {
	args := append([]string{"-n", "--", wrapper}, wrapperArgs...)
	args = append(append(args, "--"), argv...)
	return h.spawn("sudo", args, h.baseEnv(), "/", childproc.StdinIgnore, 0)
}
