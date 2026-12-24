# Brokered AWS access

The agent never holds AWS credentials. It names a profile; the broker resolves
that name to a concrete account and role, decides, mints short-lived STS
credentials on the broker host, and injects them into exactly one child process.

```sh
broker-run --aws-profiles                              # what exists, and each one's tier
broker-run --aws corp-prd-ro -- aws s3 ls s3://bucket   # read role, auto-allowed
broker-run --aws corp-prd-rw -- aws s3 cp a s3://b/c    # write role, always asks
broker-run --aws-login ops                              # re-authenticate the SSO session
```

## The two gates

An AWS request passes through two independent decisions and **the stricter one
wins**:

| | source | example |
|---|---|---|
| command tier | `rules:` in policy.yaml. Allow and ask match argv token-wise; deny still globs the joined command | `aws s3 rm*` → deny |
| profile tier | `aws_profiles:` in policy.yaml, matched **exactly** on the profile name | `corp-prd-rw` → ask |

```yaml
aws_profiles:
  corp-prd-ro: allow          # CorpEngineeringReadOnly
  corp-prd-rw: ask            # CorpEngineeringAccess — a human sees every one
```

Consequences worth stating out loud:

- **A profile that is not listed is denied.** Silence never grants.
- **A wildcard key is a lint error.** Profiles are matched exactly, so a future
  profile can never inherit a pattern nobody reviewed. The command matcher globs;
  this one deliberately does not.
- **"Allow Always" cannot widen a profile.** An approval that allow-lists a
  command adds a runtime *command* rule; the profile tier is evaluated separately
  and still applies.
- **A read-only command against a write role still asks.** The role is the thing
  being approved, not just the verb.

## Why the profile is resolved before anything else

`resolveProfile()` returns a `ResolvedProfile` — name, account id, role, region —
or null, and `mintFor()` accepts nothing else. An unknown name cannot reach a
mint, a cache, or an approval prompt, because there is no code path that takes a
bare string that far.

That ordering is what makes the rest honest:

- the approval prompt shows `corp-prd-rw → 111111111111 CorpEngineeringAccess`, so
  the alias can never misrepresent the role behind it;
- every audit line for an AWS request carries `awsProfile`, `awsAccountId` and
  `awsRoleName` — on allow, ask, deny and timeout alike, not only on failures.

## Credential handling

- Minted through the SSO portal's `GetRoleCredentials` API from the broker user's
  SSO token cache, with the access token in a request header and never in a
  process's argv. Nobody's long-lived keys are involved.
- Cached **in memory only**, keyed on name + account + role. Re-pointing a
  profile at a different role in `~/.aws/config` misses the cache rather than
  serving the previous role's credentials.
- Lockdown drops the cache, so an emergency stop invalidates what is already
  minted, not just what comes next.
- Injected through `sudo --preserve-env`, so they ride the environment of one
  child process. `/proc/<pid>/environ` is not readable by the agent's uid, and
  argv (which is world-readable) never carries them.
- **There is no endpoint that returns credentials.** `/aws/profiles` returns
  names, accounts, roles and tiers. Nothing else.

## Host setup

The broker user (`operator` in production) needs an SSO session:

```sh
aws sso login --sso-session ops --use-device-code --no-browser
```

Its `~/.aws/config` is the source of truth for what can be minted. Access tokens
last hours and are refreshed automatically via the rotating refresh token; when
that chain finally expires, mints fail closed and name the way back:
`broker-run --aws-login ops`.

## Re-authenticating without a shell on the broker host

Only the operator can complete an SSO login, and it used to need a terminal as the
broker user — so an expired session stalled every `--aws` request until he
noticed. `--aws-login` moves the parts a human must do onto broker-web and leaves
the parts a machine must do with the broker:

```sh
broker-run --aws-login ops     # the session name is required; no default
```

1. The session name is resolved against `~/.aws/config`; an `[sso-session]` that
   is not there is refused, so no unvalidated string reaches the CLI.
2. It is **always** an ask — never auto-allowed, and never widened by a policy
   rule or by "Allow Always". The operator's approval prompt is *Refresh AWS SSO session
   'ops'?*. Denial or a timeout means nothing is spawned.
3. On approval the broker runs `aws sso login --sso-session <name>
   --use-device-code --no-browser` as itself, with stdin closed, and sends the
   verification URL and the user code to broker-web as a device-code card. The
   card is held in broker memory only, never written to disk, and is removed when
   the login ends or after ten minutes.
4. Success is confirmed against the SSO cache, not against the exit code: the
   token has to be there and unexpired before it reports
   `AWS SSO 'ops' refreshed, expires <ISO>`. Exit 0 with nothing in the cache
   reports *not refreshed*.
5. **The URL, the code and the token never reach the audit log**, which records
   only `aws-login <session> requested|approved|refreshed|failed`. A failure
   returns the CLI's stderr tail with any URL or code redacted out of it.

With no broker-web connected (nothing subscribed to alerts on `approve.sock`)
the request is refused with a 503 before anything is spawned: a device code
nobody can read is a ten-minute hang, not a login. The same check runs again when the CLI prints the code, so a broker-web that drops after the approval aborts the login at once.

## Tests

```sh
go test ./internal/aws                          # tiers, resolution, mint and cache, refresh, login
./test/aws_e2e_test.sh                          # a real broker over its socket, fake ~/.aws
./test/aws_login_e2e_test.sh                    # ditto + a pane that approves and receives the device code
```

The e2e scripts print a pre-registered assertion count and fail if the count is wrong —
a run that quietly does nothing is the failure mode these are built against. The
login e2e asserts the approval prompt and the device-code message **at the
destination** (the frames the pane receives), not from the broker's own
logs.
