# internal/sudo

Port of the pure part of `src/sudo.ts`: `HasControlChars`, `ExecControlCharError`,
`ExecIntakeError`, `RequestError`, `Gate`, `ResolvedPolicyForms` and `ParseResolvedArgv`. The spawn
of the wrapper (T10/T12) is not here; `config.SudoWrapper` already holds its path.

`src/sudo.ts` has no list of protected accounts or paths. Those live in `host/broker-sudo-exec`
(T14b). The gate here refuses in lockdown and autonomous mode, on a policy deny, without an
approval channel, with a request that mixes in `profile`, `credentials`, `awsProfile`, `awsLogin`, `writeFile`, `policyWrite` or `cwd`,
for an argument that is not printable ASCII and for a command over 2000 characters.

## Regex inventory

`[^\x20-\x7e]` (any astral character is non-ASCII under both views) and
`[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]` with the `u` flag.
