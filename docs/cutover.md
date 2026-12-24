# Installing the daemon, and going back

Build as yourself. The installer needs root.

```
tools/build-go.sh
```

## Linux

```
sudo bash deploy/install-daemon.sh
```

It installs the binary root-owned in `/usr/local/lib/the-broker` and changes only `ExecStart` in
the `the-broker` unit. A host with no unit gets `deploy/the-broker.service`. Before it changes
anything it runs the [policy check](#the-policy-check) on the policy the unit really uses, as the
broker user. Then it restarts the service and waits for `/status`. If the daemon does not answer,
the old unit and binary are put back and restarted.

It replaces an `ExecStart` that is its own binary, or the `npm start` of older versions, and
refuses any other. It also refuses a unit with a drop-in that sets `ExecStart`. Move the drop-in
aside (`10-name.conf` to `10-name.conf.off`) and run it again.

### Going back

```
sudo bash deploy/install-daemon.sh --rollback
```

This undoes the last install: the previous binary and the previous unit come back. It is one step,
not a history. For an older version, check that version out, build it and run its own installer.
Installers from before the `policy-check` command also need Node 22 and `npm ci`.

If the previous unit ran `npm start`, the rollback is refused when the checkout has no
`package.json`, because that daemon was removed from the repository. A
`the-broker.service.typescript` left by an older installer is not used any more; you can delete it.

## macOS

```
bash deploy/macos/install.sh --agent AGENT --dry-run
sudo bash deploy/macos/install.sh --agent AGENT
```

There is no `--rollback`: check out the older version, build it and install it. `--uninstall`
removes the service and keeps the homes, policy, audit and grants. See
[macos-port.md](macos-port.md#deploy-on-macos).

## The policy check

```
the-broker policy-check <policy.yaml> <site.json>
```

It loads the policy and the site config as the daemon does, and prints one line. It writes nothing
and does not print the policy; for a policy that fails, the line quotes the rule or the parser's
message. Both installers run it with the binary they are about to install, so the binary that is
checked is the one that will run. A binary without the command is refused and not started.

To run it by hand, be the broker user (it refuses root) and use the working directory of the
service, so that it finds the same `.env`:

```
/path/to/dist/go/linux-amd64/the-broker policy-check /path/to/policy.yaml /path/to/config/site.json
```

| Exit code | Meaning | What to do |
| --- | --- | --- |
| 0 | The policy loads and passes lint. The line names the site config, the GCP profiles and the binary's hash | Install |
| 4 | The policy fails lint. The line has the first error | Fix the policy |
| 5 | The check could not run | Fix what the line names and run it again |

- **`.env`:** it stops with code 5 if `.env` sets `POLICY_PATH` or `BROKER_SITE_CONFIG` to another
  file than the one you named, because the daemon would use that one. A variable you export wins,
  as it does in the daemon.
- **Site config:** a file that is not there is allowed, and the line says so. The daemon then trusts
  no work profile and no Fly app for auto-reads.
- **`gcp_profiles`:** the daemon uses the profiles that the policy lists. Read their names in the
  line before you install a policy that has new ones.
- **Time limit:** `BROKER_POLICY_CHECK_TIMEOUT`, in seconds (default 60).

`--accept-gcp-profiles` is gone from both installers. They stop, change nothing, and ask you to run
the same command without it.
