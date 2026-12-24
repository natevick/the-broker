package childproc

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func script(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRunCapturesBothStreamsAndPassesExactlyTheGivenEnvironment(t *testing.T) {
	tool := script(t, `echo out; echo err >&2; echo "$FOO|$HOME|$(pwd -P)"`)
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	res := Run(Spec{File: tool, Env: []string{"FOO=bar"}, Dir: dir})
	if res.Failed || res.Stdout != "out\nbar||"+dir+"\n" || res.Stderr != "err\n" {
		t.Errorf("%+v", res)
	}
}

func TestRunReportsFailureTheWayExecFileDoes(t *testing.T) {
	tool := script(t, `echo nope >&2; exit 3`)
	res := Run(Spec{File: tool, Args: []string{"a", "b c"}, Env: []string{}})
	if !res.Failed || res.ExitCode != 3 || res.Message != "Command failed: "+tool+" a b c\nnope\n" {
		t.Errorf("%+v", res)
	}
}

func TestRunMapsASignalDeathToExitCodeOne(t *testing.T) {
	res := Run(Spec{File: script(t, `kill -9 $$`), Env: []string{}})
	if res.ExitCode != 1 || !res.Signaled {
		t.Errorf("%+v", res)
	}
}

func TestRunNamesASpawnFailureLikeNode(t *testing.T) {
	res := Run(Spec{File: "definitely-not-installed", Env: []string{"PATH=/usr/bin:/bin"}})
	if res.ExitCode != 127 || res.Message != "spawn definitely-not-installed ENOENT" || res.SpawnErr == nil {
		t.Errorf("%+v", res)
	}
	if res := Run(Spec{File: "/bin/sh", Dir: "/definitely/not/here", Env: []string{}}); res.Message != "spawn /bin/sh ENOENT" {
		t.Errorf("a missing cwd reads the same way: %+v", res)
	}
}

func TestRunSearchesTheChildsPathNotTheParents(t *testing.T) {
	tool := script(t, `echo found`)
	res := Run(Spec{File: filepath.Base(tool), Env: []string{"PATH=" + filepath.Dir(tool)}})
	if res.Stdout != "found\n" {
		t.Errorf("%+v", res)
	}
	t.Setenv("PATH", filepath.Dir(tool))
	if res := Run(Spec{File: filepath.Base(tool), Env: []string{"PATH=/usr/bin:/bin"}}); res.SpawnErr == nil {
		t.Errorf("the parent's PATH is not consulted: %+v", res)
	}
}

func TestRunKillsAtTheTimeoutAndEnforcesTheBufferLimit(t *testing.T) {
	started := time.Now()
	res := Run(Spec{File: script(t, `sleep 30`), Env: []string{"PATH=/usr/bin:/bin"}, Timeout: 100 * time.Millisecond})
	if !res.Failed || !res.Signaled || time.Since(started) > 5*time.Second {
		t.Errorf("%+v", res)
	}
	big := Run(Spec{File: script(t, `yes x`), Env: []string{"PATH=/usr/bin:/bin"}, MaxBuffer: 1000})
	if big.Message != "stdout maxBuffer length exceeded" || len(big.Stdout) != 1000 {
		t.Errorf("%q %d", big.Message, len(big.Stdout))
	}
}

func TestStdinIsAnOpenPipeUnlessIgnored(t *testing.T) {
	tool := script(t, `if [ -p /dev/stdin ]; then echo pipe; elif [ -c /dev/stdin ]; then echo null; else echo other; fi`)
	for stdin, want := range map[Stdin]string{StdinOpenPipe: "pipe", StdinIgnore: "null"} {
		if res := Run(Spec{File: tool, Env: []string{"PATH=/usr/bin:/bin"}, Stdin: stdin}); strings.TrimSpace(res.Stdout) != want {
			t.Errorf("stdin %d: %+v", stdin, res)
		}
	}
}

func TestOutputIsDecodedAsUTF8WithReplacement(t *testing.T) {
	res := Run(Spec{File: script(t, `printf 'a\377b'`), Env: []string{}})
	if res.Stdout != "a\uFFFDb" {
		t.Errorf("%q", res.Stdout)
	}
}

func TestALoneSurrogateInArgvAndEnvironmentReachesTheChildAsOneReplacementCharacter(t *testing.T) {
	tool := script(t, `printf '%s|%s' "$1" "$V" | od -An -tx1 | tr -d ' \n'`)
	res := Run(Spec{File: tool, Args: []string{"a\xed\xa0\x80b"}, Env: []string{"V=\xed\xa0\x80"}})
	want := "61" + "efbfbd" + "62" + "7c" + "efbfbd"
	if res.Failed || res.Stdout != want {
		t.Errorf("got %q (%+v), want %q", res.Stdout, res, want)
	}
}

func TestRunWritesTheInputToTheChildsStdinAndLeavesItOutOfArgv(t *testing.T) {
	tool := script(t, `cat; echo "|$#"`)
	res := Run(Spec{File: tool, Env: []string{"PATH=/usr/bin:/bin"}, Stdin: StdinOpenPipe, Input: []byte("secret-line\n")})
	if res.Failed || res.Stdout != "secret-line\n|0\n" {
		t.Errorf("%+v", res)
	}
}

func TestRunInputIsSafeWhenTheChildNeverReadsIt(t *testing.T) {
	big := make([]byte, 1<<20)
	res := Run(Spec{File: script(t, `exit 0`), Env: []string{"PATH=/usr/bin:/bin"}, Stdin: StdinOpenPipe, Input: big})
	if res.Failed || res.ExitCode != 0 {
		t.Errorf("%+v", res)
	}
}

func TestStartGivesTheChildAWritableStdinOnlyWhenAsked(t *testing.T) {
	tool := script(t, `if [ -p /dev/stdin ]; then read line; echo "got:$line"; else echo null; fi`)
	var mu sync.Mutex
	var out string
	collect := func(chunk []byte) {
		mu.Lock()
		defer mu.Unlock()
		out += string(chunk)
	}
	piped, err := Start(StreamSpec{File: tool, Env: []string{"PATH=/usr/bin:/bin"}, Stdin: true, OnStdout: collect})
	if err != nil {
		t.Fatal(err)
	}
	if err := piped.WriteStdinAndClose([]byte("4/code\n")); err != nil {
		t.Fatal(err)
	}
	if piped.Wait() != 0 {
		t.Error("the child exits 0 after reading its line")
	}
	mu.Lock()
	if out != "got:4/code\n" {
		t.Errorf("%q", out)
	}
	out = ""
	mu.Unlock()
	closed, err := Start(StreamSpec{File: tool, Env: []string{"PATH=/usr/bin:/bin"}, OnStdout: collect})
	if err != nil {
		t.Fatal(err)
	}
	if closed.WriteStdinAndClose([]byte("x")) == nil {
		t.Error("a child started without Stdin has nothing to write to")
	}
	closed.Wait()
	mu.Lock()
	defer mu.Unlock()
	if out != "null\n" {
		t.Errorf("stdin stays /dev/null by default: %q", out)
	}
}

type closedByTheExit struct{ *os.File }

func (c closedByTheExit) Write(data []byte) (int, error) {
	n, err := c.File.Write(data)
	_ = c.File.Close()
	return n, err
}

func TestADeliveredLineIsNotAFailureWhenTheChildExitsBeforeStdinIsClosed(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	child := &Child{stdin: closedByTheExit{w}}
	if err := child.WriteStdinAndClose([]byte("4/code\n")); err != nil {
		t.Errorf("the child read the line and exited, so the write succeeded: %v", err)
	}
	got := make([]byte, 16)
	if n, _ := r.Read(got); string(got[:n]) != "4/code\n" {
		t.Errorf("%q", got[:n])
	}
}

func TestALineThatNeverReachedTheChildIsAFailure(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Close()
	if (&Child{stdin: w}).WriteStdinAndClose([]byte("x\n")) == nil {
		t.Error("nobody can read this pipe")
	}
	if (&Child{stdin: w}).WriteStdinAndClose([]byte("x\n")) == nil {
		t.Error("the exit already closed this pipe before the write")
	}
}
