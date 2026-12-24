# internal/audit

Port of `src/audit.ts`: the append-only JSONL audit log. The Go line must be byte-identical to
TypeScript's for the same event, because the file is read by the TUI, by `cat`, and by
`repeatasks`.

## The line

`Encode` is `JSON.stringify(entry)` followed by `encodeAuditLine`: every code point in
U+007F-U+009F, U+2028, U+2029 and `\p{Cf}` becomes a lowercase `\uXXXX` (a surrogate pair for an
astral code point). A lone surrogate is already escaped by the JSON encoder. Go's `unicode.Cf`
has the same 170 code points as the reference engine's, and `auditEscapeSweep` in the diff
corpus compares every code point on every plane, so a Unicode upgrade that changes either set
fails the run.

`Entry` wraps an insertion-ordered `jscompat.Object`. Key order is the call site's literal
order, which differs per event family, so there are constructors for the ones the daemon
builds itself (`Head`, `Plain`, `QueueExpired`, `GrantEvent`) and `Set`/`Spread` for the rest.
`Unset` stands for a JavaScript `undefined`: the key is omitted. A later `Spread` overwrites an
earlier key in place, as `{...a, ...b}` does.

`Log` then does what `AuditLogger.log` does: a `reason` that is not a string is dropped; the
ambient session (an `AsyncLocalStorage` in TypeScript, the `context.Context` here, set with
`WithSession`) is added as the last key `session` in the order `status, id, claims, herdrPane`,
except on a line already carrying one, a `grant-*` decision, or a `mode` decision.

`CommandResult` is `commandAuditResult`: key order `exitCode, durationMs, stdout, stderr`,
duration truncated and clamped at 0 (NaN is 0), output cut at 1000 UTF-16 units, so an emoji
straddling unit 1000 is cut to its high surrogate, which then escapes.

The file is opened `O_APPEND|O_CREATE` at 0666 (the umask decides), its directory is created
with `mkdir -p` in the constructor, and followers are called after a successful write only,
each guarded so one panic does not stop the rest. `Tail` reads at most 256 KiB from the end
and drops a partial first line.

## Proof

`TestGoldenLinesMatchTheTypeScriptWriter` writes 728 events and compares each line, byte for byte, with the line TypeScript's
`AuditLogger` wrote (`testdata/ts-lines.jsonl`, `testdata/random-ts-lines.jsonl`): every kind of line the daemon writes (exec with the
aws, credentials, grantId, argv and result fields, intake, an unknown AWS profile, queue-expired, grant, mode and ask lines, sudo,
write and policy-write, aws-login, notify), hostile strings, an emoji at unit 1000, non-string reasons and each ambient session shape.
`TestEveryGoAuditCallSiteHasAFamily` counts the audit calls in the daemon and fails when the count moves, so a new one needs an event there.
