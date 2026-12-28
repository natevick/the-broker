# internal/asks

Port of `src/asks.ts` (the ask store) and `src/askhttp.ts` (`POST /ask`, `GET /ask/<id>`), plus
the pure part of `src/askfiler.ts` (already in `platform.CgroupUnit` and `config.AskFilerUnits`).

An ask is a request a webhook files for a human to approve ("start a triage on this fault"),
not a command to run. States: `pending`, `approving` (a lease is held), `approved`, `denied`,
`expired`, `superseded`. 25 may be open; 100 closed ones are kept for 7 days.

## Validation (`Validate`, `Unsafe`)

`subject` is `hb-fault|hb-alarm|nr:<16 hex>` and starts with its `source`. `title` is 1-120 UTF-16
units, `body` up to 2000, and neither may hold `UNSAFE_CHARS` (control, format, private-use and
unassigned characters, plus a list of look-alikes); a body may hold `\n`. A lone surrogate is
refused by `jscompat.HasLoneSurrogate` before the class test, because a Go string cannot hold
one and RE2 would see U+FFFD: `Handle` decodes the body with `jscompat.DecodeUTF8` and a JSON
`\ud800` escape arrives as WTF-8, which `HasLoneSurrogate` finds. The two lone-surrogate
entries in `known-divergences.txt` describe the library probe, which stays true; the guard is
what makes the port correct.

### Unicode version

`\p{Cn}` depends on the Unicode version. Go 1.27 has 17.0, but the check uses `unicode_cn.go`, the table of 16.0 (731 ranges), taken
from Node 22.12. A character assigned in 16.0 is accepted, and one new in 17.0 is refused. `askUnsafeSweep` and `askTitleSweep` in the diff corpus run every code
point through `Validate`, one case per plane, and fail when the table changes.

## Link (`AllowedLink`)

A hand-written subset of the WHATWG URL parser, for `https` and the hosts `app.honeybadger.io`
and `one.newrelic.com` only: scheme case-insensitive, leading `/` and `\` skipped, authority
ends at `/ \ ? #`, credentials allowed only if empty, host lowercased, port empty or 443, dot
segments and the path, query and fragment percent-encode sets, tab and newline stripped. The
result is the normalized string. A host that would need IDNA or percent-decoding to match is
refused where `new URL` accepts it (never looser): `stores.link-host.*` in
`known-divergences.txt`. A refused link drops the link and files the ask.

## Differences from TypeScript

- A line that is valid JSON but not an object is dropped (TypeScript keeps it):
  `stores.nonobject.asks`.
- A date in an ask detail that `toISOString` would throw on gives `Invalid Date` here;
  `isoOrInvalid` marks the one place. Only a hand-edited `expiresAt` reaches it.
- `changed()` returns its listeners to be run after the store lock is released (the "effects"
  pattern all four stores use), so a listener may call back into the store.

## Routes

`Handle` and `IsRoute` are real and diff-tested. The Go daemon still answers 501 for `/ask*`
until T12 flips the route table (see `docs/migration/GO-STUBS.md`).
