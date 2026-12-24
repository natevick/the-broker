# Saved answers

The broker was a TypeScript daemon before it was a Go one. This check runs 435,096 inputs through the Go
functions and compares each answer, byte for byte, with the one TypeScript gave. TypeScript is gone from the
repository; its answers were saved on 2026-12-23, from Node 22.12.0 on macOS and on Linux.

```
test/diff/run.sh                     # everything
test/diff/run.sh 'regex\.'           # only the corpus lines that match this regular expression
test/diff/run.sh --accept            # also save the answers described under "Changing an answer"
```

`run.sh` runs `go test` for `internal/...`, `cmd/...` and the comparator, builds the driver and the comparator into a
temp dir, runs the corpus, and exits non-zero on an unexpected diff, a stale known-divergence entry, a case with no
saved answer or no Go answer, and a saved answer with no case. `go test ./internal/...` needs `aws` on `PATH`. `TZ` is
pinned to `UTC`.

## Layout

| Path | Role |
| --- | --- |
| `corpus/*.jsonl`, `*.jsonl.gz` | the inputs, one case per line |
| `answers/*.tsv`, `*.tsv.gz` | the answer to each case of the corpus file with the same name: `id<TAB>payload`, or `id<TAB>=<earlier id>` when the payload repeats |
| `answers-linux.tsv` | 30 answers of the `op` cases that differ on Linux, because `/bin/sh` there drops variables whose names are not identifiers |
| `godriver/` | reads the corpus, calls the Go function named in the case, prints one answer per line |
| `compare/` | joins the answers with the corpus and the known divergences |
| `known-divergences.txt` | expected diffs: `id<TAB>owner<TAB>reason` |
| `fakebin/` | the fake `op`, `sudo` and `aws` that the script probes run |

The files with `private` in their name, and `exec-generated`, read or quote the live policy. `tools/publish/exclude` keeps them out
of the public copy. The publish step also renames the agent and its user, which changes a few answers: a name inside encoded text, a file
size, a hash. `tools/publish/drop-cases` lists those cases by id, and they are left out too. `test/public_copy_test.sh` builds the public
copy and runs this check in it; add a case to the list only when the name is the whole difference.

## Changing an answer

- **Go is wrong:** fix Go. The saved answer is the reference.
- **Go differs on purpose:** add a line to `known-divergences.txt` with the reason. `--accept` never touches a TypeScript answer.
- **You edited `policy.yaml` or `policy.example.yaml`:** some cases read those files, so their answers move with them. Run
  `run.sh --accept`, which lists and saves the new answers of those cases only, and read the list as part of the review.
- **You added or removed a case:** `--accept` saves Go's answer to a new case and drops the answer of a removed one. Check a new
  answer by hand: nothing else has confirmed it.

## Corpus lines

```json
{"id":"shortSessionId.cse-long","fn":"shortSessionId","args":["cse_abcdefghijkl"]}
```

- `id` is unique and has no whitespace. `fn` names a registry entry in `godriver/`. `args` is the
  argument list; an absent argument is `undefined`, so `"args":[]` calls `shortSessionId()`.
- JSON cannot carry a lone surrogate or invalid UTF-8, so an argument can be one of these
  wrappers, which the driver builds natively:
  - `{"$u16":[55357]}`: a string made of those UTF-16 code units, lone surrogates included.
  - `{"$hex":"e282"}`: a `Uint8Array` / `[]byte`.
  - `{"$file":"policy.example.yaml"}`: the file's text, path relative to the repo root.
- Use `$u16` for a lone surrogate rather than a `\ud83d` escape in the corpus line, so the case
  does not depend on how a JSON reader treats it.

## Results

The driver prints `<id><TAB><payload>` per case, and the comparator compares the payload text exactly, so number formatting, string
escaping and key order are all part of the contract:

- `{"value":<JSON>}`: the function returned a value.
- `{"undefined":true}`: the function returned `jscompat.Undefined{}` (JavaScript's `undefined`).
- `{"error":true}`: the function returned an error. The message is not compared. A function that needs its message compared returns
  it as a value.

Answers are encoded with `jscompat.Marshal`, never `encoding/json`, so the encoder is the one the daemon uses. A probe that is
about JSON itself returns the encoded text as a string (`jsonRoundTrip`).

## Adding a function

1. One entry in `godriver/registry*.go`, taking `[]any` (`float64`, `string`, `bool`, `nil`, `[]any`, `*jscompat.Object`) and
   returning a value `jscompat.Marshal` can encode (build objects with `object("key", value, ...)` or a struct with `json` tags;
   field order is the key order), `jscompat.Undefined{}`, or an error.
2. Lines in `corpus/<area>.jsonl` that name it in `fn`.
3. `run.sh --accept`, then read the saved answers.

## What the script probes do

Most cases call one function. These build a small world first and return every step's answer:

| `fn` | World |
| --- | --- |
| `policyScript(steps)` | a policy file in a temp dir; steps write it, set its mtime and query the engine. Returns the engine's log lines too |
| `guardTree(tree, home, calls)` | a temp tree (`@` is its real path) with `HOME` set, for the write boundary |
| `autoReadScript(steps, argv, req)` | `AutoReadFor` against a policy written by the steps |
| `grantScript`, `queueScript`, `alertScript`, `askScript`, `modeScript` | a store with an injected clock and, for grants, boot id. Random ids become their first-seen ordinal |
| `askUnsafeSweep`, `askTitleSweep`, `auditEscapeSweep` | a range of code points; returns the ranges a function refuses or escapes, one case per Unicode plane |
| `sessionScript(setup, steps)` | a scripted process table: a pid maps to a snapshot, to `null`, or to a list whose nth entry answers the nth read |
| `execScript(setup, steps)` | the 1Password holds, the read budget and the run itself, with the fakes in `fakebin/`, which record argv, environment, cwd and any `--env-file` |
| `awsScript(setup, steps)` | an AWS config, a token cache, a manual clock and a stub for the refresh and portal endpoints |

Paths and random names are replaced (`<repo>`, `<root>`, `<policy>`, `broker-refs-<rand>`) and so is text that comes from the
operating system or a library (`<engine message>`), so the answers do not depend on the machine.

**AWS mints.** TypeScript ran `aws sso get-role-credentials --access-token <token>`; Go calls the SSO portal with the token in a
header. Both were reduced to one neutral record before saving, so the rest of a mint is still compared. The three `aws.rec.mint-*`
divergences show the two channels.

The corpus keeps off inputs where macOS differs on purpose (`/private/etc`, `/var/root`, case variants of boundary names);
`internal/writeguard/writeguard_darwin_test.go` owns those. Cases that depend on timing are Go tests.

## Known divergences

`known-divergences.txt` has one `id<TAB>owner<TAB>reason` line per case (no comment lines). The harness:

- treats a listed case as expected,
- fails on a diff that is not listed,
- fails on a listed case where Go now gives the saved answer (stale entry), and
- fails on a listed id that is not in the corpus. With a filter, ids outside the filtered
  corpus are ignored.

Three groups are accepted by a rule instead of a line, and counted as `closed by design` (`compare/closed.go`).
Each accepts a stricter Go answer only; the reverse is an unexpected diff.

- `not-on-reviewed-list`: TypeScript cleared a read, and Go refuses it because the command or option is not on its list.
- `flyio-services-subcommand`: `flyio services` is trusted for `list` only.
- `open-allow-rule`: Go's lint refuses the policy because of an open `allow` rule, so every answer that differs is a deny.

`owner` is the migration task that decided it: accept the difference or add a check in the port. The groups are:

- regular expressions: astral characters seen as two units, line terminators, case folding, surrogate escapes, lookaround,
  backreferences and repeat limits. None can be reached from the daemon (`T7 unreachable from src`) or from a policy file (`T6
  unreachable from policy`, evidence in `internal/policy/README.md`);
- YAML that `yaml.v3` refuses or reads differently. The `policyyaml.*` cases show that Go is never looser: every one fails lint;
- the stores: links that need IDNA or percent-decoding, legacy `Date.parse` formats, and store lines that are not objects;
- AWS and 1Password: `internal/aws/README.md`, `internal/op/README.md`.

## `internal/jscompat`

| Helper | Matches JS |
| --- | --- |
| `Len`, `Units`, `FromUnits`, `Slice`, `CodePointLen` | `.length`, `charCodeAt`, `String.fromCharCode`, `.slice`, `[...s].length`. A Go string uses WTF-8 for a lone surrogate (three bytes), so a slice that cuts an emoji keeps the half. |
| `ToUTF8`, `DecodeUTF8`, `HasLoneSurrogate` | `TextEncoder` (lone surrogate becomes U+FFFD), `Buffer.toString("utf8")` (WHATWG replacement), `isWellFormed` |
| `Parse`, `Marshal`, `FormatNumber`, `Object` | `JSON.parse` / `JSON.stringify`: numbers are `float64`, shortest round-trip digits and JS exponent rules, `-0` is `0`, NaN and Infinity are `null`, `<>&` and U+2028/9 stay literal, lone surrogates become `\udxxx`, integer-like keys sort first, duplicate keys keep the first position |
| `Compile`, `Test`, `Exec`, `Split`, `ReplaceLiteral` | `new RegExp(src, flags)` translated to RE2: `\s`/`\S` use the ECMAScript space set, `.` excludes CR, U+2028 and U+2029 unless `s`, `\u` and `\u{}` escapes, `[]`, `[^]`, `\cX`, `\p{Cn}`, `\p{Script=X}`, a `[` inside a class. Returns an error for what RE2 cannot express. `Exec` reports the index in UTF-16 units. |
| `YAMLLoad` | `js-yaml` 4 `load` with the default schema, see below |

## YAML library

TypeScript loaded the policy with `js-yaml` 4.2.0 (`yaml.load`, default schema, one document).
Go uses `go.yaml.in/yaml/v3`, wrapped by `jscompat.YAMLLoad`.

Why this library:

- `gopkg.in/yaml.v3` and `go.yaml.in/yaml/v3` produced identical results on the first 12
  probes. The original author labelled `go-yaml/yaml` (`gopkg.in/yaml.v3`) unmaintained in April 2025;
  `go.yaml.in/yaml/v3` is the fork the YAML organisation maintains (its README, v3.0.6), so it
  is the one to depend on.
- `github.com/goccy/go-yaml` is a YAML 1.2 implementation but diverged more: a 30-digit integer
  and `1e3` stayed strings, and a date stayed a string.
- None of the three resolves scalars like js-yaml (`0777` is 777 in js-yaml and 511 in all
  three, `1_000` is a string in js-yaml and 1000 in all three, `.inf` breaks the JSON encode,
  a second document is silently ignored). So `YAMLLoad` decodes to `yaml.Node` and applies
  js-yaml's rules itself: the core-schema resolvers for null, bool, int and float (ported from
  `int.js` and `float.js`), timestamps rendered as `Date.toISOString()`, `<<` merge keys with
  js-yaml's override rule, non-string keys coerced with `String()`, a duplicate key (after
  coercion) as an error, a second document as an error, an empty stream as `undefined`, a
  comment-only stream as `null`, circular aliases as an error, and js-yaml's nesting limit.
  Tags js-yaml knows but policy does not need (`!!binary`, `!!set`, `!!omap`, `!!pairs`) are
  refused, which is the safe direction.
- What the parser itself decides (line breaks, directives, tabs, key length, escapes) comes from
  libyaml's Go port and is listed in the known divergences.

## Notes on `jscompat`

- A lone surrogate lives in a Go string as three bytes (WTF-8), so only `jscompat` understands
  it. `encoding/json`, `regexp`, `range` and `utf8` see U+FFFD. Strings that come from a request
  body must go through `DecodeUTF8` and then `Parse`; a raw `ED A0 80` in the bytes is invalid
  UTF-8 for Node (it decodes to U+FFFD) and must not turn into a surrogate in Go.
- `ReplaceLiteral` replaces with a fixed string, like `s.replace(re, () => rep)`. JS replacement
  patterns (`$&`, `$1`) are not implemented.
- `regex.unicode.property-cn-recent-unicode` is a tripwire on purpose: it flips to a stale
  entry when a Go release carries the Unicode version that assigned U+1C89 (16.0), which is the
  moment `\p{Cn}` stops drifting.
- The corpus is plain JSON with every non-ASCII character escaped, so invisible characters stay
  visible in a diff. Append lines by hand.
- Nothing is vendored: `go test` and `go build` download `go.yaml.in/yaml/v3` on first use.
