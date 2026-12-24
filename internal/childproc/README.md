# internal/childproc

What `src/op.ts` and `src/hostexec.ts` get from Node's `child_process.execFile`, so `internal/op` and `internal/hostexec` can spawn
the way TypeScript does and the differential harness can compare the same text.

`Run(Spec)` starts the file with an explicit environment and directory, collects stdout and stderr, kills the child with `SIGTERM` at the
timeout, and fails with `stdout maxBuffer length exceeded` over the buffer. It reports:

| Outcome | `Result` |
|---|---|
| normal exit | `ExitCode` is the status |
| death by signal | `ExitCode` 1, as `execFile` reports a null status to its callers |
| the file could not be started | `ExitCode` 127, `SpawnErr` set, text `spawn <file> <ERRNO>` |
| non-zero exit | `Failed`, `Message` is `Command failed: <file> <args joined by a space>\n<stderr>` |

## Why not `os/exec`

- `exec.Cmd` adds `PWD` to the environment when `Dir` is set and de-duplicates entries. TypeScript passes the environment object as it is,
  and the credential-handling tests compare the environment byte for byte, so `Run` calls `os.StartProcess`.
- Node resolves a bare command name against the child's `PATH` (the `env` option), not the daemon's. `Resolve` does the same and
  falls back to `/bin:/usr/bin` when the child has no `PATH`.
- Output is decoded with `jscompat.DecodeUTF8` and argv and environment are encoded with `jscompat.ToUTF8`, so a lone surrogate in a
  command line reaches the child as the replacement character, as it does from Node.

## Differences from Node

- Stdin: Node gives the child a socketpair, `StdinOpenPipe` gives it a pipe whose write end the parent holds and never writes to.
  `StdinIgnore` is `/dev/null`. See `docs/migration/GO-STUBS.md`, Decisions for the operator (T10).
- `execvp`'s fallback of running an `ENOEXEC` file through `/bin/sh` is not replicated.
- `errno.go` holds the errno names and `FSMessage`, which builds `ENOENT: no such file or directory, lstat '<path>'` for the file
  errors the TypeScript code lets escape (the temp directory, the pinned cwd).

## Streaming (`Start`)

`Run` waits for the child and returns everything it wrote. `Start` is for a child whose output has to be read while it runs
(the device code from `aws sso login`): it takes an `OnStdout` and an `OnStderr` callback, gives the child `/dev/null` for stdin, and
`Wait` returns the exit code (-1 when a signal ended it) after both pipes have closed, as Node's `close` event does. `Signal` and
`Pid` let the caller kill the child on a timeout.
