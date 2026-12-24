# internal/op

Port of `src/op.ts`: the 1Password profiles, the read budget, the held environment reads and held secrets, `op run`, and the `/status`
`op` object. `internal/hostexec` calls it; nothing calls either from a route until T12.

## Files

| File | Holds |
|---|---|
| `op.go` | `LoadProfiles` (the `OP_ACCOUNT_*_TOKEN` and `OP_PROFILE_*` scan, with its warnings), `Manager` and `New`, `ListProfiles`, `GetProfile`, `Status` |
| `budget.go` | `op-reads.json` (load and save), `ReserveOpCall` (window budget, daily budget, cooldown, with TypeScript's messages), `StartCooldownIfRateLimited` |
| `run.go` | `ReadEnvironment` (`op environment read`, single-flight, held for `OP_READ_HOLD_TTL_MS`), `ResolveSecrets` (`op run ... env -0`, held per token and reference), `MakeRefsDir`, `ParseDotenv`, `MaskSecretValues`, `DropHeldReads` |

## What is read when

TypeScript reads the settings (`OP_READ_*`, the TTLs, the state path, `TMPDIR`) on every call and the constants (`OP_PATH`,
`OP_TIMEOUT_MS`, the env binary) at module load. `Manager` does the same: `config.Config` for the constants and `cfg.Lookup` for the
settings, so a test or an operator can change a TTL without a restart, as with TypeScript.

## Why it is shaped like this

- Maps with JS key order: references, injected environment, secrets and parsed dotenv output are `*jscompat.Object`, so integer-like
  names come first and `--preserve-env=`, the refs file, the state file and the status JSON list keys in the order TypeScript does.
  `__proto__` is skipped where TypeScript's assignment to it is a no-op.
- Case folding: the profile regexes are `i`-flag in TypeScript. RE2 folds `K` (Kelvin) and `ſ` where V8 does not, so the scan
  lower-cases the ASCII range itself and compiles lower-case patterns without `i`. Upper-casing uses `jscompat.ToUpper` (full mapping).
- Sorting: `ListProfiles` sorts by UTF-16 code units, as `Array.prototype.sort` does.
- Held values: reads and secrets are single-flight. `DropHeldReads` bumps a generation, so a read already in flight when lockdown
  drops the cache does not put its result back.
- The clock is `Manager.Now`, so tests move time without sleeping.
- The state file is written to a temporary file and renamed, mode 0600 in a 0700 directory. A root that is not an object (an array,
  a number, a string, `null`) is read the way TypeScript reads it.
- `Error.Key` is the profile or account an error names; `SecretResolveError` is the one error `hostexec` answers with a fallback to
  `op run ... sudo`.

## Tests

`hold_test.go` ports `test/op_hold_test.ts` (the profile read hold, the lockdown drop, the budget and cooldown cases), with a fake `op`
script, a manual clock and a test directory under the repository. A tripwire fails the harness if `OP_PATH` is not an absolute path
inside the test directory, so the real `op` on a developer's `PATH` is never reached. `op_test.go` covers the profile scan, the
dotenv parse, masking, the state-file shapes and the status shape. The differential corpus `test/diff/corpus/op*.jsonl` compares
all of it with TypeScript's saved answers.
