# Handoff brief: native iOS/iPadOS app

For a Claude Code session running as the operator on the Mac (Xcode). Read `native-app.md` first: it is the API contract. If this brief and the server code disagree, the code wins; say so and fix the brief.

## Goal
A native companion to the Rex iOS app. Rex owns terminals; this app owns broker decisions. The point is **rich notifications: read the command and its session, then Approve or Deny**, without opening anything.

Universal (iPhone + iPad), SwiftUI, no third-party dependencies in v1. New private repo on the operator's personal GitHub, personal Apple Developer team. Bundle id: `codes.vick.broker`. The operator picks the display name.

## Ground rules
- **the agent does not write, build, sign or ship this app.** It holds the keys that approve the agent's requests. Nobody but the operator uploads a build.
- Never commit: team id, `.p8`, provisioning profiles, the broker's hostname. The hostname is typed at enrollment. Use an untracked `Local.xcconfig`.
- Do not change the server from the Mac session. File what you need as an issue on the-broker.
- Bundled text from requests is untrusted. Plain `Text`, monospaced, no markdown, no links.
- Bramley's scripts may be read for signing know-how. Its MusicKit key is not reused.

## The operator's setup (cannot be delegated)
1. App IDs: `codes.vick.broker`, `codes.vick.broker.service`, `codes.vick.broker.content`. Push and Time Sensitive Notifications on the app; Keychain Sharing on app + service.
2. APNs key saved on the broker host as `~/.config/broker-web/apns.p8`, mode 600, and the four `BROKER_WEB_APNS_*` variables (`BROKER_WEB_APNS_TOPIC` = `codes.vick.broker`). Xcode installs use env `sandbox`; TestFlight uses `production`.
3. Merge and deploy #107, then `broker-web enroll` at the box, once per device.
4. Settings > Notifications > Show Previews: When Unlocked.

## Targets
| Target | Does | Keys it can reach |
|---|---|---|
| App | enroll, unlock, all screens, runs notification actions | read, quick, full |
| Notification service extension | fetches `request` and `session`, fills in the notification | read only |
| Notification content extension | scrollable command + session view, no network | none |

## Keys
CryptoKit `SecureEnclave.P256.Signing.PrivateKey`, `dataRepresentation` in the keychain, never synced.

| Key | Accessibility | Flags | Keychain group |
|---|---|---|---|
| read | `kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly` | `.privateKeyUsage` | shared app + service |
| quick | `kSecAttrAccessibleWhenUnlockedThisDeviceOnly` | `.privateKeyUsage` | app only |
| full | `kSecAttrAccessibleWhenUnlockedThisDeviceOnly` | `.privateKeyUsage`, `.biometryCurrentSet` | app only |

Put the app-only keys in a group the service extension is not entitled to. Changing enrolled Face ID invalidates `full`: show "enroll again", do not fall back to a weaker key. No Enclave (simulator): software keys behind `#if targetEnvironment(simulator)`, pointed only at a preview server.

## Signing
Public key: base64url, no padding, of `publicKey.x963Representation` (65 bytes). Signature: base64url of `derRepresentation` over SHA-256 of the message (`signature(for: Data)` hashes for you; do not hash twice).

Request message, joined with `\n`, no trailing newline:
```
broker-device v1
https://broker.example.ts.net
<device id>
POST
/api/device/decide
1764417600000
<nonce>
2ad8a9a0846fd131dee442c082c67c961bcc2fc3b55b2d0cedc6e835e7991008
```
That hash is SHA-256 of exactly `{"id":41,"fingerprint":"abc","decision":"deny"}`; an empty body hashes to `e3b0c442…b855`. Sign the bytes you send: encode once, keep the `Data`. The path includes the query. Make both vectors unit tests.

The origin is `https://` + host, no trailing slash. Enrollment message: see `native-app.md`.

HTTP: ephemeral `URLSessionConfiguration`, cookies off, no cache, no `Origin` header, `Content-Type: application/json`. Unknown JSON fields in a request are refused; tolerate unknown fields in responses. A retry needs a new nonce and signature: URLSession's own retry of a dropped GET reuses the nonce and gets a 401, so sign and send again once. A clock more than 2 minutes behind or 5 seconds ahead is refused with 401 and `code` `clock` (also right after broker-web restarts, when a read, a receipt or a decision may be signed once more; never `session/new`, which may already have run): say so on screen, and never call it revoked.

Two nodes: a 401 with `code` `unknown_node` means this device's keys are fine but the request came from a Tailscale node the server has not approved for it, such as after switching built-in Tailscale on or off. POST `/api/device/node` from that node with the quick key (202 `pending`), tell the operator to run `broker-web devices nodes` on the broker host and approve it, and POST again until it answers 200 `bound`, at most every few seconds and for 10 minutes. Never re-enroll for it, and never call it revoked.

## Notifications
The server pushes category `BROKER_PENDING`, `mutable-content`, with `t: "approval"` and `id`.

1. **Service extension**: GET `request?id=`, then `session?id=` (keep 20 s total, and deliver the command even when the session read fails). Put title, command, reason and cwd in the content. Put `id`, `fingerprint` and the fields the view needs in `userInfo`. Thread by session. Set the category to `BROKER_QUICK` only if the response has `quick: true`.
2. **Categories**: `BROKER_PENDING` = Deny, Open. `BROKER_QUICK` = Approve, Deny, Open. Approve is `.authenticationRequired`; Deny is `.destructive`; Open is `.foreground`.
3. **Content extension** handles both categories: full command, creds and AWS identity first, then `details`, cwd, reason, session name with a `claimed` label, then the session tail, which is also claimed.
4. **Action handler** (app, background): POST `decide` with the **fingerprint from `userInfo`**. Never refetch before approving: the fingerprint is what ties the tap to what was on screen. Approve signs with quick, Deny with read. Hold a background task and call the completion handler only after the response.
5. **Result**: 200, remove the notification. A 503 from `request` is not an answer: keep the notification and its buttons. 409 with `code` `stale`: "Changed. Open the app."; with `gone`: "No longer waiting"; without a `code`, or 503: "Not sent. Open the app." 403 or no network, replace it with "Not sent. Open the app." Never imply success without a 200.
6. A background push `t: "clear"` removes the delivered approval with that id.
7. The `request` fetch is also the delivery receipt: without it the same phone gets a web push 10 seconds later. When notification permission is off, POST `push` with an empty token.
8. **Alerts and device codes**: `t` is `alert` or `devicecode`. Keep the generic text, POST `receipt` with the read key, and offer only Open (`BROKER_ALERT`, `BROKER_DEVICECODE`). `alert-clear` and `devicecode-clear` remove them. Never parse these ids as request ids.
9. Extension failed or Tailscale is down: the generic text stays, and Approve is not offered.

## Screens, in order
1. **Enroll, unlock, approvals.** Host + code + label. Face ID (`unlock`) gives a bearer session kept in memory only; 1 hour idle, 12 hours maximum. List and detail from `/api/state` + `/api/events`. Approve in the app uses `decide` with the full key, so Face ID is per approval there. Deny uses read.
2. **Queue, asks, alerts, grants, mode.** Match the PWA (`web/static/`). Never prefill `*` in a grant, never suggest a wildcard, default 15m, show the canary warning and the plain-English summary. Bypass asks to confirm. An alert can start a session: `POST session/new` with the full key, text as the PWA's `alertMessage` builds it, shown in full and editable first. Timeout 200 s; never resend on a timeout.
3. **agent chat, activity.**

Open in Rex: after `session/new`, POST `session/show` in a background task, then tell the operator to switch to Rex. Show the session name whatever the result.

## Done means
Run on a real iPhone, with evidence for each:
- [ ] Enroll; the same code a second time is refused
- [ ] Locked phone: the notification shows the command only as Show Previews allows; Approve asks to unlock first
- [ ] Approve and Deny from the notification reach the broker (audit shows `device.approve`, key `quick`, and `device.deny`, key `read`)
- [ ] Root, write, multi-line and over-600-character requests offer no Approve in the notification
- [ ] A request decided in the TUI before the tap: 409, and the notification says so
- [ ] Tailscale off: generic text, no Approve
- [ ] App force-quit: Deny and Approve still work, or the failure is shown
- [ ] First notification after a reboot, before the first unlock
- [ ] Long command and session tail scroll; Dynamic Type at the largest size hides nothing
- [ ] **Apple Watch, if one is paired: a mirrored notification must not offer Approve without the full command.** If it does, stop and tell the operator
- [ ] iPad: enrolled on its own, side by side with Rex
- [ ] `broker-web devices revoke` ends the session and stops pushes

## Unknown, check early
- Whether the service extension reaches the tailnet reliably (VPN on demand, memory limit). **Spike this first**: if it does not, the design needs an encrypted payload instead, and that is a server change.
- Whether a background Approve has time to finish on a cold start.
- Live rex: the session tail has only been tested against a fake herdr.
