# broker-web setup

Operator steps for the web app described in `docs/web-app.md`. Nothing here is run by the repo: you install and start it yourself.

## What it is
`broker-web` is one Go binary. It joins the tailnet as its own node with `tsnet`, serves HTTPS on `:443` of that node only, and talks to the broker over `approve.sock` as operator. It has no other listener. The only other socket it opens is `admin.sock`, a unix socket inside its state directory.

## Prerequisites
- MagicDNS and HTTPS certificates enabled for the tailnet (admin console, DNS page). `tsnet` refuses to start without them.
- Go 1.27.3 or newer. `tailscale.com v1.104.4` requires it (1.27.3 distrusts the compromised eMudhra intermediate certificates, TS-2026-013), so `web/go.mod` says `go 1.27.3`. An older `go` fetches that toolchain itself when the module cache does not have it.
- The system `tailscaled` running on the box. `broker-web` reads that daemon's own identity (`Status().Self`) so it can refuse the box itself, which is how the agent would arrive. It reads it at start-up, again every 60 seconds, and whenever a device it has not seen before first connects. New StableIDs and IPs are added to the refusal list and old ones are never dropped. If a refresh fails or takes longer than 5 seconds, every request is refused until one succeeds, and a request never waits on a refresh past its own deadline.

- A terminal multiplexer: herdr, or rex through the `broker-rex` adapter. Everything below names herdr's commands; under rex (`BROKER_WEB_MUX=rex`) broker-web runs the same commands through `broker-rex`, and other machines come from the adapter's config instead of `herdr machine add`. See `docs/rex.md`.

## Build
```bash
cd web
go vet -buildvcs=false ./... && go test -buildvcs=false ./...
go build -buildvcs=false -o ../bin/broker-web .
```

## Configure
Create `~/.config/broker-web/env` (mode 0600). Values below are placeholders.
```
BROKER_WEB_OWNER=you@example.com
BROKER_WEB_HOSTNAME=broker
TS_AUTHKEY=tskey-auth-xxxxxxxxxxxx
BROKER_WEB_CHAT_SSH=agent-local
```

| Variable | Meaning |
|---|---|
| `BROKER_WEB_OWNER` | Required. The Tailscale login name allowed in. Start-up fails without it. |
| `BROKER_WEB_HOSTNAME` | The node name. Default `broker`, giving `broker.<tailnet>.ts.net`. |
| `BROKER_WEB_STATE` | State directory, created 0700. Default `~/.local/state/broker-web`. Holds the tsnet node key, `credentials.json`, `vapid.json`, `push.json`, `alerts-pushed`, `alerts-pushed-native`, `devices.json`, `terminal-audit.jsonl` (all 0600) and `admin.sock` (0600). A loose `credentials.json`, `vapid.json`, `push.json` or `terminal-audit.jsonl` stops start-up. |
| `BROKER_WEB_VAPID_SUBJECT` | Optional. The contact the push service (Google, Mozilla, Apple, Microsoft) sees, per RFC 8292: `mailto:you@example.com`, or an `https://` URL with a host and no username or password. Unset, it defaults to the app's own origin, `https://<the node's MagicDNS name>`, so push is on without an email address. A malformed value turns push off (it does not fall back to the default) and start-up logs `push notifications are disabled`. |
| `BROKER_APPROVE_SOCKET` | Default `/run/the-broker/approve.sock`. |
| `BROKER_WEB_HERDR_MACHINES` | Comma-separated herdr machine labels whose sessions the Sessions tab may list and open, for example `agent`. Each label is run as `herdr --machine <label>`. Labels must match `^[A-Za-z0-9:_.-]{1,64}$` and not start with `-`, or start-up fails. Empty means only operator's own herdr server. Nothing else is ever passed to `--machine`. See "Sessions and terminals". |
| `BROKER_WEB_HERDR_BIN` | Absolute path of the `herdr` binary (ignored with `BROKER_WEB_MUX=rex`). Unset, it defaults to the mise shim `~/.local/share/mise/shims/herdr` when that exists and is executable, otherwise `herdr` on `PATH`. systemd's `PATH` has neither `~/.local/bin` nor mise, so a bare `herdr` is usually not found under the unit. broker-web should run the same build as the running herdr server (on this box the mise 0.9.3; `~/.local/bin/herdr` is a different build, 0.9.5), and the shim resolves to it even with a bare environment. Start-up logs the binary and its `--version`, or a warning when it cannot be run. |
| `BROKER_WEB_MUX` | `herdr` (default) or `rex`; anything else stops start-up. `rex` points broker-web at the herdr-compatible adapter `broker-rex`, taken from `BROKER_WEB_REX_BIN`; `BROKER_WEB_HERDR_BIN` is ignored (and logged as ignored) so an env file that already pins a herdr binary needs only this one line to cut over, and dropping it is the whole rollback. The About row, log lines and attach error name `rex`. Every other `BROKER_WEB_HERDR_*` variable keeps working. Start-up runs `--version`: in `rex` mode it must start with `broker-rex `, in `herdr` mode it must not; a mismatch logs a warning and disables the Sessions tab. See `docs/rex.md`. |
| `BROKER_WEB_REX_BIN` | Only read with `BROKER_WEB_MUX=rex`. Absolute path of the `broker-rex` adapter, default `/usr/local/bin/broker-rex` (installed root-owned by `deploy/install-broker-rex.sh`). A relative path stops start-up. |
| `BROKER_WEB_ATTACH_REMOTE_BIN` | The command word a remote attach runs after `env COLORTERM=truecolor`. Default `herdr` (`broker-rex` with `BROKER_WEB_MUX=rex`). Must match `^[A-Za-z0-9_./-]{1,128}$` and not start with `-`, or start-up fails. |
| `BROKER_WEB_HERDR_ATTACH_SSH` | `label=ssh-target` pairs (comma-separated), e.g. `agent=agent-local`. herdr cannot `agent attach` over `--machine`, so opening a remote pane runs that machine's own herdr over ssh: `/usr/bin/ssh -tt -o BatchMode=yes … <target> -- herdr agent attach <pane> --takeover`. The label must be in `BROKER_WEB_HERDR_MACHINES`; the target must be a plain ssh alias or `user@host`. Without an entry, remote panes are listed but cannot be opened. On the broker host, the target is a localhost-only sshd (`AllowUsers agent`, keys only) with operator's dedicated key `~/.ssh/agent_local`. |
| `BROKER_WEB_APPROVAL_MACHINES` | Which of those machines may have a pending approval shown above their terminals. Default: none. Name each machine explicitly (normally `agent`); adding a herdr machine never makes it an approval source by itself. `none` is the same as unset, and a label that is not in `BROKER_WEB_HERDR_MACHINES` stops start-up. operator's own server is never an approval source. See "Opening a terminal". |
| `BROKER_WEB_SESSION_AGENTS` | Comma-separated agent kinds the New session sheet offers, first one is the default. Default `claude,codex`. Each must be a kind herdr 0.9.3 supports for `agent start` (`pi`, `claude`, `codex`, `gemini`, `cursor`, `devin`, `agy`, `cline`, `omp`, `mastracode`, `opencode`, `copilot`, `kimi`, `kiro`, `droid`, `amp`, `grok`, `hermes`, `kilo`, `qodercli`, `qwen`, `letta`, `maki`, `muse`) or start-up fails. See "Starting a session". |
| `BROKER_WEB_ASK_MACHINE` | The herdr machine an approved ask starts its agent session on. Default `agent`. It must be listed in `BROKER_WEB_HERDR_MACHINES`: when set and not listed, start-up fails. `local` is refused, because a session on this box runs as the user who approves the broker's own requests, so Approve is off with a reason. When unset and `agent` is not listed, Approve is also off and the state snapshot's `asksOff` says why. |
| `BROKER_WEB_ASK_CWD` | The directory that session opens in. Default `/home/agent`. Same checks as New session's directory; a bad value fails start-up. |
| `BROKER_WEB_ASK_AGENT` | The agent kind that session runs. Default `claude`. Must be a kind herdr supports, as for `BROKER_WEB_SESSION_AGENTS`. |
| `BROKER_WEB_CHAT_SSH` | Optional. The ssh target the Chat tab runs the agent's headless Claude Code through, for example `agent-local` (the same localhost-only alias as `BROKER_WEB_HERDR_ATTACH_SSH`, key-only, no prompts). A host alias or `user@alias` of letters, digits, `.`, `-` and `_`, or start-up fails. Unset, the Chat tab is off. See "agent chat" in `docs/web-app.md`. |
| `BROKER_WEB_CHAT_CLAUDE` | Absolute path of `claude` on the target. Default `/home/agent/.local/bin/claude`. Letters, digits, `.`, `-`, `_` and `/` only, or start-up fails. |
| `BROKER_WEB_TYPESAFE_API_KEY` | Optional. A TypeSafe API key for the Jev advisor on the Repeats screen. Unset, the Ask Jev button and its routes do not exist. The key is read from the environment only, never logged, and sent only to `https://api.typesafe.ai/v1/systemone`. |
| `BROKER_WEB_REFUSE_NODES` | Comma-separated node StableIDs to refuse even though the owner matches. See "Devices agents drive". |
| `TS_AUTHKEY` | Optional, read by `tsnet` on the first start only. |

### Name
The header, the lock screen, the page title and the home-screen name come from `name` in `config/site.json`; the default is `THE BROKER`. broker-web looks for the file as the approval pane does ([tui.md](tui.md#name)) and reads it at start.

- Letters set apart (`A C M E`) are joined, because the page already spaces them. A small `broker` follows any name that does not contain that word.
- `icon` is not used here: the mark and the app icons are image files in `web/static`.
- A phone keeps the home-screen name it was added with. To change it, remove the app and add it again.

## First start
Install `deploy/broker-web.service` and start it. The node must join the tailnet once. **Use an auth key.** Create a one-off, non-reusable, **untagged** key in the admin console and put it in the env file as `TS_AUTHKEY`. Tagged nodes are tailnet-wide infrastructure and the owner check is per user, so a tagged key would be wrong here.

`broker-web` reads the key into `tsnet` and removes `TS_AUTHKEY` and `TS_AUTH_KEY` from its own environment before the node comes up. Remove the line from the env file after the first successful start. The node key then lives in the state directory.

The fallback is a login URL, which `tsnet` prints when it has no key. Avoid it: the URL goes to the journal (`journalctl -u broker-web`), where anything that can read the journal can see it and, until it is used, sign a node in. If you do use it, open it at once, sign in as the owner, and approve the node.

Log upload to Tailscale is switched off (`TS_NO_LOGS_NO_SUPPORT=true`) unless you set that variable yourself. `tsnet`'s backend logs are discarded.

## Enroll a passkey
Passkeys can only be added from this box, in a terminal you are sitting at.
```bash
broker-web enroll
```
It prints a code (single use, valid 10 minutes) and the URL `https://broker.<tailnet>.ts.net/enroll`. Open that URL on the phone or laptop (the lock screen also links to it), type the code, and approve the Face ID, Touch ID or PIN prompt. User verification is always required. The browser can never enroll anything without that code, and the agent cannot read the terminal.

Then open `https://broker.<tailnet>.ts.net/` and tap **Unlock**. The session lasts 1 hour idle (taps, keys, typing in a terminal and any action you take count; a pane's output and the app's background polling do not), 12 hours at most, is bound to the passkey and to the device, and ends whenever `broker-web` restarts.

## Add to the home screen
- **iPhone or iPad:** open the URL in Safari, tap Share, then Add to Home Screen. Open it from the new icon.
- **Status bar (iOS 26):** iOS reads the page's `apple-mobile-web-app-*` meta tags when the app is added to the Home Screen. An install made before the status-bar fix keeps the old translucent bar and its blurred header edge, so remove the icon and add it again once.
- **Android or desktop Chrome:** use the install icon in the address bar, or the menu's Install app.

The service worker caches static files only. API calls and approvals are never cached, so an offline app can show its shell but cannot approve anything.

## Credentials
```bash
broker-web credentials list
broker-web credentials revoke <id-prefix>
```
Revoking a passkey also ends every session that was unlocked with it and deletes every push subscription made with it. A lost phone: revoke its passkey first, then remove the device from the tailnet. The phone stops getting notifications at once, even if the browser still holds its subscription.

## Devices agents drive
If an agent ever drives a browser on one of your devices (a VM Chrome, Playwright on a Mac), find that node's StableID with `tailscale status --json` (`Self.ID` on that device, or the peer's `ID`) and add it to `BROKER_WEB_REFUSE_NODES`. Restart the service. That device then gets 403 for everything.

## What gets refused
Every request is checked with `WhoIs` first, and all of these answer 403 and are logged without secrets:
- a node owned by anyone but `BROKER_WEB_OWNER`;
- a tagged node;
- the box itself, by StableID or tailnet IP (this is the agent's path in);
- broker-web's own node;
- any node in `BROKER_WEB_REFUSE_NODES`;
- anything when `WhoIs` fails.

Approve, deny and grant requests also carry a fingerprint of the request the human was looking at: command, arguments, cwd, credentials, profile, AWS identity, expiry and timeout, the diff, the reason, context, root flag, grantable flag, the session label (id, status, pane, claims), the Allow Always rule or refusal note, and the broker connection. Always and batch deny carry the fingerprint too: a batch deny checks every item on its own and reports each one, and a request that changed since it was shown is reported as not denied. If anything the card showed has changed, for example after a broker restart, the server answers 409 and sends nothing to the broker. A reconnect between that check and the send is caught too: the frame is only written to the connection that was checked.

State-changing requests are `POST` only and also need `X-Broker-Web: 1`, an `Origin` equal to the app's own origin, and `Sec-Fetch-Site: same-origin`.

## The Approvals screen
- The header has the mark, a mode pill that opens Settings, the notification bell and a live dot (green live, yellow reconnecting, red broker offline). Below 1024px a bottom bar has the five tabs with icons and badge counts; from 1024px up the tabs sit in the header with their digits and a footer lists the keys.
- Each card leads with a name line and a session line. The name is the herdr workspace label of the pane the request says it came from, looked up on the server in the pane list it already polls, on the machines in `BROKER_WEB_APPROVAL_MACHINES` only, and only when the pane id exists on exactly one of them. **Both the pane and its label are chosen by the requester**: the agent can rename its own herdr workspaces, so the name is not evidence of anything. A `claimed` chip always sits beside it and the name is cut at 48 characters. The verified, unverified or ID mismatch chip belongs to the session line below it, `session <id> <chip> · pane x`, because that id is what the broker checked. When no pane resolves the name falls back to the session id, then to the claim (also marked `claimed`). A rename by the agent updates a waiting card at the next pane refresh.
- A ROOT request shows its argv as a quoted command, quoted the way the approval TUI quotes it, never as the JSON array the broker sends.
- The `⋯` button opens a sheet with Grant…, Always…, Details and Copy command. **Always** needs the broker to have previewed a rule and is never offered for root, credentialed or AWS requests; when the broker only gave a refusal note, there is no Always and Details shows the note. The sheet shows the rule it will ask for and Cancel has the focus. The broker does not confirm that the rule was written, so the toast says `approved · Always rule requested: <rule>`. Pressing `A` opens the same sheet with an `Enter confirms` hint; Enter confirms unless you have Tabbed to Cancel. No other key confirms anything. Copy command copies the command text the card shows.
- **Select** switches to batch deny: pick cards, then `Deny N` and a confirm sheet. Any change to the queue clears the picks, and picks are ignored while the queue is settling after a change, so a request that arrives late is never included. A batch is capped at 100. There is no batch approve and no batch Always, in the app or the API.

## Notifications
Push is on by default. On the first start `broker-web` generates a VAPID key pair into `vapid.json` in the state directory. Keep that file: replacing it silently disconnects every device, and each one has to switch notifications off and on again.

Then, on each device, open the app, unlock, tap the bell in the header. The browser asks for permission on that tap. The bell is outlined when notifications are off, filled blue when they are on, and shows a slash when this site is blocked or the device cannot receive push; tapping a slashed bell says why (on an iPhone Safari tab it opens the Add to Home Screen steps). The Settings tab (`5`) has the same switch, **Send test**, and the explanation. **Send test** checks the whole path for this device.

- **iPhone or iPad (iOS 16.4 or newer):** push works only in the Home Screen app. Add the app to the Home Screen first (Share, Add to Home Screen), open it from the icon, then enable notifications there. In a Safari tab the section says it is not supported.
- **Android:** Chrome works in a tab or installed. Allow notifications when asked.
- **Desktop:** Chrome, Edge and Safari 16 or newer. The app registers its service worker as an ES module (`type: "module"`), so push needs a browser that supports module service workers. Firefox is not on the list: this was not verified on a Firefox build, and if the notifications section there says `This browser cannot receive push notifications: its service worker did not start`, that is the reason. The section waits at most 5 seconds for the service worker before saying so.

What you get:

| Event | Notification | Buttons |
|---|---|---|
| A new approval is pending | `Approval waiting` | Deny, Open |
| Several pending within 10 seconds | `Approvals waiting`, with a count | Open |
| A grant ends within 5 minutes (once per grant) | `Grant expiring` | Open |
| The broker has been unreachable for over 60 seconds | `Broker disconnected` | Open |
| A session's agent goes to `blocked` (waiting for input) | `Session waiting` | Open |
| The agent sent an alert (several in one second become one push with a count) | `Alert from the agent` or `Alerts from the agent` | Open |
| A webhook ask is waiting (one push per ask) | `Ask AB12 waiting` | Deny, Open |
| `--aws-login` is waiting for you to enter a device code | `AWS login waiting` | Open |

**There is no Approve button, and there are no commands in a notification.** The push message is a type and an opaque id, for example `{"t":"approval","id":"1792000000041","n":1}`, encrypted for your device, but it still passes through the push service's servers, which can see its size, timing and your VAPID contact (by default the app's own `https://` address). A notification that also named the command would leak it there, and approving from a lock screen without seeing the command would be blind. Open the app to read the request and decide.

An alert push carries the type and the alert's id, never its text; a device code push carries the type and the code's id, never the code or the link. Alerts stored while broker-web was down are pushed once when it reconnects, as one push with a count; older ones are not replayed after a restart. That needs `alerts-pushed` in the state directory.

**Deny** is offered because it only restricts. Pressing it makes the service worker read `/api/state`, find the request by its id, and send `/api/deny` with that request's fingerprint, under the same unlock cookie and header checks as the app. If the app is locked, the request is gone or has changed (409), or the network fails, it opens the app instead. It never fails silently. **Open** focuses the app on the queue with that request selected.

Rules the server enforces:
- Only push endpoints on `fcm.googleapis.com`, `updates.push.services.mozilla.com`, `*.push.apple.com` and `*.notify.windows.com` over https are accepted. No other host, IP address, port or userinfo, so the server cannot be pointed at an internal address. Redirects are not followed and non-public addresses are not dialled.
- Each subscription is stored in `push.json`, tied to the passkey and the device (tailnet node) that made it. Another passkey or device cannot remove or take it over. Each passkey may hold 5.
- At most one approval push per 10 seconds per device. A burst becomes one push with a count.
- A subscription the push service answers with 404 or 410 is deleted. Other failures are logged with the push host and status, never the endpoint.
- Turning notifications off, or revoking the passkey, deletes the subscription.

`Session waiting` fires once when a pane changes to `blocked`, never for a pane that was already blocked when broker-web started or came back, and never for the approval TUI's own pane. Its payload holds only the pane id with `:` and `.` turned into `-` (for example `{"t":"waiting","id":"w1-p1"}`), never the machine, workspace, title or output. A grant warning is keyed by grant id and expiry, so extending a grant that already warned makes it warn again when the new expiry comes within 5 minutes.

## Grants, Activity and Settings
- **Grants** (`3`): active grants first, each row showing the pattern, its scope and credentials, uses and time left (red inside five minutes, `∞` for no expiry, `7h 59m` style above an hour). Ended grants sit under `# INACTIVE` and do not count in the badge. Tap a row for the detail sheet: Extend (choose how long from now, then Extend; when that is sooner than what is left the button says `Shorten to …` and a callout shows `now 7h 50m left → 15m from now (shorter)`), Edit and Revoke; Revoke confirms with the pattern and scope shown. **New** creates a grant with no request (`POST /api/grant/new`): pattern, duration chips (`15m 1h 8h today ∞ custom`), note and optional credentials, profile and AWS profile. A new grant is always for all sessions, because the broker only pins a session from a request, and the sheet shows the summary the server built before it creates anything. Create stays off until the summary of exactly what is on screen has loaded, so a fast tap only fetches it. A pattern the broker refuses (canary, file or text rules) outlines the pattern field and keeps Create off until the pattern changes; a refusal about credentials, profile or AWS is shown inside the credentials section instead, and any other error appears as a message.
- **Activity** (`4`): chips `All Allowed Denied Grants Timeouts Repeats Alerts` and one search over the command, decision, session and grant id. Each row has the decision glyph, the command on one line (tap to expand), a relative time (the exact time is on the element), the decision, the session as a chip and the exit and duration, red on a non-zero exit.
- **Settings** (`5`): the mode control (NORMAL, BYPASS, LOCKDOWN, the current one filled in its status color). BYPASS reveals duration chips (`15m 1h 8h today custom`, never infinity: the broker refuses an indefinite bypass) and `Start bypass…`, which confirms; LOCKDOWN is one tap; leaving lockdown or bypass confirms. Everything is disabled while the broker is offline. Notifications repeat the bell, with `Send test`. Device has `Lock now`. About shows the build revision, the broker connection and the herdr machines.
- **Desktop (1024px and up):** Approvals is a two-pane view, a dense list on the left and the selected request as a full card on the right with the key on each button. After a decision the right pane shows the tombstone and then waits; `j` or `k` picks the next request, so nothing slides under the pointer. The other tabs stay in a centered column.

## Sessions and terminals
The Sessions tab (`2`) lists every herdr agent pane, grouped by machine: operator's own server (`LOCAL`) first, then each machine in `BROKER_WEB_HERDR_MACHINES`. A row's headline is the herdr workspace label, which you set yourself; next comes the pane title (a leading spinner glyph is dropped), then the state in words (`needs you`, `working`, `idle`, `done`), the agent, and the machine and pane id small and dim. Rows are sorted needs you, working, idle, done, and the approval TUI's own pane goes last, dimmed. A pending approval that names the pane shows an orange count and `asks`. An unreachable machine is one `<machine> — unreachable` row. The tab's count is the number of sessions waiting for input (the approval TUI's own pane is not counted). Tap a row to open its terminal (no passkey prompt; unlocking already covers viewing); long-press it, or tap the info button, for the session detail: the grants that skip approval for it, each with time left and Revoke, and Revoke all pinned. Session-pinned grants are matched to a pane only while a pending request with a verified session names that pane. Each Revoke there asks for the same confirmation as on the Grants tab.

broker-web runs `herdr agent list` and `herdr workspace list` (and `herdr --machine <label> ...` for each configured machine) as operator, with fixed arguments, never through a shell, and with a trimmed environment: only `HOME`, `USER`, `LOGNAME`, `PATH`, `LANG`, `TMPDIR` and `HERDR_*`, `XDG_*`, `LC_*` variables, plus `TERM=xterm-256color` and `COLORTERM=truecolor` (for a remote machine the attach runs `env COLORTERM=truecolor herdr agent attach ...` over ssh, because ssh does not forward `COLORTERM`). It never gets an SSH key or agent of its own. An unreachable machine shows as an error line in the tab and does not hide the others.

herdr keeps its server socket under `~/.config/herdr`, and the shipped unit runs as operator with `HOME` set, so it normally finds it. If the tab lists nothing, look for `herdr listing failed` in `journalctl -u broker-web`, run `herdr status` as operator, and if herdr uses a non-default socket put `HERDR_SOCKET_PATH` in the env file (herdr panes export it).

### Reaching the agent's sessions
How operator's multiplexer reaches agent's server is yours to set up; broker-web only runs `herdr --machine <label>` (or `broker-rex --machine <label>`). Nothing here is configured for you.
- **Under rex:** add the machine to `machines` in `~/.config/broker-rex/config.json` (an ssh target that needs no prompt, and the path of `broker-rex` on that host), then list the label in `BROKER_WEB_HERDR_MACHINES`. Check it first: `env -i HOME=$HOME PATH=/usr/bin:/bin /usr/local/bin/broker-rex --machine agent agent list`. `docs/rex.md` has the details. The options below are for herdr.
- **A (recommended): a saved SSH machine.** As operator, `herdr machine add agent@<host> --label agent` once, then check it with `herdr machine status`. Over Tailscale SSH no SSH key is involved, and agent gets no path into operator's herdr. A machine that needs a password or a browser sign-in must be completed once in a terminal with `herdr machine reconnect agent`, because broker-web cannot answer prompts. Then set `BROKER_WEB_HERDR_MACHINES=agent`. **Before setting it, check that `herdr --machine agent agent list` works with no terminal and no prompt**, as operator and with the same binary broker-web uses (`env -i HOME=$HOME PATH=/usr/bin:/bin ~/.local/share/mise/shims/herdr --machine agent agent list`). If it prompts or hangs, broker-web will only ever show that machine as an error.
- **B: a group-readable socket on agent's side.** the agent's herdr socket is made reachable by operator's group. This needs a change on agent's account, and agent controls that socket's permissions, so it is weaker and the machine label would have to be a herdr machine pointing at it.
- **Never:** anything that gives agent a path into broker-web or into operator's herdr.

### Opening a terminal
Every pane opens **view-only**.
1. Tap the session. There is no passkey prompt: unlocking the app already covers viewing every pane. A terminal has no time limit; it stays open until you close it or the session ends.
2. To type, tap `Input`. The **first** time in an unlock, the browser asks for the passkey (Face ID, Touch ID or PIN, user verification required, the session's own passkey only). After that, `Input` on any pane needs no prompt until you lock, the session idles out or reaches 12 hours, or the passkey is revoked. The button fills red while it is on and the banner turns red: `TYPING into <machine> <pane>`. In view-only mode the banner says `viewing · view only`. Input is off again every time a terminal is opened. Tapping `Input` again returns to view-only. `A-` and `A+` change the text size (10 to 20) and the size is remembered on this device.
3. If that pane is already open in the web app (another tab or device), you are asked before the new connection replaces it. A pane has at most one web attach.

The server drops every keystroke byte in view-only mode. Only a resize reaches the pane, so a view-only terminal cannot type even if the browser is tampered with. A pending approval whose session names the pane is docked above the terminal as a compact card (about 190px) with Approve, Deny and Later in the same slots as the queue, a `1/2` pager when there are several, and a tap on the command opens the full card. It follows the same fingerprint and mis-tap rules as the queue; when the next request replaces a decided one, Approve ignores taps for one second. The placement is **"pane claimed by the requester"**: the broker only passes on the pane id the caller says it is in, even for a verified session, so the web app treats it as a label and not as proof. A card is therefore placed only above a pane on a machine in `BROKER_WEB_APPROVAL_MACHINES` (set it to the agent's machine, e.g. `agent`), matched on machine and pane id. It is never placed above one of operator's own panes, and never above a pane on another machine, so a requester cannot choose which of your terminals its approval appears over. The card carries a `claimed pane` chip that explains this on tap, and its session still shows verified, unverified or ID mismatch.

On a phone the terminal fills the screen. In input mode a key bar appears (Esc, Ctrl, ^C, Tab, arrows, | ~ / - $); Ctrl arms the next key you type and shows filled while armed. There is no key bar in view-only mode. When the session ends a centered `Session closed` message says why and offers `Open again` (no passkey); the close button stays. `Ctrl+]` still leaves the terminal in either mode.

The terminal closes, and the `herdr agent attach` process group with it, when the page closes or the connection drops, when you lock the app, when the unlock times out or its passkey is revoked, when another attach replaces it, and when broker-web stops. A connection that stops answering pings is dropped.

What the terminal will not do: xterm.js runs with no link, clipboard or other addon, only the fit addon and the WebGL renderer (a canvas renderer for the terminal's own output, with no link, clipboard, file or network capability). A link in program output does nothing when clicked, OSC 52 clipboard writes and OSC 8 hyperlinks are discarded, window-title and size reports are not answered, and the output is only ever written to xterm as bytes. xterm is also kept from answering terminal queries (device attributes, status and cursor-position reports, mode queries, colour queries, DECRQSS), because in input mode those replies would be typed into the pane by program output. As a second layer, anything xterm emits that is not within 150 ms of a real key, paste, touch or mouse event is dropped before it is sent. With the WebGL renderer, which every current browser uses when it has WebGL 2, all 24-bit, 256-colour and 16-colour output is drawn in full. If the renderer cannot start, or its GL context is lost, the terminal falls back to xterm's DOM renderer. That one applies 24-bit colour through style attributes, which the page's Content-Security-Policy blocks on purpose, so on such a device 24-bit colour is shown in the default foreground and background; the 16 ANSI colours and the 256-colour palette still work. The page's policy gains one thing for the DOM renderer: `style-src-elem` with a per-load nonce, so the style elements xterm creates are allowed and injected ones are not.

### Starting a session
On the Sessions tab, `+ New` (or `n` on a keyboard) opens a sheet: **Machine** (`local` and each machine in `BROKER_WEB_HERDR_MACHINES`), **Name** (the workspace label, 1 to 48 characters), **Directory** (chips of the directories existing panes on that machine are in, most used first and preselected, or `custom…`; an absolute path with no `..`, at most 256 characters), **Agent** (`BROKER_WEB_SESSION_AGENTS`) and an optional **First message** (at most 4000 characters). Create starts the workspace and the agent, then opens the new pane's terminal in input mode.

Starting a session is typing into a terminal, so it needs the same one Face ID per unlock as `Input`. If this unlock has not done it yet, Create asks for it first, inside the tap (the Face ID sheet appears over the form and the form is kept). Afterwards Create needs no prompt until the session ends. The server limits it to 10 per passkey per hour and logs and audits every attempt as `session.create` with the machine, pane, name, directory, agent, the length (never the text) of the first message and the result.

It runs `herdr [--machine <label>] workspace create --cwd <dir> --label <name> --no-focus`, then `agent start <agent-name> --kind <agent> --pane <pane> --timeout 60000`, then, with a first message, `agent prompt <pane> <message>`. Every argument is one argv element, with no shell anywhere: herdr's machine bridge forwards all three commands, so a remote machine needs no ssh for this (only attaching does). herdr requires an agent name of `[a-z][a-z0-9_-]{0,31}`, so the name is derived from your label and the pane id (`fix-login-w7-p1`). A name starting with `-` is refused.

If the directory does not exist (or is a file), herdr opens your home directory instead without an error; broker-web compares the pane's reported directory with the one you asked for and stops before the agent starts: "herdr opened <dir> instead — does the directory exist?", with the workspace left open. A symlinked directory fails this check too, because herdr reports the resolved path; pick the real path. (With `BROKER_WEB_MUX=rex` a symlinked directory passes: the adapter reports the path you asked for when it resolves to the shell's actual directory.) `local` is the name the API uses for this box, so a herdr machine cannot be labelled `local`.

If a step fails the sheet closes and says which one. If the workspace was created but the agent did not start, the workspace is left open for you to look at in herdr; nothing is ever closed for you. A common cause is claude blocking at its trust-this-folder prompt in a directory it has not seen (`agent_not_ready` or `agent_blocked`): the agent is running and waiting, so the new pane's terminal opens in input mode with the toast "The agent is waiting for you" and you answer the prompt there (if herdr does not list the blocked pane yet, the toast says where it is waiting and to open it from Sessions once it appears). If only the first message failed, the terminal opens too so you can type it.

### Sending an alert to a session
On Activity, Alerts, each card has **New session** and **Send to session** beside Dismiss. Both open a sheet with the alert as an editable message (`agent alert <id> (<local time>, caller: <verified pane | unknown>):`, a blank line, the text). Nothing is sent until you press Create or Send. The alert text comes from the agent and from data the agent does not control, so read it before you send it: it reaches the agent as typed input.

**New session** is the Starting a session sheet with the name `alert-<id>` and the message as the first message. **Send to session** lists the agent sessions broker-web can see, grouped by machine, with their state; a verified alert preselects its own pane. Sessions that are waiting on you or whose state is unknown are listed but cannot be picked: answer them in their terminal first. Send needs the same one Face ID per unlock as Input, runs `herdr [--machine <label>] agent prompt <pane> <message>` and is limited to 20 per passkey per hour (separate from New session). It logs and audits `session.prompt` with the machine, pane, alert id, message length (never the text) and result. Nothing about the alert changes: dismiss it yourself.

### Approving an ask
`POST /api/asks/approve {id, note?}` starts one agent session for a webhook ask the broker is holding (`broker-run --ask`, see `docs/web-app.md`). The only variable in what runs is the ask's 4-character id: the session is `herdr [--machine <ask machine>] workspace create --cwd <ask cwd> --label ask-<ID> --no-focus`, `agent start ... --kind <ask agent>`, then `agent prompt <pane> <fixed template with the id>`. The ask's title, body and link are never read on this path and never reach herdr or the prompt; the session reads the record itself with `broker-run --ask-show <ID>`.

- Plain Approve needs only the unlock, with no extra Face ID. A `note` (the operator's own text, folded to one line and appended to the first message) needs the input grant, and without it the answer is 409 `inputRequired`.
- The id must be in the list broker-web last showed (409 otherwise), and approves are limited to 30 an hour per credential.
- Lockdown is checked before the broker is asked and before each herdr step (workspace, agent, first message), so no step runs after lockdown begins. A start that stops short of a running agent (a wrong directory, an agent error that is not a waiting prompt, lockdown before the agent) settles the ask back to pending with an error that names the pane left open. If the broker refuses the pane settle (lockdown began while herdr ran), the ask goes back to pending with an error naming the session and pane, and the reply says `settled: false`.
- The broker's approve answer carries a lease token, and broker-web settles with it: the pane on success, an error when no agent is running (the ask returns to pending). If the agent is running or blocked on a prompt, or only the first message failed, the ask is settled with the pane, so a second approve cannot start a second session; the reply carries `needsYou` and a `warning`. If approve.sock is down when the settle is sent, broker-web holds it and sends it again after reconnecting. Whenever a session exists but the broker did not accept the pane (held, refused, or the lease lapsed), broker-web remembers the pane for that ask: the snapshot carries it as `started`, the card says a session was started and keeps Approve off, and `POST /api/asks/approve` answers 409 until the ask expires or is denied. That memory is in broker-web's process, so a broker-web restart forgets it.
- The herdr steps and the settle run even if the phone drops the request.
- The answer is `{ok, machine, pane, label, input, needsYou, settled, warning?}`. `input` says whether this unlock already holds the input grant; the client opens the pane view-only unless it does.
- Audited as `session.create` in `terminal-audit.jsonl` (label `ask-<ID>`, prompt length, never text) and as an `ask.approve` action line. `POST /api/asks/deny {id}` denies; it runs nothing.

### First real use
These could only be tested against a fake herdr, so do this once, on a pane you do not mind disturbing, before relying on it. Nothing here is automated.
1. **Takeover.** Open a pane that is also on screen in a herdr client. Note what `--takeover` does to that client (does it freeze, resize, lose input, or show the web client's size?). View-only mode still runs the attach with `--takeover`.
2. **Control returns.** Close the web terminal. Confirm the original client gets the pane back at its own size and accepts keys again.
3. **The agent survives.** With an agent running in the pane, close the terminal and also kill the attach by hand (find its PID with `pgrep -af "agent attach"` and `kill <that PID>` as operator; don't pattern-kill, it would hit your other attaches). The agent must keep running, since only the attach process group is ever signalled.
4. **Audit.** After steps 1 and 2, `tail terminal-audit.jsonl` must show `open` and `close` lines for that pane, and an `input-enable` line only if you enabled input.
5. **One Face ID per unlock.** Open a pane: no passkey prompt. Tap `Input`: one prompt. Close it, open a second pane and tap `Input`: no prompt. Keep a terminal open past 5 minutes: it must stay open. Lock and unlock: the next `Input` prompts once again.
6. **the agent.** `herdr --machine agent agent list` as operator, non-interactively, then open one of the agent's panes view-only and confirm a pending approval from that pane appears above it labelled "pane claimed by the requester".

### The audit file
`terminal-audit.jsonl` in the state directory (0600, append-only) gets one line per event: `open`, `input-enable` (when a terminal is opened in input mode) and `close` (with `durationMs` and a reason such as `client closed`, `unlock expired`, `locked`). Each line has the passkey credential id, the tailnet node, machine, pane and mode. It never holds keystrokes or terminal output. If the file cannot be written, the terminal refuses to open.

```bash
tail -f ~/.local/state/broker-web/terminal-audit.jsonl
```

### Updates and diagnostics
After a deploy the open app reloads itself: the server sends its build id (12 hex characters, a hash of the embedded static files) and the app compares it with its own on every API response (a 401 included), on every state event and when the page becomes visible. With no terminal, editor or sheet open it reloads at once; otherwise an `Update ready: Reload` banner appears and the app reloads when they close. It reloads at most once per build, so a mismatch that survives a reload shows the banner instead.

In `journalctl -u broker-web`, the `action` lines for `unlock`, `terminal.ticket`, `terminal.open` and `input.grant` carry `build=<id>` (`build=?` when the client sent none or a malformed one). `unlock` and `input.grant` also carry `via=tap` (the passkey prompt ran inside your tap) `via=continue` (it ran from the Confirm with Face ID sheet) or `via=retry` (it ran from the Try again sheet). `passkey client error` warnings carry `build`, `prefetched` and `via`, plus the fields under "Passkey troubleshooting".

### Passkey troubleshooting
The only enrolled passkey (`credentials.json`) lives in 1Password (AAGUID `bada5566-a7aa-401f-bd96-45619a55120d`, transports `internal` and `hybrid`). On iOS the system alert "Unable to use passkey" means 1Password's credential provider extension refused the assertion after Face ID, and the page sees `NotAllowedError`. Unlock worked 33 of 33 times while Input failed 6 of 16 (2026-10-17 to 2026-10-21). The Input request used to send `allowCredentials` without `transports`, unlike Unlock; it now sends the stored credential's descriptor, so the two requests are identical apart from the challenge. Whether that was the cause is not established: it cannot be reproduced without the phone.

When an Input step-up is refused after you interacted (500 ms or more after the tap), a "Passkey didn't work" sheet offers **Try again**. Its tap fetches fresh options with a new challenge and calls the passkey again inside that tap. A refusal in under 500 ms still gets the Confirm with Face ID sheet, once. Cancelling either sheet ends the attempt quietly. Unlock has no Try again sheet.

`passkey client error` lines in `journalctl -u broker-web` carry:
- `elapsedMs`: time from the `get` call to the refusal. A few hundred ms means no prompt was shown; seconds mean you got through Face ID before the refusal.
- `optionsAgeMs`: how old the options were when `get` ran (the app refreshes them every 90 s and discards them after 100 s). A failure that tracks a high value points at stale ceremonies; a flat value points elsewhere.
- `allowCount`: how many credentials `allowCredentials` listed (1 for Input).
- `allowTransports`: `true` when at least one of them carried `transports`. `false` on an Input failure means the server is not sending them.
- `via`: `tap`, `continue` or `retry`. A `retry` that succeeds after a `tap` failure supports the fresh-challenge theory; a `retry` that fails the same way does not.

Each is validated; an out-of-range or mistyped value logs as `?` and an absent one is not logged.

### Browsers
Terminals need `inert`: current Chrome, Edge and Firefox, and Safari 16.4 or newer (iOS 16.4 or newer). Chrome and Edge send no `Sec-Fetch-Site` on a WebSocket handshake, so the upgrade requires `Origin` to equal the app's own origin, refuses any `Sec-Fetch-Site` that is present and not `same-origin`, and relies on the single-use, session-bound ticket as the real gate.

## Previewing the UI
broker-web is tailnet-only, passkey-locked and refuses agent-driven browsers, so UI changes can't be looked at on the real app. The preview harness serves the real handlers and the real embedded frontend on `127.0.0.1` over the fakes the Go tests already use: the fake broker socket, a fake herdr, a fake tailnet identity and a soft passkey. Everything it shows is invented.

```bash
web/preview/serve.sh 8099                       # prints the URLs, Ctrl-C stops it
node web/preview/shots.mjs ~/.cache/broker-web-preview/shots-main   # every screen, phone and desktop
```

- `/` shows the lock screen; `/__preview/unlock` starts an unlocked session and redirects to the app (Lock now works and returns to the lock screen); `/__preview/empty` clears approvals, asks and queued items; `/__preview/input` allows typing into terminals for the current session (the passkey step-up is not driven); `/__preview/nochats` deletes every chat (it stops the running turn first). `BROKER_WEB_PREVIEW_CHAT=off` starts the server with chat switched off, the way a deployment without an SSH target shows it.
- Seeded: 3 pending approvals (plain, credentialed with a long command, a file write), 2 asks, 2 queued items, 7 grants (active, expiring in minutes, session-pinned, expired, ended), about 35 activity entries, 3 alerts and an AWS device-code card, 4 repeat groups, 9 sessions on two machines, push enabled. 7 chats on a fake agent runner (`web/preview_chat_test.go`): a long markdown answer with a table and code blocks, a message with three attachments, a turn that stays running with tool steps and partial text, a turn that ended in an error, and older short ones. Uploads go to a fake uploader: a name containing `slow` never finishes (uploading chip) and one containing `fail` fails (failed chip), anything else succeeds. Terminals attach to a fake herdr that prints coloured text. Mode changes, deny/approve of queued items, ask deny, alert dismiss and grant create/revoke are answered; other writes time out as if the broker were slow.
- `shots.mjs` writes `phone-*.png` (390x844 at 3x, touch and mobile user agent) and `desktop-*.png` (1440x900) for lock, approvals (with items, empty, the ... sheet), sessions (list, detail, new session), terminal (live, history), grants (list, detail), activity (log, Repeats, Alerts, and the Send to session and New session sheets opened from an alert, `alerts-send` and `alerts-new`), and settings (modes, bypass confirm, bypass on, lockdown). It also writes `dock-*` (the approval dock over Activity: `dock-activity` the collapsed bar, `dock-open` after a tap, `dock-bottom` scrolled to the end of the list, `dock-safe-area` on a phone with a 34px bottom inset set through `Emulation.setSafeAreaInsetsOverride`, `chat-dock`), `more-sheet` (phone nav), `chat-*` (`chat-list`, `chat-answer`, `chat-answer-table`, `chat-attachments`, `chat-running`, `chat-error`, `chat-empty`, `chat-composer-chips` with an uploading, a ready and a failed chip, `chat-list-empty`) and `terminal-input` (Input mode: the key bar with Paste and Attach on phone, the header on desktop) plus `terminal-paste-sheet` (phone only, the fallback when the clipboard cannot be read). Two more viewports cover the small cases: `phone360-*` (360x740: the dock shots, approvals, sessions, activity, activity-alerts, alerts-send, alerts-new, more-sheet, grants, settings and the chat shots including `chat-answer-table`) and `phone-nochat-*` (the nav with chat switched off). A step whose screen lacks the feature (no More button, no key bar) is named as skipped rather than failing. Every shot also checks that the page does not scroll sideways, and on touch viewports prints `NOTE` lines for tap targets under 44px. It exits non-zero when a screenshot is missing, the page threw, logged an error or made a failed request. Needs Chrome (`/usr/bin/google-chrome`, or `CHROME_BIN`) and Node 24; it drives Chrome over `--remote-debugging-pipe`, with one reused profile in `~/.cache/broker-web-preview/chrome` and nothing in `/tmp`.
- Not the real thing: WebGL is switched off in the browser so xterm draws with its DOM renderer (headless Chrome paints a blank WebGL canvas); the service worker and push subscriptions are not exercised; the passkey unlock and Face ID step-up are not driven; the clock follows the wall clock but approvals expire 9 to 27 minutes after the server starts.

It can't ship by accident. The harness is `web/preview_test.go`, a `_test.go` file behind `//go:build preview`, so `go build` and plain `go test` never compile it. `web/shipping_guard_test.go` fails if a preview file loses its tag or stops being a test file, if the tag changes the file list of the shipped package, or if the shipped handler answers a `/__preview/` path. Vet the harness with `(cd web && go vet -tags preview ./...)`.
