# internal/hostexec

Port of `src/hostexec.ts`: run a command as the runner user under `sudo -n -u`, with credentials only in the child's environment.

## What `Exec` does

1. Verifies the pinned cwd (`VerifyPinnedCwd`): a directory the broker owns, not group- or world-writable, searchable, empty, and every
   ancestor owned by root or the broker and not group- or world-writable. Any other state refuses the command with the reason.
2. Picks the isolation mode from the reference and injected-variable counts (`isolation.ModeFor`), and refuses the command when a host
   file for that mode is missing, not a regular file, owned by someone else or group- or world-writable (checked at most every 5 s).
3. Builds the runner argv (`isolation.RunnerArgv`) behind the umask wrapper, if `BROKER_UMASK_WRAPPER` exists when the `HostExec` is built.
4. With references and an account token: resolves the secrets (`op.Manager.ResolveSecrets`, held per token and reference) and runs
   `sudo -n --preserve-env=<names> -u <runner> -- <runner argv>` with the secrets in the child environment, masking their values in
   the output. With the hold off, or when a resolve fails in a way that falls back, it runs
   `op run --env-file=<refs file> -- sudo ...` instead, and the refs file holds references only.
5. Starts a rate-limit cooldown when a failed `op run` reports one.

A credential reaches the runner through the environment of `sudo`, which `--preserve-env` passes on. It is never an argument and never
written to a file by the broker.

## Why the test is built the way it is

`test/exec_env_e2e_test.sh` runs the Go `hostexec` (through `test/execprobe`) against a fake `op` on `PATH` and a real `sudo -n -u
$BROKER_TEST_PEER_USER` standing in for the runner, with `test/execchild` as the command. The child stays alive until the test releases
it, so the test can inspect it while it runs:

| Check | Linux | macOS |
|---|---|---|
| the credential is in the child's environment | `sudo -n -u <peer> cat /proc/<pid>/environ` | `sudo -n -u <peer> ps -ww -E -o command= -p <pid>` |
| the child's argv is the asked-for command | `ps -ww -o args= -p <pid>` | the same |
| no process anywhere has a credential in its argv | `ps -axww -o args=` | the same |
| no file under the run directory, the temp directory, the host files or the binaries holds a credential | `grep -rIlF` | the same |
| the cwd is the pinned directory | the child `stat`s `.` and the test compares device and inode with the pinned directory | the same |
| the umask wrapper's mask is applied | the child reports its umask | the same |

On macOS `ps -E` shows the environment only to the process's own user, so the test reads it as the peer, which is the user the child runs
as. Run as another user it prints the argv alone. The cwd is compared by inode rather than by path because the peer cannot walk the
repository's parent directories (`getcwd` fails for it). The credential is a random fake value and the `op` is a fake script that checks
a fake token; the test refuses to run if the `op` it would find on `PATH` is not the fake. Four seeded mistakes (a credential appended to
argv, written to a temp file, a changed umask, a changed cwd) each turn the test red.

## Tests

`budget_test.go` ports `test/op_run_budget_test.ts`, `secrethold_test.go` ports `test/op_secret_hold_test.ts`, `cwd_test.go` covers the pinned
cwd. The differential corpus `test/diff/corpus/op*.jsonl` runs `Exec`
and `ExecRoot` against shared fake `op` and `sudo` scripts and compares the argv, environment and cwd of each child, plus the result.
