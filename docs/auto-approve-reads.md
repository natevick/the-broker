# Auto-approved reads

When a request would ask, and the read classifier (`internal/readclass`) can show it is a read, the broker runs it with no prompt and no push. The audit line is `decision: "allow"`, `decisionReason: "auto-approved read: <tool> <prefix>"`, and the Activity tab labels it `auto · read`.

```yaml
autoApproveReads: true
```

Top level of `policy.yaml`. Shipped `true`. Absent means `false`. A non-boolean fails lint. The key is part of the file, so the agent can change it through `policy-write`; that write still needs the operator's approval and the lint gate, like any other rule change. There is no UI toggle.

## Precedence

deny > lockdown > grant > policy allow > auto-read > ask.

Auto-read only replaces an ask that came from `default: ask`:

- A matched explicit rule is never lifted. `PolicyEngine.askFromDefault` reports whether any file rule or built-in deny matched; if one did, the ask stands, whatever its action.
- A queued autonomous request stays queued and a no-channel request stays refused. Auto-read is consulted only where the answer would otherwise be `ask`, so an autonomous caller gets its reads from policy allows, not from this.
- Bypass, lockdown, a boundary path, a grant, an ask-tier or unlisted AWS profile, and a command the policy allows only without these credentials (`credentialsNeedApproval`) are unchanged.
- A root request takes the sudo path and never reaches `decideExec`; the classifier refuses `root` as well.

## What is a read

`readOnlyReason(argv, req)` reuses the Allow Always tables (`ALLOW_ALWAYS_READ`, the aws predicate) and applies every Allow Always check: bare argv0, exact longest-prefix match, `allowRuleRefusal` and the canary battery. Then it adds checks Allow Always does not need, because Allow Always has a human behind it:

- **Secret-revealing reads never auto-approve.** Every `op` subcommand; `flyio ssh`, `tokens`, `auth token`; any `config env`; and a list of aws ops (`secretsmanager get-secret-value`, `ssm get-parameter*`, `kms decrypt`, `sts get-session-token` / `assume-role*` / `get-federation-token` / `get-web-identity-token`, `ecr get-login-password` / `get-authorization-token`, `eks get-token`, `apigateway get-api-key(s)`, `lambda list-functions`, `ecs describe-task-definition`, `ec2 describe-instance-attribute` / `get-console-output`, `get-*-embed-url`, and the rest in `AWS_SECRET_OPS`). **The aws predicate (`describe-` / `list-` / `get-`) is not a secret-free set by itself.** It was written for a human-approved Allow Always rule, and the list above is what it lets through that still returns secrets; it is a denylist and cannot prove the rest of aws is clean (see Residual risk). `AWS_SECRET_OPS` also names every op in the `ask` rules of `policy.yaml` (`iam get-credential-report`, `s3api get-object*`, `lambda get-function*`, `lightsail get-*`, `cognito-identity get-*`, `redshift get-cluster-credentials*`, `gamelift get-instance-access*`, `iam get-account-authorization-details`), and a test walks the shipped ask list so a new rule cannot drift out of it. Those rules do not match once an option is present, so with options such a request reaches `default: ask`, and the classifier is what stops it from being lifted. ECR image pulls are reads: `ecr batch-get-image` and `ecr get-download-url-for-layer` auto-read on allow-tier profiles. The layer URL is presigned for that one layer's bytes, the same content the pull reads. `get-login-password` and `get-authorization-token` still ask. `AWS_OUTFILE_OPS` refuses the aws ops that take an outfile positional (`apigateway get-export`, `get-sdk`, `appsync get-introspection-schema`, and similar).
- **Options that write, execute or redirect.** Any `--out*` / `-o` for every tool except aws, where `--output` is only a format, and badger, where `-o` / `--output` / `--output=` pass only with the exact value `json`, `table` or `text`, git `--ext-diff`, `--textconv`, `--exec-path`, `--upload-pack`, `--receive-pack`, `--exec`, `--config`, `--config-env`, `-c`, `--no-index`, `--contents`, `--set-upstream`, `--git-dir`, `--work-tree`, gh `--web` / `--browser` / `--hostname`, tailscale `--web` / `--listen` / `--browser`, badger `--endpoint` / `--api-key` / `--config`, flyio `-c` / `--config`, `-t` / `--access-token`, `--debug`, `--verbose`, `--watch`, `--local`, `--org`, tailscale-api `-d` / `--data*` / `--if-match`, mise `-C`, aws `--endpoint-url`, `--profile`, `--debug`, `--ca-bundle`, `--cli-input-*`. Long options match by abbreviation (`--conf` is `--config`). Anything after `--` is a path. Any argument containing `file://` or `fileb://` is refused.
- **Refs that change.** `git branch <name>` creates a ref and only passes with a listing flag. `git fetch` takes a plain remote name, not a refspec or URL. gh refuses URLs, a `--repo` that is not `OWNER/REPO`, and any positional with two or more slashes (`evil.example/o/r`), which would reach another host.
- **Anything not in the table.** Unknown tool, path argv0, `flyio m`, `gh pr`, `gh pr create` all ask.
- **Any option that is not listed.** `internal/readclass/options.go` lists the options each subcommand may carry, by exact name. A new, misspelled or abbreviated option asks, so an option that a tool adds in a later version asks until someone reviews it. The refusals above still run first and still win. `tailscale-api` has no list, so any option asks.
- **gh `--jq` and `--template`.** Their expressions can read the environment, where the token is (`env.GH_TOKEN`), and an encoded token passes the output mask. They are left off the list. Use `--json` and pipe the output to `jq`.

## Tools that are never auto-approved

| tool | why |
|---|---|
| op | every subcommand can print a secret |
| rwx | `/usr/local/bin/rwx` is owned by `agent` (0775). Running it is code execution the agent chose, as the runner |
| gog, himalaya | binaries owned by `agent`, and they need account config in HOME |
| spark | binary, ownership and config needs are not established |

This also covers the file-writing Allow Always prefixes (`rwx artifacts download`, `rwx docs pull`, `gog drive download`, ...).

## Credentials

A credentialed request is auto-approved only when everything below holds. The point: auto-read never grants a tool more credentials than the policy itself grants it.

1. The tool has a `creds` list in `READ_TOOLS`, and every requested credential is in it. Names and profiles were read from the allow rules in `policy.yaml`, and a test fails if the shipped policy stops granting them.
2. The profile is in the tool's `profiles` list (none listed means any profile).
3. An AWS profile is attached only to an `aws` read on an allowlisted service and verb, and only when its `aws_profiles` tier is `allow`. See AWS reads below.
4. `policy.fileAction(<argv without its options>, same credentials and profile)` is `allow` (for aws, see AWS reads). So an auto-read only covers option variants of a read the policy already trusts with these credentials: `gh pr list --json number` runs because `gh pr list` is allowed with `GH_TOKEN`.

| tool | credentials | profiles |
|---|---|---|
| gh | GH_TOKEN | personal, the work profile, oss |
| crunchy | CB_API_KEY | the work profile |
| badger | HONEYBADGER_AUTH_TOKEN | the work profile |
| flyio | FLY_TOKEN | the work profile |
| tailscale-api | TS_OAUTH_CLIENT_ID, TS_OAUTH_SECRET | personal |
| aws | none of its own; the profile injects AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY, AWS_SESSION_TOKEN | allowlisted services and verbs, allow-tier `awsProfile`, no `--cred` |
| git, tailscale, mise | none | credential-free reads only |

git is credential-free because repo config the agent controls (`core.fsmonitor`, `diff.external`, textconv, credential helpers) would run planted code with the token.

In practice git reads only classify as `git <subcommand> ...` with no `-C`, so `git -C <repo> status` is not auto-approved (Allow Always refuses a `-C` prefix); the only git forms that run are those in the runner's empty directory, such as `git ls-remote <url>`.

## flyio reads

`flyio` is auto-approved for `FLY_TOKEN` on the work profile, for the wrapper's tier-1 reads that are safe to run unattended. It used to be refused outright (flyctl needs a writable config dir, and `-c` would unpin the app). Both reasons are gone.

**Why the writable `~/.fly` is no longer a blocker.** A run with a `--cred` ref is a credentialed run whether or not it is an auto-read: `internal/hostexec` calls `isolation.ModeFor(refCount, ...)`, which returns `credentialed` for any ref, and `RunnerIsolation` then sets `FLY_CONFIG_DIR=<runner home>/.fly` next to the read-only `HOME`. The auto-read flag only adds the empty HOME for runs with no credentials. `test/auto_read_e2e_test.sh` (E20b) runs a fake `flyio` through the real broker as an auto-read and sees the pinned empty `HOME`, `FLY_CONFIG_DIR=<runner home>/.fly` and the resolved token. flyctl's own behaviour was checked offline with no token: with `HOME=/nonexistent` and `FLY_CONFIG_DIR` set to a writable dir it puts its lock files and a `logs` directory there. The residual from `docs/isolation.md` stands: WireGuard state in a agentrun-writable dir, which is why `dig` and `ping` are excluded (below).

**What runs.** `flyReadPaths` in `internal/readclass/tables.go` mirrors the wrapper's tier-1 reads, with the child spelled out where the wrapper only names the group:

- `status`, `logs`, `releases`, `version` (exactly `flyio version`, nothing after it)
- `services list`, `incidents list`
- `apps list`, `apps releases`
- `machine|machines list`, `machine|machines status`, `machine|machines leases view`
- `secrets list` (names and digests), `config show`, `config validate`
- `volumes list`, `volumes show`, `volumes snapshots list`
- `certs list`, `ips list`, `ips private`, `checks list`, `image show`
- `auth whoami`, `orgs list`, `scale show`

**Excluded though the wrapper calls them reads.**

- `dig` and `ping` start the flyctl agent and a WireGuard tunnel, which `docs/isolation.md` describes as orphaned agents and peers.
- `logs` without a bare `-n` / `--no-tail` streams until killed. Every `--no-tail=...` form asks, because the last one wins and `--no-tail=false` turns the tail back on.
- `machine leases clear` and `volumes snapshots create` are writes under a group the wrapper lists as a read, so only `leases view` and `snapshots list` pass. `services` and `incidents` need their `list` child (`incidents hosts` is a group).
- `certs check` calls the `checkCertificate` mutation.
- `version upgrade` and `version update` download and run an installer as agentrun with the token in its environment, so `version` is a leaf and any word after it asks (`flyio version -j upgrade` too).
- `auth authenticated` is not a flyctl subcommand.
- `--watch` (status) never exits.

**The app pin.** The wrapper (`host/flyio`) pins `-a` / `--app` to its own list of apps, and the classifier allows only the apps in `config/site.json`, which must be a subset of that list. The classifier is stricter than the wrapper in three ways.

- Every path except `version`, `apps list`, `orgs list`, `auth whoami` and `incidents list` needs at least one `-a` / `--app` naming one of the site's apps. Without it flyctl resolves the app from a machine or volume id through the API, which reaches any app in the org, and the wrapper never sees an `-a`.
- Every `-a V`, `--app V` and `--app=V` must name one of the site's apps. The wrapper reads only those forms, but flyctl also accepts `-aX` and a cluster such as `-na X`, so any single-dash token longer than two characters asks. `--` asks as well.
- A value-taking flag (`-a`, `-m`, `-r`, `--app`, `--machine`, `--region`, `--org`, `--check-name`, `--rate`) must be followed by a value that does not start with `-`. flyctl would read `-m -n` as machine `-n`, which let a tailing `logs` pass the `--no-tail` check.

**Refused options.** `-c` / `--config` (a config file can name another app and the token is org-wide and unscoped), `-t` / `--access-token`, `--debug`, `--verbose`, `--watch`, `--local` (config show reads a local file), `--org` (other orgs' listings), any `file://`, and every `--out*` / `-o`. Long options match by abbreviation and with `=`, like the other tools. flyctl's other global flags (`-h`, `-v`) change nothing. The API host is only repointed by environment variables, which the broker sets and the wrapper clears (`FLY_API_BASE_URL`, `FLY_FLAPS_BASE_URL`).

**Still never.** `flyio ssh`, `tokens`, `auth token` (`NEVER_PATHS`) and `config env` (prints `DATABASE_URL`), and anything not in the list above, which asks.

**The policy bare form.** Rule 4 needs the policy to allow the argv without its options. For flyio the classifier tries two forms: the usual one (options dropped, `-a <app>` leaving `<app>` behind, which the existing `flyio status * **`-style rules match) and one that keeps `-a V`. The second exists because `flyio machine status`, `machines status`, `machine leases view`, `machines leases view`, `volumes show` and `volumes snapshots list` are now allowed by policy only with an app, as `flyio <path> * -a <app>` for each app; the triage shape `flyio machine status <id> -a <app>` is a plain policy allow, and `--app`, `-d` or `--json` variants auto-read. `config validate` and `incidents list` have new `**` rules; `version` is exactly `flyio version`. A request with no options (`flyio status`) with no app asks; flyctl would fail it for lack of an app anyway. The rule `flyio logs -a *` is removed: it allowed `flyio logs -a <app>`, which tails forever, and the `-n` / `--no-tail` form now auto-reads.

**Allow Always.** The flyio prefixes are `incidents list` (not the `incidents` group), `config validate`, `machine|machines leases view` and `volumes snapshots list`, so one tap cannot install a rule that allows `leases clear`. `version` is an exact leaf: Allow Always installs `flyio version`, not `flyio version **`.

## AWS reads

**The list decides.** An `aws` read is auto-approved only when `internal/readclass/aws_reads_list.go` names its service, its command and every option it carries, apart from nine global ones (`--region`, `--output`, `--query`, `--no-paginate`, `--no-cli-pager`, `--color`, `--cli-read-timeout`, `--cli-connect-timeout`, `--no-cli-auto-prompt`). It holds 932 commands, made from aws-cli 2.34.26. A command or option that AWS adds later is not on it, so it asks.

Checks 1 to 3 below decide what may be put on the list, and still run on every request. A request that carries an `awsProfile` must also pass 4 to 7:

1. **The service and verb are on the allowlist.** This applies to every aws auto-read, not only to profile ones, so a read that needs no AWS credentials (an API-key outfile read such as `geo-maps get-tile --key K <path>`) asks like any other. `awsAutoReadVerbs` in `internal/readclass/tables.go` maps each service to the verbs (the first word of the op) it may use. Every other service, and every other verb of a listed service, asks as before. `ssm` lists `describe` and `list` but not `get`, because parameters live there; `secretsmanager` and `ecr` have no `get`; `sts` allows only `get-caller-identity`. The op must also be what Allow Always accepts for aws (`describe-*`, `list-*`, `get-*`).
2. **The op is not refused by name or by list.** `AWS_SECRET_OPS` and `AWS_OUTFILE_OPS` still apply, and so does a substring check on the op name: `credential|token|password|secret|presign|login|-url|session|challenge|auth|ingest|job-details|export`. Three `secretsmanager` metadata ops (`list-secrets`, `describe-secret`, `list-secret-version-ids`) are exempt from the name check in `AWS_REVIEWED_NAMES`. Over-refusing only costs a tap.
3. **No file and no refused option.** No argument contains `file://` or `fileb://`, and no option is `--endpoint-url`, `--profile`, `--debug`, `--ca-bundle`, `--no-verify-ssl`, `--cli-input-json`, `--cli-input-yaml`, `--generate-cli-skeleton` or `--cli-auto-prompt` (abbreviations too; `--no-cli-auto-prompt` is fine). What is left must be on the list.
4. **The request carries no `--cred` of its own.** The AWS keys come from the profile. A request that also names AWS keys (or any other credential) refuses, so 1Password keys cannot ride along. The callers pass the request's own credentials; `autoReadFor` adds the injected AWS key names itself when it asks the policy.
5. **No policy rule objects to the bare read.** `policy.fileAction(<argv without its options>, <the AWS credentials>)` is `allow`, or no rule matches it and it falls to `default: ask`. An explicit `ask` or `deny` rule always wins. The other tools need an `allow`; aws does not, because the list above names every command and the policy has no AWS wildcard to lean on.
6. **The profile tier is `allow`.** `autoReadFor` refuses any other tier so Repeats stays accurate, and `decideExec` applies the tier again. An ask-tier profile (`corp-prd-rw`, `corp-dev-admin`) still asks and an unlisted profile is still denied.
7. **The run is isolated.** The classifier asks `internal/isolation` which environment a run with no `--cred` refs and the three injected AWS keys gets, and refuses unless it has `AWS_CONFIG_FILE=/dev/null`, `AWS_SHARED_CREDENTIALS_FILE=/dev/null` and an empty `HOME`. By then rule 4 has already refused any request with its own `--cred`, so the ref count is always 0; the check is a tripwire on `isolation.ts`, not a per-request input.

Why the isolation makes this possible: an aws run used to have no proof that `credential_process` or `endpoint_url` in an AWS config file could not redirect the credentials. Since the isolation change (`docs/isolation.md`) every run with STS credentials injected is a credentialed run, whatever the auto-read flag says, so the runner sets those variables, and the broker refuses to spawn at all if the host files are not installed (`host isolation not installed`). `~/.aws/cli/alias` is under the empty `HOME`.

Why an allowlist: a denylist over the whole AWS API cannot be proven complete. About 30 read ops stream a blob into a required `<outfile>` positional (`iot-data get-thing-shadow`, `appconfig get-configuration`, `location get-map-tile`, ...), and dozens mint or return credentials (`lakeformation get-temporary-data-location-credentials`, `ssm get-access-token`, `codepipeline get-job-details`, `emr get-*-presigned-url`, ...). With live STS credentials in the run, any op missed from the list would write a file or hand a secret to the agent.

The audit line is the same as any other auto-read, with the AWS identity fields: `decisionReason: "auto-approved read: aws guardduty list-detectors"`, `awsProfile`, `awsAccountId`, `awsRoleName`.

`--region` takes any value; the CLI validates it as a host label (`evil.example.com` and `evil.com/x` are rejected before any request). A parameter value that starts with `http://` is sent literally and not fetched (checked on aws-cli 2.34.26).

### Adding a service or a verb

Edit `awsAutoReadVerbs` in `internal/readclass/tables.go`, regenerate the list with `UPDATE_AWS_READS=1 go test ./internal/aws -run TestWriteAWSReads`, read its diff, then run `go test ./internal/aws -run TestAllowlistRatchet`. A newer aws-cli changes nothing until someone does this. While a host still runs the TypeScript daemon, make the same edit in `src/readclass.ts`; `test/diff/run.sh` fails when the two differ. The test reads the installed aws-cli's command index (`data/ac.index`, the real CLI op names, including commands the CLI adds on top of the API) and botocore models (`test/helpers/aws_models.py`). For every op in a listed service that the full classifier clears, it fails if the op:

- streams a blob (a payload member of type blob or `streaming`) or takes an `outfile` parameter in the CLI index;
- exists only in the CLI and not in the model (an unreviewed customization);
- has an output member, at any depth, that is marked `sensitive: true` in the model, or whose name looks like a credential (credential, secret, password, session or access token, presigned or login URL, pre-shared key, MFA seed, QR code, header value, and similar), and that is not in `reviewedMembers`.

It fails, not skips, if aws-cli is not installed, and it prints the cleared and refused ops for every service.

When it flags an op, do one of two things:

- If the op returns a secret or writes a file, or you cannot show it does not, add `"service op"` to `awsSecretOps` or `awsOutfileOps` (an entry matches by prefix). To make it ask even after an Allow Always, also add an `ask` rule for it in `policy.yaml`.
- If the member is a false positive, add `"service member"` to `reviewedMembers` in the test with a true reason. The `sensitive` trait marks anything that should not be logged, which includes contact data, free-text descriptions and prompts as well as credentials, so each member is judged on what it holds, not on the trait. The test also fails when a reviewed member is no longer hit by a cleared op, so entries cannot go stale.

**Policy rules are closed too.** The lint refuses an `allow` rule for `aws` that does not name one service and one command, and an `allow` rule for any other read tool with a wildcard where the subcommand belongs (`internal/policy/openallow.go`). `ask` and `deny` rules may use wildcards.

The scan reads member names and traits, not values, so it cannot prove an op is clean. It catches the classes above and nothing else; the residual list below is what it does not.

## Read-only HOME

The runner (`agentrun`) can write its own home, and the agent can run code as `agentrun`, so config there can redirect a token (gh `http_unix_socket` in `~/.config/gh/config.yml`, badger `endpoint` in `~/.honeybadger-cli.yaml`, crunchy `~/.config/cb`). An auto-read child therefore runs as `sudo -u agentrun -- [umask wrapper] /usr/bin/env HOME=<d> XDG_CONFIG_HOME=<d> XDG_CACHE_HOME=<d> XDG_DATA_HOME=<d> XDG_STATE_HOME=<d> GH_CONFIG_DIR=<d> <argv>`, where `<d>` is the broker's pinned empty cwd. That directory is verified at every exec: empty, owned by the broker user, not group- or world-writable, ancestors safe. It is broker-owned rather than root-owned, but neither the runner nor the agent can write it, which is the property that matters. The variables ride `env(1)` arguments after the sudo boundary, so sudo's env handling cannot undo them. Policy-allowed runs are unchanged.

Run against an empty, read-only HOME with a fake token: gh, crunchy, badger, nr-api, tailscale-api and tailscale all reach their API (the only failure is the fake credential). flyio does too once `FLY_CONFIG_DIR` points at a writable dir, which a credentialed run always sets (see flyio reads). The root-owned wrappers try to append their own audit line under `$HOME/.local/state`; under the read-only HOME that write fails with a warning and the run continues, so an auto-read leaves only the broker's audit line.

## Residual risk

- The list closes new commands and options, not new output. If AWS makes a listed command return a secret, it still runs. Between aws-cli 2.34.26 and 2.44.6 two commands gained a credential-like member (`logs describe-subscription-filters`, `pi get-performance-analysis-report`); both are kept off the list. Run the ratchet against the new version before upgrading the aws-cli that the broker runs.
- Allow Always on `flyio machine status`, `machines status` or `volumes show` installs `<prefix> **`, which matches the id with no `-a`; flyctl then resolves the app from the id. The classifier still requires `-a`, but a tapped Allow Always rule is a policy allow.
- Credential-free git reads can still run textconv or fsmonitor commands from repo config as the runner. The empty HOME removes global config, and `git -C` never classifies, so this needs a repo in the empty cwd. `policy.yaml` already allows the same commands without a prompt.
- The runner's PATH and its sudoers handling of `/usr/bin/env` were not checked from this host.
- Binary ownership was read on 2026-10-19. If a binary changes owner, change its row.
- aws describe, get and list calls on the allowlist can still print values a read-only role can read that no member name or trait catches. Known cases: `cloudformation describe-stacks` (parameter values) and `get-template` (hardcoded values), `logs get-log-events` and `get-query-results` (whatever was logged), `s3api get-bucket-policy` and similar configuration, `iam get-ssh-public-key`. Launch-template, spot-request and VPN-connection output that carries user data or pre-shared keys is refused by name. The exposure is bounded by what the `-ro` role can read.

**Limits worth knowing.**
- The aws secret-op list is not exhaustive, and for credential-free aws reads it does not need to be (no credentials, nothing to return). With an AWS profile the run has live STS credentials, so the allowlist and the model ratchet above are what bound it, not the list. The credentials are the allow-tier role's own, and the `-ro` roles are read-only.
- Option refusals match by prefix (`--dat` is caught as `--data`). The root-owned `tailscale-api` wrapper matches `-d`/`--data` exactly and rejects abbreviations itself, which is why prefix matching is safe there.
- tailscale uses Go's `flag` package, so `-web` and `-listen=…` are long options and are refused like `--web`.
- Under the read-only HOME, the crunchy and badger wrappers cannot write their own audit line; the broker's audit line still records every auto-read.
