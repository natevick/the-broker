package op

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"broker/internal/modes"
)

const sec = 1000.0

var holdProfiles = map[string]string{"a": "fake", "b": "fake", "c": "other", "d": "other", "e": "cool", "h": "cool", "f": "hits", "g": "fails", "i": "off", "j": "daily", "k": "ovr", "m": "plain"}

func check(t *testing.T, name string, cond bool, detail ...any) {
	t.Helper()
	if !cond {
		t.Errorf("%s %v", name, detail)
	}
}

func TestFP_TheTripwireIsCleanAndTheFakeOpRuns(t *testing.T) {
	f := newFixture(t, holdProfiles)
	check(t, "FP1: the tripwire is clean, so OP_PATH is the fake and not the real op", f.tripwire() == "")
	for _, p := range []string{"a", "c", "e", "i"} {
		got, ok := f.mgr.GetProfile(p)
		check(t, "FP2: the test accounts are registered as profiles", ok && got.Token == "fake-token", p)
	}
	first, err := f.read("a")
	v, _ := first.Get("KEY")
	check(t, "FP3: a first read really runs the fake op and returns its output", err == nil && f.calls() == 1 && v == "value-1", v)
}

func TestHold(t *testing.T) {
	f := newFixture(t, holdProfiles)
	if _, err := f.read("a"); err != nil {
		t.Fatal(err)
	}
	check(t, "H1: a second read inside the TTL is served from memory with no op invocation", f.heldRead("a"))
	copyOf, _ := f.read("a")
	copyOf.Set("KEY", "mutated")
	again, _ := f.read("a")
	v, _ := again.Get("KEY")
	check(t, "H2: a caller that mutates its result does not change what is held", v == "value-1", v)
	f.clock.advance(299 * sec)
	check(t, "H3: still held just inside the TTL", f.heldRead("a"))
	f.clock.advance(2 * sec)
	check(t, "H4: after the TTL the next read invokes op once", f.delta(func() { f.fails("a") }) == 1)
	check(t, "H5: profile b on the same account has its own entry, so it invokes op", f.delta(func() { f.fails("b") }) == 1)
}

func TestSingleFlight(t *testing.T) {
	f := newFixture(t, holdProfiles)
	f.clock.advance(400 * sec)
	f.setMode("slow")
	results := make([]string, 5)
	var wg sync.WaitGroup
	d := f.delta(func() {
		for i := range results {
			wg.Add(1)
			go func() {
				defer wg.Done()
				env, err := f.read("a")
				if err == nil {
					v, _ := env.Get("KEY")
					results[i], _ = v.(string)
				}
			}()
		}
		wg.Wait()
	})
	f.setMode("ok")
	same := results[0] != ""
	for _, r := range results {
		same = same && r == results[0]
	}
	check(t, "S1: concurrent reads of one profile all get the same environment", same, results)
	check(t, "S2: five concurrent reads of one profile share one op invocation", d == 1, d)
}

func TestFailuresAreNotHeld(t *testing.T) {
	f := newFixture(t, holdProfiles)
	f.clock.advance(400 * sec)
	f.setMode("fail")
	m1 := f.fails("a")
	check(t, "F1: a failed read throws an OpError naming the profile", strings.Contains(m1, "op environment read failed for profile 'a'"), m1)
	check(t, "F2: a second read after the failure invokes op again, so the failure was not held", f.delta(func() { f.fails("a") }) == 1)
	m3 := f.fails("a")
	check(t, "F3: a non-rate-limit failure does not start a cooldown", m3 != "" && !strings.Contains(m3, "rate limited"), m3)
	f.setMode("ok")
	check(t, "F4: once op recovers the read succeeds, and that success is then held", f.delta(func() { f.fails("a") }) == 1 && f.heldRead("a"))
}

func TestLockdownDropsHeldReads(t *testing.T) {
	f := newFixture(t, holdProfiles)
	if _, err := f.read("a"); err != nil {
		t.Fatal(err)
	}
	manager := modes.New()
	manager.OnEnterLockdown(func() { f.mgr.DropHeldReads() })
	check(t, "L1: control: a is held before lockdown", f.heldRead("a"))
	manager.Lockdown()
	check(t, "L2: entering lockdown drops the held read, so the next read invokes op", f.delta(func() { f.fails("a") }) == 1)
	f.clock.advance(400 * sec)
	f.setMode("slow")
	done := make(chan struct{})
	started := f.calls()
	go func() {
		defer close(done)
		_, _ = f.read("b")
	}()
	for f.calls() == started {
		runtimeYield()
	}
	manager.Lockdown()
	<-done
	f.setMode("ok")
	check(t, "L4: a read in flight when lockdown starts is not held afterwards", f.delta(func() { f.fails("b") }) == 1)
}

func TestZeroTTLSharesNothing(t *testing.T) {
	f := newFixture(t, holdProfiles)
	f.set("OP_READ_HOLD_TTL_MS", "0")
	d := f.delta(func() {
		f.fails("a")
		f.fails("a")
	})
	check(t, "T1: with the TTL at 0 every sequential read invokes op", d == 2, d)
	f.setMode("slow")
	var wg sync.WaitGroup
	dc := f.delta(func() {
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				f.fails("a")
			}()
		}
		wg.Wait()
	})
	f.setMode("ok")
	check(t, "T2: with the TTL at 0 concurrent reads are not shared either", dc == 2, dc)
}

var budgetMessage = regexp.MustCompile(`account 'other': 3 op reads.*10 min.*limit 3.*Next read allowed in 2 min \(at `)

func TestReadBudget(t *testing.T) {
	f := newFixture(t, holdProfiles)
	f.set("OP_READ_HOLD_TTL_MS", "0")
	f.set("OP_READ_BUDGET", "3")
	f.clock.advance(700 * sec)
	start := f.clock.now()
	within := f.delta(func() {
		f.fails("c")
		f.clock.advance(200 * sec)
		f.fails("c")
		f.clock.advance(200 * sec)
		f.fails("c")
	})
	check(t, "B1: three reads within budget all invoke op", within == 3, within)
	f.clock.advance(100 * sec)
	refused := ""
	d := f.delta(func() { refused = f.fails("c") })
	check(t, "B2: the read over budget is refused with no op invocation", d == 0 && refused != "", d)
	check(t, "B3: the refusal names the account, the count, the window and when it frees up", budgetMessage.MatchString(refused), refused)
	check(t, "B4: the budget is per account, so another account is unaffected", f.delta(func() { f.fails("a") }) == 1)
	check(t, "B5: a different profile on the exhausted account is refused too", f.delta(func() { f.fails("d") }) == 0)
	f.clock.advance(101 * sec)
	check(t, "B6: when the oldest read leaves the window one read is allowed again", f.clock.now()-start == 601*sec && f.delta(func() { f.fails("c") }) == 1)
	f.clock.advance(1 * sec)
	check(t, "B7: the window slides rather than resets: the next read is refused again", f.delta(func() { f.fails("c") }) == 0)
	f.mgr.DropHeldReads()
	check(t, "B8: dropping the hold does not refund the budget", f.delta(func() { f.fails("c") }) == 0)
}

func TestConcurrentReadsAgainstABudget(t *testing.T) {
	f := newFixture(t, holdProfiles)
	f.set("OP_READ_HOLD_TTL_MS", "0")
	f.set("OP_READ_BUDGET", "2")
	f.clock.advance(700 * sec)
	outcomes := make([]string, 3)
	names := []string{"c", "d", "c"}
	var wg sync.WaitGroup
	d := f.delta(func() {
		for i, n := range names {
			wg.Add(1)
			go func() {
				defer wg.Done()
				outcomes[i] = f.fails(n)
			}()
		}
		wg.Wait()
	})
	var ok, exhausted int
	for _, o := range outcomes {
		if o == "" {
			ok++
		}
		if strings.Contains(o, "budget exhausted") {
			exhausted++
		}
	}
	check(t, "B9: three concurrent reads on two profiles of one account against a budget of 2 invoke op twice and refuse once", d == 2 && ok == 2 && exhausted == 1, d, outcomes)
}

func TestHeldReadsDoNotCountAgainstTheBudget(t *testing.T) {
	f := newFixture(t, holdProfiles)
	f.set("OP_READ_BUDGET", "1")
	d := f.delta(func() {
		f.fails("f")
		f.fails("f")
		f.fails("f")
	})
	check(t, "B10: reads served from the hold do not count against the budget", d == 1 && f.heldRead("f"), d)
}

func TestFailedInvocationsCountAgainstTheBudget(t *testing.T) {
	f := newFixture(t, holdProfiles)
	f.set("OP_READ_HOLD_TTL_MS", "0")
	f.set("OP_READ_BUDGET", "2")
	f.setMode("fail")
	d := f.delta(func() {
		f.fails("g")
		f.fails("g")
	})
	refused := f.delta(func() { f.fails("g") })
	check(t, "B11: failed invocations count against the budget", d == 2 && refused == 0, d, refused)
}

func TestCooldown(t *testing.T) {
	f := newFixture(t, holdProfiles)
	f.setMode("ratelimit")
	check(t, "C1: an op rate-limit response is a failed read that invokes op once", f.delta(func() { f.fails("e") }) == 1)
	f.setMode("ok")
	msg := ""
	d := f.delta(func() { msg = f.fails("e") })
	check(t, "C2: the next read fails fast during the cooldown with no op invocation", d == 0 && msg != "", d)
	check(t, "C3: the cooldown message names the account, says op was not invoked, and gives the time", regexp.MustCompile(`account 'cool' was rate limited; op not invoked.*Retry in \d+ min \(at `).MatchString(msg), msg)
	check(t, "C4: another profile on the cooled-down account fails fast too", f.delta(func() { f.fails("h") }) == 0)
	check(t, "C5: another account is unaffected by the cooldown", f.delta(func() { f.fails("b") }) == 1)
	f.clock.advance(850 * sec)
	check(t, "C6: still cooling down before the cooldown ends", f.delta(func() { f.fails("e") }) == 0)
	f.clock.advance(60 * sec)
	check(t, "C7: after the cooldown ends op is invoked again", f.delta(func() { f.fails("e") }) == 1)
	f.setMode("ratelimit")
	f.fails("h")
	f.setMode("ok")
	served := f.heldRead("e")
	check(t, "C8: a read already held is still served during the cooldown", served && strings.Contains(f.fails("h"), "rate limited"))
}

func TestOtherRateLimitWording(t *testing.T) {
	f := newFixture(t, holdProfiles)
	f.clock.advance(2000 * sec)
	f.setMode("ratelimit2")
	f.fails("i")
	f.setMode("ok")
	check(t, "C9: the 'rate limit exceeded' wording also starts the cooldown", f.delta(func() { f.fails("i") }) == 0)
}

func TestGuardsCanBeDisabled(t *testing.T) {
	f := newFixture(t, holdProfiles)
	f.clock.advance(2000 * sec)
	f.set("OP_READ_HOLD_TTL_MS", "0")
	f.set("OP_READ_BUDGET", "0")
	f.set("OP_RATE_LIMIT_COOLDOWN_MS", "0")
	d := f.delta(func() {
		for range 5 {
			f.fails("i")
		}
	})
	f.setMode("ratelimit")
	f.fails("i")
	f.setMode("ok")
	after := f.delta(func() { f.fails("i") })
	check(t, "D1: budget 0 and cooldown 0 disable those guards", d == 5 && after == 1, d, after)
}

func TestDailyBudget(t *testing.T) {
	f := newFixture(t, holdProfiles)
	f.set("OP_READ_HOLD_TTL_MS", "0")
	f.set("OP_READ_BUDGET", "1000")
	f.set("OP_READ_DAILY_BUDGET", "4")
	f.set("OP_ACCOUNT_OVR_DAILY_READS", "6")
	f.clock.advance(2000 * sec)
	const hour = 3600 * sec
	day := f.delta(func() {
		for range 4 {
			f.fails("j")
			f.clock.advance(hour)
		}
	})
	check(t, "DB1: reads up to the daily limit all invoke op", day == 4, day)
	refused := ""
	over := f.delta(func() { refused = f.fails("j") })
	check(t, "DB2: the read over the daily limit is refused with no op invocation", over == 0 && refused != "", over)
	check(t, "DB3: the daily refusal names the account, count, limit and when it frees up", regexp.MustCompile(`daily read budget exhausted for account 'daily': 4 op reads in the last 24 h \(limit 4\).*Next read allowed in 1200 min \(at `).MatchString(refused), refused)
	f.clock.advance(20*hour + sec)
	check(t, "DB4: the day slides: once the oldest read is 24 h old one read is allowed again, then refused", f.delta(func() { f.fails("j") }) == 1 && f.delta(func() { f.fails("j") }) == 0)

	info, err := os.Stat(f.stateOp)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(f.stateOp)
	var state map[string][]float64
	parseErr := json.Unmarshal(raw, &state)
	_, hasDaily := state["daily"]
	check(t, "DB5: the state file is mode 0600 and holds only account names mapped to timestamps", info.Mode().Perm() == 0o600 && parseErr == nil && hasDaily, info.Mode().Perm())
	check(t, "DB6: the state file holds no token, environment value or reference", !regexp.MustCompile(`fake-token|value-|env-|op://`).Match(raw))

	probe := func(at float64, statePath string) string {
		m := f.newManager(statePath)
		m.Now = func() float64 { return at }
		p, _ := m.GetProfile("j")
		if _, err := m.ReadEnvironment(p); err != nil {
			if strings.Contains(err.Error(), "daily read budget exhausted") {
				return "refused-daily"
			}
			return "refused-other"
		}
		return "read"
	}
	var restarted string
	afterRestart := f.delta(func() { restarted = probe(f.clock.now(), f.stateOp) })
	check(t, "DB7: a restarted process still refuses: the state file kept the day's reads", restarted == "refused-daily" && afterRestart == 0, restarted, afterRestart)
	var later string
	afterDay := f.delta(func() { later = probe(f.clock.now()+23*hour, f.stateOp) })
	check(t, "DB8: a restarted process reads again once the day has passed", later == "read" && afterDay == 1, later, afterDay)
	corrupt := f.dir + "/corrupt.json"
	if err := os.WriteFile(corrupt, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var tolerated string
	f.delta(func() { tolerated = probe(f.clock.now(), corrupt) })
	check(t, "DB9: an unreadable state file starts the day empty instead of failing every read", tolerated == "read", tolerated)

	ovr := f.delta(func() {
		for range 6 {
			f.fails("k")
		}
	})
	ovrOver := f.delta(func() { f.fails("k") })
	check(t, "DB10: OP_ACCOUNT_<NAME>_DAILY_READS overrides the default for that account", ovr == 6 && ovrOver == 0, ovr, ovrOver)
	plain := f.delta(func() {
		for range 4 {
			f.fails("m")
		}
	})
	plainOver := f.delta(func() { f.fails("m") })
	check(t, "DB11: an account with no override uses OP_READ_DAILY_BUDGET", plain == 4 && plainOver == 0, plain, plainOver)
	var written []string
	entries, err := os.ReadDir(f.dir)
	leaked := false
	for _, entry := range entries {
		written = append(written, entry.Name())
		data, readErr := os.ReadFile(f.dir + "/" + entry.Name())
		leaked = leaked || readErr != nil || (entry.Name() != "op-bin" && strings.Contains(string(data), "value-"))
	}
	check(t, "W1: no secret was written to disk: only the state files and the fake op are there", err == nil && !leaked && strings.Join(written, " ") == "corrupt.json mode op-bin op-calls.log op-reads.json", written)
}
