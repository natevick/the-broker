# internal/session

Port of `src/session.ts`: which Claude session opened an `exec.sock` connection. agent sessions
share one unix user, so a claimed `CLAUDE_CODE_SESSION_ID`, an environment variable or a key file
is not an identity. The identity is the kernel's: the connecting pid (read at accept, see
`internal/platform`), the nearest ancestor that is a Claude process, that process's start time and
this boot's id. A same-uid descendant of a session's claude process is that session: it can name
itself anything, but it cannot choose a different parent.

## Where each TypeScript function went

| TypeScript | Go |
| --- | --- |
| `sanitizeSessionId`, `sanitizeHerdrPane`, `shortSessionId`, `sessionIdFromArgv`, `sessionDisplayId` | `SanitizeSessionID`, `SanitizeHerdrPane`, `ShortSessionID`, `SessionIDFromArgv`, `DisplayID` |
| `isClaudeProcess`, `sessionRoot`, `confirmProcess`, `processAlive` | `IsClaudeProcess` (takes comm, argv0 and exe, so a recorded call replays as is), `SessionRoot`, `ConfirmProcess`, `ProcessAlive` |
| `unverifiedSession`, `sessionForWire`, `assignSessionAudit`, `requestAudit` | `UnverifiedSession`, `WireLabel`, `AssignAudit`, `RequestAudit` (the holder is an `audit.Session` carried by `audit.WithSession`) |
| `SessionTracker` | `Tracker` (`NewTracker`, `Observe`, `IDMismatches`) |
| `parseStat`, `parseUptimeTicks`, `readBootId`, `readUptimeTicks`, `readProc` | `internal/platform` (T5): `ParseStat`, `ParseUptimeTicks`, `ReadBootIDFS`, `ReadUptimeTicksFS`, `ReadProcFS` |
| `readPeerCred` (the python helper) | `platform.System.PeerCred`, read at accept and carried as `daemon.Caller` |
| `loadExpectedUids` | `config.ExpectedUIDs` (T5) |
| `sessionPinAlive` | `grants.PinAlive` (T8) |
| `USER_HZ`, `BOOT_ID_RE` | `platform.UserHZ`; `bootIDRE` here and in `grants` |

`Tracker.Observe` takes the peer and its read error (what `daemon.CallerFrom` returns) and an
optional `platform.Arrival`. A nil arrival means "read the clock now", as TypeScript does when
`arrived` is omitted. The caller takes the arrival before reading the request body, so a process
that starts while the body is read is not the request's peer. `FixedTicks` builds an arrival from a tick count; a count that is not a
non-negative safe integer gives an arrival that `Observe` refuses before reading any process, as `ticksAt` does.

The reads happen in TypeScript's order: two reads confirm the peer, the walk reads the peer again
and then each ancestor, and one more read of the root confirms it is still that process. The
differential harness drives scripted readers that change between calls, so the order is pinned.

The mismatch counter is atomic and the "no expected caller uid" line is logged once, because the
daemon serves requests concurrently. A failed peer read logs `[session] peercred read (<n>)` on the
first failure and every hundredth, in place of the python helper's `spawn`, `timeout`, `exit` and
`parse` kinds.

## The macOS argv rule

On macOS `/bin/ps` joins argv with spaces and gives no argument boundaries, so
`claude "note --session-id VICTIM" --session-id real-1` reads as `VICTIM` there and `real-1` on
Linux (`platform.Snapshot.ArgvExact` is false on macOS, true on Linux). The rule, decided by the operator
(LOG.md, "T9 decision"), applies only when the root's `ArgvExact` is false:

- count the argv tokens that are `--session-id` or start with `--session-id=`, and, separately,
  the tokens that are `--resume` or start with `--resume=`;
- more than one of either: the root is ambiguous and `Observe` returns `UnverifiedSession`, the
  same value as any other failed check;
- one of each (`--resume X --fork-session --session-id Y`) or fewer parses as TypeScript does, so
  `--session-id` wins.

On Linux (`ArgvExact` true) there is no extra check and the parse is TypeScript's.

A single flag hidden inside a quoted argument is not caught, and it does not need to be: the
token sequence is then one the caller could have passed on Linux by writing the flag itself, and
the Go answer is exactly TypeScript's answer for that argv. A split that matters can only change
which occurrence comes first, which is what two flags of one kind would show.

### Other readers of argv tokens

`isClaudeProcess` reads only `argv0` (the first token) and the process's `comm` and `exe`. On
macOS the first token of the `ps` line is a prefix of the real argv0 when it contains a space.
That can make `argv0` look like `claude` or `…/claude/versions/<semver>` where the real one is not
(`"/tmp/claude --x"`), but it is the argv0 a caller could set on Linux, where any process may
choose its own argv0 and `comm` and become its own session root. It can also make a real
`/Applications/Claude Code.app/…/claude` stop matching, which fails closed. `exe` and `comm`
come from the kernel and are unaffected. So the check is never looser than one the caller could
already pass on Linux; `TestMacOSArgv0TokensAreNeverLooserThanAnArgv0TheCallerCouldPassOnLinux`
pins it. `sessionRoot` and `confirmProcess` compare pid, ppid and start time, never argv.

## Differential and tests

`test/diff/ts/registry_session.ts` and `test/diff/godriver/registry_session.go` register the
pure functions and `sessionScript(setup, steps)`, which builds the TypeScript tracker and the Go
tracker over the same scripted process table (per-pid, per-call snapshots), peer credentials,
boot id and uptime, and compares every step's result, the mismatch counter and the logged
lines. `corpus/session.jsonl` holds the cases taken from the three TypeScript tests;
`corpus/session-generated.jsonl` is `test/diff/gen/session_corpus.ts` (a seeded generator with
hostile argv, ids, panes, comms, semvers and process trees).

The corpus is limited to what `readProc` can produce: `argv0` is `argv[0]`, pids, ppids and start
times are integers, and the argv is exact. The macOS rule has no TypeScript counterpart, so it
is unit-tested here (`TestMacOSArgvCountsSessionFlagsAndResumeFlagsSeparately` and the same argv
with `ArgvExact` true), and `test/session_peer_e2e_test.sh` runs it against a real process tree
started as a second user.
