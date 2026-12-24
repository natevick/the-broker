package hostexec

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"broker/internal/jscompat"
)

const budgetOpScript = `#!/bin/sh
echo "$@" >> "%CALLS%"
case "$(cat "%CTRL%")" in
  opratelimit) echo "Error: [ERROR] 2026/12/16 12:00:00 (429) Too Many Requests: You've reached the maximum number of this type of requests this service account is allowed to make. Please retry in 59 minutes." >&2; exit 1 ;;
  childnoise) echo "gh: API rate limit exceeded for user" >&2; exit 1 ;;
  zeroexit) echo "[ERROR] (429) Too Many Requests printed by the child" >&2; exit 0 ;;
esac
echo ran
`

func budgetFixture(t *testing.T) *fixture {
	return newFixture(t, ".op-run-test.", budgetOpScript, "", map[string]string{
		"OP_READ_HOLD_TTL_MS":   "300000",
		"OP_SECRET_HOLD_TTL_MS": "0",
		"OP_READ_BUDGET":        "2",
		"OP_READ_DAILY_BUDGET":  "1000",
	})
}

func (f *fixture) runCred(account string) Result {
	f.t.Helper()
	res, err := f.host.Exec([]string{"true"}, Options{Refs: refs("KEY", "op://vault/item/field"), OpToken: "fake-token", OpAccount: account})
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

func (f *fixture) spawns() int { return len(lines(f.opLog)) }

func TestRunBudget(t *testing.T) {
	f := budgetFixture(t)
	check(t, "FP1: the tripwire is clean, so OP_PATH is the fake and not the real op", f.tripwire() == "")
	first := f.runCred("budgeted")
	check(t, "FP2: a credentialed exec reaches the fake op run, so the path under test executes", f.spawns() == 1 && first.ExitCode == 0 && strings.Contains(first.Stdout, "ran"), first)
	check(t, "FP3: the fake was asked to `run --env-file`", strings.HasPrefix(lines(f.opLog)[0], "run --env-file="))

	f.runCred("budgeted")
	before := f.spawns()
	refused := f.runCred("budgeted")
	check(t, "R1: over the 10-minute budget the exec is refused before spawning op", f.spawns() == before && refused.ExitCode == 126 && regexp.MustCompile(`budget exhausted for account 'budgeted'`).MatchString(refused.Stderr), refused)

	f.set("OP_READ_BUDGET", "1000")
	f.set("OP_READ_DAILY_BUDGET", "2")
	f.runCred("daily")
	f.runCred("daily")
	dailyBefore := f.spawns()
	dailyRefused := f.runCred("daily")
	check(t, "R2: over the daily budget the exec is refused before spawning op", f.spawns() == dailyBefore && dailyRefused.ExitCode == 126 && strings.Contains(dailyRefused.Stderr, "daily read budget exhausted"), dailyRefused)

	f.set("OP_READ_DAILY_BUDGET", "1000")
	f.setMode("opratelimit")
	limited := f.runCred("limited")
	limitedSpawns := f.spawns()
	check(t, "C1: the run that op itself reports as rate limited fails with op's exit code after one spawn", limited.ExitCode == 1 && limitedSpawns == dailyBefore+1, limited)
	f.setMode("ok")
	cooling := f.runCred("limited")
	check(t, "C2: the next credentialed exec for that account is refused during the cooldown with no spawn", f.spawns() == limitedSpawns && cooling.ExitCode == 126 && strings.Contains(cooling.Stderr, "rate limited; op not invoked"), cooling)
	other := f.runCred("unaffected")
	check(t, "C3: another account is unaffected by the cooldown", other.ExitCode == 0 && f.spawns() == limitedSpawns+1, other)

	f.setMode("childnoise")
	f.runCred("noise")
	f.setMode("ok")
	afterNoise := f.spawns()
	noiseNext := f.runCred("noise")
	check(t, "C4: a child's own 'rate limit exceeded' output does not start a 1Password cooldown", noiseNext.ExitCode == 0 && f.spawns() == afterNoise+1, noiseNext)

	f.setMode("zeroexit")
	f.runCred("zero")
	f.setMode("ok")
	afterZero := f.spawns()
	f.runCred("zero")
	check(t, "C5: a successful run whose output mentions 429 does not start a cooldown", f.spawns() == afterZero+1)

	data, err := os.ReadFile(f.state)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := jscompat.Parse(string(data))
	if err != nil {
		t.Fatal(err)
	}
	state := parsed.(*jscompat.Object)
	count := func(account string) int {
		v, _ := state.Get(account)
		list, _ := v.([]any)
		return len(list)
	}
	check(t, "C6: every spawned credentialed exec was counted in the state file", count("budgeted") == 2 && count("daily") == 2 && count("limited") == 1, string(data))
}

func TestACooldownUsesTheInjectedClock(t *testing.T) {
	f := budgetFixture(t)
	f.set("OP_READ_BUDGET", "1000")
	f.setMode("opratelimit")
	f.runCred("clocked")
	f.setMode("ok")
	check(t, "the account is cooling down", f.runCred("clocked").ExitCode == 126)
	f.clock.advance(901_000)
	check(t, "after the cooldown the account runs again", f.runCred("clocked").ExitCode == 0)
}
