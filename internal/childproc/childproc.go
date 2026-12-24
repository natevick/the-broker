package childproc

import (
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"broker/internal/jscompat"
)

type Stdin int

const (
	StdinOpenPipe Stdin = iota
	StdinIgnore
)

type Spec struct {
	File      string
	Args      []string
	Env       []string
	Dir       string
	Timeout   time.Duration
	MaxBuffer int
	Stdin     Stdin
	Input     []byte
}

type Result struct {
	ExitCode int
	Signaled bool
	Stdout   string
	Stderr   string
	Message  string
	Failed   bool
	SpawnErr error
}

const defaultSearchPath = "/bin:/usr/bin"

func envValue(env []string, key string) (string, bool) {
	prefix := key + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return entry[len(prefix):], true
		}
	}
	return "", false
}

func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode().Perm()&0o111 != 0
}

func Resolve(file string, env []string) (string, error) {
	if file == "" {
		return "", syscall.ENOENT
	}
	if strings.Contains(file, "/") {
		return file, nil
	}
	search, ok := envValue(env, "PATH")
	if !ok {
		search = defaultSearchPath
	}
	var denied bool
	for _, dir := range strings.Split(search, ":") {
		if dir == "" {
			dir = "."
		}
		candidate := dir + "/" + file
		if executable(candidate) {
			return candidate, nil
		}
		if _, err := os.Stat(candidate); err == nil {
			denied = true
		}
	}
	if denied {
		return "", syscall.EACCES
	}
	return "", syscall.ENOENT
}

type capture struct {
	mu       sync.Mutex
	buf      []byte
	limit    int
	exceeded bool
}

func (c *capture) write(chunk []byte) (exceeded bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.limit > 0 && len(c.buf)+len(chunk) > c.limit {
		c.buf = append(c.buf, chunk[:c.limit-len(c.buf)]...)
		c.exceeded = true
		return true
	}
	c.buf = append(c.buf, chunk...)
	return false
}

func (c *capture) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return jscompat.DecodeUTF8(c.buf)
}

func hasNul(values ...string) bool {
	for _, v := range values {
		if strings.IndexByte(v, 0) >= 0 {
			return true
		}
	}
	return false
}

func encodeAll(values []string) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = string(jscompat.ToUTF8(v))
	}
	return out
}

func Run(spec Spec) Result {
	argv := append([]string{spec.File}, spec.Args...)
	if hasNul(argv...) || hasNul(spec.Env...) || hasNul(spec.Dir) {
		return Result{ExitCode: 127, Failed: true, SpawnErr: errors.New("argument contains a null byte")}
	}
	path, err := Resolve(spec.File, spec.Env)
	if err != nil {
		return spawnFailure(spec.File, err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return spawnFailure(spec.File, err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		return spawnFailure(spec.File, err)
	}
	var inR, inW *os.File
	if spec.Stdin == StdinOpenPipe {
		if inR, inW, err = os.Pipe(); err != nil {
			for _, f := range []*os.File{outR, outW, errR, errW} {
				_ = f.Close()
			}
			return spawnFailure(spec.File, err)
		}
	}
	stdinFile := inR
	if spec.Stdin == StdinIgnore {
		if stdinFile, err = os.Open(os.DevNull); err != nil {
			for _, f := range []*os.File{outR, outW, errR, errW} {
				_ = f.Close()
			}
			return spawnFailure(spec.File, err)
		}
	}
	env := spec.Env
	if env == nil {
		env = []string{}
	}
	proc, err := os.StartProcess(string(jscompat.ToUTF8(path)), encodeAll(argv), &os.ProcAttr{
		Dir:   string(jscompat.ToUTF8(spec.Dir)),
		Env:   encodeAll(env),
		Files: []*os.File{stdinFile, outW, errW},
	})
	_ = outW.Close()
	_ = errW.Close()
	_ = stdinFile.Close()
	if err != nil {
		_ = outR.Close()
		_ = errR.Close()
		if inW != nil {
			_ = inW.Close()
		}
		return spawnFailure(spec.File, err)
	}

	if inW != nil && spec.Input != nil {
		go func(w *os.File, data []byte) {
			_, _ = w.Write(data)
			_ = w.Close()
		}(inW, spec.Input)
	}

	out := &capture{limit: spec.MaxBuffer}
	errOut := &capture{limit: spec.MaxBuffer}
	var killOnce sync.Once
	var killed atomic.Bool
	kill := func() {
		killOnce.Do(func() {
			killed.Store(true)
			_ = proc.Signal(syscall.SIGTERM)
			_ = outR.Close()
			_ = errR.Close()
		})
	}
	var readers sync.WaitGroup
	pump := func(file *os.File, sink *capture) {
		defer readers.Done()
		chunk := make([]byte, 32*1024)
		for {
			n, readErr := file.Read(chunk)
			if n > 0 && sink.write(chunk[:n]) {
				kill()
				return
			}
			if readErr != nil {
				return
			}
		}
	}
	readers.Add(2)
	go pump(outR, out)
	go pump(errR, errOut)

	var timer *time.Timer
	if spec.Timeout > 0 {
		timer = time.AfterFunc(spec.Timeout, kill)
	}
	state, waitErr := proc.Wait()
	readers.Wait()
	if timer != nil {
		timer.Stop()
	}
	_ = outR.Close()
	_ = errR.Close()
	if inW != nil {
		_ = inW.Close()
	}

	result := Result{Stdout: out.text(), Stderr: errOut.text()}
	if waitErr != nil {
		result.ExitCode = 1
		result.Failed = true
		result.Message = waitErr.Error()
		return result
	}
	code := state.ExitCode()
	if code < 0 {
		code = 1
		result.Signaled = true
	}
	result.ExitCode = code
	switch {
	case out.exceeded:
		result.Failed = true
		result.Message = "stdout maxBuffer length exceeded"
	case errOut.exceeded:
		result.Failed = true
		result.Message = "stderr maxBuffer length exceeded"
	case code != 0 || result.Signaled || killed.Load():
		result.Failed = true
		result.Message = "Command failed: " + strings.Join(append([]string{spec.File}, spec.Args...), " ") + "\n" + result.Stderr
	}
	return result
}

func spawnFailure(file string, err error) Result {
	code := "UNKNOWN"
	if name, ok := ErrnoName(err); ok {
		code = name
	}
	spawn := &SpawnError{File: file, Code: code}
	return Result{ExitCode: 127, Failed: true, Message: spawn.Error(), SpawnErr: spawn}
}
