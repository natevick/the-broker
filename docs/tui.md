# broker-approve (terminal approval pane)

Go / Bubble Tea TUI in `tui/`. It runs as the broker user against the 0600
approval socket, so approvals given here cannot be forged by the agent.

## Name

The header shows `💵 THE BROKER`. To use your own, set `name` and `icon` in `config/site.json`:

```json
{ "name": "ACME", "icon": "🔑", "workProfile": "work", "flyApps": [] }
```

- The pane reads the first file it finds: `config/site.json` in the checkout its binary was
  built in (`<checkout>/bin/broker-approve`), then `~/config/site.json` of the user it runs as,
  which is where the macOS install keeps the operator's. `BROKER_SITE_CONFIG` replaces both.
- A name is cut at 24 columns and an icon may take 2. `"icon": ""` shows none. A missing or
  broken value falls back to the default, so a bad file never stops the pane.
- The daemon reads the same file and refuses to start without a valid `workProfile` and
  `flyApps`, so keep both when you add a name.
- It is read at start: restart the pane after a change. broker-web takes its name from the same
  file ([web-setup.md](web-setup.md#name)).

## Layout

A fixed frame: header (mode pill, live / offline dot), numbered tab bar, body,
footer. The body is always exactly the window height, at every size. The
breakpoints use the inner width (window columns minus 4):

| inner width | layout |
|---|---|
| 110 or more | list and detail side by side |
| 80 to 109 | one column: a windowed list of 2-line rows, then the detail |
| under 80 | one column with 1-line rows and keys-only hints |

Tabs: `1 Approvals`, `2 Sessions`, `3 Grants`, `4 Activity`, `5 Mode`. In
BYPASS or LOCKDOWN the frame border takes the mode colour on every tab (yellow, red). While requests are pending the Approvals border is orange, so red always means LOCKDOWN.

## Approvals

- The detail shows the quoted command in full, never truncated. When the detail
  is taller than its pane the middle scrolls (PgUp / PgDn) behind a `▼ more`
  marker, the command moves ahead of the field grid, and the buttons stay
  pinned to the bottom. **approve and Always are refused while the command is
  not completely on screen; deny never is.**
- ROOT requests show the resolved argv, parsed from the `ROOT [...]` action,
  with the red ROOT tag. Allow Always and Grant stay disabled.
- When the request's `herdrPane` is a known local pane, its workspace label is
  shown with a dim `(claimed)`: the requester names the pane and nothing
  verifies it. The session status (verified / ID mismatch / unverified) is
  always shown beside it.
- Marks are for batch **deny** only. `space` toggles, `*` marks all or none,
  `Esc` clears. With marks, `a`, `A` and `g` are refused with a flash, and `d`
  asks `deny N marked?` and needs Enter. Marks are request ids, so a request
  that arrives later is never swept in.

## Keys

| context | keys |
|---|---|
| everywhere | `1`-`5`, `tab` / `shift+tab`, `m` mode, `?` help, `q` quit (asks while requests are pending), `ctrl+c` |
| gcloud sign-in | `L` opens it from any tab; then paste the code, Enter sends it, `ctrl+y` copies the link, `Esc` closes |
| Approvals | `j` `k`, `a` approve, `d` deny, `A` then Enter for Allow Always, `g` grant, `space`, `*`, PgUp / PgDn |
| Sessions | `j` `k`, Enter focuses the pane, `r` refreshes (it also refreshes every 5s) |
| Grants | `j` `k`, Enter detail (single column), `c` new, `e` edit, `x` set expiry, `r` then Enter revoke |
| Mode | `b` bypass, `l` lockdown (immediate), `n` normal; bypass and a loosening to normal need Enter |
| Activity | `j` `k`, Home / End, `f` cycles all / approved / denied / grant / mode / repeats, `R` jumps to repeats |
| Repeats | `j` `k`, Home / End, Enter detail (single column), `g` grant…, `r` refresh, `f` next filter |
| Grant editor | `tab` fields, Left / Right on the Duration and Scope chips, Enter next field, `ctrl+s` submit, `Esc` cancel |
| prompts | Enter confirms, `Esc` cancels, `1`-`5` cancel and switch, every other key is ignored |

`y` and `n` only flash `approve is now a, deny is d`.

The input guard ignores `a`, `d`, `A` and `g` for 500ms after any decision, after the
selected request changes for any reason other than `j` / `k`, when the
Approvals list becomes visible again, and on key repeat (the same key within
150ms). Allow Always and batch deny need an Enter at least 300ms after the prompt was armed.

## gcloud sign-in

Go daemon only. When `broker-run --gcp-login` has been approved, the header shows
`GCLOUD LOGIN · L`. `L` opens a panel with the link (clickable in terminals that
support OSC 8, only for `https://accounts.google.com/`; `ctrl+y` sends it to the
terminal clipboard with OSC 52) and a field for the verification code. The code
is shown as dots, sent once as `gcp.login.code`, and dropped from the field. The
panel never opens by itself, and while it is open no key decides a request. If the
link is used, withdrawn or replaced, or the connection drops, the panel stays open,
says so and ignores every key but `Esc`, so the rest of a typed code cannot reach
the approvals behind it.
"code handed to gcloud" is not the outcome of the login: that goes to the
requester and to Activity. The TUI does not show AWS device codes.

## Grants and the editor

Grant rows are 2 lines: the id, the pattern, and a right-hand `7h50m left`
column that is never truncated. The list is sorted by expiry, indefinite last.
The editor renders in the detail pane. It shows the request it grants from as a
quoted Request row, prefills the exact command as literal tokens (a token with
spaces, `"`, `\` or `*`, or an empty one, is written `"..."`), and names the
wildcard in a callout (`*` (token 3) matches any one argument). When a token has
a line break or the command passes 500 characters no pattern can say it: the
editor shows the closest text and a note, and Create is refused until the
pattern is edited.
Duration is `15m · 1h · 8h · until midnight · indefinite · custom…`; a bare
number in a custom duration is minutes. Scope is `this session <id> · all
sessions`. Set expiry shows `now 7h50m left → 15m from now (shorter)`.

## Repeats

Activity tab, `R` or the last stop of the `f` filter. It is the TUI twin of the
web Repeats screen (`docs/web-app.md`) without the Jev advisor. Opening it, and
`r`, send `{type:"repeat-asks", ref, days:7}` on the approval socket and read
the `repeat-asks.result` reply; a reply for an older `ref` is ignored, and the
selection follows its shape across a refresh. Every string in the reply is
agent-controlled and is cleaned before it is drawn.

- A row is 2 lines: the shape and `70× 62✓ 5✗ 3 t/o` (approved, denied, timed
  out), then a green `auto now` or a dim `asks: <short reason>` and `last 25m`.
  Under 80 columns rows are 1 line.
- The detail pane shows the command Grant will use (the most asked exact
  command, quoted), the latest command when it differs, status, creds, profile,
  AWS profile, session, the distinct examples and a `⚡ Grant… g` button.
- `g` opens the new-grant editor (a direct create, no request id) on that
  exact command as literal tokens, with its creds, profile and AWS profile, an
  `8h` duration and all sessions. The summary and wildcard callout work as
  they do everywhere, Enter on Create or `ctrl+s` submits, and nothing adds a
  `*`.
- `g` is refused, with the reason in the footer and under the pane, when the
  broker says the group is not grantable or the command was cut
  (`command too long to grant exactly`).
- `a`, `d`, `A`, `y`, `n`, space and `*` do nothing here. The input guard
  belongs to Approvals only.

## Mode

BYPASS auto-approves every ask for a duration, until a time the confirm
states. It still asks for ROOT requests and for a command that policy allows
only without the credentials or profile requested (`internal/execdecision`), and
it still enforces policy denies and boundary paths. LOCKDOWN refuses every
request and drops cached AWS credentials until you set normal.

## Overlay (`--overlay`)

Herdr only. A one-request popup drawn like the Approvals detail pane: the same header, bar,
fields, command, diff and boxed buttons, without Grant. If that does not fit the popup it uses
a compact card that leaves out empty rows, Timeout and Always. Buttons are lit only
while keys count. It ignores input until 1s has passed without a key after
opening, gaining focus or a decision. `a`, `d` and `q` count only if no other key
follows within 400ms, so text typed as it opens does not decide. If a request the
user did not dismiss is still pending when the overlay closes, it opens once more. `g` says to grant from the main window. If the card does not fit the
popup, the command is clipped, approve and Always are refused, and deny still
works.

## Taking the screen (rex)

Inside rex there is no popup. When a request arrives and you are not working in
the TUI (focused, with a key in the last 10s), it runs
`broker-rex agent focus --platform macos` on its own pane, which makes Rex.app on a Mac
show it from any session, including one on another rex server. Phones and tablets are
not moved. When your decision empties the queue, `broker-rex agent back` sends the
app back to the pane you were in. `esc` goes back without deciding.

It goes back only if a key counted here after the switch, in the last 10s: that is the
only proof you are here. Focus reports are not, because rex's server sends one when the
session's focused pane changes, whether or not an app shows it, and none when the app
changes session. A request decided in the app or on the web also goes back, unless focus
left this pane after the switch. One that expires does not. Neither does one that arrives
within a minute of your last key here. Rex cannot say which session the Mac shows, so if
you moved it yourself after the switch, an app decision still sends it back. A focus-out is not proof
you left either: a key that counts after one still goes back, unless a focus-in came more
than 750ms after it. `journalctl -t broker-approve` says, per request, whether the app was
switched and returned, and if not why. It never holds the command. A reconnect does not
switch again. A later request does if nothing counted here for 30s. While a grant editor is open it waits for you to close it.
Approvals is shown with the new request selected, unless an editor is open.

Inside rex the keys are always guarded, because the pane can get the keyboard while
you are typing for another one. Nothing counts until 1s has passed without a key after
startup, gaining focus, a switch or an ignored burst. After that a key that acts, on any
tab, counts only with no other key in the 400ms before and after it. Moving
(`j` `k` arrows, page keys) and typing in an open field act at once. Pastes and bursts
are ignored outside fields. `q` and `ctrl+c` ask first; `ctrl+c` is ignored in an editor.

## Inside rex

In a rex terminal (`REX_BLOCK` set, `HERDR_ENV` not `1`) the pane report and
the Sessions tab go through the `broker-rex` adapter instead of herdr, with pane
`$REX_BLOCK`. The adapter is `BROKER_REX_BIN`, else `broker-rex` beside the
`broker-approve` executable, else `broker-rex` on `PATH`. The resolved binary
(after symlinks) and its directory must be owned by root or the current user and
not group or world writable, otherwise that candidate counts as missing: the
signal channel stays off and the Sessions list says broker-rex was not found. A
binary beside `broker-approve` in a checkout built under a `002` umask is group
writable and is refused; use the root-owned `/usr/local/bin/broker-rex`. If the
adapter cannot be run the usual one-time "herdr signal failed" note appears.
Inside herdr nothing changes. See `docs/rex.md`.

With `install.sh` on macOS the panel runs as the operator, through `sudo`. `sudo` drops `REX_BLOCK`, and the operator cannot open
the rex server of the person who approves. So the Sessions tab is empty there, and a request does not bring the panel to the
front, unless you install with `--rex-user` (`docs/macos-port.md`, "Rex"). Everything else works without it.

## Tests

`cd tui && go vet ./... && go test -count=1 ./... && go test -race -count=1 ./...`
covers the height invariant at 80x24, 100x30, 141x40 and 201x50 on every tab,
a check that every painted cell keeps the One Dark background, the Repeats view
at the same sizes against a fake broker socket, and the safety behaviours above.
