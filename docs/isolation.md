# Isolated runs

The agent can run code as `agentrun`, so it can plant config in `/home/agentrun` that redirects a token the broker injects. Proven: a `~/.honeybadger-cli.yaml` `endpoint` made `badger` dial a chosen host, and gh's `http_unix_socket` sent a token to a socket. Documented: curl's `.curlrc`, git's `http.proxy`, aws plugins and `endpoint_url`, `~/.psqlrc` through `cb psql`.

## What a credentialed run gets

A credentialed run is one with `--cred` refs or `--aws` STS env. After the sudo boundary, `runner.py` sets (see Runner below):

| Variable | Value |
|---|---|
| `HOME`, `XDG_CONFIG_HOME`, `XDG_CACHE_HOME`, `XDG_DATA_HOME`, `XDG_STATE_HOME`, `GH_CONFIG_DIR`, `DOCKER_CONFIG` | the pinned empty read-only dir (`run/empty-cwd`) |
| `FLY_CONFIG_DIR` | `/home/agentrun/.fly`, flyctl's existing config dir (`BROKER_RUNNER_HOME` changes the home) |
| `CURL_HOME` | `/etc/the-broker/curlhome`, root-owned, holds an empty `.curlrc` |
| `AWS_CONFIG_FILE`, `AWS_SHARED_CREDENTIALS_FILE`, `PSQLRC`, `NPM_CONFIG_USERCONFIG` | `/dev/null` |
| `GIT_CONFIG_GLOBAL` | `/etc/the-broker/gitconfig`, root-owned, installed from `deploy/the-broker-gitconfig` |
| `KUBECTL_KUBERC` | `false` |
| `PYTHONNOUSERSITE` | `1` |
| `AGENT_GH_AUDIT` | `/home/agentrun/.local/state/agent-gh-audit.jsonl` |

The gitconfig carries what agentrun's own `~/.gitconfig` had, as reviewed content: `core.sharedRepository = group`, and the `gh auth git-credential` helper for github.com and gist.github.com (gh reads `GH_TOKEN` from the environment). Add a `safe.directory` entry there, not in agentrun's home.

`CURL_HOME` is needed because curl falls back to the passwd home even when `HOME` changes. The root curl wrappers also pass `-q` as the first argument. `AGENT_GH_AUDIT` keeps the `crunchy`, `badger` and `flyio` audit lines landing in the real file, since the wrappers already honour it and would otherwise write into the read-only dir.

Auto-reads keep the six home variables only. Runs with no credentials keep today's environment.

## Runner

`/usr/local/bin/broker-umask-exec` is a POSIX sh front-end: `umask 002`, then `exec "$@"` exactly as before. If its first argument is `--setenv` or `--fresh-dir` it execs `/usr/local/lib/the-broker/runner.py` (root-owned, `python3 -I`) instead:

```
broker-umask-exec [--setenv NAME=VALUE]... [--fresh-dir VAR[,VAR...]] -- argv...
```

The runner sets the variables itself, so no `env(1)` sits in front of the command and an argv0 such as `HOME=x` is just a program name. Everything after `--` is the command, including an argv0 of `--fresh-dir` or `--setenv`. Intake also refuses any `command` that contains `=` or starts with `-`. SIGPIPE and SIGXFSZ are reset to default before the command starts.

With `--fresh-dir` the runner creates a `0700` `mkdtemp` dir, points each variable at it, runs the command without `exec`, forwards `TERM`/`INT`/`HUP`/`QUIT`, removes the dir, and exits with the child's code (or dies by the child's signal). The broker picks the variables from a table in `src/isolation.ts`, keyed by exact argv0:

| argv0 | Fresh dir | Why |
|---|---|---|
| `crunchy` | `XDG_CONFIG_HOME` | cb refetches its team cert |
| `gh` | `XDG_CACHE_HOME` | `gh run view --log*` caches |

`flyio` is deliberately not in the table. flyctl needs a writable `FLY_CONFIG_DIR` (it fails on a read-only HOME even for `version`, checked), but a fresh one per run made every `deploy` or `ssh console` leave a WireGuard peer and an orphaned `flyctl agent` behind (about 36 a month). flyio's config has no endpoint key and the env token wins over `access_token`, so it uses the existing `/home/agentrun/.fly`. The residual is WireGuard state in a agentrun-writable dir.

Checked offline under a read-only HOME: `rwx --version`, `cb version`, `hb --version`, `gh --version`, `aws --version` and an offline `aws` call with `/dev/null` config (region comes from `AWS_DEFAULT_REGION`). `rwx`, `badger`, `aws`, `nr-api`, `perplexity-api` and the python scripts get no fresh dir.

## Host files are required

Before an isolated run the broker checks that the front-end, `runner.py` and, for credentialed runs, `/etc/the-broker/curlhome/.curlrc` and `/etc/the-broker/gitconfig` exist, are regular files, are root-owned and are not group- or world-writable (cached for 5 seconds). If not, the run is refused with `host isolation not installed: run deploy/install-isolation.sh`. A broker restarted before the install therefore fails closed instead of running without isolation.

## Curl wrappers

The vendored root wrappers (`perplexity-api`, `gemini-image`, `composio-api`, `tailscale-api`) run `curl -q` and pass no secret in curl's argv: the header or OAuth form fields go in a curl config on stdin (`curl -q -K -`, written with the `printf` builtin). `/proc` has no `hidepid`, so an argv key would be readable by any uid during the call. A key containing a quote, backslash or newline cannot be written into a config line and is refused.

## Policy

`rwx logs` and `rwx artifacts download` are allowed only with `--output /srv/agent/*` (optional `--task`, `--zip`, `--all`, `--auto-extract[=true|false]`, in the orderings seen in the audit). The bare forms are denied with "use --output /srv/agent/..." because rwx would write into the read-only `$HOME/Downloads`. Both also take the deprecated alias `--output-dir /srv/agent/*` in the same forms. Any other output path and `--open` ask, and a `..` is denied. The `--output` forms have asked since the argv matcher of 2026-10-16, so against main this widens what runs unprompted, to paths under `/srv/agent` only.

## Auto-fix worker

agent-webhooks pushes a fix branch and opens a draft PR with no tap, for two pipelines: CI failures on `natevick/dotfiles` (profile `personal`, clone `/srv/agent/ci-fix-<run>-<hex8>/repo`, branch `agent/ci-fix-<run>`) and Honeybadger alarms on the work app's repo (the work profile, clone `/srv/agent/alarm-fix-alarm-<hex32>-<hex8>/repo`, branch `agent/alarm-fix-<hex32>`). Each is a set of four allow rules with `creds: ["GH_TOKEN"]`, in the auto-fix section of `policy.yaml`:

| Call | Shape |
|---|---|
| push | `git -C /srv/agent/<kind>-*/repo push -u origin agent/<kind>-*` |
| ref check | `gh api repos/<repo>/git/ref/heads/agent/<kind>-* --jq .object.sha` |
| PR | `gh pr create --repo <repo> --base <*, or main for alarms> --head agent/<kind>-* --draft --title * --body-file /srv/agent/<kind>-*/pr-body.md` |
| reviewer | `gh pr edit https://github.com/<repo>/pull/* --add-reviewer operator` |

The worker's push is `git -C D -c safe.directory=D push -u origin B`, and the `git -C * -c*` deny refuses every `-c`. A deny glob cannot say "the `-c` value equals the `-C` value", so `src/policy.ts` canonicalises for rule matching only: when the argv is exactly those 9 tokens, the two `D` values are equal, and `(D, B)` are a CI pair or an alarm pair with the same run id (CI dir with CI branch, alarm dir with alarm branch, `<n>` or `<hex32>` equal), the `-c safe.directory=D` pair is dropped before the rules are tried. Anything else, including a second `-c`, `safe.directory=*`, an extra token, `--`, another order or a `D` outside the regexes, matches the deny as before. The built-in push denies (force, delete, `:` and `+` refspecs, `main`/`master`, tags) run on the original argv, so they still apply. Credentials come from the allow rule: the root-owned `/etc/the-broker/gitconfig` supplies the `gh auth git-credential` helper, so the command carries no `credential.helper`.

The policy pins the command line, not the destination repo or ref. `safe.directory` tells git to trust the repo's own config, and that config is agent-written: in the clone, `git config remote.origin.push refs/heads/agent/ci-fix-1:refs/heads/main` makes the allowed argv push to `main` (reproduced with git 2.53), `remote.origin.pushurl` or `url.*.insteadOf` can send the push to another repo, and a `.git/hooks/pre-push` runs as `agentrun` with `GH_TOKEN` in its environment. So "nothing here can merge or push to a base branch" is not a policy-layer guarantee; the built-in push denies see only the argv. This does not raise the ceiling: it is the existing residual under Limits (a credentialed git run inside a agent-owned checkout reads config the agent wrote), and the agent can already reach the token through same-uid `/proc/<pid>/environ` and other credentialed allows. The guarantees that hold are GitHub-side: a fine-grained token scoped to `natevick/dotfiles` and the work app's repo, and branch protection on `main` with "do not allow bypassing" (an admin token bypasses protection by default). CI bases are whatever branch the failing run was on, usually unprotected, so protection on `main` does not cover them. Within the policy, the push rule is one `agent/` branch, the PR rule requires `--draft` from a `agent/` head, and `gh pr merge` or a `gh pr edit` with any other flag asks.

The `--body-file` is published to the PR, so it is pinned to `/srv/agent/<kind>-*/pr-body.md`. An allow rule's glob token (one with text around the `*`, such as `/srv/agent/ci-fix-*/pr-body.md`) never matches a token that has a `..` path segment, which keeps that pin from reaching other files. A bare `*` token is not covered: it matches any one non-option token, so `--base ..` is accepted, and that is harmless because the base is not read as a path. The check applies to allow rules only; an ask or deny that matches a `..` token still asks or denies. Residual: the agent owns `/srv/agent`, so it can make `pr-body.md` a symlink to any file `agentrun` can read, and the PR on the operator's repo will show it. That is the same accepted symlink case as `--output` under Limits. The no-`-c` push and the PR rules are pinned by clone path and branch prefix but do not compare run ids; only the `-c` form does.

A request with no credentials also matches these rules, because the matcher lets a credentialless run through a creds-gated allow. It has no token to push or call the API with. Checked 2026-10-20: `agentrun`'s home has no `~/.config/gh/hosts.yml`, no `~/.git-credentials` and no git credentials file, only a 370-byte `~/.gitconfig`, so a credentialless push has no stored login to use.

## Host install

Run from your own checkout. The script walks every source file and its ancestors and refuses unless they are owned by root, the install owner or `$SUDO_USER` and are not group- or world-writable (a root-owned sticky dir such as `/tmp` is accepted):

```
sudo bash deploy/install-isolation.sh
sudo systemctl restart the-broker
```

Install first, restart second; the broker refuses isolated runs until the host files exist. The script installs `runner.py`, the front-end, the curl wrappers, the gitconfig and the empty `.curlrc`. It is idempotent, backs up anything it replaces under `/var/backups/agent-isolation-*`, and prints a verification.

## Limits

- Same-uid `environ`. A concurrent `agentrun` process can read `/proc/<pid>/environ` and can race a fresh dir. That is already the case for injected tokens, so this does not raise the ceiling. Moving credentialed runs to a uid the agent cannot signal is a separate structural change.
- `kubectl` is not fixed here. Its kubeconfig and exec plugins are a separate change.
- agent-written scripts under ask. Approval covers the command line, not the contents of a script the agent wrote, and that script runs with the injected token.
- A `SIGKILL` of the runner itself leaves its fresh dir behind in `TMPDIR`.
- A symlink in `/srv/agent` can still redirect `--output` out of `/srv/agent`. That is accepted: the agent owns `/srv/agent`, so it could write there directly.
- Repo-local `.git/config` and hooks are agent-writable, so a credentialed git or gh run inside a agent-owned checkout still reads config the agent wrote.
- OpenSSH and libpq use the passwd home, not `HOME`: `~/.ssh/config` and `.pgpass` (and `~/.pg_service.conf`) under `/home/agentrun` still apply to a credentialed `ssh` or `psql`.
- flyio's WireGuard state lives in a agentrun-writable dir (see Runner).
- The `safe.directory` list is fixed in `deploy/the-broker-gitconfig`. A credentialed git run in a repo that is not listed reports dubious ownership; adding one is a reviewed change plus a rerun of the install script. The one exception is in code: the auto-fix push passes `-c safe.directory=<clone>` for two path families, `/srv/agent/ci-fix-<n>-<hex8>/repo` and `/srv/agent/alarm-fix-alarm-<hex32>-<hex8>/repo` (see Auto-fix worker), so those clones are trusted without a gitconfig entry.
