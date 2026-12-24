# Brokered Google Cloud access

The agent never holds Google credentials. It names a profile; the broker
resolves that name to a service account and a project, decides, mints a
short-lived access token for the service account, and hands it to exactly one
child process.

The operator (the user the daemon runs as) holds a `gcloud` user login. Every
profile is a service account that login may impersonate. Nobody's long-lived
service account keys are involved.

That login needs the role Service Account Token Creator on each service account (project
Owner does not include it), and the project needs the IAM Service Account Credentials API.

```http
POST /exec  {"command":"gcloud","args":["storage","ls"],"gcpProfile":"prod-ro","reason":"..."}
GET  /gcp/profiles
POST /exec  {"gcpLogin":true,"reason":"..."}
```

## Client

```sh
broker-run --gcp prod-ro --reason "why" -- gcloud storage ls
broker-run --gcp-profiles
broker-run --gcp-login --reason "why"
```

`--gcp` and `--gcp-login` first ask for `GET /gcp/profiles` on the same
connection. A daemon without GCP support answers 404, `broker-run` exits 1 and
nothing is posted. Without that check a daemon from before GCP support would ignore
`gcpProfile` and run the command with no profile. `--gcp` follows `--aws`: it is
refused with `--sudo`, `--ask` and `--ask-show`, and `--queue` is refused with
`--gcp-profiles` and `--gcp-login`. `--gcp` and `--gcp-login` are also refused
with `--write`, `--policy` and `--notify`.

## Policy

```yaml
gcp_profiles:
  prod-ro:
    service_account: reader@my-project-1.iam.gserviceaccount.com
    project: my-project-1
    tier: allow
  prod-rw:
    service_account: writer@my-project-1.iam.gserviceaccount.com
    project: my-project-1
    tier: ask
```

A request passes two independent gates and the stricter wins, as with AWS:
the command rules (`rules:`) and the profile tier. A profile that is not listed
is denied. Names are matched exactly, wildcards are a lint error, and so is an
unknown key, a name outside `[A-Za-z0-9][A-Za-z0-9._-]{0,63}`, a service
account that is not `<id>@<project>.iam.gserviceaccount.com` (id of 6 to 30
characters) or `<number>-compute@developer.gserviceaccount.com`, and a project
that is not a project id.

`allow` rules that should run with a profile list its four credential names,
because the broker counts them as credentials the way `--aws` counts three:

```yaml
rules:
  - match: "gcloud storage ls **"
    action: allow
    creds: [CLOUDSDK_AUTH_ACCESS_TOKEN_FILE, CLOUDSDK_CONFIG, CLOUDSDK_CORE_PROJECT, GOOGLE_OAUTH_ACCESS_TOKEN]
```

Rules around a GCP request:

- `gcpProfile` cannot be combined with `awsProfile`, `credentials` or `sudo`
  (400).
- An unknown profile is a 400 that lists the available names. A `deny` tier is
  a 403. Both are audited, and neither reaches the minting code.
- An `ask` tier asks. The approval card carries the profile, the service
  account and the project, and never offers Allow Always.
- A grant made from the card carries the profile, the service account and the
  project, and matches only that triple. An autonomous request never uses it.
- The auto-read shortcut never applies to a request with a profile.
- A queued request keeps its profile. Approving it re-checks the tier and
  refuses with 409 if the profile has gone or is now `deny`.

## Minting

1. `gcloud auth print-access-token`, run as the operator with its own
   `CLOUDSDK_CONFIG` (`GCP_CONFIG_DIR`, default `~/.config/gcloud`) and a
   minimal environment.
2. `POST /v1/projects/-/serviceAccounts/<sa>:generateAccessToken` on the IAM
   Credentials API with that token in an `Authorization: Bearer` header and the
   body `{"scope":["https://www.googleapis.com/auth/cloud-platform"],"lifetime":"3600s"}`.
   The token is never in argv or in a URL. Redirects are refused, bodies are
   capped, and token-shaped text is redacted from every error.

The result is cached in memory per service account, with a 60 second expiry
margin and a one hour ceiling. Concurrent requests for one service account share
one mint. Entering lockdown drops the cache, and a mint that was in flight when
lockdown began is discarded.

A mint failure is a 502 naming the profile and the service account, audited as
`GCP mint failed: ...`, and the command does not run.

## Handoff

The token reaches the child through a private per-run directory owned by the
runner, never the operator:

| | |
|---|---|
| base | `/dev/shm` on Linux; the runner's `DARWIN_USER_TEMP_DIR` on macOS (`/tmp` if that fails); `GCP_TOKEN_DIR` overrides it |
| directory | `broker-gcp-<32 hex>`, mode 0700, owned by the runner |
| `token` | the access token, mode 0600 |
| `config/` | an empty per-run gcloud configuration directory |

The directory is created, written and removed through `sudo -n -u <runner>`,
with the token on stdin. It is never in argv. The child gets:

- `CLOUDSDK_AUTH_ACCESS_TOKEN_FILE=<dir>/token`
- `CLOUDSDK_CONFIG=<dir>/config`, so the runner's own gcloud configuration is
  ignored
- `CLOUDSDK_CORE_PROJECT=<project>`
- `GOOGLE_OAUTH_ACCESS_TOKEN=<token>`, for libraries that read the environment

The child has no input. A gcloud question, such as "enable this API and retry?", gets its
default answer at once, as with `--quiet`, instead of waiting for the run limit.

The directory is removed when the run ends by any path: normal exit, a kill, or
the run limit (`GCP_EXEC_TIMEOUT_MS`, default one hour). Directories left by a
crashed daemon are swept at startup when `gcp_profiles` is configured. The sweep
skips symlinks and anything not named `broker-gcp-*`, and logs only a count.

Responses, the audit and the daemon's log never carry a token. The audit
records `gcpProfile`, `gcpServiceAccount` and `gcpProject`.

`sudo` sees only `/bin/sh` and `/bin/rm` for this, plus
`/usr/bin/getconf DARWIN_USER_TEMP_DIR` on macOS. `mkdir` and `cat` run inside
that shell. `deploy/install-root-access.sh` allows exactly those, operator to
runner, in `/etc/sudoers.d/broker-runner`. The rule that lets the operator run
`broker-umask-exec` as the runner is in `/etc/sudoers.d/broker-exec`, from the
same installer. The fragment carries `SETENV` because the last matching sudoers
rule wins: without it, a host rule such as `NOPASSWD:SETENV: ALL` would stop
passing credentials to a brokered `/bin/sh`.

## Login

`{"gcpLogin":true}` refreshes the operator's `gcloud` login.

1. Refused with 503 when nothing can show the link (no broker-web subscribed to
   alerts and no broker-approve subscribed with `gcp.subscribe`), and with 403
   in lockdown. A second login while one runs is 409.
2. Approval first, unless bypass. The prompt is *Log in the operator's gcloud
   account?*
3. The broker runs `gcloud auth login --no-launch-browser` as the operator and
   pushes the sign-in link to broker-web (in `alerts`) and broker-approve (in
   `gcp.logins`) as an entry with `kind:"gcp-login"` and an empty `userCode`. The link is held in memory for ten minutes and is
   withdrawn when the login ends.
4. The human signs in and pastes the verification code into broker-web
   (Activity, Alerts) or broker-approve (press `L`), which send
   `{"type":"gcp.login.code","code":"..."}` on `approve.sock`. The broker writes
   it to gcloud's stdin. `gcp.login.result` says only that gcloud was handed the
   code; the outcome goes to the requester and the audit.
5. Success is confirmed by minting an operator token, not by the exit code. The
   child is killed on timeout (`GCP_LOGIN_TIMEOUT_MS`, default 11 minutes).
6. The audit records `gcp-login requested|approved|refreshed|failed`. The link,
   the code and tokens never reach the audit, the response or the log.

## Settings

| variable | default | |
|---|---|---|
| `GCP_BIN` | `gcloud` | the CLI the broker runs as the operator |
| `GCP_CONFIG_DIR` | `~/.config/gcloud` | the operator's gcloud configuration |
| `GCP_IAM_CREDENTIALS_URL` | the Google endpoint | loopback only; anything else is ignored and logged, so tests can fake it and a real token can never be sent elsewhere |
| `GCP_TOKEN_DIR` | see above | base for per-run directories |
| `GCP_TIMEOUT_MS` | 15000 | each gcloud or IAM call |
| `GCP_LOGIN_TIMEOUT_MS` | 660000 | a login |
| `GCP_EXEC_TIMEOUT_MS` | 3600000 | a run with a profile |

On macOS, `deploy/macos/install.sh --with-gcloud` installs a root-owned `gcloud` and updates it every night:
[macos-port.md](macos-port.md#gcloud).

## Checked against Google

The tests use a fake `gcloud` and a fake IAM endpoint. On 2026-12-23 the broker ran
on a Mac against a real project and service account, with gcloud 596.0.1:

- `gcloud auth login --no-launch-browser` still prompts for a pasted code.
- `generateAccessToken` answers as documented: a token, 403 without the Token Creator
  role, and 404 for a service account that does not exist. No command ran after a refusal.
- gcloud reads `CLOUDSDK_AUTH_ACCESS_TOKEN_FILE`: its error names that file, and
  Google's refusal names the service account, not the operator.
- No token was in a command line or an answer.

Not seen yet: a read that returns data. The service account had no role on the project,
so Google refused both reads. The credential name `GOOGLE_OAUTH_ACCESS_TOKEN`, for other
programs, is tested with fakes only.

## Tests

```sh
go test ./internal/gcp ./internal/gcpname ./internal/policy ./internal/grants ./internal/daemon
BROKER_TEST_PEER_USER=<second user> ./test/gcp_go_e2e_test.sh
BROKER_TEST_PEER_USER=<second user> ./test/clients_gcp_e2e_test.sh
./test/client_gcp_unsupported_e2e_test.sh
```

The e2e starts the Go daemon with a fake `gcloud` and a fake IAM endpoint, runs
as a second local user, and reads the child's environment, the file modes as
that user, and the process table (sampled throughout the run).
