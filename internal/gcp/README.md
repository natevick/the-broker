# internal/gcp

Brokered Google Cloud access for the Go daemon: minting a service account token, handing it to one child through a private
directory, and the operator's `gcloud` login. New in Go (T12c), with no TypeScript counterpart. `docs/gcp.md` is the operator-facing
description. Nothing here calls Google from a test: every test uses a fake `gcloud`, a fake `sudo` and a local `httptest` endpoint.

| File | What it is |
| --- | --- |
| `gcp.go` | `Manager`, `Options`, `FromConfig` (a non-loopback `GCP_IAM_CREDENTIALS_URL` is ignored with a logged line), `FlushCache`, the operator's minimal environment |
| `mint.go` | `Mint`: `gcloud auth print-access-token`, then `generateAccessToken` over HTTPS, the in-memory cache, single flight per service account |
| `handoff.go` | `Prepare`, `Remove`, `Sweep`: the per-run 0700 directory, created, written and removed as the runner through `sudo -n -u` |
| `login.go` | `Login`, `SubmitCode`: `gcloud auth login --no-launch-browser`, the link pushed once, the code taken back over `approve.sock` |

Names, service accounts and projects are checked by `internal/gcpname`, which `internal/policy` and the daemon both use.

## Decisions the code does not say

- **The token never touches argv.** The operator's token comes out of gcloud's stdout and goes into an `Authorization` header. The
  minted token goes to the runner on stdin of `/bin/cat > token`. The only way the child sees it is its environment and the file.
- **The runner owns the directory**, so the operator cannot read the token file and cannot remove the directory itself. Create, write,
  remove and sweep all run through `sudo -n -u <runner> -- /bin/sh -c ...` or `/bin/rm -rf`. `Remove` refuses a path whose last element
  is not `broker-gcp-*`, and the sweep skips symlinks and non-directories.
- **The base** is `/dev/shm` on Linux so a token never reaches a disk, the runner's `DARWIN_USER_TEMP_DIR` on macOS, and `GCP_TOKEN_DIR`
  when set. `Options.GOOS` exists so the macOS branch can be tested on Linux.
- **The cache is keyed by service account**, clamps the lifetime to one hour whatever the answer says, and serves a token until 60 s
  before it expires. `FlushCache` bumps a generation counter, so a mint that was in flight during a lockdown returns an error and is not
  cached. TypeScript's AWS cache does not do this, and AWS in Go does not either.
- **Errors**: only remote or child text is scrubbed (`aws.Scrub`, which also drops token-shaped runs), then the profile and service
  account are prepended. A body is capped at 1 MiB, an error body at 64 KiB, and the message at 300 UTF-16 units. Redirects are refused,
  because Go would forward the header.
- **One login at a time.** A second `Login` returns `ErrLoginBusy` instead of sharing a result, because the code that arrives belongs to
  one prompt. A failed delivery of the link sends SIGTERM and the timeout sends SIGKILL.
- **Wire facts not yet checked against Google**: the IAM path, body and error shape, `CLOUDSDK_AUTH_ACCESS_TOKEN_FILE`, and the
  `--no-launch-browser` prompt with a pasted code.
