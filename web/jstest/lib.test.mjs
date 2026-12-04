import assert from "node:assert/strict";
import test from "node:test";
import {
  activeGrantCount,
  b64urlToBytes,
  CEREMONY_GONE,
  MOVED_MS,
  NAV_MORE,
  navBadge,
  navItems,
  navKey,
  navLabel,
  stepTab,
  visibleTabs,
  TABS,
  TAB_LABELS,
  BATCH_MAX,
  NAME_MAX,
  OFFLINE_ERROR,
  alwaysRefusal,
  alwaysSheet,
  alwaysToast,
  capName,
  centerOffset,
  commandParts,
  LONG_ARG,
  scrollEdges,
  enterAction,
  sessionLine,
  BYPASS_CHIPS,
  DURATION_CHIPS,
  bypassDurationError,
  createReady,
  durationMs,
  extendPlan,
  refusalKind,
  submitStep,
  batchItems,
  batchOutcome,
  batchSelection,
  bellTap,
  bellView,
  liveState,
  relTime,
  sessionChips,
  TOMBSTONE_MS,
  bytesToB64url,
  clientErrorBody,
  FAST_REFUSAL_MS,
  gestureProbe,
  isFastRefusal,
  releaseFocus,
  clockText,
  countdownFraction,
  filterActivity,
  fullyInView,
  grantClock,
  grantExpiry,
  grantLive,
  durationChip,
  flatSessions,
  paneGrants,
  sessionGroups,
  sessionHeadline,
  shortClock,
  splitCreds,
  splitGrants,
  stateWord,
  isFieldTarget,
  keyAction,
  layoutKey,
  modeStripLabel,
  movedBlock,
  openTombstones,
  settleTombstones,
  passkeyMessage,
  GestureCancelled,
  continuePrompt,
  allowCredentialsShape,
  RETRY_COPY,
  gestureCredential,
  keepAlive,
  prefetcher,
  viewportVars,
  warmsInput,
  pruneExpired,
  pushPhase,
  queueChange,
  reselect,
  selectionFromSearch,
  SETTLE_MS,
  streamStale,
  terminalKeyAction,
  tombstoneText,
  tombstoneVerb,
  trackMoves,
  withTombstones,
  tapBlock,
  validSelection,
  withTimeout,
} from "../static/lib.js";

test("countdown drains from full at the start to empty at expiry", () => {
  const window = 180_000;
  const start = 1_000_000;
  assert.equal(countdownFraction(start, start + window, window), 1);
  assert.equal(countdownFraction(start + window / 2, start + window, window), 0.5);
  assert.equal(countdownFraction(start + window, start + window, window), 0);
  assert.equal(countdownFraction(start + window + 5, start + window, window), 0);
  assert.equal(countdownFraction(start - 1000, start + window, window), 1);
  assert.equal(countdownFraction(start, start + window, 0), 0);
  assert.equal(countdownFraction(start, 0, window), 0);
});

test("clock text is m:ss and never negative", () => {
  assert.equal(clockText(90_000), "1:30");
  assert.equal(clockText(5_000), "0:05");
  assert.equal(clockText(-4_000), "0:00");
});

test("mode strip label matches the TUI", () => {
  assert.deepEqual(modeStripLabel("lockdown", null, 0), { text: "LOCKDOWN", tone: "fail" });
  assert.deepEqual(modeStripLabel("normal", null, 0), { text: "NORMAL", tone: "ink" });
  assert.deepEqual(modeStripLabel("bypass", null, 0), { text: "BYPASS", tone: "flake" });
  assert.deepEqual(modeStripLabel("bypass", 100_000, 10_000), { text: "BYPASS 1:30", tone: "flake" });
  assert.deepEqual(modeStripLabel("bypass", 5_000, 10_000), { text: "NORMAL", tone: "ink" });
  assert.deepEqual(modeStripLabel("", null, 0), { text: "…", tone: "dim" });
  assert.deepEqual(modeStripLabel("odd", null, 0), { text: "ODD", tone: "dim" });
});

test("grant time reads infinity, m:ss under an hour and hours and minutes above, and goes red inside five minutes", () => {
  assert.deepEqual(grantClock(null, 0), { text: "∞", tone: "flake" });
  assert.deepEqual(grantClock(61_000, 0), { text: "1:01", tone: "fail" });
  assert.deepEqual(grantClock(10 * 60_000, 0), { text: "10:00", tone: "flake" });
  assert.equal(grantClock(8 * 3_600_000 - 5_000, 0).text, "7h 59m");
  assert.equal(grantClock(3 * 86_400_000 + 5 * 3_600_000, 0).text, "3d 5h");
  assert.deepEqual(grantClock(100, 100), { text: "ended", tone: "dim" });
  assert.equal(grantExpiry(61_000, 0), "1:01");
});

test("ended and expired grants are inactive and are not counted", () => {
  const grants = [{ expiresAt: null }, { expiresAt: 5 }, { expiresAt: 500 }, { expiresAt: null, ended: true }];
  assert.equal(activeGrantCount(grants, 100), 2);
  const { active, inactive } = splitGrants(grants, 100);
  assert.equal(active.length, 2);
  assert.deepEqual(inactive.map((g) => g.expiresAt), [5, null]);
  assert.equal(grantLive({ expiresAt: 100 }, 100), false);
});

test("the duration chips map to the strings the server accepts and anything else is custom", () => {
  assert.deepEqual(DURATION_CHIPS.map((c) => [c.label, c.wire]), [["15m", "15m"], ["1h", "1h"], ["8h", "8h"], ["today", "until-midnight"], ["∞", "indefinite"]]);
  assert.equal(durationChip("until-midnight"), "today");
  assert.equal(durationChip(" 1h "), "1h");
  assert.equal(durationChip("90m"), "custom");
  assert.equal(durationChip(""), "custom");
});

test("activity filter chips and search narrow the rows", () => {
  const rows = [
    { kind: "allow", command: "git status", decision: "Allowed by policy rule", session: "", sessionId: "", grantId: "" },
    { kind: "deny", command: "rm -rf x", decision: "Denied by policy rule", session: "", sessionId: "", grantId: "" },
    { kind: "allow", command: "npm test", decision: "Grant #g7", session: "agent-main", sessionId: "agent-main", grantId: "g7" },
    { kind: "grant-create", command: "grant create: ls", decision: "Grant #g1", session: "", sessionId: "", grantId: "g1" },
    { kind: "timeout", command: "aws sts", decision: "Refused: timeout", session: "", sessionId: "", grantId: "" },
    { kind: "lockdown", command: "ls", decision: "Refused: lockdown", session: "", sessionId: "", grantId: "" },
    { raw: "plain text audit line" },
  ];
  const f = (kind, q = "") => filterActivity(rows, { kind, q }).length;
  assert.equal(f("all"), 7);
  assert.equal(f("allowed"), 2);
  assert.equal(f("denied"), 2);
  assert.equal(f("grants"), 1);
  assert.equal(f("timeouts"), 1);
  assert.equal(f("all", "AGENT"), 1);
  assert.equal(f("all", "g7"), 1);
  assert.equal(f("allowed", "git"), 1);
  assert.equal(f("all", "plain text"), 1);
  assert.equal(f("denied", "plain text"), 0);
  assert.equal(f(undefined), 7);
});

test("base64url round-trips arbitrary bytes without padding", () => {
  for (const len of [0, 1, 2, 3, 31, 32, 255]) {
    const bytes = Uint8Array.from({ length: len }, (_, i) => (i * 37 + 11) % 256);
    const text = bytesToB64url(bytes.buffer);
    assert.doesNotMatch(text, /[+/=]/);
    assert.deepEqual(new Uint8Array(b64urlToBytes(text)), bytes);
  }
});

test("taps are blocked while the stream is down or the broker is offline", () => {
  const live = { stream: true, connected: true, nowMs: 1_000, quietUntil: 0 };
  assert.equal(tapBlock(live), "");
  assert.equal(tapBlock({ ...live, stream: false }), "offline");
  assert.equal(tapBlock({ ...live, connected: false }), "offline");
  assert.equal(tapBlock({ ...live, stream: false, connected: false }), "offline");
});

test("taps are ignored for 400 ms after the queue layout changes", () => {
  assert.equal(SETTLE_MS, 400);
  const base = { stream: true, connected: true };
  assert.equal(tapBlock({ ...base, nowMs: 1_399, quietUntil: 1_400 }), "settling");
  assert.equal(tapBlock({ ...base, nowMs: 1_400, quietUntil: 1_400 }), "");
  assert.equal(tapBlock({ stream: false, connected: true, nowMs: 1_000, quietUntil: 1_400 }), "offline");
});

test("layout key changes when a request is added, removed, reordered or replaced", () => {
  const a = { id: 41, fingerprint: "aa" };
  const b = { id: 42, fingerprint: "bb" };
  const key = layoutKey([a, b]);
  assert.notEqual(layoutKey([a]), key);
  assert.notEqual(layoutKey([b, a]), key);
  assert.notEqual(layoutKey([a, { id: 42, fingerprint: "cc" }]), key);
  assert.equal(layoutKey([a, b]), key);
  assert.equal(layoutKey([]), "");
});

const card = (id, expiresAt = 0) => ({ id, fingerprint: `fp${id}`, expiresAt });

test("expired cards are pruned and live ones kept", () => {
  const pending = [card(1, 500), card(2, 2_000), card(3)];
  assert.deepEqual(pruneExpired(pending, 1_000).map((p) => p.id), [2, 3]);
  assert.deepEqual(pruneExpired(pending, 100).map((p) => p.id), [1, 2, 3]);
});

test("the selection follows its request instead of its index", () => {
  const before = [card(1), card(2), card(3)];
  assert.equal(reselect(before, [card(2), card(3)], 1), 0);
  assert.equal(reselect(before, [card(1), card(3)], 2), 1);
  assert.equal(reselect(before, before, 1), 1);
});

test("the selection is cleared when its request disappears, never moved to another card", () => {
  const before = [card(1), card(2), card(3)];
  assert.equal(reselect(before, [card(1), card(3)], 1), -1);
  assert.equal(reselect(before, [], 0), -1);
  assert.equal(reselect([], [], 0), -1);
});

test("a cleared selection stays cleared on the next push of the same queue", () => {
  const before = [card(1), card(2)];
  const afterExpiry = [card(2)];
  const cleared = reselect(before, afterExpiry, 0);
  assert.equal(cleared, -1);
  // The next state push carries the same queue: nothing may pick card 2 for `y`.
  assert.equal(reselect(afterExpiry, afterExpiry, cleared), -1);
  const first = queueChange({ pending: before, selected: 0, layoutKey: "x", quietUntil: 0 }, afterExpiry, 1_000);
  const second = queueChange({ pending: afterExpiry, selected: first.selected, layoutKey: first.layoutKey, quietUntil: first.quietUntil }, afterExpiry, 2_000);
  assert.equal(first.selected, -1);
  assert.equal(second.selected, -1);
});

test("a first selection lands on the first card", () => {
  assert.equal(reselect([], [card(7), card(8)], 0), 0);
  assert.equal(reselect([], [card(7)], -1), 0);
});

test("an expiry opens the settle window and clears the selection", () => {
  const pending = [card(1, 500), card(2, 9_000)];
  const prev = { pending, selected: 0, layoutKey: "1:fp1,2:fp2", quietUntil: 0 };
  const live = pruneExpired(pending, 1_000);
  const next = queueChange(prev, live, 1_000);
  assert.equal(next.changed, true);
  assert.equal(next.quietUntil, 1_000 + SETTLE_MS);
  assert.equal(next.layoutKey, "2:fp2");
  assert.equal(next.selected, -1);
  assert.equal(tapBlock({ stream: true, connected: true, nowMs: 1_100, quietUntil: next.quietUntil }), "settling");
});

test("an unchanged queue keeps its settle window and selection", () => {
  const pending = [card(1), card(2)];
  const prev = { pending, selected: 1, layoutKey: layoutKey(pending), quietUntil: 777 };
  const next = queueChange(prev, [card(1), card(2)], 5_000);
  assert.deepEqual(next, { selected: 1, layoutKey: layoutKey(pending), quietUntil: 777, changed: false });
});

test("a replaced request under the same id still counts as a layout change", () => {
  const prev = { pending: [card(1)], selected: 0, layoutKey: layoutKey([card(1)]), quietUntil: 0 };
  const next = queueChange(prev, [{ id: 1, fingerprint: "other", expiresAt: 0 }], 2_000);
  assert.equal(next.changed, true);
  assert.equal(next.selected, 0);
  assert.equal(next.quietUntil, 2_000 + SETTLE_MS);
});

test("a selection from the notification must be an opaque token", () => {
  assert.equal(selectionFromSearch("?select=1792000000041"), "1792000000041");
  assert.equal(selectionFromSearch(""), "");
  assert.equal(selectionFromSearch("?select="), "");
  assert.equal(selectionFromSearch("?select=a%20b"), "");
  assert.equal(selectionFromSearch("?select=%3Cscript%3E"), "");
  assert.equal(selectionFromSearch("?select=" + "1".repeat(33)), "");
  assert.equal(validSelection(41), "");
  assert.equal(validSelection(null), "");
  assert.equal(validSelection("g7"), "g7");
});

test("the notification settings explain what to do in each situation", () => {
  const ready = { supported: true, ios: false, standalone: false, permission: "default", serverEnabled: true, subscribed: false };
  assert.deepEqual(pushPhase(ready), { kind: "off", text: "Notifications are off for this device.", canEnable: true, canDisable: false });
  assert.deepEqual(pushPhase({ ...ready, permission: "granted", subscribed: true }), { kind: "on", text: "Notifications are on for this device.", canEnable: false, canDisable: true });
  assert.match(pushPhase({ ...ready, supported: false, ios: true, standalone: false }).text, /Home Screen/);
  assert.doesNotMatch(pushPhase({ ...ready, supported: false, ios: true, standalone: true }).text, /Home Screen/);
  assert.match(pushPhase({ ...ready, supported: false }).text, /cannot receive/);
  assert.equal(pushPhase({ ...ready, supported: false }).canEnable, false);
  assert.match(pushPhase({ ...ready, serverEnabled: false }).text, /BROKER_WEB_VAPID_SUBJECT/);
  assert.equal(pushPhase({ ...ready, serverEnabled: false }).canEnable, false);
  const blocked = pushPhase({ ...ready, permission: "denied" });
  assert.match(blocked.text, /blocked/);
  assert.equal(blocked.canEnable, false);
  assert.equal(pushPhase({ ...ready, permission: "denied", subscribed: true }).canDisable, true);
});

test("a service worker that never becomes ready is reported as unable to receive push", () => {
  const ready = { supported: true, ios: false, standalone: false, permission: "granted", serverEnabled: true, subscribed: false, swFailed: true };
  const phase = pushPhase(ready);
  assert.match(phase.text, /cannot receive push notifications/);
  assert.match(phase.text, /service worker/);
  assert.equal(phase.canEnable, false);
  assert.equal(phase.canDisable, false);
});

test("withTimeout rejects a promise that never settles and clears its timer otherwise", async () => {
  const fired = [];
  const cleared = [];
  const schedule = (fn, ms) => {
    fired.push({ fn, ms });
    return fired.length;
  };
  const cancel = (id) => cleared.push(id);
  const never = new Promise(() => {});
  const stuck = withTimeout(never, 5000, schedule, cancel);
  assert.equal(fired[0].ms, 5000);
  fired[0].fn();
  await assert.rejects(stuck, /timed out/);
  assert.deepEqual(cleared, [1]);
  const quick = await withTimeout(Promise.resolve("ready"), 5000, schedule, cancel);
  assert.equal(quick, "ready");
  assert.deepEqual(cleared, [1, 2]);
  await assert.rejects(withTimeout(Promise.reject(new Error("boom")), 5000, schedule, cancel), /boom/);
});

function deferredFetch() {
  const calls = [];
  const fetchFn = (key) =>
    new Promise((resolve, reject) => {
      calls.push({ key, resolve, reject });
    });
  return { calls, fetchFn };
}

test("a prefetched value is available synchronously once it resolves, and only for its own key", async () => {
  const { calls, fetchFn } = deferredFetch();
  const p = prefetcher(fetchFn);
  const pending = p.start("a");
  assert.equal(p.peek("a"), undefined);
  calls[0].resolve({ n: 1 });
  await pending;
  assert.deepEqual(p.peek("a"), { n: 1 });
  assert.equal(p.peek("b"), undefined);
});

test("starting the same key twice shares one request, a different key replaces it", async () => {
  const { calls, fetchFn } = deferredFetch();
  const p = prefetcher(fetchFn);
  const first = p.start("a");
  assert.equal(p.start("a"), first);
  assert.equal(calls.length, 1);
  p.start("b");
  assert.equal(calls.length, 2);
  calls[0].resolve({ n: 1 });
  await first;
  assert.equal(p.peek("a"), undefined);
});

test("a consumed value is gone, so a challenge is never reused after it was signed", async () => {
  const { calls, fetchFn } = deferredFetch();
  const p = prefetcher(fetchFn);
  const pending = p.start("a");
  calls[0].resolve({ n: 1 });
  await pending;
  p.consume("a");
  assert.equal(p.peek("a"), undefined);
  p.start("a");
  assert.equal(calls.length, 2);
});

test("a value older than the max age is not used and a forced start refetches", async () => {
  let t = 0;
  const { calls, fetchFn } = deferredFetch();
  const p = prefetcher(fetchFn, { now: () => t, maxAgeMs: 100 });
  const pending = p.start("a");
  calls[0].resolve({ n: 1 });
  await pending;
  t = 99;
  assert.deepEqual(p.peek("a"), { n: 1 });
  t = 100;
  assert.equal(p.peek("a"), undefined);
  p.start("a");
  assert.equal(calls.length, 2);
  p.start("a", true);
  assert.equal(calls.length, 3);
});

test("a failed prefetch leaves nothing behind and the next start fetches again", async () => {
  const { calls, fetchFn } = deferredFetch();
  const p = prefetcher(fetchFn);
  const failing = p.start("a");
  calls[0].reject(new Error("nope"));
  await assert.rejects(failing, /nope/);
  assert.equal(p.peek("a"), undefined);
  p.start("a");
  assert.equal(calls.length, 2);
});

test("a fetch that throws synchronously still comes back as a rejected promise", async () => {
  const p = prefetcher(() => {
    throw new Error("boom");
  });
  await assert.rejects(p.start("a"), /boom/);
});

test("a forced refresh keeps serving the current value until the new one lands, then swaps it in", async () => {
  const { calls, fetchFn } = deferredFetch();
  const p = prefetcher(fetchFn);
  const first = p.start("a");
  calls[0].resolve({ n: 1 });
  await first;
  const refresh = p.start("a", true);
  assert.deepEqual(p.peek("a"), { n: 1 });
  calls[1].resolve({ n: 2 });
  await refresh;
  assert.deepEqual(p.peek("a"), { n: 2 });
});

test("a failed forced refresh leaves the current value usable", async () => {
  const { calls, fetchFn } = deferredFetch();
  const p = prefetcher(fetchFn);
  const first = p.start("a");
  calls[0].resolve({ n: 1 });
  await first;
  const refresh = p.start("a", true);
  calls[1].reject(new Error("derp"));
  await assert.rejects(refresh, /derp/);
  assert.deepEqual(p.peek("a"), { n: 1 });
});

test("a forced refresh that lands after clear or after another key took over is dropped", async () => {
  const { calls, fetchFn } = deferredFetch();
  const p = prefetcher(fetchFn);
  const first = p.start("a");
  calls[0].resolve({ n: 1 });
  await first;
  const cleared = p.start("a", true);
  p.clear();
  calls[1].resolve({ n: 2 });
  await cleared;
  assert.equal(p.peek("a"), undefined);
  const again = p.start("a");
  calls[2].resolve({ n: 3 });
  await again;
  const stale = p.start("a", true);
  const other = p.start("b");
  calls[3].resolve({ n: 4 });
  calls[4].resolve({ n: 5 });
  await Promise.all([stale, other]);
  assert.equal(p.peek("a"), undefined);
  assert.deepEqual(p.peek("b"), { n: 5 });
});

test("passkey errors read as plain text", () => {
  const named = (name) => Object.assign(new Error("browser text"), { name });
  assert.equal(passkeyMessage(named("NotAllowedError"), "login"), "Face ID was cancelled or timed out. Tap Unlock again.");
  assert.equal(passkeyMessage(named("NotAllowedError")), "Face ID was cancelled or timed out. Tap again.");
  assert.match(passkeyMessage(named("InvalidStateError")), /already be registered|removed/);
  assert.match(passkeyMessage(named("SecurityError")), /refused the passkey/);
  assert.match(passkeyMessage(named("AbortError")), /interrupted/);
  assert.equal(passkeyMessage(new Error(CEREMONY_GONE)), "That challenge expired. Tap again");
  assert.equal(passkeyMessage(new Error("unlock failed")), "unlock failed");
  assert.equal(passkeyMessage(null), "the passkey check failed");
});

test("the client error report truncates the message and names the phase", () => {
  const body = clientErrorBody("login", Object.assign(new Error("m".repeat(500)), { name: "NotAllowedError" }));
  assert.deepEqual(Object.keys(body), ["phase", "name", "message"]);
  assert.equal(body.phase, "login");
  assert.equal(body.name, "NotAllowedError");
  assert.equal(body.message.length, 200);
  assert.deepEqual(clientErrorBody("enroll", null), { phase: "enroll", name: "Error", message: "" });
});

test("the client error report says whether the options were prefetched only when it knows", () => {
  const err = new Error("m");
  assert.equal(clientErrorBody("terminal", err, true).prefetched, true);
  assert.equal(clientErrorBody("terminal", err, false).prefetched, false);
  assert.equal("prefetched" in clientErrorBody("enroll", err), false);
});

test("a client error carries via only when it is tap, continue or retry", () => {
  const err = new Error("m");
  assert.equal(clientErrorBody("login", err, true, "tap").via, "tap");
  assert.equal(clientErrorBody("login", err, false, "continue").via, "continue");
  assert.equal(clientErrorBody("input", err, false, "retry").via, "retry");
  for (const bad of [undefined, "", "push", "TAP", 1, null]) assert.equal("via" in clientErrorBody("login", err, true, bad), false, String(bad));
});

test("a client error carries the options age, allowCredentials count and transports flag only when valid", () => {
  const err = new Error("m");
  const body = clientErrorBody("input", err, true, "tap", { optionsAgeMs: 91234.6, allowCount: 1, allowTransports: true });
  assert.deepEqual([body.optionsAgeMs, body.allowCount, body.allowTransports], [91235, 1, true]);
  const none = clientErrorBody("input", err, true, "tap", { optionsAgeMs: undefined, allowCount: undefined, allowTransports: undefined });
  for (const name of ["optionsAgeMs", "allowCount", "allowTransports"]) assert.equal(name in none, false, name);
  for (const bad of [-1, 600_001, Number.NaN, "5", null]) assert.equal("optionsAgeMs" in clientErrorBody("input", err, true, "tap", { optionsAgeMs: bad }), false, String(bad));
  for (const bad of [-1, 17, 1.5, "1", null]) assert.equal("allowCount" in clientErrorBody("input", err, true, "tap", { allowCount: bad }), false, String(bad));
  assert.equal("allowTransports" in clientErrorBody("input", err, true, "tap", { allowTransports: "yes" }), false);
});

test("the allowCredentials shape counts descriptors and sees transports on any of them", () => {
  assert.deepEqual(allowCredentialsShape({ allowCredentials: [{ id: "a", transports: ["internal"] }] }), { allowCount: 1, allowTransports: true });
  assert.deepEqual(allowCredentialsShape({ allowCredentials: [{ id: "a" }, { id: "b", transports: [] }] }), { allowCount: 2, allowTransports: false });
  assert.deepEqual(allowCredentialsShape({}), { allowCount: 0, allowTransports: false });
  assert.deepEqual(allowCredentialsShape(undefined), { allowCount: 0, allowTransports: false });
});

test("a prefetched value reports its age from when its fetch started, and an unknown value has none", async () => {
  let t = 1000;
  const value = { challenge: "a" };
  const p = prefetcher(async () => value, { now: () => t });
  await p.start("k");
  t = 1750;
  assert.equal(p.ageOf(value), 750);
  assert.equal(p.ageOf({}), undefined);
});

test("a refusal that is not a fast one retries through the prompt with the retry copy and via retry", async () => {
  const vias = [];
  const prompts = [];
  let refused = false;
  const result = await gestureCredential({
    ready: {},
    load: () => Promise.resolve({ fresh: true }),
    askContinue: (run, copy) => (prompts.push(copy), run()),
    shouldFallback: () => false,
    shouldRetry: (err) => err.name === "NotAllowedError",
    get: async (options, via) => {
      vias.push(via);
      if (!refused) {
        refused = true;
        throw Object.assign(new Error("denied"), { name: "NotAllowedError" });
      }
      return "cred";
    },
  });
  assert.equal(result, "cred");
  assert.deepEqual(vias, ["tap", "retry"]);
  assert.deepEqual(prompts, [RETRY_COPY]);
});

test("without shouldRetry a refusal is rethrown and never prompts", async () => {
  await assert.rejects(
    gestureCredential({ ready: {}, load: () => Promise.reject(new Error("unused")), askContinue: () => assert.fail("no prompt"), get: () => Promise.reject(Object.assign(new Error("d"), { name: "NotAllowedError" })) }),
    { name: "NotAllowedError" },
  );
});

test("get is told whether it runs inside the original tap or from the Continue prompt", async () => {
  const seen = [];
  const get = (options, via) => (seen.push(via), Promise.resolve("cred"));
  await gestureCredential({ ready: {}, load: () => Promise.reject(new Error("unused")), askContinue: () => assert.fail("no prompt"), get });
  await gestureCredential({ ready: undefined, load: () => Promise.resolve({}), askContinue: (run) => run(), get });
  assert.deepEqual(seen, ["tap", "continue"]);
});

test("ready options reach get synchronously, before any microtask can run", async () => {
  const calls = [];
  let loads = 0;
  const done = gestureCredential({
    ready: { n: 1 },
    load: () => (loads++, Promise.resolve({ n: 2 })),
    askContinue: () => assert.fail("no prompt when the options are ready"),
    get: (options) => (calls.push(options), Promise.resolve("cred")),
  });
  assert.deepEqual(calls, [{ n: 1 }]);
  assert.equal(await done, "cred");
  assert.equal(loads, 0);
});

test("a get that throws synchronously still comes back as a rejection", async () => {
  const boom = new Error("boom");
  await assert.rejects(
    gestureCredential({
      ready: {},
      load: () => Promise.reject(new Error("unused")),
      askContinue: () => {},
      get: () => {
        throw boom;
      },
    }),
    boom,
  );
});

test("a miss loads the options and calls get only from the prompt's run, never before", async () => {
  const calls = [];
  let prompted = null;
  const done = gestureCredential({
    ready: undefined,
    load: () => Promise.resolve({ n: 2 }),
    askContinue: (run) => new Promise((resolve) => (prompted = { run, resolve })),
    get: (options) => (calls.push(options), Promise.resolve("cred")),
  });
  await new Promise((resolve) => setTimeout(resolve, 0));
  assert.notEqual(prompted, null);
  assert.deepEqual(calls, []);
  prompted.resolve(prompted.run());
  assert.deepEqual(calls, [{ n: 2 }]);
  assert.equal(await done, "cred");
});

test("a miss whose load fails never prompts and never calls get", async () => {
  const calls = [];
  await assert.rejects(
    gestureCredential({ ready: undefined, load: () => Promise.reject(new Error("offline")), askContinue: () => calls.push("prompt"), get: () => calls.push("get") }),
    /offline/,
  );
  assert.deepEqual(calls, []);
});

function fakeSheet() {
  const shown = [];
  const show = (spec) =>
    new Promise((resolve) => {
      shown.push({ spec, resolve });
    });
  return { shown, show };
}

test("the Continue sheet runs get inside the button's click and the picked value only closes it afterwards", async () => {
  const { shown, show } = fakeSheet();
  const order = [];
  const result = continuePrompt(show)(() => (order.push("get"), Promise.resolve("cred")));
  assert.equal(shown[0].spec.title, "Confirm with Face ID");
  assert.deepEqual(shown[0].spec.buttons.map((b) => b.label), ["Continue"]);
  assert.deepEqual(order, []);
  shown[0].spec.buttons[0].onPick();
  order.push("click-returned");
  shown[0].resolve(true);
  assert.equal(await result, "cred");
  assert.deepEqual(order, ["get", "click-returned"]);
});

test("dismissing the Continue sheet rejects with GestureCancelled and never calls get", async () => {
  const { shown, show } = fakeSheet();
  let gets = 0;
  const result = continuePrompt(show)(() => gets++);
  shown[0].resolve(null);
  await assert.rejects(result, GestureCancelled);
  assert.equal(gets, 0);
});

function fakeDoc(hidden = false) {
  const listeners = new Set();
  return {
    hidden,
    listeners,
    addEventListener: (name, fn) => name === "visibilitychange" && listeners.add(fn),
    removeEventListener: (name, fn) => name === "visibilitychange" && listeners.delete(fn),
    fire() {
      for (const fn of [...listeners]) fn();
    },
  };
}

function fakeTimers() {
  const timers = [];
  return {
    timers,
    setTimer: (fn, ms) => (timers.push({ fn, ms, live: true }), timers.length),
    clearTimer: (id) => {
      timers[id - 1].live = false;
    },
  };
}

test("the keep-alive refreshes at start, on every interval and on becoming visible, and stops cleanly", () => {
  const doc = fakeDoc();
  const clock = fakeTimers();
  const forced = [];
  const keep = keepAlive((force) => forced.push(force), { doc, ...clock });
  keep.start();
  keep.start();
  assert.deepEqual(forced, [false, false]);
  assert.equal(clock.timers.length, 1);
  assert.equal(clock.timers[0].ms, 90_000);
  clock.timers[0].fn();
  doc.fire();
  assert.deepEqual(forced, [false, false, true, true]);
  keep.stop();
  keep.stop();
  assert.equal(clock.timers[0].live, false);
  assert.equal(doc.listeners.size, 0);
  doc.fire();
  assert.equal(forced.length, 4);
});

test("the keep-alive does not refresh while the page is hidden", () => {
  const doc = fakeDoc(true);
  const clock = fakeTimers();
  const forced = [];
  keepAlive((force) => forced.push(force), { doc, ...clock }).start();
  clock.timers[0].fn();
  doc.fire();
  assert.deepEqual(forced, []);
  doc.hidden = false;
  doc.fire();
  assert.deepEqual(forced, [true]);
});

test("a terminal keeps the input options warm only while viewing a live terminal whose session has no input grant", () => {
  assert.equal(warmsInput({ mode: "view", ended: false, destroyed: false, granted: false }), true);
  assert.equal(warmsInput({ mode: "view", ended: false, destroyed: false, granted: true }), false);
  assert.equal(warmsInput({ mode: "input", ended: false, destroyed: false, granted: false }), false);
  assert.equal(warmsInput({ mode: "view", ended: true, destroyed: false, granted: false }), false);
  assert.equal(warmsInput({ mode: "view", ended: false, destroyed: true, granted: false }), false);
});

test("the keyboard inset is what the layout viewport has that the visual viewport lost, and never negative", () => {
  assert.deepEqual(viewportVars(800, { height: 500, offsetTop: 0, scale: 1 }), { "--vvh": "500px", "--vvtop": "0px", "--kb": "300px" });
  assert.equal(viewportVars(800, { height: 500, offsetTop: 120, scale: 1 })["--kb"], "180px");
  assert.equal(viewportVars(800, { height: 800, offsetTop: 0, scale: 1 })["--kb"], "0px");
  assert.equal(viewportVars(800, { height: 810, offsetTop: 20, scale: 1 })["--kb"], "0px");
});

test("without a visual viewport, or while pinch-zoomed, no variables are set so the CSS fallbacks apply", () => {
  assert.equal(viewportVars(800, undefined), null);
  assert.equal(viewportVars(800, { height: 400, offsetTop: 0, scale: 2 }), null);
});

test("a card whose offsetTop changed refuses approve for one second, and only that card", () => {
  const prev = { 51: 100, 52: 300, 53: 500 };
  const moved = trackMoves(prev, { 52: 100, 53: 500 }, {}, 10_000);
  assert.deepEqual(moved, { 52: 10_000 });
  assert.equal(movedBlock(moved, 52, 10_000 + MOVED_MS - 1), true);
  assert.equal(movedBlock(moved, 52, 10_000 + MOVED_MS), false);
  assert.equal(movedBlock(moved, 53, 10_100), false);
  assert.equal(movedBlock({}, 52, 0), false);
});

test("a card that keeps its place does not renew the guard, and a moved card stays guarded until it expires", () => {
  const first = trackMoves({ 52: 300 }, { 52: 100 }, {}, 1000);
  const same = trackMoves({ 52: 100 }, { 52: 100 }, first, 1400);
  assert.deepEqual(same, { 52: 1000 });
  const again = trackMoves({ 52: 100 }, { 52: 140 }, same, 1600);
  assert.deepEqual(again, { 52: 1600 });
  assert.deepEqual(trackMoves({}, { 52: 100 }, {}, 1), {});
  assert.deepEqual(trackMoves({ 52: 100 }, {}, { 52: 5 }, 9), {});
});

const req = (id, extra = {}) => ({ id, fingerprint: `f${id}`, expiresAt: 0, ...extra });

test("a decided card becomes a tombstone that remembers its height and slot, with the verb the user chose", () => {
  const geometry = (id) => ({ queueHeight: 210 + id, queueIndex: id - 51, dockHeight: null, dockIndex: 0 });
  const intents = new Map([[51, "approved"]]);
  const tombs = openTombstones({ prevPending: [req(51), req(52)], nextPending: [req(52)], existing: [], geometry, intents, nowMs: 5000 });
  assert.equal(tombs.length, 1);
  assert.equal(tombs[0].verb, "approved");
  assert.equal(tombs[0].queueHeight, 261);
  assert.equal(tombs[0].at, 5000);
  assert.deepEqual(tombstoneText(51, "approved"), { text: "✓ #51 approved", tone: "pass" });
  assert.deepEqual(tombstoneText(51, "denied"), { text: "✗ #51 denied", tone: "fail" });
  assert.deepEqual(tombstoneText(51, "timed out"), { text: "#51 timed out", tone: "flake" });
});

test("tombstones last 1500 ms, are not duplicated, and are skipped when the card was not on screen", () => {
  const geometry = (id) => ({ queueHeight: 200, queueIndex: 0, dockHeight: null, dockIndex: 0 });
  const first = openTombstones({ prevPending: [req(51)], nextPending: [], existing: [], geometry, intents: new Map(), nowMs: 1000 });
  const stillThere = openTombstones({ prevPending: [req(51)], nextPending: [], existing: first, geometry, intents: new Map(), nowMs: 1000 + TOMBSTONE_MS - 1 });
  assert.equal(stillThere.length, 1);
  const gone = openTombstones({ prevPending: [], nextPending: [], existing: first, geometry, intents: new Map(), nowMs: 1000 + TOMBSTONE_MS });
  assert.deepEqual(gone, []);
  const offscreen = openTombstones({ prevPending: [req(51)], nextPending: [], existing: [], geometry: () => null, intents: new Map(), nowMs: 1 });
  assert.deepEqual(offscreen, []);
  const replaced = openTombstones({ prevPending: [req(51)], nextPending: [req(51, { fingerprint: "other" })], existing: [], geometry, intents: new Map(), nowMs: 1 });
  assert.deepEqual(replaced, []);
});

test("a tombstone disappears at once when its request comes back, so the same id is never shown twice", () => {
  const geometry = () => ({ queueHeight: 200, queueIndex: 0, dockHeight: null, dockIndex: 0 });
  const gone = openTombstones({ prevPending: [req(51)], nextPending: [], existing: [], geometry, intents: new Map(), nowMs: 1000 });
  assert.equal(gone.length, 1);
  const back = openTombstones({ prevPending: [], nextPending: [req(51)], existing: gone, geometry, intents: new Map(), nowMs: 1100 });
  assert.deepEqual(back, []);
});

test("a request that vanished without a click reads as timed out near its expiry and otherwise as gone", () => {
  assert.equal(tombstoneVerb(req(1, { expiresAt: 10_500 }), undefined, 10_000), "timed out");
  assert.equal(tombstoneVerb(req(1, { expiresAt: 60_000 }), undefined, 10_000), "gone");
  assert.equal(tombstoneVerb(req(1), undefined, 10_000), "gone");
  assert.equal(tombstoneVerb(req(1, { expiresAt: 10_500 }), "denied", 10_000), "denied");
});

test("tombstones are spliced back into the cards at the slot the card had", () => {
  const tombs = [
    { id: "t2", queueHeight: 100, queueIndex: 2 },
    { id: "t0", queueHeight: 100, queueIndex: 0 },
    { id: "hidden", queueHeight: null, queueIndex: 1 },
  ];
  const out = withTombstones(["A", "C"], tombs, "queueHeight", "queueIndex");
  assert.deepEqual(out.map((x) => x.id || x), ["t0", "A", "t2", "C"]);
  assert.deepEqual(withTombstones(["A"], [{ id: "late", queueHeight: 5, queueIndex: 9 }], "queueHeight", "queueIndex").map((x) => x.id || x), ["A", "late"]);
});

test("a stream that has been silent for over 35 seconds is stale", () => {
  assert.equal(streamStale(1000, 1000 + 35_000), false);
  assert.equal(streamStale(1000, 1000 + 35_001), true);
});

test("a card counts as in view only when fully inside the viewport", () => {
  assert.equal(fullyInView({ top: 10, bottom: 400 }, 900), true);
  assert.equal(fullyInView({ top: -1, bottom: 400 }, 900), false);
  assert.equal(fullyInView({ top: 600, bottom: 901 }, 900), false);
  assert.equal(fullyInView({ top: 600, bottom: 860 }, 900, { top: 0, bottom: 56 }), false);
  assert.equal(fullyInView({ top: 100, bottom: 1200 }, 900), false);
});

test("tabs are ordered Approvals, Sessions, Grants, Activity, Settings, Chat", () => {
  assert.deepEqual([...TABS], ["queue", "sessions", "grants", "activity", "settings", "chat"]);
  assert.deepEqual(TABS.map((t) => TAB_LABELS[t]), ["Approvals", "Sessions", "Grants", "Activity", "Settings", "Chat"]);
});

test("the phone nav shows five slots and keeps the digit shortcuts on TABS order", () => {
  assert.deepEqual(navItems(true), ["queue", "chat", "sessions", "activity", "more"]);
  assert.deepEqual(navItems(false), ["queue", "sessions", "grants", "activity", "settings"]);
  assert.equal(navItems(true).length, 5);
  assert.equal(navItems(false).length, 5);
  assert.deepEqual([...NAV_MORE], ["grants", "settings"]);
  const press = (key) => keyAction({ key, metaKey: false, ctrlKey: false, altKey: false, repeat: false }, { hasSnap: true, dialogOpen: false, inField: false, tabs: visibleTabs(true) });
  assert.deepEqual(["1", "2", "3", "4", "5", "6"].map((k) => press(k).name), ["queue", "sessions", "grants", "activity", "settings", "chat"]);
  assert.deepEqual(visibleTabs(true), [...TABS]);
});

test("Grants and Settings light the More slot, and every tab lights exactly one slot", () => {
  const items = navItems(true);
  assert.equal(navKey("grants", items), "more");
  assert.equal(navKey("settings", items), "more");
  for (const tab of ["queue", "sessions", "activity", "chat"]) assert.equal(navKey(tab, items), tab);
  for (const tab of TABS) assert.equal(items.filter((slot) => slot === navKey(tab, items)).length, 1);
  const plain = navItems(false);
  for (const tab of plain) assert.equal(navKey(tab, plain), tab);
});

test("arrow keys step along the order the person sees", () => {
  const nav = navItems(true);
  assert.equal(stepTab(nav, "queue", 1), "chat");
  assert.equal(stepTab(nav, "chat", 1), "sessions");
  assert.equal(stepTab(nav, "activity", 1), "grants");
  assert.equal(stepTab(nav, "activity", 1, "settings"), "settings");
  assert.equal(stepTab(nav, "settings", 1), "queue");
  assert.equal(stepTab(nav, "settings", -1), "activity");
  assert.equal(stepTab(nav, "queue", -1), "grants");
  const row = visibleTabs(true);
  assert.equal(stepTab(row, "queue", 1), "sessions");
  assert.equal(stepTab(row, "chat", 1), "queue");
  assert.equal(stepTab(row, "queue", -1), "chat");
  assert.equal(stepTab(navItems(false), "settings", 1), "queue");
});

test("badges mark only what needs action: approvals as a count, waiting sessions and unread alerts as dots, grants never", () => {
  assert.deepEqual(navBadge("queue", { queue: 3 }), { kind: "count", text: "3", label: "3 waiting" });
  assert.deepEqual(navBadge("queue", { queue: 14 }), { kind: "count", text: "9+", label: "14 waiting" });
  assert.equal(navBadge("queue", { queue: 0 }).kind, "none");
  assert.deepEqual(navBadge("sessions", { sessions: 2 }), { kind: "dot", text: "", label: "2 waiting for you" });
  assert.deepEqual(navBadge("activity", { activity: 1 }), { kind: "dot", text: "", label: "1 unread alert" });
  assert.deepEqual(navBadge("activity", { activity: 3 }), { kind: "dot", text: "", label: "3 unread alerts" });
  for (const name of ["grants", "settings", "chat", "more"]) assert.equal(navBadge(name, { [name]: 5 }).kind, "none");
  assert.equal(navLabel("queue", navBadge("queue", { queue: 3 })), "Approvals, 3 waiting");
  assert.equal(navLabel("more", navBadge("more", {})), "More");
  assert.equal(navLabel("grants", navBadge("grants", { grants: 5 })), "Grants");
});

test("a chosen chip is centred in a scrolling row and the offset stays inside what the row can scroll", () => {
  assert.equal(centerOffset(0, 80, 300, 700), 0);
  assert.equal(centerOffset(300, 80, 300, 700), 190);
  assert.equal(centerOffset(640, 60, 300, 700), 400);
  assert.equal(centerOffset(10, 80, 300, 200), 0);
});

test("a scrolling row fades the end that has more behind it", () => {
  assert.deepEqual(scrollEdges(0, 300, 700), { start: true, end: false });
  assert.deepEqual(scrollEdges(150, 300, 700), { start: false, end: false });
  assert.deepEqual(scrollEdges(400, 300, 700), { start: false, end: true });
  assert.deepEqual(scrollEdges(0, 300, 300), { start: true, end: true });
});

function fakeElement(tag, { editable = false, inside = [] } = {}) {
  return {
    isContentEditable: editable,
    closest(selector) {
      const wanted = selector.split(",").map((part) => part.trim());
      const hit = [tag, ...inside].some((name) => wanted.includes(name) || (name === "dialog" && wanted.includes("dialog[open]")));
      return hit ? {} : null;
    },
  };
}

test("typing in inputs, textareas, selects, dialogs and contenteditable never counts as a shortcut", () => {
  for (const tag of ["input", "textarea", "select"]) assert.equal(isFieldTarget(fakeElement(tag)), true, tag);
  assert.equal(isFieldTarget(fakeElement("button", { inside: ["dialog"] })), true);
  assert.equal(isFieldTarget(fakeElement("div", { editable: true })), true);
  assert.equal(isFieldTarget(fakeElement("button")), false);
  assert.equal(isFieldTarget(null), false);
  assert.equal(isFieldTarget({}), false);
});

const base = { inField: false, hasSnap: true, dialogOpen: false, selectMode: false, editorOpen: false, tab: "queue", onTabs: false, onBody: true, hasSelected: true, selectedGrantable: true };
const press = (key, extra = {}) => ({ key, repeat: false, metaKey: false, ctrlKey: false, altKey: false, ...extra });
const route = (key, ctx = {}, extra = {}) => keyAction(press(key, extra), { ...base, ...ctx });

test("a approves, d denies, A arms Always, g opens the grant editor, and y and n only point at the new keys", () => {
  assert.deepEqual(route("a"), { type: "approve" });
  assert.deepEqual(route("d"), { type: "deny" });
  assert.deepEqual(route("A"), { type: "always" });
  assert.deepEqual(route("g"), { type: "grant" });
  assert.deepEqual(route("y"), { type: "hint" });
  assert.deepEqual(route("n"), { type: "hint" });
  assert.equal(route("g", { selectedGrantable: false }), null);
  assert.equal(route("D"), null);
});

test("n starts a new session on the Sessions tab only, and never in a field, a dialog or a repeat", () => {
  const sessions = { tab: "sessions", canStartSession: true };
  assert.deepEqual(route("n", sessions), { type: "newSession" });
  assert.deepEqual(route("n", { ...sessions, hasSelected: false }), { type: "newSession" });
  assert.equal(route("n", { ...sessions, canStartSession: false }), null);
  assert.equal(route("n", { tab: "sessions" }), null);
  assert.equal(route("n", { ...sessions, inField: true }), null);
  assert.equal(route("n", { ...sessions, dialogOpen: true }), null);
  assert.equal(route("n", sessions, { repeat: true }), null);
  assert.equal(route("n", sessions, { ctrlKey: true }), null);
  assert.equal(route("n", { tab: "activity", canStartSession: true }), null);
});

test("decision keys act only on the Approvals tab, with a selection and no editor open, and never repeat", () => {
  for (const key of ["a", "d", "A", "g", "y", "n"]) {
    assert.equal(route(key, { tab: "grants" }), null, `${key} on grants`);
    assert.equal(route(key, { editorOpen: true }), null, `${key} with the editor open`);
    assert.equal(route(key, {}, { repeat: true }), null, `${key} repeating`);
  }
  assert.equal(route("a", { hasSelected: false }), null);
  assert.equal(route("a", { hasSnap: false }), null);
  assert.equal(route("a", {}, { ctrlKey: true }), null);
  assert.equal(route("a", {}, { metaKey: true }), null);
});

test("keys typed in a field never act, digits included", () => {
  for (const key of ["a", "d", "A", "g", "y", "n", "j", "k", "1", "2", "5", "?", "ArrowDown", "Enter"]) assert.equal(route(key, { inField: true }), null, key);
});

test("digits switch tabs in the new order and may repeat", () => {
  assert.deepEqual(["1", "2", "3", "4", "5", "6"].map((k) => route(k).name), ["queue", "sessions", "grants", "activity", "settings", "chat"]);
  assert.deepEqual(route("2", {}, { repeat: true }), { type: "tab", name: "sessions" });
  assert.equal(route("7"), null);
});

test("Escape closes an open editor even from inside a field, but leaves a dialog to close itself", () => {
  assert.deepEqual(route("Escape", { editorOpen: true, inField: true }), { type: "closeEditor" });
  assert.deepEqual(route("Escape", { editorOpen: true }), { type: "closeEditor" });
  assert.equal(route("Escape", { editorOpen: true, dialogOpen: true, inField: true }), null);
  assert.equal(route("Escape"), null);
});

test("a question mark opens help and Escape leaves select mode", () => {
  assert.deepEqual(route("?"), { type: "help" });
  assert.deepEqual(route("?", { tab: "grants" }), { type: "help" });
  assert.deepEqual(route("Escape", { selectMode: true }), { type: "endSelect" });
  assert.deepEqual(route("Escape", { selectMode: true, editorOpen: true }), { type: "closeEditor" });
  assert.equal(route("Escape", { selectMode: true, dialogOpen: true }), null);
});

test("while selecting for a batch deny no single-request key acts, so there is no way to batch approve", () => {
  for (const key of ["a", "d", "A", "g", "y", "n"]) assert.equal(route(key, { selectMode: true }), null, key);
  assert.deepEqual(route("j", { selectMode: true }), { type: "move", step: 1 });
});

test("movement keys repeat, and the arrows change tabs only from the tab bar", () => {
  assert.deepEqual(route("j", {}, { repeat: true }), { type: "move", step: 1 });
  assert.deepEqual(route("k"), { type: "move", step: -1 });
  assert.deepEqual(route("ArrowDown"), { type: "move", step: 1 });
  assert.equal(route("ArrowRight"), null);
  assert.deepEqual(route("ArrowRight", { onTabs: true }), { type: "tabStep", step: 1 });
  assert.deepEqual(route("ArrowLeft", { onTabs: true }), { type: "tabStep", step: -1 });
  assert.deepEqual(route("Enter", { tab: "sessions" }), { type: "open" });
  assert.equal(route("Enter", { tab: "sessions", onBody: false }), null);
  assert.equal(route("Enter"), null);
});

test("in a view-only terminal Escape closes and 1 to 5 switch tabs", () => {
  assert.deepEqual(terminalKeyAction(press("Escape"), "view"), { type: "close" });
  assert.deepEqual(terminalKeyAction(press("3"), "view"), { type: "closeToTab", name: "grants" });
  assert.equal(terminalKeyAction(press("a"), "view"), null);
  assert.equal(terminalKeyAction(press("3", { ctrlKey: true }), "view"), null);
});

test("in an input terminal every key goes to the pane except Ctrl+] which leaves", () => {
  for (const key of ["Escape", "1", "5", "a", "d", "Enter", "ArrowDown"]) assert.equal(terminalKeyAction(press(key), "input"), null, key);
  assert.deepEqual(terminalKeyAction(press("]", { ctrlKey: true }), "input"), { type: "close" });
  assert.deepEqual(terminalKeyAction(press("]", { ctrlKey: true }), "view"), { type: "close" });
  assert.equal(terminalKeyAction(press("]"), "input"), null);
  assert.equal(terminalKeyAction(press("]", { ctrlKey: true, metaKey: true }), "input"), null);
});

test("when a tombstone collapses the ones below it keep their slot among the cards", () => {
  const tA = { req: { id: "A" }, verb: "gone", at: 0, queueHeight: 50, queueIndex: 0, dockHeight: null, dockIndex: 0 };
  const tC = { req: { id: "C" }, verb: "gone", at: 1000, queueHeight: 50, queueIndex: 2, dockHeight: 40, dockIndex: 1 };
  const show = (items) => items.map((x) => (x.verb ? `t${x.req.id}` : x)).join(",");
  assert.equal(show(withTombstones(["B", "D"], [tA, tC], "queueHeight", "queueIndex")), "tA,B,tC,D");
  const settled = settleTombstones([tA, tC], 1600, []);
  assert.deepEqual(settled.map((t) => t.req.id), ["C"]);
  assert.equal(settled[0].queueIndex, 1);
  assert.equal(show(withTombstones(["B", "D"], settled, "queueHeight", "queueIndex")), "B,tC,D");
  assert.equal(settled[0].dockIndex, 1);
});

test("a collapsing tombstone only shifts the lists it was shown in", () => {
  const queueOnly = { req: { id: "A" }, verb: "gone", at: 0, queueHeight: 50, queueIndex: 0, dockHeight: null, dockIndex: 0 };
  const both = { req: { id: "C" }, verb: "gone", at: 1000, queueHeight: 50, queueIndex: 2, dockHeight: 40, dockIndex: 2 };
  const [kept] = settleTombstones([queueOnly, both], 1600, []);
  assert.equal(kept.queueIndex, 1);
  assert.equal(kept.dockIndex, 2);
});

test("no shortcut acts while a dialog is open", () => {
  for (const key of ["a", "d", "A", "g", "y", "j", "1", "3", "?", "Enter", "ArrowRight"]) assert.equal(route(key, { dialogOpen: true, onTabs: true, tab: "sessions" }), null, key);
  assert.equal(route("Escape", { dialogOpen: true, editorOpen: true }), null);
});

test("clearing the prefetcher drops a ready value", async () => {
  const p = prefetcher(async () => ({ n: 1 }));
  await p.start("a");
  assert.deepEqual(p.peek("a"), { n: 1 });
  p.clear();
  assert.equal(p.peek("a"), undefined);
});

test("a session is named by its server-chosen name, and only a pane or claim name is marked claimed", () => {
  const pane = sessionChips({ name: "Widget", nameSource: "pane", status: "verified", id: "agent-main·4f2a91", claims: "agent-main", pane: "w1:p1" });
  assert.deepEqual(pane, { name: "Widget", claimed: true, status: { text: "✓ verified", tone: "ok" }, id: "agent-main·4f2a91", claims: "agent-main", pane: "w1:p1" });
  const own = sessionChips({ name: "claude-7c1e02", nameSource: "session", status: "mismatch", id: "claude-7c1e02", claims: "agent-main", pane: "w2:p1" });
  assert.equal(own.claimed, false);
  assert.deepEqual(own.status, { text: "✗ ID mismatch", tone: "bad" });
  const claim = sessionChips({ name: "agent-main", nameSource: "claims", status: "unverified", id: "", claims: "agent-main", pane: "" });
  assert.equal(claim.claimed, true);
  assert.equal(claim.status.text, "? unverified");
  assert.equal(sessionChips({ name: "", nameSource: "", status: "unverified", id: "", claims: "", pane: "" }).name, "unknown session");
  assert.equal(sessionChips({ name: "x", nameSource: "session", status: "weird" }).status.tone, "warn");
  assert.equal(sessionChips(null), null);
});

test("a name the requester can choose is capped, and the verified status sits on the session id line, not the name", () => {
  const long = "x".repeat(200);
  assert.equal(capName(long).length, NAME_MAX);
  assert.ok(capName(long).endsWith("…"));
  assert.equal(capName("Widget"), "Widget");
  assert.equal(capName("é".repeat(48)), "é".repeat(48));
  const view = sessionChips({ name: long, nameSource: "pane", status: "verified", id: "agent-main·4f2a91", claims: "agent-main", pane: "w1:p1" });
  assert.equal(view.name.length, NAME_MAX);
  assert.deepEqual(sessionLine(view), ["session", "agent-main·4f2a91", "claims agent-main", "pane w1:p1"]);
  assert.deepEqual(sessionLine(sessionChips({ name: "agent-main", nameSource: "claims", status: "unverified", id: "", claims: "agent-main", pane: "" })), ["session", "unknown"]);
});

test("the Always sheet shows the rule it installs; a refusal note is shown under Details and never offers Always", () => {
  assert.equal(alwaysSheet({ allowAlways: false, allowAlwaysRule: "git *" }), null);
  assert.deepEqual(alwaysSheet({ allowAlways: true, allowAlwaysRule: "git fetch *", allowAlwaysNote: "" }), { title: "Always allow", body: "Allow Always installs: git fetch *", label: "Always allow" });
  const refused = { allowAlways: true, allowAlwaysRule: "", allowAlwaysNote: "too broad" };
  assert.equal(alwaysSheet(refused), null);
  assert.equal(alwaysRefusal(refused), "too broad");
  assert.equal(alwaysRefusal({ allowAlways: true, allowAlwaysRule: "git *", allowAlwaysNote: "" }), "");
  assert.equal(alwaysRefusal({ allowAlways: false, allowAlwaysRule: "", allowAlwaysNote: "x" }), "");
  assert.equal(alwaysToast({ allowAlwaysRule: "git fetch *" }), "approved · Always rule requested: git fetch *");
});

test("Enter on an armed Always sheet confirms only while focus is where it started, never when held or too soon", () => {
  const base = { armed: true, focusMoved: false, elapsedMs: 500, repeat: false };
  assert.equal(enterAction(base), "confirm");
  assert.equal(enterAction({ ...base, focusMoved: true }), "native");
  assert.equal(enterAction({ ...base, armed: false }), "ignore");
  assert.equal(enterAction({ ...base, repeat: true }), "ignore");
  assert.equal(enterAction({ ...base, elapsedMs: 100 }), "ignore");
});

test("a batch deny carries exactly the picked cards in queue order, each with its own fingerprint", () => {
  const pending = [{ id: 1, fingerprint: "a" }, { id: 2, fingerprint: "b" }, { id: 3, fingerprint: "c" }];
  assert.deepEqual(batchItems(pending, new Set([3, 1, 99])), [{ id: 1, fingerprint: "a" }, { id: 3, fingerprint: "c" }]);
  assert.deepEqual(batchItems(pending, new Set()), []);
});

test("any layout change clears the picked set and an unchanged queue keeps it", () => {
  const select = { on: true, ids: new Set([1, 2]) };
  const cleared = batchSelection(select, { changed: true });
  assert.equal(cleared.on, true);
  assert.equal(cleared.ids.size, 0);
  assert.equal(select.ids.size, 2);
  assert.equal(batchSelection(select, { changed: false }), select);
  const prev = { pending: [{ id: 1, fingerprint: "a" }, { id: 2, fingerprint: "b" }], selected: 0, layoutKey: layoutKey([{ id: 1, fingerprint: "a" }, { id: 2, fingerprint: "b" }]), quietUntil: 0 };
  assert.equal(batchSelection(select, queueChange(prev, [...prev.pending, { id: 3, fingerprint: "c" }], 1000)).ids.size, 0);
  assert.equal(batchSelection(select, queueChange(prev, prev.pending, 1000)).ids.size, 2);
});

test("a batch deny reports what was denied and what changed underneath", () => {
  assert.deepEqual(batchOutcome([{ id: 1, ok: true }, { id: 2, ok: true }]), { denied: [1, 2], kept: [], text: "2 denied", tone: "fail" });
  const mixed = batchOutcome([{ id: 1, ok: true }, { id: 2, ok: false, error: "stale" }]);
  assert.deepEqual(mixed.denied, [1]);
  assert.equal(mixed.kept.length, 1);
  assert.equal(mixed.tone, "flake");
  assert.match(mixed.text, /1 denied, 1 changed or gone and not denied/);
  assert.match(batchOutcome([{ id: 2, ok: false }]).text, /none denied/);
  const offline = batchOutcome([{ id: 1, ok: false, error: OFFLINE_ERROR }, { id: 2, ok: false, error: "stale" }, { id: 3, ok: true }]);
  assert.equal(offline.text, "1 denied, 1 changed or gone, 1 not sent, broker offline and not denied");
  assert.match(batchOutcome([{ id: 1, ok: false, error: OFFLINE_ERROR }]).text, /1 not sent, broker offline, none denied/);
  assert.equal(BATCH_MAX, 100);
});

test("the bell shows the push state and one tap does the matching thing", () => {
  assert.deepEqual(["on", "off", "blocked", "ios-tab", "unsupported", "loading"].map((k) => bellTap(k)), ["disable", "enable", "explain", "home-screen", "explain", "wait"]);
  assert.deepEqual([bellView("off").icon, bellView("off").pressed, bellView("on").pressed, bellView("on").tone], ["bell", false, true, "phos"]);
  assert.deepEqual([bellView("blocked").icon, bellView("blocked").tone], ["bell-slash", "fail"]);
  assert.equal(bellView("ios-tab").icon, "bell-slash");
  assert.equal(bellView("nonsense").icon, "bell");
  const ready = { supported: true, ios: false, standalone: false, permission: "default", serverEnabled: true, subscribed: false };
  assert.equal(pushPhase(ready).kind, "off");
  assert.equal(pushPhase({ ...ready, permission: "denied" }).kind, "blocked");
  assert.equal(pushPhase({ ...ready, serverEnabled: false }).kind, "blocked");
  assert.equal(pushPhase({ ...ready, supported: false, ios: true }).kind, "ios-tab");
  assert.equal(pushPhase({ ...ready, supported: false, ios: true, standalone: true }).kind, "unsupported");
  assert.equal(pushPhase({ ...ready, swFailed: true }).kind, "unsupported");
});

test("the live dot reads reconnecting before broker offline before live", () => {
  assert.deepEqual(liveState({ stream: false, connected: true }), { tone: "flake", text: "reconnecting" });
  assert.deepEqual(liveState({ stream: true, connected: false }), { tone: "fail", text: "broker offline" });
  assert.deepEqual(liveState({ stream: true, connected: true }), { tone: "pass", text: "live" });
});

test("relative time reads now, minutes, hours and days", () => {
  const now = Date.parse("2026-10-18T12:00:00Z");
  assert.equal(relTime("2026-10-18T11:59:30Z", now), "now");
  assert.equal(relTime("2026-10-18T11:58:00Z", now), "2m");
  assert.equal(relTime("2026-10-18T09:00:00Z", now), "3h");
  assert.equal(relTime(now - 3 * 86_400_000, now), "3d");
  assert.equal(relTime("2026-10-18T12:05:00Z", now), "now");
  assert.equal(relTime("not a time", now), "");
});

const panes = [
  { machine: "", workspace: "the-broker", pane: "w1:p2", agent: "broker-approve", state: "blocked", title: "approve TUI" },
  { machine: "", workspace: "Widget", pane: "w1:p1", agent: "claude", state: "idle", title: "docs" },
  { machine: "", workspace: "Payment PCI", pane: "w2:p1", agent: "claude", state: "blocked", title: "evidence" },
  { machine: "agent", workspace: "random-stuff", pane: "w4:p1", agent: "grok", state: "done", title: "" },
  { machine: "agent", workspace: "Spotifast (bramley)", pane: "w3:p1", agent: "codex", state: "working", title: "rebase" },
];

test("sessions group by machine with local first, sort blocked then working then idle then done, and the approval pane goes last", () => {
  const groups = sessionGroups({ panes, errors: [{ machine: "studio", error: "refused" }] });
  assert.deepEqual(groups.map((g) => g.title), ["LOCAL · this box", "AGENT", "STUDIO"]);
  assert.deepEqual(groups[0].rows.map((p) => p.workspace), ["Payment PCI", "Widget", "the-broker"]);
  assert.deepEqual(groups[1].rows.map((p) => p.workspace), ["Spotifast (bramley)", "random-stuff"]);
  assert.equal(groups[2].error, "refused");
  assert.deepEqual(groups[2].rows, []);
  assert.deepEqual(flatSessions({ panes, errors: [] }).map((p) => p.pane), ["w2:p1", "w1:p1", "w1:p2", "w3:p1", "w4:p1"]);
  assert.deepEqual(sessionGroups({ panes: [], errors: [] }), []);
});

test("the workspace label is the headline and the pane title comes next", () => {
  assert.deepEqual(sessionHeadline(panes[1]), { name: "Widget", sub: "docs" });
  assert.deepEqual(sessionHeadline(panes[3]), { name: "random-stuff", sub: "" });
  assert.deepEqual(sessionHeadline({ workspace: "", title: "only a title", pane: "w9:p1" }), { name: "only a title", sub: "" });
  assert.deepEqual(sessionHeadline({ workspace: "", title: "", pane: "w9:p1" }), { name: "w9:p1", sub: "" });
  assert.deepEqual(["blocked", "working", "idle", "done", "odd"].map(stateWord), ["needs you", "working", "idle", "done", "unknown"]);
});

test("a session detail lists all-session grants and the grants pinned to the session a pending request names", () => {
  const grants = [
    { id: "a", pinned: false, sessionLabel: "", expiresAt: null },
    { id: "b", pinned: true, sessionLabel: "agent-main·4f2a91", expiresAt: 900 },
    { id: "c", pinned: true, sessionLabel: "other", expiresAt: 900 },
    { id: "d", pinned: true, sessionLabel: "agent-main·4f2a91", expiresAt: 5 },
    { id: "e", pinned: true, sessionLabel: "agent-main·4f2a91", expiresAt: 900, ended: true },
  ];
  const got = paneGrants(grants, "agent-main·4f2a91", 100);
  assert.deepEqual(got.everywhere.map((g) => g.id), ["a"]);
  assert.deepEqual(got.pinned.map((g) => g.id), ["b"]);
  assert.deepEqual(paneGrants(grants, "", 100).pinned, []);
});

test("credentials typed as a comma list become names and short clocks read minutes and seconds", () => {
  assert.deepEqual(splitCreds(" GH_TOKEN, ,PGPASSWORD ,"), ["GH_TOKEN", "PGPASSWORD"]);
  assert.deepEqual(splitCreds(""), []);
  assert.equal(shortClock(155_000), "2m35s");
  assert.equal(shortClock(9_000), "9s");
});

test("Create stays off until the preview of exactly this pattern is on screen, and a tap before that only asks for the preview", () => {
  const ready = { summary: "Auto-approve `ls`.", refused: false, frozen: false, pattern: "ls" };
  assert.equal(createReady(ready), true);
  assert.equal(createReady({ ...ready, summary: "" }), false);
  assert.equal(createReady({ ...ready, refused: true }), false);
  assert.equal(createReady({ ...ready, frozen: true }), false);
  assert.equal(createReady({ ...ready, pattern: "   " }), false);
  assert.equal(createReady({ ...ready, prefill: "ls", prefillNote: "" }), true);
  assert.equal(submitStep({ summary: "" }), "preview");
  assert.equal(submitStep({ summary: "Auto-approve `ls`." }), "send");
});

test("Create stays off while the pattern is still the prefill the broker cannot store, and comes back once it is edited", () => {
  const ready = { summary: "Auto-approve `echo \"a b\"`.", refused: false, frozen: false, pattern: 'echo "a b"', prefill: 'echo "a b"', prefillNote: "token 2 has a line break" };
  assert.equal(createReady(ready), false);
  assert.equal(createReady({ ...ready, pattern: "echo *" }), true);
  assert.equal(createReady({ ...ready, prefillNote: "" }), true);
});

test("bypass offers no infinity chip and refuses an indefinite or blank duration before the broker does", () => {
  assert.deepEqual(BYPASS_CHIPS.map((c) => c.label), ["15m", "1h", "8h", "today"]);
  assert.ok(DURATION_CHIPS.some((c) => c.wire === "indefinite"));
  assert.match(bypassDurationError("indefinite"), /indefinite/);
  assert.match(bypassDurationError(" ∞ "), /indefinite/);
  assert.match(bypassDurationError(""), /Choose/);
  assert.equal(bypassDurationError("15m"), "");
  assert.equal(bypassDurationError("90m"), "");
});

test("durations parse like the server and extend says when it would shorten a grant", () => {
  const now = Date.parse("2026-10-18T20:00:00");
  assert.equal(durationMs("15m", now), 900_000);
  assert.equal(durationMs("1h", now), 3_600_000);
  assert.equal(durationMs("90m", now), 5_400_000);
  assert.equal(durationMs("2d", now), 172_800_000);
  assert.equal(durationMs("5000", now), 5000);
  assert.equal(durationMs("indefinite", now), Infinity);
  assert.equal(durationMs("until-midnight", now), 4 * 3_600_000);
  for (const bad of ["", "0", "0m", "soon", "-5m", "1.5h"]) assert.equal(durationMs(bad, now), null, bad);
  const grant = { expiresAt: now + 7 * 3_600_000 + 50 * 60_000 };
  const shorter = extendPlan(grant, "15m", now);
  assert.deepEqual([shorter.shorter, shorter.label, shorter.note], [true, "Shorten to 15m", "now 7h 50m left → 15m from now (shorter)"]);
  assert.deepEqual([extendPlan(grant, "8h", now).shorter, extendPlan(grant, "8h", now).label], [false, "Extend"]);
  assert.equal(extendPlan(grant, "indefinite", now).shorter, false);
  const forever = { expiresAt: null };
  assert.equal(extendPlan(forever, "8h", now).note, "now ∞ left → 8h from now (shorter)");
  assert.equal(extendPlan(forever, "indefinite", now).shorter, false);
  assert.equal(extendPlan(forever, "until-midnight", now).label, "Shorten to today");
  assert.equal(extendPlan(grant, "soon", now).valid, false);
});

test("a refusal is placed on the pattern, on the credential fields, or shown as a general error", () => {
  assert.equal(refusalKind("pattern opens canary: cat ~/.ssh/id_ed25519 (git *)"), "pattern");
  assert.equal(refusalKind("pattern does not match the pending request it was made from"), "pattern");
  assert.equal(refusalKind("note is longer than 200 characters"), "pattern");
  assert.equal(refusalKind("AWS profile 'x' is not permitted by policy"), "context");
  assert.equal(refusalKind("unknown credential FOO"), "context");
  assert.equal(refusalKind("something else went wrong"), "general");
});

test("a client error carries each gesture probe field only when it is well formed", () => {
  const err = new Error("m");
  const good = { elapsedMs: 37.4, hasFocus: false, visibility: "hidden", activeTag: "TEXTAREA", userActivation: true, fallback: "continue" };
  assert.deepEqual(clientErrorBody("input", err, true, "tap", good), { phase: "input", name: "Error", message: "m", prefetched: true, via: "tap", elapsedMs: 37, hasFocus: false, visibility: "hidden", activeTag: "TEXTAREA", userActivation: true, fallback: "continue" });
  const bad = { elapsedMs: -1, hasFocus: "yes", visibility: "prerender", activeTag: "textarea", userActivation: 1, fallback: "tap" };
  assert.deepEqual(Object.keys(clientErrorBody("input", err, true, "tap", bad)), ["phase", "name", "message", "prefetched", "via"]);
  for (const elapsedMs of [600001, NaN, Infinity, "5", null]) assert.equal("elapsedMs" in clientErrorBody("input", err, true, "tap", { elapsedMs }), false, String(elapsedMs));
  for (const activeTag of ["A1", "ABCDEFGHIJKLMNOPQ", "MY-EL", "", 5]) assert.equal("activeTag" in clientErrorBody("input", err, true, "tap", { activeTag }), false, String(activeTag));
  assert.equal(clientErrorBody("input", err, true, "tap", { elapsedMs: 600000, activeTag: "ABCDEFGHIJKLMNOP" }).elapsedMs, 600000);
  assert.equal(clientErrorBody("input", err, true, "tap", { elapsedMs: 0 }).elapsedMs, 0);
});

test("the gesture probe snapshots the page at the call and measures the time to the rejection", () => {
  let now = 1000;
  const doc = { hasFocus: () => true, visibilityState: "visible", activeElement: { tagName: "textarea" } };
  const finish = gestureProbe(doc, { userActivation: { isActive: false } }, () => now);
  doc.activeElement = { tagName: "BODY" };
  now = 1042;
  assert.deepEqual(finish(), { hasFocus: true, visibility: "visible", activeTag: "TEXTAREA", userActivation: false, elapsedMs: 42 });
});

test("the gesture probe survives a missing document, element or userActivation", () => {
  assert.deepEqual(gestureProbe(undefined, undefined, () => 5)(), { hasFocus: undefined, visibility: undefined, activeTag: undefined, userActivation: undefined, elapsedMs: 0 });
  assert.equal(gestureProbe({ activeElement: null }, {})().activeTag, undefined);
});

test("only a NotAllowedError under 500ms counts as a refusal before any prompt", () => {
  const denied = Object.assign(new Error("x"), { name: "NotAllowedError" });
  assert.equal(FAST_REFUSAL_MS, 500);
  assert.equal(isFastRefusal(denied, 0), true);
  assert.equal(isFastRefusal(denied, 499), true);
  assert.equal(isFastRefusal(denied, 500), false);
  assert.equal(isFastRefusal(Object.assign(new Error("x"), { name: "AbortError" }), 1), false);
  assert.equal(isFastRefusal(null, 1), false);
});

test("releaseFocus blurs the focused element but leaves the body and a missing document alone", () => {
  let blurred = 0;
  const body = { blur: () => blurred++ };
  releaseFocus({ body, activeElement: body });
  releaseFocus({ body, activeElement: null });
  releaseFocus(undefined);
  releaseFocus({ body, activeElement: {} });
  assert.equal(blurred, 0);
  releaseFocus({ body, activeElement: { blur: () => blurred++ } });
  assert.equal(blurred, 1);
});

test("a fast refusal on the tap falls back to the Continue prompt exactly once", async () => {
  const seen = [];
  const refusal = new Error("fast");
  const get = (options, via) => (seen.push(via), via === "tap" ? Promise.reject(refusal) : Promise.resolve("cred"));
  const result = await gestureCredential({ ready: {}, load: () => Promise.resolve({}), askContinue: (run) => run(), get, shouldFallback: (err) => err === refusal });
  assert.equal(result, "cred");
  assert.deepEqual(seen, ["tap", "continue"]);
  await assert.rejects(gestureCredential({ ready: {}, load: () => Promise.resolve({}), askContinue: () => assert.fail("no prompt"), get: () => Promise.reject(refusal) }), refusal);
});

test("commandParts keeps every flag whole and every space where it was", () => {
  const parts = commandParts("git -C  /srv/acme-api fetch --all --prune");
  assert.equal(parts.map((p) => p.text).join(""), "git -C  /srv/acme-api fetch --all --prune");
  assert.deepEqual(parts.filter((p) => p.kind === "arg").map((p) => p.text), ["git", "-C", "/srv/acme-api", "fetch", "--all", "--prune"]);
  assert.deepEqual(parts.filter((p) => p.kind === "space").map((p) => p.text), [" ", "  ", " ", " ", " "]);
  for (const p of parts.filter((x) => x.kind === "arg")) assert.deepEqual(p.pieces, [p.text]);
});

test("commandParts offers slash break points only inside long arguments", () => {
  const path = "./deploy/overlays/staging/api-deployment.yaml";
  assert.ok(path.length > LONG_ARG);
  const [arg] = commandParts(path);
  assert.deepEqual(arg.pieces, ["./", "deploy/", "overlays/", "staging/", "api-deployment.yaml"]);
  assert.equal(arg.pieces.join(""), path);
  assert.deepEqual(commandParts("/srv/a/b")[0].pieces, ["/srv/a/b"]);
});

test("commandParts handles empty input and newlines", () => {
  assert.deepEqual(commandParts(""), []);
  const parts = commandParts("echo a\nb");
  assert.deepEqual(parts.map((p) => p.kind), ["arg", "space", "arg", "space", "arg"]);
});
