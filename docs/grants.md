# Grants: approve.sock protocol

Newline-delimited JSON on `approve.sock` (0600, broker user only). Decision
messages are unchanged. An `add` frame may include a session label; see
Session scope. Grant traffic is opt-in: a
client that never sends a `grant.*` message never receives grant frames, because
the deployed `broker-approve` treats every non-`remove` frame as a pending request.

Every request may carry `"ref"`; the reply echoes it.

| Request | Fields |
|---|---|
| `{"type":"grant.subscribe"}` | opt in to `grants` broadcasts; replies with the list |
| `{"type":"grant.list"}` | one-shot list |
| `{"type":"grant.create", ...}` | `match` (argv pattern), `note?`, `duration?`, `scope?` (`"request"`, `"all"`, or `"*"`), and either `requestId` or `profile?`/`awsProfile?`/`creds?` |
| `{"type":"grant.edit","id":"..."}` | `match?`, `note?`. Context never changes |
| `{"type":"grant.extend","id":"...","duration":...}` | `duration` required; counted from now |
| `{"type":"grant.revoke","id":"..."}` | |

A grant is allow-producing, so `match` uses the allow/ask pattern language
(README "Pattern language"). The pattern is split on whitespace and compared
to the real argv, one token at a time.

| pattern | matches |
|---|---|
| `git -C /srv/agent/repo push origin agent/feature` | those tokens, exactly |
| `gh pr view * --json *` | `gh pr view`, one non-option, `--json`, one non-option |
| `git status **` | `git status`, then zero or more later tokens, none starting with `-` |

A bare `*` is one argv token that does not start with `-`. A `*` glued to
other characters stays inside that one token. `**` is only legal as the last
token; create, edit, and load (`sound()`) reject it anywhere else. It matches
the remaining positional arguments and rejects every token that starts with
`-`. Options have to be written out. `git **` does not match
`git fetch --upl=x` or `git -c a=b status`.

`?` is a literal character. A token with no `*` matches exactly, and inside a
`*` token `?` is literal. A pattern that would match a policy canary (shells,
`git -c`, `--upload-pack`, `--receive-pack`, `--exec`, `--exec-path`, `clone -u`) is refused.
The probe is the strict argv matcher, the same one Allow Always uses. Create
and edit also refuse a pattern that is file-denied. A literal pattern is
checked as itself. A wildcard is checked as the command formed by replacing
each `*` with a literal token, and `**` both as one literal token and as
nothing. `git push origin agent/feature` can be stored. `git push origin
HEAD:refs/heads/main` is file-denied (the refspec colon) and cannot.

The `git * -c*` deny matches the text ` -c` in the joined command, so
`git commit -m "fix -c thing"` is denied. `git switch -c <branch>` and
`git -C <dir> switch -c <branch>` are exact ask rules above that deny: one
non-option branch name and nothing after it. An extra token is denied.
`git switch --create <branch>` and `git -C <dir> switch --create <branch>`
do not contain ` -c` and stay ask. A grant cannot widen the deny.

`duration`: `"15m"` (default when absent), `"1h"`, `"8h"`, `"until-midnight"`
(broker-local), `"indefinite"`, or a positive integer of milliseconds.

`grant.create` with `requestId` approves that pending request in the same step.
The request must be an ask-tier command request (`grantable: true` in its `add`
frame); root, policy-write, file-write and aws-login requests are refused. The
context (profile, AWS profile, creds) is copied from the request and anything the
client sent for it is ignored. `match` must match the request's argv. If
`match` is omitted, the broker stores that argv joined by spaces only when
every token is non-empty, contains no whitespace, and contains no `*`.
Otherwise it refuses and the operator types the pattern. Nothing is escaped: a
literal token is already exact, so `?` stays `?`. A `match` that is
byte-identical to that join is the same refusal when a token contains `*`
(the pane pre-fill is not an explicit pattern). An explicit pattern that is
not that join is stored when it matches the pending argv.

Replies, to the sender only:

    {"type":"grant.result","op":"create","ref":1,"ok":true,"grant":{...}}
    {"type":"grant.result","op":"create","ref":1,"ok":false,"error":"..."}
    {"type":"grant.result","op":"list","ref":1,"ok":true,"grants":[...]}

Broadcast to subscribed clients after any change, including expiry and use:

    {"type":"grants","op":"create|edit|extend|revoke|expire|use","id":"...","grants":[...]}

Grant shape:

    {"id":"ab12cd34","match":"git push origin agent/feature","profile":"personal","awsProfile":"corp-rw",
     "awsAccountId":"111111111111","awsRoleName":"CorpEngineeringAccess",
     "creds":["GH_TOKEN"],"expiresAt":1792152900000,"note":"","createdAt":1792152000000,"uses":0}

`expiresAt` is epoch milliseconds or `null` for indefinite. `profile` and
`awsProfile` are omitted when unset. An AWS grant also stores `awsAccountId`
and `awsRoleName` and matches only that pair. A direct create resolves them
from the profile; a client-supplied account or role is ignored. A grant made
from a pending request keeps the account and role the human was shown. A
stored AWS grant missing either field is dropped on load.

The broker decides in this order: file deny (including an unlisted or denied
AWS profile), then lockdown, boundary, and root, then a grant, then runtime
Allow Always. The AWS profile tier is applied again with strictest, so an
ask-tier profile still asks or queues when the command rule is allow. A grant
is consulted only when that pre-runtime tier is `ask`, and it only turns that
into a run. It never beats a file deny, so `git **` does not allow
`git push origin +main`. Lookup is before the autonomous queue and before the
"no approval channel" denial. An autonomous request skips any grant that
carries credentials or an AWS profile; a grant with neither still applies.

`uses` counts runs. A grant created from a pending request is stored with
`uses: 1` for the run that triggered it; that count is not rolled back if
credential fetch or AWS mint then fails. Every later use increments only after
the command has been executed, so a fetch or mint failure does not count, and
a failure to save the counter does not stop the command.

## Session scope

A grant applies to one Claude session, or to every session. The session is the
Claude Code CLI process, read from the kernel. Every agent session runs as the
unix user `agent`, so a claimed `CLAUDE_CODE_SESSION_ID`, an environment
variable, or a key file is only a label.

When it accepts a connection on `exec.sock`, the broker notes the time and
asks the kernel for the pid and uid of the process that connected
(`SO_PEERCRED` on Linux, `LOCAL_PEERPID` and `LOCAL_PEERCRED` on macOS). It
works out the session only when that can change the outcome: a session grant
could turn an ask into a run, or an approval will show the session (sudo, a
file write, a policy write, or an AWS or gcloud login). Anything else stays
unverified, and the claimed id is not its label. The uid must be the agent's
(`agent` on the original host), or a uid listed in
`BROKER_CALLER_UIDS` when that variable is set. A malformed or empty override
matches nobody. It then reads the process twice and keeps the pid
only when both reads show the same start time, so a reused pid does not
inherit the previous process. It walks parent pids, at most 32 steps, to the
nearest session root, including the connecting process itself. A session root
is a process whose `comm` is `claude` or whose argv0 basename is `claude`,
or the versioned Claude binary: an argv0 or exe path under
`…/claude/versions/<semver>`, or a `comm` that is itself a semver such as
`2.1.296`. Nearest wins. `claude remote-control` is one process; each child
running `…/claude/versions/2.1.296` with its own `--session-id` is a separate
session. A grant for one of those children does not match the others.
The path of the program is often unreadable across uids, so the walk uses the
name and the arguments, and the path when the kernel allows the read. The
identity is that pid plus the start time of the process. The walk stops at
pid 1, a cycle, or depth 32. The connecting process and the session root must
both have started before the connection was accepted. A process that started
later does not belong to it, also when a later request uses the same
connection. If the time cannot be read the request is unverified. Any failure
leaves the request unverified. The command itself still runs through the
same decision order.

| | Linux | macOS |
|---|---|---|
| Process name, parent, start time | `/proc/<pid>/stat`, start time in ticks since boot | `sysctl kern.proc.pid`, start time in wall-clock microseconds |
| Arguments | `/proc/<pid>/cmdline`, exact | `/bin/ps`, split at spaces |
| Time of the connection | `/proc/uptime` | the wall clock; if it was set since, the request is unverified |

Because `ps` does not show where an argument ends, a process on macOS with more
than one `--session-id`, or more than one `--resume`, is unverified.

Same-uid descendants of that process are that session. A process that sets
its own `comm` or argv0 to `claude`, or its `comm` to a semver, is its own
session root. It does not join a different parent's session.

This narrows accidental cross-session use. It does not stop a determined
same-uid adversary. The agent can make session A's claude spawn code via shared
~/.claude settings or hooks, or via herdr pane input. That code runs as a
descendant of session A's claude, so it is session A.

`broker-run` copies `CLAUDE_CODE_SESSION_ID` to `session` and `HERDR_PANE_ID`
(else `REX_BLOCK`, inside a rex terminal) to `herdrPane` on the exec body when
those values are non-empty. The label
The operator sees is not that claim. It is taken from the session root's own
arguments: `--session-id <id>` when that value is a session id,
otherwise `--resume <id>` when that value is a session id. A `--resume` URL
is not an id. When the root has neither, the label is `pid <n>` for that
root. The claimed id is shown only as `claims <id>`, and the status is
`mismatch`, when it differs from the root's own id. A process that claims
another session's id cannot display under that session's label, including
when it presents the claim first. `GET /status` counts those mismatches in
`idMismatches`. Matching uses the kernel identity. A mismatched caller still
matches a grant scoped to its own `(pid, start time)`, and the grant label
is the root's label, not the claim. A request with no session root is
unverified, and the claim is not used as its label.

`session` on a grant is `"*"` or an object
`{"pid","starttime","bootId","label"?,"mismatch"?}`. `"*"` matches every caller,
including unverified requests and cron. A pinned object matches only a
request with that pid, start time, and boot id, and only while that process
is still alive. `bootId` is `/proc/sys/kernel/random/boot_id` when the grant
was pinned. A different boot is ended and does not match, even if the pid
and start time collide after a reboot. A pin with no `bootId` does not match.
An ID mismatch on the claimed label does not block a match of the caller's
own process. `ended` is computed for display when the process is gone or the
boot id differs. It is not written to `grants.json`. A dead session grant
stays listed until it expires or is revoked, and it does not match. An
indefinite grant whose process is gone stays listed so the operator can revoke it,
and it does not match either. After a restart the same grant matches only
while that pid, start time, and boot id still exist. A stored session that
is not `"*"` and not a well-formed pin drops the whole grant on load. A
grant with no `session` field is the older global grant.

Create from a pending request defaults to that request. Send `scope`
`"request"` to pin it, or `"all"` / `"*"` to match every session. `"request"`
requires a verified or ID-mismatch identity on that request; an unverified
request returns `requesting session is unverified; choose all sessions
explicitly`. Omitting `scope` when the pending request has a session label
means `"request"`. Omitting `scope` on a direct create, or when the request
has no session label, stores `"*"`. The pane defaults a verified request to
this session and sends `"all"` for an unverified request or a direct create.
`session`, `pid`, `starttime`, `sessionPid`, and `sessionStart` on a create
are refused. Edit and extend refuse any scope change. Grant writes still
arrive only on `approve.sock`. `exec.sock` answers 403 for a grant write,
including one that carries `scope`.

An `add` frame and an exec audit line carry
`session: {"id"?,"status","herdrPane"?,"claims"?}`. `id` is the root's own
session id, shortened by dropping a leading `cse_` and keeping eight
characters, or `pid <n>` when the root has no session id. `claims` is that
same shortening of the claimed id, and only when the claim differs from the
root. `status` is `verified`, `mismatch`, or `unverified`. The pid and start
time stay in the broker. Grant audit lines and mode changes
are not tagged with the request that was in flight. Allow Always stays
global: session scope is checked only inside grant matching.

## Activity

`activity.subscribe` opts in to the audit tail. The reply is
`{"type":"activity.result","op":"subscribe","ok":true}`, then one
`{"type":"activity","line":"<jsonl>"}` per recent line, then the same frame
for each new line. `line` is the audit JSONL record with no extra wrapping
and no newline. Any other `activity.*` operation replies
`{"type":"activity.result","ok":false,"error":"activity is read-only"}` and
writes nothing. Clients that never subscribe receive no activity frames.

## Mode

`mode.subscribe` and `mode.get` reply
`{"type":"mode.result","op":"subscribe|get","ok":true,"mode":"normal|bypass|lockdown","expiresAt":null}`.
`expiresAt` is epoch milliseconds, or null when the mode does not expire.

`mode.set` changes it:

| `mode` | extra |
|---|---|
| `normal` | revert |
| `lockdown` | one step, no duration |
| `bypass` | `duration` required and finite: `15m`, `1h`, `8h`, `until-midnight`, or a positive integer of milliseconds. `indefinite` is refused |

Subscribers also get `{"type":"mode","mode":"...","expiresAt":...}` after a
successful set. A client that never subscribes receives no mode frames, so an
older `broker-approve` cannot mistake one for a pending request.
