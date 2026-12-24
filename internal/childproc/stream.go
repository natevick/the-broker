package childproc

import (
	"errors"
	"io"
	"os"
	"sync"
	"syscall"

	"broker/internal/jscompat"
)

type StreamSpec struct {
	File     string
	Args     []string
	Env      []string
	Dir      string
	Stdin    bool
	OnStdout func([]byte)
	OnStderr func([]byte)
}

type Child struct {
	proc    *os.Process
	done    chan struct{}
	code    int
	readers sync.WaitGroup
	stdin   io.WriteCloser
}

func Start(spec StreamSpec) (*Child, error) {
	argv := append([]string{spec.File}, spec.Args...)
	if hasNul(argv...) || hasNul(spec.Env...) || hasNul(spec.Dir) {
		return nil, errors.New("argument contains a null byte")
	}
	path, err := Resolve(spec.File, spec.Env)
	if err != nil {
		return nil, spawnFailure(spec.File, err).SpawnErr
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return nil, spawnFailure(spec.File, err).SpawnErr
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		_ = outR.Close()
		_ = outW.Close()
		return nil, spawnFailure(spec.File, err).SpawnErr
	}
	var inR, inW *os.File
	stdinFile, err := os.Open(os.DevNull)
	if spec.Stdin && err == nil {
		_ = stdinFile.Close()
		inR, inW, err = os.Pipe()
		stdinFile = inR
	}
	if err != nil {
		for _, f := range []*os.File{outR, outW, errR, errW} {
			_ = f.Close()
		}
		return nil, spawnFailure(spec.File, err).SpawnErr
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
		return nil, spawnFailure(spec.File, err).SpawnErr
	}

	child := &Child{proc: proc, done: make(chan struct{})}
	if inW != nil {
		child.stdin = inW
	}
	pump := func(file *os.File, sink func([]byte)) {
		defer child.readers.Done()
		defer file.Close()
		chunk := make([]byte, 64*1024)
		for {
			n, readErr := file.Read(chunk)
			if n > 0 && sink != nil {
				sink(append([]byte(nil), chunk[:n]...))
			}
			if readErr != nil {
				return
			}
		}
	}
	child.readers.Add(2)
	go pump(outR, spec.OnStdout)
	go pump(errR, spec.OnStderr)
	go func() {
		state, waitErr := proc.Wait()
		if child.stdin != nil {
			_ = child.stdin.Close()
		}
		child.readers.Wait()
		child.code = -1
		if waitErr == nil {
			child.code = state.ExitCode()
		}
		close(child.done)
	}()
	return child, nil
}

func (c *Child) Pid() int { return c.proc.Pid }

func (c *Child) WriteStdinAndClose(data []byte) error {
	if c.stdin == nil {
		return errors.New("the child has no stdin pipe")
	}
	_, err := c.stdin.Write(data)
	if closeErr := c.stdin.Close(); err == nil && !errors.Is(closeErr, os.ErrClosed) {
		err = closeErr
	}
	return err
}

func (c *Child) Signal(sig syscall.Signal) {
	_ = c.proc.Signal(sig)
}

func (c *Child) Wait() int {
	<-c.done
	return c.code
}
