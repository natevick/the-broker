# the-broker

Credential broker for a deprivileged AI agent. The agent (`agent`) holds **no
secrets**; it asks the broker to run credentialed commands on its behalf, and
writes are gated behind a human approval the agent cannot forge.

**This is a reference for you to fork.** It builds on
[eldar-os](https://github.com/benjaminwood/eldar-os). Its iOS approval app is
[Assent](https://github.com/natevick/assent).

The agent works in terminal sessions under a multiplexer, and the broker
supports two: [herdr](https://herdr.dev) and rex. Pick one per host; see
[Multiplexers](#multiplexers-herdr-or-rex).

To start a fork: copy `policy.example.yaml` to `policy.yaml` and
`config/site.example.json` to `config/site.json`, then edit both for your
profiles and tools. `name` and `icon` in the site config are what the approval
pane and the web app call themselves ([docs/tui.md](docs/tui.md#name)).

## Why

An agent that holds API tokens can leak them, and an agent that can edit its own
guardrails has none. This splits the roles across three OS users so the boundary
is enforced by the kernel rather than by the agent's good intentions.

| User | Holds | Can |
|---|---|---|
| `agent` (agent) | nothing | talk to the broker over a unix socket |
| `operator` (broker) | 1Password SA tokens | resolve creds, evaluate policy, ask for approval |
| `agentrun` (runner) | nothing | execute the command, with only the requested creds injected into its env |

`agent` cannot read `~operator` (0750), cannot `sudo` (flat deny), and cannot open
the approval socket (0600 `operator`). Those three facts are what make the rest
trustworthy — verify them before trusting anything below.

## Flow

```
agent: broker-run --profile work --cred GH_TOKEN -- gh pr create …
  → POST /exec on /run/the-broker/exec.sock   (argv, never a shell string)
  → boundary guard: refuse paths touching the broker's own dir, .ssh, .env, …
  → policy.yaml: allow (run) / ask (approve first) / deny
  → op run --no-masking resolves the op:// refs once; the broker holds the values in memory
  → sudo -n --preserve-env=GH_TOKEN -u agentrun -- gh pr create …
```

Secrets reach the command through the **environment**, never argv (argv is world
readable in `/proc`). The broker never writes a resolved secret to disk. It holds resolved values
in its own memory for `OP_SECRET_HOLD_TTL_MS` (default 10 minutes), keyed by service-account token
and reference and cleared on lockdown, and masks them in command output itself. OTP references and
`OP_SECRET_HOLD_TTL_MS=0` keep one `op run` per command, with op's own masking.

## Multiplexers: herdr or rex

The broker, broker-web and the approval TUI drive terminal sessions through
one CLI shape: herdr's. Under [herdr](https://herdr.dev) they call `herdr`
itself. Under rex they call `broker-rex` (source in `rex/`), an adapter that
takes the same argv, prints the same JSON and exits with the same statuses,
but talks to a rex server. Validation, argv and audit are the same code either
way.

| | herdr | rex |
|---|---|---|
| Install | herdr on `PATH` (or `BROKER_WEB_HERDR_BIN`) | `sudo bash deploy/install-broker-rex.sh` |
| broker-web | default | `BROKER_WEB_MUX=rex` |
| `broker-run` claims | `HERDR_PANE_ID` | `REX_BLOCK` |
| Other machines | `herdr machine add` | `machines` in `~/.config/broker-rex/config.json` |
| Approval popup | `tui/herdr-plugin` | none; the TUI brings its pane forward in Rex.app on a Mac |

herdr is the default when nothing is set. `docs/rex.md` covers rex setup,
moving existing herdr sessions into rex, and the known differences.

## Approvals

Anything policy marks `ask` needs a human. Two surfaces are offered
simultaneously and the first answer wins:

- **broker-web** (`web/`, a PWA over the tailnet) — the same approvals on a phone
  or desktop, with Web Push. It holds `approve.sock` open like the TUI does.
- **Terminal pane** (`bin/broker-approve`, a Go/Bubble Tea TUI) — runs as
  `operator` against a `0600` socket. A fixed-height
  frame with numbered tabs (Approvals, Sessions, Grants, Activity, Mode): a list
  of pending requests beside a detail pane with the full quoted command, the
  claimed session and workspace, creds, AWS identity and a draining countdown
  (`docs/tui.md`). The terminal bell rings for each new request. Inside a
  herdr pane (`HERDR_ENV`, `HERDR_PANE_ID` and `HERDR_BIN_PATH` all set) or a
  rex block (`REX_BLOCK` set, `HERDR_ENV` not) it
  reports the pane as `blocked` while requests wait and `idle` once the
  queue drains, with the pending count, repo and profile (never the command) as
  the message. Under rex it also brings its pane forward in Rex.app on a Mac and hands it
  back after the decision (`docs/tui.md`, "Taking the screen").
  Under herdr, with the plugin in `tui/herdr-plugin` linked from the broker user's own
  checkout (`herdr plugin link <operator checkout>/tui/herdr-plugin`; that
  directory must not be writable by the agent, since its manifest command runs
  as operator), each request that arrives with no card open
  also opens `broker-approve --overlay` as a herdr popup (70% x 60%, like Go To): a condensed
  card (position, countdown, session, creds, AWS, reason, quoted command) and its own connection to the
  approval socket. If herdr refuses the popup (`ui_busy`: Settings, Copy mode or
  another modal is open) it falls back to the zoomed overlay placement. A popup
  receives every key, so the card ignores input for 1s (again whenever a
  request leaves the queue), then `a` approves and `d` denies in one key (`y` and `n`
  only remind you of this). `A` (allow always, a standing grant) stays two-key: `A`,
  then a deliberate `Enter`; it only flashes the reason when Always is not offered
  (root, credentials, AWS). Every confirm prompt takes `Enter` to confirm, `Esc` to
  cancel, and ignores other keys. `Esc` dismisses. It closes when the queue empties or another channel answers.

Both are unforgeable by the agent. **Never** move approvals onto a channel whose
credentials the agent holds — that would let it approve its own requests.

## Layout

```
cmd/the-broker/ the daemon's main program (Go)
internal/       its packages, each with a README where the rules are not obvious
  daemon          HTTP over the unix sockets, approval race, write path, approval socket
  policy          argv-aware allow/ask rules, joined-string deny globs, canary linter
  readclass       which asks are determinable reads and run unprompted (docs/auto-approve-reads.md)
  hostexec, op    held secrets (or op run) → sudo → the runner, argv-direct (no shell)
  isolation       the home/config environment a credentialed run gets (docs/isolation.md)
  approval        approval request and result types, the Allow Always preview
  grants, queue, asks, alerts   the stores
  aws, gcp        short-lived cloud credentials (docs/aws.md, docs/gcp.md)
  session         which agent session a request came from
  writeguard      boundary paths that are refused even with approval
  sudo            root-request shape checks and the always-ask gate
  platform        what differs between Linux and macOS
tui/            Go source for the approval TUI
client/         agent side, installed to ~/.local/bin
  broker-run      the only way the agent runs anything credentialed
host/           privileged host side, installed to /usr/local/bin and /usr/local/sbin
  broker-umask-exec  restores umask 002 in the runner (sudo clamps it to 022); starts the python runner for --setenv and --fresh-dir
  runner.py          sets the isolation env and per-run dirs, installed to /usr/local/lib/the-broker
  broker-sudo-exec   root-side re-check + exec for brokered sudo
policy.yaml     the rule set (allow/ask/deny; default ask)
deploy/         systemd unit, sudoers fragments, install-root-access.sh, install-isolation.sh
```

## Policy

`default: ask`, first match wins. Every load is linted before adoption: the
default may not be `allow`, `**` is only legal as the last token of a pattern,
and a battery of canary commands (shells, `sudo`, container escapes,
boundary-file writes, blanket network, git options that execute a command)
must never resolve to `allow`. A policy that fails keeps the last good one; a
first-load failure fails closed.

### Pattern language

Allow and ask rules match the argv array, one token at a time. The pattern is
split on whitespace (outside quotes). Deny rules are unchanged: `*` globs the whole joined
command, so a deny still sees a flag wherever it sits. Narrowing a deny would
open a hole, so deny stays broad.

| pattern | matches |
|---|---|
| `git status` | exactly those two argv tokens |
| `git status **` | `git status`, then zero or more later tokens, none starting with `-` |
| `git -C * status` | `-C`, one non-option path, then `status` |
| `git clone https://*` | `https://` plus the rest of that one token |
| `git log --format=*` | one token with that prefix (`--format=%H`) |
| `psql -c "select 1"` | `psql`, `-c`, then the one argv token `select 1` |

A bare `*` is one argv token that does not start with `-`. A `*` glued to
other characters stays inside that one token and does not reach the next
argument. `**` is only legal as the last token; anywhere else the policy fails
lint. It matches the remaining positional arguments and rejects every token
that starts with `-`, including after `--`. Options have to be written out
literally (`git fetch --all`, `git remote -v`). A wildcard never consumes a
flag.

A token wrapped in double quotes is one literal argv token. It may contain
spaces, and `*` inside is a literal star, not a wildcard. `\"` and `\\` are the
only escapes. An unterminated quote, an unknown escape, text glued after the
closing quote, or a quote inside an unquoted token fails lint. Deny rules refuse
quotes: they glob the joined command, so a quote would be a literal character
that never matches the token it was written for. `ParsePattern` in
`internal/policy` is the one tokenizer for lint, matching, the canary probe and
grants.

Allow Always writes `<argv0> <subcommand> **` only for an allowlisted
subcommand CLI (git, gh, aws, kubectl, docker, npm, and the other CLIs
whose argv[1] is a subcommand in `policy.yaml`). argv[1] has to match
`/^[a-z][a-z0-9-]*$/`. Exec-capable subcommands are refused (`git push`,
`git submodule`, `docker run`, `docker compose`, `npm install`, `gh api`,
and the rest of that denylist). Anything else is refused with
"Allow Always isn't available for <argv0>; approve once or create a grant".
The blanket `<argv0> **` form is not written. The canary probe still
refuses a pattern handed to it that would allow a canary. The migration
of the old allow rules was checked rule by rule against the audit log. A quoted argv0 is refused.

The agent can propose a full policy rewrite (`broker-run --policy < file`), but
it is linted *before* a human ever sees it — approval cannot override the canary
gate.

Git config injection is denied by coarse globs. `git * -c*` matches the text
` -c` anywhere in the joined command, so a commit subject that contains it
(`git commit -m "fix -c thing"`) is denied. `git switch -c <branch>` and
`git -C <dir> switch -c <branch>` sit above that deny as exact ask rules: one
non-option branch name, nothing else. An extra token falls through to the deny.
`git switch --create <branch>` does not contain ` -c` and stays ask.

### Credentials on allow rules

An `allow` rule only covers the command. To run it **with credentials** and no
prompt, the rule has to name them:

```yaml
- match: "crunchy scope *"
  action: allow
  creds: [CB_API_KEY]        # exact env-var names, no wildcards
  profiles: [work]           # optional; exact profile names
```

A request with `--cred` stays `allow` only when every requested name is in
`creds` and, if `profiles` is set, `--profile` is in it. If not, it drops to
`ask`. The prompt shows the cred names (never values), and autonomous sessions
queue it, with the cred names shown in `/queue`. An allow rule without `creds`
never hands out credentials unprompted. Credential-free requests, deny rules and
ask rules work as before. `creds`/`profiles` on a deny or ask rule fail lint.

Allow Always adds a credential-free `<argv0> <subcommand> **` rule only
for an allowlisted subcommand CLI, and never for `git push`. It never
grants credentials, it never overrides a file rule whose action is deny,
and it can only upgrade ask to allow. The canary probe still runs on the
pattern.
`--aws` counts as requesting `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and
`AWS_SESSION_TOKEN`, so the rule must list all three. `aws_profiles` still gates
which account.

**Migration:** deploy the broker first, then a policy that adds `creds:` (and
`profiles:` where the cred exists in several profiles) to every allow rule that
legitimately runs with credentials. Until that policy lands, those requests
fall back to approval (fail-closed). Before you deploy, grep cron scripts and
wrappers for `broker-run --cred` against allow-tier commands. Each one needs a
matching annotation, or it will queue or prompt instead of running.

## Queueing a command for approval

`broker-run --queue [--reason R] [--profile P --cred K ...] -- <argv>` is for
scripts with no human at the prompt. It sends the request with `autonomous:
true`. If policy allows the command it runs exactly as it would without the
flag. If policy would ask, the command is queued instead, the client prints the
queued id on stdout and exits 0, and broker-web shows it under `[queued]` with
Approve and Deny and sends a `queued` push. Approve runs that exact argv; Deny or
`QUEUE_TTL_MS` (default 24h) drops it, unrun. A deny, lockdown or full queue
(25 pending) exits 1. An identical pending request returns the existing id
instead of queueing twice. `--queue` cannot be combined with `--sudo`,
`--write`, `--policy`, `--notify`, `--ask`, `--ask-show`, `--aws-profiles` or
`--aws-login`.

An autonomous request never gets more than an interactive one. It cannot use a
grant that carries credentials or an AWS profile, root and policy writes refuse
it, lockdown and file denies are checked before the queue, and under
`autoApproveReads` it queues where an interactive request would auto-run. In
bypass mode an ask runs for both, which is parity. Approving a queued item
re-checks lockdown, cwd and the AWS profile tier, not command rules added after
it was queued; the 24h expiry bounds that window.

## Grants

A grant turns `ask` into a run for one exact context, for a limited time. It
matches only under the same 1Password profile, AWS account and role, and creds
set it was created with, and only after policy says `ask`: a `deny`, an AWS profile that
`aws_profiles` does not list, root (`--sudo`) and `--policy` are never widened.
Lookup runs before the autonomous queue and before the "no approval channel"
denial, so a matching grant runs with no human present. An autonomous request
does not use a grant that carries credentials or an AWS profile; that request
stays queued. A grant with neither still applies.
Grant patterns use the argv pattern language above (`**` only as the last
token). The canary probe is the same strict matcher as Allow Always. A file
deny is checked before a grant, and a grant is checked before Allow Always.
Default 15 minutes;
`indefinite` is allowed. State lives in `grants.json` (0600, next to
`policy.yaml`, `GRANTS_PATH` to move it), is a boundary file, and every create,
use, edit, extend, revoke and expiry is audited, with the grant id on the
executed command.

Only `approve.sock` can create, edit, extend or revoke. `exec.sock` can read
(`GET /grants`, `GET /policy`) and any write is a 403. The same socket carries mode changes and a read-only
audit tail (`activity.subscribe` writes nothing). Wire protocol: `docs/grants.md`.

## Root access

Two paths, both installed once by the operator with `sudo deploy/install-root-access.sh`
run from his own checkout (the script refuses to run from `/srv/agent`, which the
agent can write).

**Brokered sudo** — `broker-run --sudo [--reason R] -- <cmd> [args...]`.
Every call waits for a human. A policy `allow` still asks, bypass mode still
asks, Allow Always is not offered (and counts as a denial if sent), and
autonomous sessions are refused rather than queued. The policy's deny tier still
wins, checked on both the requested and the resolved command. The broker runs
the root-owned wrapper `/usr/local/sbin/broker-sudo-exec` as operator: once with
`--check` before anyone is asked, then for real after approval, with the argv
shown in the prompt (`ROOT [...]`, command path resolved). It runs from operator
and not agentrun because allow-tier commands run as agentrun with no approval, so
a root rule there would be root without one.

What you approve is what runs: root commands always run in `/`, path arguments
must be absolute, the command and its arguments must be printable ASCII, and the
command must resolve through root-owned directories (no swappable symlink).

If operator itself holds a blanket `NOPASSWD: ALL`, the broker process was
already root-capable before this, and the wrapper is defense in depth inside it.

The wrapper refuses shells and interpreters, privilege tools, protected paths
(sudoers, PAM, shadow, the broker's own files, `~operator`, `.ssh`), setuid and
capabilities, privileged group changes, local `.deb` files and apt source
changes, and any binary that is not root-owned. That list is a tripwire, not a
wall: the approval is the gate. Approving a root `cp` or `install` of a file the
agent wrote is approving that file's contents as root code.

**Pre-approved** — `/etc/sudoers.d/agent-preapproved`: exact argv, no wildcards,
no approval. Each addition is a reviewed change to `deploy/sudoers.d/` plus a
re-run of the installer.

**Brokered commands** — `/etc/sudoers.d/broker-exec`: the operator may run
`broker-umask-exec` as the runner. Classic `sudo`, on macOS too, writes the value
of every credential it passes on to the system log, so its log is off for this
one program; the broker's audit log records each command. `sudo-rs` logs no
values, and the installer leaves the setting out there. If brokered commands ran
under classic `sudo` before this rule was installed, treat those credentials as
logged and rotate them.

**GCP token handoff** — `/etc/sudoers.d/broker-runner`: the operator may run the
few programs in [docs/gcp.md](docs/gcp.md#handoff) as the runner.

**Rex on macOS** — `/etc/sudoers.d/broker-rex`, only with `--rex-user`: the
operator may list and show that person's rex terminals, and nothing else. See
[docs/macos-port.md](docs/macos-port.md#rex).

**macOS** — `install-root-access.sh` takes `BROKER_USER`, `BROKER_RUNNER_USER`
and `BROKER_AGENT_USER` (default `operator`, `agentrun`, `agent`), and skips the
pre-approved systemd restart. The wrapper compares protected paths by file
identity and ignores case there, because one file has many spellings on macOS.

## Install the daemon

The daemon is one static Go binary, from `cmd/` and `internal/`. Build it as
yourself, then run one installer as root. Both installers first check that the
new binary loads the installed policy and that it passes lint, and change nothing
if it does not ([docs/cutover.md](docs/cutover.md)).

```bash
tools/build-go.sh

sudo bash deploy/install-daemon.sh                       # Linux: installs it and restarts the broker unit
sudo bash deploy/install-daemon.sh --rollback            # back to the binary and unit it replaced

bash deploy/macos/install.sh --agent AGENT --dry-run     # macOS: print every step first
sudo bash deploy/macos/install.sh --agent AGENT
sudo bash deploy/macos/install.sh --agent AGENT --with-gcloud   # also a root-owned gcloud, updated every night
sudo bash deploy/macos/install.sh --uninstall
```

What the macOS installer creates, how to approve and how to remove it are in
[docs/macos-port.md](docs/macos-port.md#deploy-on-macos). `AGENT` is the
existing, non-admin user the agent runs as.

## Development

```bash
go vet ./... && go test ./...                       # the daemon
test/run_all.sh                                     # the whole suite (LINUX_ONLY=1 steps run on Linux only)
test/diff/run.sh                                    # the daemon's answers against the recorded ones (test/diff/README.md)
test/diff/run.sh --accept                           # after an edit to a policy file: list and save the answers that moved
go run ./cmd/the-broker policy-check policy.example.yaml config/site.example.json   # does this policy load and pass lint
(cd tui && CGO_ENABLED=0 go build -ldflags="-s -w" -o ../bin/broker-approve .)
(cd web && go vet ./... && go test ./... && go build -buildvcs=false -o ../bin/broker-web .)   # web app, see docs/web-setup.md
node --test web/jstest/lib.test.mjs                 # web frontend helpers
./test/install_broker_rex_test.sh                   # rex adapter installer, docs/rex.md
```

Deploy = build and run the installer again.

## Not committed

`.env` (SA tokens), `run/` (audit log, queue, sockets), the built
binary. See `.env.example` for the shape of the config.

## License

[PolyForm Shield 1.0.0](LICENSE.md): you may use, change and run it for
any purpose except providing a product that competes with it.

[![License: PolyForm Shield 1.0.0](https://img.shields.io/badge/license-PolyForm%20Shield%201.0.0-blue)](LICENSE.md)
