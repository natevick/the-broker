# internal/aws

`src/aws.ts` in Go: profile resolution and tiers, SSO credential minting, the OIDC refresh of an expired SSO token,
`--aws-login` (the device-code flow), the AWS gate and the allowlist ratchet. The TypeScript daemon is the reference.
Nothing here calls AWS from a test: every test uses a fake `aws` on `PATH`, a stub transport or a local endpoint.

| File | What it is |
| --- | --- |
| `aws.go` | `Manager`, `Options`, `FromConfig`, `FlushCache`, `Describe`, the JS coercion helpers |
| `profiles.go` | the config parser, `ListProfilesFile`, `ResolveProfileFile`, `ResolveSSOSessionFile`, `Identity` (the grant store's `AwsIdentity` hook) |
| `token.go` | the SSO token cache lookup, the refresh (single-flight per cache file) and the 0600 write-back |
| `mint.go` | `MintFor`: one HTTPS GET to the SSO portal (`/federation/credentials`), the in-memory STS cache with a 60 s margin, single-flight per identity |
| `devicecode.go` | `ParseDeviceCode`, `RedactDeviceCode` and the verification-URL host check |
| `login.go` | `SSOLogin`: one login per session, the code pushed once, the child killed on timeout |
| `dial.go` | the HTTP client of the refresh and the mint (the `ipv4first` replacement) |

The gate (`aws_gate_test.ts`) and the allowlist ratchet (`aws_allowlist_test.ts`) have no code of their own: they are ports of
tests over `internal/policy` and `internal/readclass`, in `gate_test.go` and `allowlist_test.go`. `TestAllowlistRatchet` walks the
installed aws-cli and fails without it on `PATH`, as the TypeScript test does; a `mise` shim is not enough, run it with
`mise x aws-cli@<version> -- go test ./internal/aws/`.

## Decisions the code does not say

- **Profile ordering.** `listProfiles` sorts with `localeCompare`, which is ICU. `golang.org/x/text/collate` with `language.AmericanEnglish`
  agrees with Node 22 (ICU 76) on 20000 random pairs, but orders U+FFFD and supplementary-plane Han differently. A collator is not safe
  for concurrent use, so one is built per call. `listSsoSessions` uses plain `.sort()`, which is `jscompat.SortUnits` (UTF-16 order).
- **The config parser keeps the TypeScript quirks** that a hand-edited file can hit: keys before the first header land in the first
  section, a repeated section replaces the earlier one but keeps its position in the list, and `??` against truthiness decides when an
  empty `sso_region` in a session blocks the profile's own region.
- **Mint (T12b, a deliberate divergence from TypeScript).** TypeScript runs `aws sso get-role-credentials --access-token <token>`, which
  puts the SSO access token in the argv of a process any uid can read (`/proc` has no `hidepid`, macOS `ps` lists other users' argv) and
  in the first 300 units of `Command failed: <argv>`, which reaches the 502 `detail` and the audit line. Go sends
  `GET https://portal.sso.<ssoRegion>.amazonaws.com/federation/credentials?role_name=<role>&account_id=<account>` with the token in the
  `x-amz-sso_bearer_token` header and reads `roleCredentials` (`accessKeyId`, `secretAccessKey`, `sessionToken`, `expiration` in epoch
  milliseconds) into the same in-memory set. The token is in no URL, argv, error, log or audit line: an error names the profile and the HTTP
  status, plus AWS's error `message` with the literal token and any run of 20 or more token characters replaced by `[redacted]`, and
  the whole text is cut to 300 UTF-16 units. The mint request never follows a redirect (Go would forward the custom header to the
  target), reads at most 1 MiB, and is bounded by `AWS_TIMEOUT_MS`. `ssoRegion` must match `^[a-z0-9-]+$`, as the refresh region does,
  before it is put in a host name. The non-JSON, incomplete and null-answer texts are TypeScript's. The cache key is the account, the
  role and the session; a cached set is served until 60 s before it expires; a missing `expiration` is an hour from now. A cached set is
  returned as a copy so a caller cannot change it. `FlushCache` does not cancel a mint in flight, so a mint that started before a
  lockdown can cache a set after it; TypeScript does the same. `Options.PortalURL` replaces the endpoint in tests, as `OIDCURL` does;
  the daemon takes it from `AWS_SSO_PORTAL_URL`, which is honoured only for an http(s) URL on a loopback address and otherwise ignored
  with a logged line, so the variable cannot send the token to another host.
- **Refresh endpoint.** The default endpoint is `https://oidc.<region>.amazonaws.com/token`. TypeScript does not validate the region
  from the cache file; Go requires `^[a-z0-9-]+$` and otherwise refuses with a logged line (T12b keeps this and fixes only Go; TypeScript
  is left as it is by decision). `TestARegionThatIsNotAPlainNameIsNeverPutInTheRefreshHost` and the `aws.gen.region.*` diff cases pin it. A test
  injects `Options.OIDCURL`.
- **The refresh is single-flight per cache file and the write-back is atomic**: a temp file in the same directory at 0600, then a rename,
  with the key order of the cache file kept. The rotated refresh token is the one thing that cannot be lost, so a failed write-back is
  logged and the new access token is still used for the one mint.
- **Verification-URL host check.** `isSigninURL` is a hand parser: `new URL()` in Go has other rules, and `net/url` is not WHATWG. It
  follows WHATWG for leading slashes and backslashes, `\` ending the authority, userinfo and ports, and refuses a percent-encoded or
  non-ASCII host (WHATWG would decode or fold it). The `i`-flag patterns of `aws.ts` are written out as ASCII classes, because RE2
  folds U+017F and U+212A and V8 does not.
- **The login child is streamed** with `childproc.Start`, not `childproc.Run`: the device code has to be read while the child is
  still running. Stdout and stderr are decoded per chunk as Node does, the scan runs over `out + err`, the delivery callback runs inside
  the data handler, and a failed delivery sends SIGTERM. The timeout sends SIGKILL, and the exit is reported only after both pipes close.
  `refreshed` is true only when the cache holds an unexpired token afterwards. Neither the URL nor the code reaches the result, the audit
  line or the failure text.
- **Outbound traffic** (the refresh and the mint) uses `newHTTPClient`: A records are tried before AAAA (Node's `setDefaultResultOrder("ipv4first")`) and
  AAAA is still the fallback, no proxy variables are read, and redirects are followed as `fetch` does.
