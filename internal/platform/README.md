# internal/platform

What the daemon reads from the operating system, on Linux and macOS, behind one interface
(`System`, from `Current()`). It replaces the python3 `SO_PEERCRED` helper, the `/proc` reads and
the boot id in `src/session.ts`, the cgroup read in `src/askfiler.ts` and the `/etc/passwd` read
in `loadExpectedUids`. Everything builds with `CGO_ENABLED=0`. The OS-specific files are chosen by
filename suffix (`_linux.go`, `_darwin.go`). The parsers are in plain files that build on both, so
the unit tests and the differential harness run on both.

| Need | Linux | macOS |
| --- | --- | --- |
| Peer credentials | `SO_PEERCRED` (`GetsockoptUcred`) | `LOCAL_PEERCRED` (`GetsockoptXucred`) and `LOCAL_PEERPID` (`GetsockoptInt`) |
| Process snapshot | `/proc/<pid>/{stat,cmdline,exe}` | `kern.proc.pid` (`kinfo_proc`), `proc_info` syscall, `/bin/ps -ww -o args=` |
| Boot id | `/proc/sys/kernel/random/boot_id` | `kern.bootsessionuuid` |
| Start time and arrival | `/proc` start ticks against `/proc/uptime` ticks (both since boot) | `p_starttime` (wall clock, microseconds) against a `Reading` taken at arrival, see Clock |
| Filer unit (`POST /ask`) | the `0::` cgroup path of `/proc/<pid>/cgroup` | `/uid/<peer uid>` (GO-STUBS.md, Decisions (T13)) |
| Caller uid by name | `/etc/passwd`, TypeScript's exact parse | `/usr/bin/dscl . -read /Users/<name> UniqueID` |

`Snapshot` carries only what TypeScript reads (`ProcSnap` in `src/session.ts`): pid, comm, argv,
exe, ppid and start time. TypeScript reads no process uid, process group or session id, so none is
returned. `Peer.Groups` is the connecting process's group list on macOS (the xucred) and nil on
Linux, because `SO_PEERCRED` has no groups and TypeScript never used them.

## Peer credentials are read at accept

Read them in `http.Server.ConnContext` (`internal/daemon/peer.go`), before the handler runs. On
macOS `LOCAL_PEERCRED` and `LOCAL_PEERPID` fail with `ENOTCONN` once the peer has closed, so a client that
sends a request and exits before the daemon asks cannot be identified. On Linux the credentials
stay readable after the peer closes. `test/platform_peer_e2e_test.sh` shows both.

## macOS exe path: the `proc_info` syscall

`proc_pidpath` is a libproc function, and there is no libproc without cgo. It is a thin wrapper:
`proc_info(PROC_INFO_CALL_PIDINFO = 2, pid, PROC_PIDPATHINFO = 11, 0, buf, 4096)`, which is syscall
336 (`unix.SYS_PROC_INFO`). It succeeds with a zero return, so the path is the NUL-terminated
buffer, not the return value. Measured on macOS 27 across uids (`/bin/sleep` run by the other user,
and `/sbin/launchd`): it returns the executable path. It goes through `syscall.Syscall6`, which on
darwin reaches libc `syscall(2)`, deprecated by Apple but working. If it ever fails the exe is
empty, which is what TypeScript returns when it cannot read `/proc/<pid>/exe`; `isClaudeProcess`
then relies on comm and argv0. The `ps -o comm=` fallback was not added: it prints the path as the
process was exec'd, which is the argv0 case already covered.

Linux returns an empty exe across uids (`readlink /proc/<pid>/exe` is refused), as `ProcSnap.exe`
documents for TypeScript.

Not usable across uids on macOS (EPERM, measured): `PROC_PIDTBSDINFO` and `proc_pid_rusage`
(`ri_proc_start_abstime`). Same-uid they work. The `kinfo_proc` ppid (`Eproc.Ppid`) matched
`ps -o ppid` and is read across uids.

## macOS argv: `/bin/ps` is lossy

`sysctl kern.procargs2` fails across uids (EINVAL), and `/bin/ps` is setuid, so it is the only way
to read another user's argv. `ps` prints the arguments joined with a single space and gives no
argument boundaries. Measured:

- An argument with spaces cannot be told from several arguments.
- A tab, a newline and a control character are printed escaped (`\011`, `\012`, `^A`), so they cannot
  forge a split. They are not decoded.
- An empty argument is a doubled space, and TypeScript's `cmdlineArgv` drops empty arguments too,
  so splitting on single spaces and dropping empty tokens matches it.
- Output is not truncated with `-ww` and a pipe (a 20 KB argument came back whole).
- `-ww` and a fixed environment (`LC_ALL=C`), an absolute path and a 2 s timeout keep the output the same under
  launchd.

The consequence is a security one. TypeScript takes the **first** argv element equal to
`--session-id` (or `--resume`) and its next element. For
`claude "note --session-id VICTIM" --session-id real-1` TypeScript's argv gives `real-1`, and the
split of the ps line gives `VICTIM`. So on macOS `Snapshot.Argv` is a best effort and
`Snapshot.ArgvExact` is false; Linux sets it true. `internal/platform` does not decide what T9 does
with that (`internal/session` refuses a root with more than one `--session-id` token or more than one `--resume` token when `ArgvExact` is false; see its README). The session id is a label (grants pin pid, start time and boot id, not the id), but T9
must not treat a macOS `--session-id` as the same evidence as a Linux one. The unit test
`TestParsePSArgsCannotKeepAnArgumentWithSpacesTogether` pins the case, and the e2e asserts it.

`Snapshot` reads `kinfo_proc` before and after the `ps` call and refuses the snapshot if the start
time changed, so a pid reused during the `ps` run does not yield another process's argv.

## Clock: arrival and start time

TypeScript compares a process's start time with the uptime tick count taken when the request
arrived (`peer.starttime > ticks` is unverified), and later pins a session by equality of
`pid`, start time and boot id.

- **Linux:** both numbers are ticks since boot (`CLOCK_BOOTTIME`), so a wall-clock step cannot
  move either.
- **macOS:** no monotonic start time is reachable across uids, so `p_starttime` (wall clock, set at
  fork) is used. A backward step after arrival would let a process forked later look as if it
  started before the request. `Arrive()` therefore takes a `Reading` (wall time, `CLOCK_MONOTONIC_RAW`
  and `kern.boottime`), and `Covers(start)` takes another one and returns false, for every start,
  when:
  - `kern.boottime` changed (a guard in case the kernel adjusts it when the clock is set; not verified,
    because setting the clock needs root), or
  - the monotonic clock went backwards, or
  - the wall delta and the raw-monotonic delta since arrival differ by more than 1 s plus 0.1% of
    the elapsed time.
  The 0.1% allows NTP slew (at most 500 ppm). **Ceiling:** a step smaller than about a second goes
  undetected. `CLOCK_MONOTONIC_RAW` is used because `CLOCK_MONOTONIC` follows the wall clock
  (measured: it equals wall minus `kern.boottime`), and `CLOCK_UPTIME_RAW` stops during sleep.
  Stored pins compare start time by equality of a value read twice from the kernel, which a
  step cannot change.

Only the window between arrival and the check can fail open, and that window is the one the
`Reading` guards. A step before arrival either leaves old processes looking older (still true) or
makes them look newer (refused). The test `TestWallArrivalFailsClosedOnAClockStep` fakes the three
clock readers. A real step needs root, so it is not exercised against the system clock.

## Caller uids

TypeScript's `BROKER_CALLER_UIDS` is a numeric list; names are not accepted. Names matter only for the default,
the `agent` user's uid. `config.ExpectedUIDs` takes the lookup as a function so `config` stays pure:
`System.LookupUID` is `/etc/passwd` on Linux, parsed as TypeScript does, and Directory Services on
macOS because the cgo-free `os/user` reads only `/etc/passwd`, which has none of the real users.

## Facts settled on macOS 27

- `kern.bootsessionuuid` is a UUID in upper case, identical for two users and across calls, and readable
  without admin rights. The Go value is lower-cased, as `readBootId` does.
- ppid from `kinfo_proc` is `Eproc.Ppid` in `golang.org/x/sys/unix`, and it is correct.
- `PROC_PIDTBSDINFO` is EPERM across uids.
- A monotonic start time (`proc_pid_rusage`) is EPERM across uids.
- `LOCAL_PEERCRED` (level 0, option 1) gives the uid and gid of the peer, and `LOCAL_PEERPID` (option 2) its pid.
  Both work only while the peer is connected; after it closes, the read fails with ENOTCONN.

## Tests

`go test ./internal/platform` runs on both systems, including a live socket pair, a child process
and fake clock readers. `test/platform_peer_e2e_test.sh` is the cross-uid test; it needs
`BROKER_TEST_PEER_USER`. `test/diff/corpus/platform.jsonl` runs the pure functions against the
TypeScript ones.
