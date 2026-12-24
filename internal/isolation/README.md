# internal/isolation

Port of `src/isolation.ts`.

| File | Holds |
|---|---|
| `isolation.go` | `ModeFor` and `RunnerIsolation` (pulled forward from T10 because `internal/readclass` calls them) |
| `host.go` | `RunnerArgv` (the umask wrapper, `--setenv` and `--fresh-dir` flags), `HostFilesFor` (the files a mode needs on the host), `HostIsolationProblem` (the first host file that is missing, not a regular file, owned by someone else or group- or world-writable) |

`host_test.go` ports `test/isolation_test.ts`. `internal/hostexec` is the caller.
