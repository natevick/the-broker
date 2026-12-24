# Native iOS/iPadOS app

Decided by the operator on 2026-11-29: a native app with broker-web as its API, companion to the Rex iOS app. Rex owns terminals; this app owns decisions, notifications, grants, alerts and agent chat. This replaces the "No native apps" non-goal in `web-app.md`. The PWA stays served; desktop uses it.

## Trust
- The gate is unchanged: WhoIs on every request, tailnet only, the broker host refused.
- A device enrolls with a `broker-web enroll` code and three P-256 Secure Enclave keys, bound to the tailnet node that enrolled it, and to at most one more that the operator approves (see Two nodes):

| Key | Enclave access | May |
|---|---|---|
| `read` | after first unlock | read pending requests and session tails, deny, set the push token, confirm a push |
| `quick` | device unlocked | also approve a request that the notification shows in full |
| `full` | Face ID / passcode | also approve anything, unlock a session, start a session from an alert and show it in Rex |

- **Quick approve** (the operator, 2026-11-29: Approve in the notification) is refused by the server for root, writes, AWS logins, anything but printable ASCII in the argv, profile, cwd, credentials or AWS identity, anything but printable ASCII on each line of the note (details may span lines; the card keeps its line breaks), and more than 8192 characters of those together (the card scrolls; the limit stays because a very tall label can render blank). Raised from 600 on 2026-12-05 (the operator: approve rich notifications from the notification). `reason` is the requester's own words, is cut at 300 characters and is not counted. There is no separate Face ID check: whoever holds an unlocked phone can approve what remains.
- The server cannot see enclave access rules. It trusts that the enrolled app created each key with the access in the table, which is why enrollment needs the code.
- Decisions carry the fingerprint of what was shown, exactly as in the PWA.
- `broker-web devices list` / `broker-web devices revoke <id-prefix>`. Revoking ends the device's sessions. A lost phone may also hold a passkey: `broker-web credentials revoke` is separate.

## Signed requests (`/api/device/*`)
Headers: `X-Broker-Device`, `X-Broker-Time` (unix ms, at most 2 minutes old, at most 5 seconds ahead, and not before broker-web started; outside that, a 401 with `code` `clock`), `X-Broker-Nonce` (16 to 64 of `A-Za-z0-9_-`, single use), `X-Broker-Signature` (base64url DER ECDSA over SHA-256). A request with `Origin` or `Sec-Fetch-Site` is refused. Signed text, joined with `\n`:
`broker-device v1`, origin, device id, method, path with query, time, nonce, hex SHA-256 of the body.

Enrollment signs `broker-device enroll v1`, origin, code (upper case, no dashes), then the read, quick and full public keys, once with each key. Keys are base64url uncompressed points.

| Route | Key | Body / result |
|---|---|---|
| `POST enroll` | none (code) | `{code,label,keys,proofs}` → `{id}` |
| `POST push` | any | `{token,env}`; env `sandbox` or `production`; an empty token turns push off |
| `GET pending` | any | `{connected,pending,serverNow}` |
| `GET request?id=` | any | one request, with `command`, `quick`, `quickOff`; 404 once it is over, 503 while the broker is down or has just reconnected |
| `GET session?id=` | any | plain last 40 lines of the pane the request claims; 404 and 503 as for `request` |
| `POST receipt` | any | `{t,id}`; `t` is `alert` or `devicecode`, from the push; 404 if that push is no longer out |
| `POST decide` | by decision (409 has `code`: `stale`, still pending so fetch it again, or `gone`, no longer listed; no `code` just after a reconnect, when nobody knows; 503 while the broker is down) | `{id,fingerprint,decision}`; approve or deny |
| `POST unlock` | full | → `{session}` |
| `POST session/new` | full | `{alert,machine,label,cwd,kind,prompt}` → `{ok,machine,pane,label,session,window}` |
| `POST session/show` | full | `{session}` → see Open in Rex |
| `POST node` | quick or full, from any of the operator's nodes | empty or `{}` → see Two nodes |

The session pane is the requester's claim, so its output is context, not evidence. It is read only from machines in `BROKER_WEB_APPROVAL_MACHINES`.

## Two nodes
Decided by the operator on 2026-12-02: Assent can run its own Tailscale node (built in, shared with its notification extension) or use the Tailscale app's, so a device may be bound to two nodes. The gate is unchanged: WhoIs on every request, the operator's untagged nodes only, the broker host refused.

- A signed request from a node the device is not bound to gets 401 with `code` `unknown_node`, only once the signature is good and the time is fresh; otherwise the usual 401 with no `code` (a stale time from such a node is not `clock`). The request is not acted on, and its nonce is spent.
- `POST /api/device/node` from that node, signed with the quick or full key (read: 403), asks to add it: 202 `{ok,status:"pending",expires}`. Asking again from the same node returns the same `expires`; asking from a third node takes the place of the earlier ask. Asks last 10 minutes and are forgotten by a restart. From a node already bound: 200 `{ok,status:"bound"}`, which is also how the app learns it was approved.
- The operator approves on the broker host: `broker-web devices nodes` lists the asks with the command to run (not one for a node already bound), `broker-web devices approve <device> <node>`. The broker-web log also has a warning with that command. A device with two nodes needs `--replace <node>`; the replaced node's sessions end and it is refused with `unknown_node` from then on. Only a node that asked can be approved.
- Each node's sessions stay its own: a session is used only from the node that unlocked it, and unlocking on one node ends the device's session on the other. A receipt from either node holds web push on both. `devices list` shows `nodes`.
- `devices.json` keeps `nodeId` as the first node, so an older broker-web still accepts that one. broker-web refuses to start on a record with more than two nodes, a node listed twice, or `nodeId` not first.

## Sessions
`Authorization: Bearer <session>` works on the routes in `nativeRoutes` (`devicesession.go`), with no browser headers. Terminals, typing, session creation, session prompts and web push are not on it. Approving an ask still starts its fixed agent session, and a session can be started from an alert with the full key (below). Idle and maximum times match a passkey session. Cookie and bearer sessions are not interchangeable, and a bearer request that also carries a cookie, `Origin` or `Sec-Fetch-Site` is not treated as native.

## New session from an alert
Left out at first, added at the operator's request for alerts (2026-11-30, relayed by the Mac session). It starts an agent as the operator with any first message and directory, so it takes the full key: Face ID each time, over the exact body. A bearer session, `quick` and `read` are refused.

- `alert` must still be listed by the broker (409 otherwise). Other fields and limits are those of `POST /api/sessions/new`; `machine` is `local` or one of `machines`, `kind` one of `agents`, both from `GET /api/sessions`. The hourly limit is per device.
- The server does not compare `prompt` with the alert, because it is editable. Show the full text before Face ID: alert text is the agent's words, not the operator's.
- Success is `{ok:true,...}`. `session` and `window` are the multiplexer's own ids (Rex `session_id` and `window_id`), or empty. `pane` matches `GET /api/sessions`.
- A 502 carries `error`, `step`, `code` and any ids: something may have been left open. The call can take 3 minutes. On a timeout do not send again; look in `GET /api/sessions` first, because a new signature starts a second session.

## Push
APNs carries an event type and a request id, never command text. The notification service extension fetches `request` and `session` over the tailnet with the read key; without Tailscale the generic text shows. One push per request, replaced by collapse id, and a background `clear` once it is decided elsewhere (best effort: iOS may delay it). A signed `GET request` from a device is its receipt. Web push for an approval waits 10 seconds on a node with a native push token, and is skipped only if that receipt arrived; otherwise it is sent. A request gone for 5 seconds is cleared, and pushed again if it returns. A push Apple did not take (no answer, 429, 5xx) is tried up to 6 more times, 10 seconds apart, until it is receipted or over. When broker-web reconnects to the broker, a live request is pushed again, at most every 30 seconds, under the same collapse id, because its fingerprint changed. Other web pushes are unchanged, except alerts and device codes (below).

**Alerts and device codes** carry a type, an opaque id and sometimes a count, never text, code or link. The app reads them from `/api/alerts` and `/api/state` once unlocked; the read key cannot.

| `t` | Payload | Category | Clear |
|---|---|---|---|
| `approval` | `id` | `BROKER_PENDING` | `clear` |
| `alert` | `id`, `n` when it stands for several | `BROKER_ALERT` | `alert-clear` |
| `devicecode` | `id` | `BROKER_DEVICECODE` | `devicecode-clear` |

- `id` is a string. Alert ids are 10 hex characters and can be all digits, so tell events apart by `t`, never by the shape of `id`.
- One push per new unread alert. Alerts that show up together (after an outage) share one push: newest id, `n` the count. Its clear comes when the last of them is read or dismissed.
- The watermark is `alerts-pushed-native`, with the web push rules: no replay on restart, no backlog on the first start. Clears are forgotten on a restart, so the app should drop delivered alerts that are no longer listed.
- The extension sends a signed `POST receipt` with the push's `t` and `id`. Web push to that node waits 10 seconds and is skipped only if it arrived. A broker outage extends the wait, and a restart during it offers the alert again (other phones may get it twice). The receipt reads nothing.
- A device code that is live when broker-web restarts is pushed again under the same collapse id, as web push does.

Set all four in `~/.config/broker-web/env`, or none: `BROKER_WEB_APNS_KEY` (absolute path of the `.p8`, mode 600), `BROKER_WEB_APNS_KEY_ID`, `BROKER_WEB_APNS_TEAM_ID`, `BROKER_WEB_APNS_TOPIC` (bundle id). iOS shows fetched command text on the lock screen unless Show Previews is When Unlocked.

## Open in Rex
`rex://` did nothing in Safari on the operator's iPhone (2026-11-30), so the server asks Rex instead, with `client.perform` `session.select` through `broker-rex ios select`.

`POST /api/device/session/show` `{session}`, full key. `session` must be one this device started in the last 15 minutes (404 otherwise; a broker-web restart forgets them). The app calls it, then its user switches to Rex.

| Status | `result` | Meaning |
|---|---|---|
| 200 | `done` | Rex on this device accepted it |
| 504 | `no-client` | Rex on this device is not on that session's server; `error` names the server, and `code` `other_ios_client` means another device's Rex is |
| 504 | `unknown` | Rex was asked, or may have been, and did not answer, so it may still open the session later |
| 409 | `ambiguous` | this device has more than one Rex connected; none was asked |
| 502 | `refused` | Rex declined (Remote Control off?) or the device was revoked; `code` says |
| 503 | `unsupported` | the installed `broker-rex` is too old, missing here (`code` `adapter_missing`) or could not be started for the whole wait (`adapter_not_run`); missing on agent cannot be told from a lost ssh connection and is `unknown` |
| 503 | `stopped` | broker-web is restarting |
| 429 | | `code` `waiting`: this device is already waiting; `limited`: it asked 10 times in a minute |

A 503 without `result` means Rex is not in use, or its adapter is disabled.

- Only a connected client with kind `app`, platform `ios` and the Tailscale device name of the phone that is asking, on the rex server the session lives on. An iPad is never steered by a phone. `local` is operator's server; a session on `agent` needs this phone's Rex connected to agent's server. If Rex joins the tailnet under its own name, or over ssh, it is not matched and the result is `no-client`.
- The wait is 60 s and outlives the app's connection, because iOS suspends the app when Rex comes forward. Expect to miss the reply; treat a dropped reply as unknown, not failure.
- A missing client, a timeout, a client that drops while it is asked or a lost ssh connection is tried again every 2 s; selecting a session twice is harmless. After three unanswered asks it stops (a client that dropped is asked for the whole wait), and after any of them every result but `done` is `unknown`, since Rex may still act. Other refusals are final.

## Terminals
Left to Rex. If a terminal is ever added here, use libghostty, not SwiftTerm (the operator, 2026-11-29). The bearer terminal path (ticket, WebSocket, typing step-up) was built and tested in the first commit of #107, then removed, so it can be restored from there.
