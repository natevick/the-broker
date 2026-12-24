# internal/policy

Port of `src/policy.ts`: the pattern language, deny globs, creds and profiles on allow rules,
the canary linter, Allow Always, the runtime rules, and the pure part of the policy-write path.
HTTP and approval plumbing is T12 and stays out.

## Files

| File | Holds |
|---|---|
| `pattern.go` | `ParsePattern`, the strict token matcher, `OptionsArgvMatches`, the deny glob matcher |
| `git.go` | builtin git push and `ext::` denies, the autofix `safe.directory` canonicalization |
| `allowalways.go` | `AllowAlwaysRefusal`, `AllowAlwaysPattern`, `CommitAllowAlways` |
| `canaries.go` | the canary battery, `AllowRuleRefusal`, `GrantMayWiden`, `Strictest` |
| `engine.go` | `Engine`: refresh keyed on size and mtime, keep-last-good, first-load fail closed, runtime rules, lint |
| `openallow.go` | the lint against `allow` rules whose wildcard covers a program, service, command or subcommand (Go only, T16e) |
| `load.go` | YAML loading with the refusals below, Node-style fs error text |
| `write.go` | `Engine.CheckWrite` (validate, lint gate, diff, hash, `.prev` name), temp-file name |
| `tables.go` | generated from the TypeScript exports: the Allow Always read table and the canary lists |

`internal/textdiff` holds `RenderDiff`, ported from `writeguard.ts`; T7 reuses it.

## Deviations from the brief and from TypeScript

- **Glob matching is a hand matcher, not an escaper plus a regex.** `policy.ts` builds
  `new RegExp("^" + body + "$")` from a glob whose metacharacters are escaped with a replace that
  uses `$&` (line 868). Go splits the glob on `*`, matches segments greedily from the left, and
  works on bytes. It is exact for lone surrogates and U+FFFD (a regex over UTF-8 is not), has no
  escaper to keep in step, and the diff functions `globToken` and `globDeny` probe it against the
  real regex construction over the metacharacter matrix and random inputs. A strict `*` also
  refuses a token holding a line terminator, as the regex `.` does.
- **`jscompat.ToLower`** (`internal/jscompat/lower.go`) lowers with `golang.org/x/text/cases`
  because `strings.ToLower` differs from `String.prototype.toLowerCase` on U+0130 and the final
  sigma. `golang.org/x/text` v0.31.0 is a new dependency (v0.44.0 needs Go 1.26).
- **Fail-closed YAML refusals at load** (`load.go`): U+0085, U+2028, U+2029 anywhere, and a bare
  `!` token. The YAML libraries disagree on these. Everything else the two parsers disagree on is
  already refused by `jscompat.YAMLLoad` or `yaml.v3`. Decisions for the operator in
  `docs/migration/GO-STUBS.md` lists each and the direction.

## Regex inventory

The fixed non-`u` patterns in `regex.go` (`allowAlwaysToken`, `optionName`, `pushShortDeny`, the ci-fix and alarm-fix clone and branch patterns) use only explicit ASCII classes and counted repeats over them: no `.`, no negated class, no `\S`, `\W` or `\D`. An astral or lone-surrogate token cannot match any of them differently in UTF-16 units and in code points. The `gen.hostile.*` and `genscript.hostile.*` cases (8,475) feed astral, lone-surrogate, U+FFFD, U+0130 and line-separator tokens through every function that applies one, with zero diffs.

The policy author reaches a regex only through an escaped glob body (`^${body}$`), which the hand matcher replaces. The broad deny glob
lets `*` span line terminators (JavaScript's `s` flag) and the strict matcher does not. No pattern uses `m`, `y` or `v`, lookaround,
backreferences, modifier groups or a repeat count over 127, so the regex differences listed as `T6 unreachable from policy` cannot be
reached from a policy file. Redo this inventory before a pattern here takes policy text any other way.
