# internal/grants

Port of `src/grants.ts`: standing approvals ("allow this command pattern for N minutes"), the
pure pattern and refusal helpers, and the `GrantStore`.

## Invariants (each has a test in `store_test.go`)

- **A grant never outlives its expiry.** `Find`, `List`, `Load` and `Prune` all drop a grant whose
  `expiresAt <= now`, emit one `expire` event, and rewrite the file. `expiresAt: null` is
  indefinite.
- **A grant never outlives its boot.** A pinned grant stores the session's `{pid, starttime,
  bootId}`. The boot id is checked in two places and the tests isolate each: `sessionMatches`
  compares the pin with the request's identity, and `PinAlive` compares the pin with the
  broker's current boot id (read through `internal/platform`) and then asks whether the pid
  with that start time is alive. Boot ids compare case-insensitively and must be well-formed;
  a missing id, a malformed one, a probe that panics, or no `SessionAlive` hook all fail
  closed. `internal/session` supplies the probe (`session.AliveFunc`, wired in `daemon.NewStores`).
- **The file is trusted only at mode 0600 and owned by this uid.** Anything else is refused and
  left in place. A file that does not parse or has the wrong shape is renamed `.corrupt` and
  the store starts empty. A record is `sound` only with the fields a grant needs; the rest of
  its keys, and their order, are kept when it is rewritten.

## File format

`{"version":1,"grants":[...],"revoked":[...]}` pretty-printed with two spaces
(`jscompat.MarshalIndent2`), written to `<file>.<pid>.tmp` (removed first, opened `O_EXCL`,
mode 0600) and renamed. A grant is `id, match, creds, expiresAt, note, createdAt, uses,
session`, then `profile`, `awsProfile`, `awsAccountId`, `awsRoleName` when present. `revoked` is
a list of tombstones capped at 256: when the cap is hit the oldest unprotected ones go.
`trimTombstones` reproduces TypeScript's `slice(-room)` with `room = 0`, which keeps every
unprotected tombstone once 256 or more are pinned by resident grants. The diff corpus has the
256 and 257 shapes.

## Concurrency

TypeScript takes no lock. Go takes one mutex per store, and runs the `OnEvent` hook after
releasing it, because the daemon's hook writes the audit line and broadcasts, and re-enters
`List`.

## Pulled forward

`Canon` (the command canonicalizer from `src/op.ts`) lives here because `grantRefusal` needs it;
T10 may move it. `Refusal` takes the policy's `fileAction` and `awsAllowed` as functions, so
the package depends on `internal/policy` only for the `Action` type.
