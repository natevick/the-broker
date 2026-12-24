package hostexec

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"broker/internal/jscompat"
	"broker/internal/op"
)

const secretOpScript = `#!/bin/sh
echo "$*" >> "%OPLOG%"
mode="$(cat "%CTRL%")"
[ "$1" = "run" ] || exit 9
envfile="${2#--env-file=}"
if [ "$3" != "--no-masking" ]; then echo "ran-under-op"; exit 0; fi
case "$mode" in
  fail) echo "[ERROR] 2026/12/17 10:00:00 could not resolve item" >&2; exit 1 ;;
  ratelimit) echo "[ERROR] 2026/12/17 10:00:00 (429) Too Many Requests" >&2; exit 1 ;;
  oldop) echo "[ERROR] 2026/12/17 10:00:00 unknown flag: --no-masking" >&2; exit 1 ;;
  slow) sleep 0.4 ;;
esac
while IFS='=' read -r k v; do
  [ -n "$k" ] || continue
  if [ "$mode" = "masked" ]; then printf '%s=<concealed by 1Password>\0' "$k"
  else printf '%s=secret:%s:%s\0' "$k" "$v" "$OP_SERVICE_ACCOUNT_TOKEN"; fi
done < "$envfile"
printf 'UNRELATED=leave-me-out\0'
`

const secretSudoScript = `#!/bin/sh
echo "$*" >> "%SUDOLOG%"
printf '%s' "$KEY" > "%GOT%"
echo "child KEY=$KEY"
echo "token=${OP_SERVICE_ACCOUNT_TOKEN:-absent} unrelated=${UNRELATED:-absent}" >&2
`

const ref = "op://vault/item/field"

type secretFixture struct {
	*fixture
}

func secretHoldFixture(t *testing.T) *secretFixture {
	f := newFixture(t, ".op-secret-test.", secretOpScript, secretSudoScript, map[string]string{
		"OP_SECRET_HOLD_TTL_MS": "600000",
		"OP_READ_BUDGET":        "100",
		"OP_READ_DAILY_BUDGET":  "1000",
	})
	return &secretFixture{f}
}

func (f *secretFixture) opCalls() int   { return len(lines(f.opLog)) }
func (f *secretFixture) sudoCalls() int { return len(lines(f.sudoLog)) }

func (f *secretFixture) got() string {
	data, _ := os.ReadFile(f.gotFile)
	return string(data)
}

func (f *secretFixture) run(token, account string, extra ...string) Result {
	f.t.Helper()
	r := ref
	if len(extra) > 0 {
		r = extra[0]
	}
	res, err := f.host.Exec([]string{"true"}, Options{Refs: refs("KEY", r), OpToken: token, OpAccount: account})
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

func (f *secretFixture) delta(fn func()) int {
	before := f.opCalls()
	fn()
	return f.opCalls() - before
}

func (f *secretFixture) reads(account string) int {
	data, err := os.ReadFile(f.state)
	if err != nil {
		return 0
	}
	var state map[string][]float64
	if json.Unmarshal(data, &state) != nil {
		return 0
	}
	return len(state[account])
}

func statusText(m *op.Manager) string {
	text, _ := jscompat.Marshal(m.Status())
	return text
}

func statusNumber(m *op.Manager, field string) float64 {
	hold, _ := m.Status().Get("secretHold")
	v, _ := hold.(*jscompat.Object).Get(field)
	n, _ := v.(float64)
	return n
}

func TestSecretHold(t *testing.T) {
	f := secretHoldFixture(t)
	check(t, "FP1: the tripwire is clean, so OP_PATH is the fake and not the real op", f.tripwire() == "")

	first := f.run("tok-a", "acct")
	check(t, "FP2: a first credentialed exec resolves through the fake op and reaches the fake sudo", f.opCalls() == 1 && f.sudoCalls() == 1, f.opCalls(), f.sudoCalls())
	check(t, "FP3: the resolve asked op for --no-masking and the env dump", regexp.MustCompile(`^run --env-file=\S+ --no-masking -- \S*env -0$`).MatchString(lines(f.opLog)[0]), lines(f.opLog)[0])
	check(t, "H1: the child received the resolved value", f.got() == "secret:"+ref+":tok-a", f.got())
	check(t, "H2: the value is masked in the output the broker returns", first.Stdout == "child KEY=<concealed by 1Password>\n" && !strings.Contains(first.Stdout, "secret:"), first.Stdout)
	check(t, "H3: the child does not get the service-account token, nor op output keys outside the refs", strings.Contains(first.Stderr, "token=absent") && strings.Contains(first.Stderr, "unrelated=absent"), first.Stderr)

	check(t, "H4: a second exec within the hold spawns no op", f.delta(func() { f.run("tok-a", "acct") }) == 0 && f.got() == "secret:"+ref+":tok-a", f.got())
	check(t, "H5: only the miss counted as a 1Password read", f.reads("acct") == 1, f.reads("acct"))

	check(t, "H6: another token on the same account resolves on its own", f.delta(func() { f.run("tok-b", "acct") }) == 1 && f.got() == "secret:"+ref+":tok-b", f.got())
	check(t, "H7: and token a still reads its own value", f.delta(func() { f.run("tok-a", "acct") }) == 0 && f.got() == "secret:"+ref+":tok-a", f.got())

	f.ops.DropHeldReads()
	check(t, "L1: lockdown drops held secrets, so the next exec invokes op", f.delta(func() { f.run("tok-a", "acct") }) == 1)

	f.set("OP_SECRET_HOLD_TTL_MS", "1")
	f.run("tok-ttl", "acct")
	f.clock.advance(10)
	check(t, "T1: an expired hold resolves again", f.delta(func() { f.run("tok-ttl", "acct") }) == 1)
	f.set("OP_SECRET_HOLD_TTL_MS", "600000")

	otpRef := "op://vault/item/code?attribute=otp"
	otp1 := f.delta(func() { f.run("tok-a", "acct", otpRef) })
	otp2 := f.delta(func() { f.run("tok-a", "acct", otpRef) })
	last := lines(f.opLog)
	check(t, "O1: an OTP reference bypasses the hold and runs under op every time", otp1 == 1 && otp2 == 1 && !strings.Contains(last[len(last)-1], "--no-masking"), last[len(last)-1])

	f.set("OP_SECRET_HOLD_TTL_MS", "0")
	zero := f.run("tok-zero", "acct")
	zeroAgain := f.delta(func() { f.run("tok-zero", "acct") })
	check(t, "Z1: a hold of 0 runs under op run each time, as before", strings.Contains(zero.Stdout, "ran-under-op") && zeroAgain == 1, zero.Stdout)
	f.set("OP_SECRET_HOLD_TTL_MS", "600000")

	f.setMode("fail")
	fallbacks := func() float64 { return statusNumber(f.ops, "fallbacks") }
	fallbackBefore := fallbacks()
	failCalls := f.delta(func() {
		fb := f.run("tok-fail", "acct")
		check(t, "F1: an op failure is returned once, with op's message and no second op call", fb.ExitCode == 126 && strings.Contains(fb.Stderr, "could not resolve item") && fallbacks() == fallbackBefore, fb.Stderr)
	})
	check(t, "F1b: so a failing reference costs one 1Password call per exec", failCalls == 1, failCalls)
	f.setMode("oldop")
	oldOp := f.run("tok-old", "acct")
	check(t, "F1c: an op that lacks --no-masking falls back to op run for that exec", strings.Contains(oldOp.Stdout, "ran-under-op") && fallbacks() == fallbackBefore+1, oldOp.Stdout)
	f.setMode("ok")
	check(t, "F2: a failure is not held, so the next exec resolves again", f.delta(func() { f.run("tok-fail", "acct") }) == 1)

	f.setMode("masked")
	masked := f.run("tok-masked", "acct")
	check(t, "F3: op output that is still masked is a resolver failure, not a value", strings.Contains(masked.Stdout, "ran-under-op") && f.got() != "<concealed by 1Password>", masked.Stdout)
	f.setMode("ok")

	f.setMode("ratelimit")
	limited := f.run("tok-rl", "limited")
	last = lines(f.opLog)
	check(t, "R1: a rate-limited resolve is refused with no fallback", limited.ExitCode == 126 && strings.Contains(limited.Stderr, "Too Many Requests") && strings.Contains(last[len(last)-1], "--no-masking"), limited.Stderr)
	f.setMode("ok")
	check(t, "R2: the account then cools down with no op call", f.delta(func() { f.run("tok-rl", "limited") }) == 0)

	f.set("OP_READ_BUDGET", "1")
	f.run("tok-budget", "budget")
	hitWhileFull := f.run("tok-budget", "budget")
	missWhileFull := f.run("tok-budget-2", "budget")
	check(t, "B1: a held value still serves when the read budget is spent", hitWhileFull.ExitCode != 126 && f.got() != "", hitWhileFull.Stderr)
	check(t, "B2: a miss is refused when the read budget is spent", missWhileFull.ExitCode == 126 && strings.Contains(missWhileFull.Stderr, "read budget exhausted"), missWhileFull.Stderr)
	f.set("OP_READ_BUDGET", "100")

	f.ops.DropHeldReads()
	parallelDone := make(chan struct{}, 3)
	parallel := f.delta(func() {
		for range 3 {
			go func() {
				f.run("tok-p", "acct")
				parallelDone <- struct{}{}
			}()
		}
		for range 3 {
			<-parallelDone
		}
	})
	check(t, "P1: parallel misses for the same token and reference share one resolve", parallel == 1, parallel)

	f.setMode("slow")
	inflight := make(chan struct{})
	started := f.opCalls()
	go func() {
		f.run("tok-race", "acct")
		close(inflight)
	}()
	for f.opCalls() == started {
		time.Sleep(5 * time.Millisecond)
	}
	f.ops.DropHeldReads()
	<-inflight
	f.setMode("ok")
	check(t, "P2: a lockdown during a resolve keeps the result from being held", f.delta(func() { f.run("tok-race", "acct") }) == 1)

	settled := make(chan struct{})
	go func() {
		_, _ = f.host.Exec([]string{"true", strings.Repeat("x", 300_000)}, Options{Refs: refs("KEY", ref), OpToken: "tok-a", OpAccount: "acct"})
		close(settled)
	}()
	select {
	case <-settled:
		check(t, "X1: a command too big to spawn settles the request instead of crashing the broker", true)
	case <-time.After(5 * time.Second):
		check(t, "X1: a command too big to spawn settles the request instead of crashing the broker", false, "hung")
	}

	f.set("OP_SECRET_HOLD_TTL_MS", "1")
	f.run("tok-prune", "acct")
	f.clock.advance(10)
	f.set("OP_SECRET_HOLD_TTL_MS", "600000")
	f.ops.DropHeldReads()
	f.run("tok-a", "acct")
	f.run("tok-b", "acct")
	f.set("OP_SECRET_HOLD_TTL_MS", "1")
	f.run("tok-c", "acct")
	f.clock.advance(10)
	f.set("OP_SECRET_HOLD_TTL_MS", "600000")
	f.run("tok-a", "acct")
	check(t, "E1: expired values are dropped from memory, not just ignored", statusNumber(f.ops, "held") == 2, statusNumber(f.ops, "held"))

	check(t, "M1: masking replaces the longest value first", op.MaskSecretValues("xabcdefx abc", []string{"abc", "abcdef", ""}) == "x<concealed by 1Password>x <concealed by 1Password>")

	text := statusText(f.ops)
	check(t, "S1: /status reports held counts without values or references", regexp.MustCompile(`"held":\d+`).MatchString(text) && !strings.Contains(text, "secret:") && !strings.Contains(text, "op://") && !strings.Contains(text, "tok-"), text)
}
