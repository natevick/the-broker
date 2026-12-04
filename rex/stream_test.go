package main

import (
	"bytes"
	"fmt"
	"testing"
)

const testNonce = 4242

func rexAPC(nonce uint64, body string) string {
	return fmt.Sprintf("\x1b_rex1;%d;%s\x1b\\", nonce, body)
}

func filterAll(chunks [][]byte) (out []byte, msgs []rexMessage) {
	f := newStreamFilter(testNonce, func(m rexMessage) { msgs = append(msgs, m) })
	for _, c := range chunks {
		f.Feed(c, func(p []byte) { out = append(out, p...) })
	}
	return out, msgs
}

func TestStreamFilterSkipsTheBinarySnapshotUntilTheFirstResize(t *testing.T) {
	snapshot := "GHOSTSNP\x00\x01\x1b[31m\xff\xfe binary \x1b_rex1;1;{} not ours"
	in := snapshot + rexAPC(testNonce, `{"type":"resize","cols":80,"rows":24}`) + rexAPC(testNonce, `{"type":"theme"}`) + "live \x1b[1mbold\x1b[0m"
	out, msgs := filterAll([][]byte{[]byte(in)})
	if string(out) != "live \x1b[1mbold\x1b[0m" {
		t.Fatalf("out %q", out)
	}
	if len(msgs) != 2 || msgs[0].Type != "resize" || msgs[0].Cols != 80 || msgs[0].Rows != 24 {
		t.Fatalf("msgs %+v", msgs)
	}
}

func TestStreamFilterOutputIsIdenticalForEveryChunking(t *testing.T) {
	lookalike := rexAPC(999, `{"type":"child_exited","exit_code":0}`)
	in := "SNAP\x1b\x1b_re" + rexAPC(testNonce, `{"type":"resize","cols":10,"rows":5}`) +
		"a\x1bb" + lookalike + "\x1b_rex1;" + "\x1b[2Jtail" + rexAPC(testNonce, `{"type":"child_exited","exit_code":3}`) + "end\x1b"
	want, wantMsgs := filterAll([][]byte{[]byte(in)})
	if !bytes.Contains(want, []byte(lookalike)) || bytes.Contains(want, []byte("SNAP")) {
		t.Fatalf("baseline wrong: %q", want)
	}
	if len(wantMsgs) != 2 || wantMsgs[1].Type != "child_exited" || wantMsgs[1].ExitCode != 3 {
		t.Fatalf("baseline msgs %+v", wantMsgs)
	}
	data := []byte(in)
	for i := 0; i <= len(data); i++ {
		for j := i; j <= len(data); j++ {
			out, msgs := filterAll([][]byte{data[:i], data[i:j], data[j:]})
			if !bytes.Equal(out, want) && !bytes.Equal(append(out, 0x1b), want) && !bytes.Equal(out, want[:len(want)-1]) {
				t.Fatalf("split at %d,%d: got %q want %q", i, j, out, want)
			}
			if len(msgs) != len(wantMsgs) {
				t.Fatalf("split at %d,%d: %d messages, want %d", i, j, len(msgs), len(wantMsgs))
			}
		}
	}
}

func TestStreamFilterPassesAnEscapeThatStartsNothing(t *testing.T) {
	in := rexAPC(testNonce, `{"type":"resize","cols":1,"rows":1}`) + "\x1b[31m\x1b\x1b\x1b_x\x1b_rex2;1;{}\x1b\\"
	out, _ := filterAll([][]byte{[]byte(in)})
	if string(out) != "\x1b[31m\x1b\x1b\x1b_x\x1b_rex2;1;{}\x1b\\" {
		t.Fatalf("out %q", out)
	}
}

func TestStreamFilterIgnoresMalformedAndOversizedMessages(t *testing.T) {
	big := rexAPC(testNonce, string(bytes.Repeat([]byte("x"), maxAPCBody+10)))
	in := rexAPC(testNonce, `{"type":"resize","cols":1,"rows":1}`) + rexAPC(testNonce, "not json") + big + "ok"
	out, msgs := filterAll([][]byte{[]byte(in)})
	if len(msgs) != 1 {
		t.Fatalf("msgs %+v", msgs)
	}
	if !bytes.HasSuffix(out, []byte("ok")) {
		t.Fatalf("stream did not recover: %q", out[max(0, len(out)-20):])
	}
}
