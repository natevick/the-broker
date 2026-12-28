# Installing the broker on macOS

Three users keep the roles apart, as on Linux: `agent` holds nothing, `operator` holds the
1Password service-account tokens, and `agentrun` runs the commands. The install needs root, so a
person runs it, never the agent.

`deploy/macos/install.sh` does the whole install. It has been run for real on one Mac
(2026-12-22 and 23); a reboot and `--uninstall` have not been tried there. Run `--dry-run`
first: it needs no root, changes nothing, and prints every command and file.

## Before

- An existing agent user that is not an admin.
- Root-owned copies of `gh` and `op` (and `aws` if you use it) in
  `/usr/local/bin`. Homebrew's files are writable by the admin user, so they are refused:
  `sudo install -o root -g wheel -m 0755 "$(brew --prefix)/bin/gh" /usr/local/bin/gh`.
  Copy them again after an upgrade. For `gcloud`, see [gcloud](#gcloud).
- `tools/build-go.sh`, and for the terminal approver
  `(cd tui && CGO_ENABLED=0 go build -o ../bin/broker-approve .)`.

```
sudo bash deploy/macos/install.sh --agent AGENT
```

With no policy installed it sets everything up, does not start the daemon, exits 3 and
says which file to create. `--example-policy` starts from `policy.example.yaml` instead.
With a policy installed, it first runs the [policy check](cutover.md#the-policy-check) on
it as you, not as root, and stops if that fails.

## What it creates

| What | Detail |
| --- | --- |
| Hidden users `operator`, `agentrun`, `brokerhook` | uid below 500, no shell, no password, each with its own group `broker-<user>`. macOS already has a group named `operator` |
| Group `broker` | the agent, operator and webhook users; guards `exec.sock` |
| `/var/db/the-broker/` | the three homes (0700). The operator's holds `.env`, `policy.yaml`, `run/` (audit, queue, grants) |
| `/var/db/the-broker/run/` | `exec.sock`, `approve.sock`; 0750, plus search for `agentrun` |
| `/usr/local/lib/the-broker/`, `/usr/local/bin`, `/usr/local/sbin` | the daemon, approver and wrappers, all root-owned |
| `/etc/the-broker/`, `/etc/sudoers.d/broker-*` | isolation config and three sudo fragments, four with `--rex-user` |
| `/Library/LaunchDaemons/dev.the-broker.daemon.plist` | the daemon, as `operator`; no secrets in it |

The sockets are not under `/var/run`: that directory is `0775 root:daemon`, and the daemon
refuses to run commands below a group-writable directory. `/var/db` also survives a
reboot, so nothing has to recreate the directory at boot.

Not installed: broker-web, the webhook service and the tool updater (`agent-tool-update`).

## Approve

```
sudo -H -u operator env BROKER_APPROVE_SOCKET=/var/db/the-broker/run/approve.sock \
  /usr/local/lib/the-broker/broker-approve
```

This asks for your password; the installer adds no `NOPASSWD` rule for you. broker-web
would also have to run as `operator`. The agent sets
`BROKER_SOCKET=/var/db/the-broker/run/exec.sock` for `client/broker-run`, and logs out
and in once to pick up the group.

## Rex

The operator cannot open your rex server. To get the Sessions tab, and a panel that comes to the front for a request, build
the adapter with `(cd rex && CGO_ENABLED=0 go build -o ../bin/broker-rex .)` and add `--rex-user YOU` to the install command.
The approve command it prints then also passes `REX_BLOCK`; run it in a rex terminal.

This adds one sudo rule, `/etc/sudoers.d/broker-rex`: the operator may run
`/usr/local/lib/the-broker/broker-rex-bridge` as you. That script accepts four commands and refuses the rest:

| Command | What it does |
| --- | --- |
| `agent list`, `workspace list` | names, folders, titles and status of your rex terminals |
| `agent focus`, `agent back` | shows a terminal in Rex, or goes back |

It cannot read a terminal's contents, type into one, start one or use another machine. The agent and the runner get
nothing. The panel's own status needs no rule, because it is written to the panel's own terminal.

Give the flag on every run. A run without it removes the rule and the adapter.

## gcloud

`--with-gcloud` installs a root-owned `gcloud` and keeps it up to date. It needs its own Python, because the one macOS
ships is 3.9 and gcloud wants 3.10 or newer. A copy from Homebrew or mise will not do: your account can change it.

| What | Detail |
| --- | --- |
| `/usr/local/bin/gcloud` | a small launcher for the current copy |
| `/usr/local/lib/the-broker/gcloud/` | the current and the previous copy, about 400 MB each |
| `/usr/local/sbin/broker-gcloud-update` | the updater |
| `/Library/LaunchDaemons/dev.the-broker.gcloud-update.plist` | runs it as root every night at 04:05, or at the next wake; log in `/var/log/broker-gcloud-update.log` |

- gcloud comes from Google's component list, and Python from the newest `astral-sh/python-build-standalone` release, in the
  minor version Google bundles. Every download must match the sha256 its publisher lists.
- A new copy runs once as `nobody`, never as root, and must report the expected version. Then the launcher is replaced in one
  step. If anything fails, the old copy stays.
- It has `gcloud` only, not `bq` or `gsutil`. Apple silicon only.
- It refuses to replace a `/usr/local/bin/gcloud` it did not make.

Give the flag on every run. A run without it removes the job and the copies. To update now: `sudo /usr/local/sbin/broker-gcloud-update`.

## Secrets, upgrades, removal

Create `/var/db/the-broker/operator/.env` (owner `operator`, mode 0600), then
`sudo launchctl kickstart -k system/dev.the-broker.daemon`. To upgrade, build and run the
installer again; if the new daemon does not answer, the previous one is put back.

`sudo bash deploy/macos/install.sh --uninstall` removes the daemon, rules, files, users
and groups it made. It keeps the three homes, owned by root.

After the daemon starts, the installer checks that the agent cannot read the operator's home, use
sudo or open `approve.sock`, that `agentrun` cannot read the home, and that the operator
can run the wrapper as `agentrun`.
