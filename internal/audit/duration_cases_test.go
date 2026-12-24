package audit

import (
	"context"
	"io"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"broker/internal/jscompat"
)

func TestCaseCommandResultDurationAndStreams(t *testing.T) {
	long := func(letter string) *string {
		s := strings.Repeat(letter, 1200)
		return &s
	}
	field := func(o *jscompat.Object, key string) any {
		v, has := o.Get(key)
		if !has {
			return Unset
		}
		return v
	}
	slow := CommandResult(2, long("a"), long("b"), 1_000, 2_500)
	stdout, _ := field(slow, "stdout").(string)
	stderr, _ := field(slow, "stderr").(string)
	if stdout != strings.Repeat("a", 1000) || stderr != strings.Repeat("b", 1000) {
		t.Errorf("stdout and stderr are capped at 1000: %d %d", len(stdout), len(stderr))
	}
	empty := ""
	if d := field(CommandResult(0, &empty, &empty, math.NaN(), 1_000), "durationMs"); d != 0.0 {
		t.Errorf("a non-finite start records 0: %v", d)
	}
	kept := CommandResult(7, &empty, &empty, 0, 10)
	if field(kept, "exitCode") != 7 || field(kept, "stdout") != "" || field(kept, "stderr") != "" || field(kept, "durationMs") != 10.0 {
		t.Errorf("an empty capture is kept and the exit code stays: %v", kept.Keys())
	}
	bare := CommandResult(0, nil, nil, 0, 5)
	if field(bare, "stdout") != Unset || field(bare, "stderr") != Unset || field(bare, "durationMs") != 5.0 {
		t.Errorf("omitted streams stay omitted: %v", bare.Keys())
	}
}

func TestCaseAFollowerReceivesTheDurationOnTheEncodedLine(t *testing.T) {
	l := NewLogger(filepath.Join(t.TempDir(), "audit.jsonl"), io.Discard)
	seen := ""
	l.Follow(func(line string) { seen = line })
	stdout, stderr := "ok", ""
	l.Log(context.Background(), Plain("t", 1, "ls", "allow", "Allowed by policy rule", "normal").
		Set("result", CommandResult(0, &stdout, &stderr, 0, 1_200)))
	if want := `"result":{"exitCode":0,"durationMs":1200,"stdout":"ok","stderr":""}}`; !strings.HasSuffix(seen, want) {
		t.Errorf("a follower receives the duration on the encoded line: %s", seen)
	}
}
