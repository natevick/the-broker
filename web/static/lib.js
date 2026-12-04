export function clockText(ms) {
  const total = Math.max(0, Math.floor(ms / 1000));
  return `${Math.floor(total / 60)}:${String(total % 60).padStart(2, "0")}`;
}

export function countdownFraction(nowMs, expiresAt, timeoutMs) {
  if (!(timeoutMs > 0) || !(expiresAt > 0)) return 0;
  const remain = expiresAt - nowMs;
  if (remain <= 0) return 0;
  return Math.min(1, remain / timeoutMs);
}

export function modeStripLabel(name, expiresAt, nowMs) {
  switch (name) {
    case "lockdown":
      return { text: "LOCKDOWN", tone: "fail" };
    case "bypass": {
      if (expiresAt === null || expiresAt === undefined) return { text: "BYPASS", tone: "flake" };
      const left = expiresAt - nowMs;
      if (left <= 0) return { text: "NORMAL", tone: "ink" };
      return { text: `BYPASS ${clockText(left)}`, tone: "flake" };
    }
    case "normal":
      return { text: "NORMAL", tone: "ink" };
    case "":
    case undefined:
    case null:
      return { text: "…", tone: "dim" };
    default:
      return { text: String(name).toUpperCase(), tone: "dim" };
  }
}

export const SOON_MS = 300_000;

export function longClock(ms) {
  const mins = Math.floor(Math.max(0, ms) / 60_000);
  if (mins < 60) return clockText(ms);
  const hours = Math.floor(mins / 60);
  if (hours < 48) return `${hours}h ${String(mins % 60).padStart(2, "0")}m`;
  return `${Math.floor(hours / 24)}d ${hours % 24}h`;
}

export function grantClock(expiresAt, nowMs) {
  if (expiresAt === null || expiresAt === undefined) return { text: "∞", tone: "flake" };
  const left = expiresAt - nowMs;
  if (left <= 0) return { text: "ended", tone: "dim" };
  return { text: longClock(left), tone: left < SOON_MS ? "fail" : "flake" };
}

export function grantExpiry(expiresAt, nowMs) {
  return grantClock(expiresAt, nowMs).text;
}

export function grantLive(g, nowMs) {
  return !g.ended && (g.expiresAt === null || g.expiresAt > nowMs);
}

export function activeGrantCount(grants, nowMs) {
  return grants.filter((g) => grantLive(g, nowMs)).length;
}

export function splitGrants(grants, nowMs) {
  return { active: grants.filter((g) => grantLive(g, nowMs)), inactive: grants.filter((g) => !grantLive(g, nowMs)) };
}

export const DURATION_CHIPS = Object.freeze([
  { label: "15m", wire: "15m" },
  { label: "1h", wire: "1h" },
  { label: "8h", wire: "8h" },
  { label: "today", wire: "until-midnight" },
  { label: "∞", wire: "indefinite" },
]);

export const BYPASS_CHIPS = Object.freeze(DURATION_CHIPS.filter((c) => c.wire !== "indefinite"));

export function bypassDurationError(value) {
  const text = String(value).trim();
  if (text === "") return "Choose how long bypass lasts.";
  if (text === "indefinite" || text === "∞") return "Bypass cannot be indefinite. Choose a duration.";
  return "";
}

const UNIT_MS = Object.freeze({ ms: 1, s: 1000, m: 60_000, h: 3_600_000, d: 86_400_000 });

export function durationMs(value, nowMs) {
  const text = String(value).trim();
  if (text === "indefinite") return Infinity;
  if (text === "until-midnight") {
    const midnight = new Date(nowMs);
    midnight.setHours(24, 0, 0, 0);
    return midnight.getTime() - nowMs;
  }
  if (/^[0-9]+$/.test(text)) return Number(text) > 0 ? Number(text) : null;
  const m = /^([0-9]+)(ms|s|m|h|d)$/.exec(text);
  return m && Number(m[1]) > 0 ? Number(m[1]) * UNIT_MS[m[2]] : null;
}

export function spanText(ms) {
  if (ms < 60_000) return `${Math.max(0, Math.floor(ms / 1000))}s`;
  if (ms < 3_600_000) return `${Math.floor(ms / 60_000)}m`;
  if (ms % 3_600_000 === 0 && ms < 48 * 3_600_000) return `${ms / 3_600_000}h`;
  return longClock(ms);
}

export function extendPlan(grant, value, nowMs) {
  const ms = durationMs(value, nowMs);
  if (ms === null) return { valid: false, shorter: false, label: "Extend", note: "" };
  const current = grant.expiresAt === null ? Infinity : grant.expiresAt - nowMs;
  const shorter = ms < current;
  const newText = ms === Infinity ? "∞" : spanText(ms);
  const nowText = current === Infinity ? "∞" : spanText(current);
  return {
    valid: true,
    shorter,
    label: shorter ? `Shorten to ${value === "until-midnight" ? "today" : value === "indefinite" ? "∞" : value}` : "Extend",
    note: shorter ? `now ${nowText} left → ${newText} from now (shorter)` : "",
  };
}

export function refusalKind(message) {
  const text = String(message).toLowerCase();
  if (/canary|pattern|match|wildcard|note|text|character/.test(text)) return "pattern";
  if (/aws|profile|cred|account|role/.test(text)) return "context";
  return "general";
}

export function createReady({ summary, refused, frozen, pattern, prefill, prefillNote }) {
  const unedited = Boolean(prefillNote) && pattern === prefill;
  return summary !== "" && !refused && !frozen && pattern.trim() !== "" && !unedited;
}

export function submitStep(editor) {
  return editor.summary === "" ? "preview" : "send";
}

export function durationChip(value) {
  const found = DURATION_CHIPS.find((c) => c.wire === String(value).trim());
  return found ? found.label : "custom";
}

export const ACTIVITY_FILTERS = Object.freeze([
  { id: "all", label: "All" },
  { id: "alerts", label: "Alerts" },
  { id: "allowed", label: "Allowed" },
  { id: "denied", label: "Denied" },
  { id: "grants", label: "Grants" },
  { id: "timeouts", label: "Timeouts" },
  { id: "repeats", label: "Repeats" },
]);

const ACTIVITY_KINDS = Object.freeze({
  allowed: (k) => k === "allow" || k === "approved",
  denied: (k) => k === "deny" || k === "denied" || k === "lockdown",
  grants: (k) => k.startsWith("grant-"),
  timeouts: (k) => k === "timeout",
});

export function filterActivity(rows, filter) {
  const query = (filter.q || "").trim().toLowerCase();
  const kindOk = Object.hasOwn(ACTIVITY_KINDS, filter.kind) ? ACTIVITY_KINDS[filter.kind] : () => true;
  return rows.filter((row) => {
    if (row.raw) return filter.kind === "all" || !filter.kind ? query === "" || row.raw.toLowerCase().includes(query) : false;
    if (!kindOk(row.kind || "")) return false;
    if (query === "") return true;
    return [row.command, row.decision, row.session, row.sessionId, row.grantId].some((field) => (field || "").toLowerCase().includes(query));
  });
}

const STATE_RANK = Object.freeze({ blocked: 0, working: 1, idle: 2, done: 3 });

export function sessionGroups(data, approvalAgent = "broker-approve") {
  const order = [];
  const seen = new Set();
  const note = (machine) => {
    if (!seen.has(machine)) {
      seen.add(machine);
      order.push(machine);
    }
  };
  note("");
  for (const p of data.panes) note(p.machine);
  for (const e of data.errors) note(e.machine);
  const rank = (p) => (p.agent === approvalAgent ? 9 : Object.hasOwn(STATE_RANK, p.state) ? STATE_RANK[p.state] : 4);
  return order
    .map((machine) => ({
      machine,
      title: machine === "" ? "LOCAL · this box" : machine.toUpperCase(),
      error: (data.errors.find((e) => e.machine === machine) || {}).error || "",
      rows: data.panes
        .filter((p) => p.machine === machine)
        .map((p, i) => ({ p, i }))
        .sort((a, b) => rank(a.p) - rank(b.p) || a.i - b.i)
        .map((x) => x.p),
    }))
    .filter((g) => g.rows.length > 0 || g.error !== "");
}

export function sessionHeadline(p) {
  const name = p.workspace || p.title || p.pane;
  return { name, sub: p.workspace && p.title ? p.title : "" };
}

export const STATE_WORDS = Object.freeze({ blocked: "needs you", working: "working", idle: "idle", done: "done" });

export function stateWord(state) {
  return Object.hasOwn(STATE_WORDS, state) ? STATE_WORDS[state] : "unknown";
}

export function paneGrants(grants, label, nowMs) {
  const live = grants.filter((g) => grantLive(g, nowMs));
  return { everywhere: live.filter((g) => !g.pinned), pinned: label === "" ? [] : live.filter((g) => g.pinned && g.sessionLabel === label) };
}

export function shortClock(ms) {
  const total = Math.max(0, Math.floor(ms / 1000));
  return total >= 60 ? `${Math.floor(total / 60)}m${String(total % 60).padStart(2, "0")}s` : `${total}s`;
}

export function bytesToB64url(buffer) {
  const bytes = new Uint8Array(buffer);
  let binary = "";
  for (const b of bytes) binary += String.fromCharCode(b);
  return btoa(binary).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

export function b64urlToBytes(text) {
  const padded = text.replace(/-/g, "+").replace(/_/g, "/") + "=".repeat((4 - (text.length % 4)) % 4);
  const binary = atob(padded);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  return bytes.buffer;
}

export const SETTLE_MS = 400;

export function layoutKey(pending) {
  return pending.map((p) => `${p.id}:${p.fingerprint}`).join(",");
}

export function tapBlock({ stream, connected, nowMs, quietUntil }) {
  if (!stream || !connected) return "offline";
  if (nowMs < quietUntil) return "settling";
  return "";
}

export function pruneExpired(pending, nowMs) {
  return pending.filter((p) => !(p.expiresAt > 0 && p.expiresAt < nowMs));
}

export function reselect(oldPending, newPending, selectedIndex) {
  const was = oldPending[selectedIndex];
  // Nothing selected: pick the first card only when the queue was empty before. A
  // selection cleared because its request vanished stays cleared until `j` picks again.
  if (was === undefined) return oldPending.length === 0 && newPending.length > 0 ? 0 : -1;
  return newPending.findIndex((p) => p.id === was.id);
}

export function queueChange(prev, nextPending, nowMs) {
  const key = layoutKey(nextPending);
  const selected = reselect(prev.pending, nextPending, prev.selected);
  if (key === prev.layoutKey) return { selected, layoutKey: key, quietUntil: prev.quietUntil, changed: false };
  return { selected, layoutKey: key, quietUntil: nowMs + SETTLE_MS, changed: true };
}

export function validSelection(id) {
  return typeof id === "string" && /^[A-Za-z0-9_-]{1,32}$/.test(id) ? id : "";
}

export function selectionFromSearch(search) {
  return validSelection(new URLSearchParams(search).get("select"));
}

export const SW_READY_MS = 5000;

export function withTimeout(promise, ms, schedule = setTimeout, cancel = clearTimeout) {
  let timer;
  const expiry = new Promise((_, reject) => {
    timer = schedule(() => reject(new Error("timed out")), ms);
  });
  return Promise.race([promise, expiry]).finally(() => cancel(timer));
}

export function pushPhase({ supported, ios, standalone, permission, serverEnabled, subscribed, swFailed }) {
  if (swFailed) return { kind: "unsupported", text: "This browser cannot receive push notifications: its service worker did not start.", canEnable: false, canDisable: false };
  if (!supported) {
    if (ios && !standalone) {
      return { kind: "ios-tab", text: "On iPhone and iPad, notifications need the app on the Home Screen. Tap Share, then Add to Home Screen, and open it from the new icon.", canEnable: false, canDisable: false };
    }
    return { kind: "unsupported", text: "This browser cannot receive push notifications.", canEnable: false, canDisable: false };
  }
  if (!serverEnabled) return { kind: "blocked", text: "Push is not enabled on the server. Check BROKER_WEB_VAPID_SUBJECT and restart broker-web.", canEnable: false, canDisable: subscribed };
  if (permission === "denied") return { kind: "blocked", text: "Notifications are blocked for this site. Allow them in the browser settings.", canEnable: false, canDisable: subscribed };
  if (subscribed && permission === "granted") return { kind: "on", text: "Notifications are on for this device.", canEnable: false, canDisable: true };
  return { kind: "off", text: "Notifications are off for this device.", canEnable: true, canDisable: false };
}

const BELLS = Object.freeze({
  on: { icon: "bell", tone: "phos", pressed: true, label: "Notifications on. Tap to turn off." },
  off: { icon: "bell", tone: "dim", pressed: false, label: "Notifications off. Tap to turn on." },
  blocked: { icon: "bell-slash", tone: "fail", pressed: false, label: "Notifications blocked. Tap for help." },
  "ios-tab": { icon: "bell-slash", tone: "flake", pressed: false, label: "Notifications need the Home Screen app. Tap for help." },
  unsupported: { icon: "bell-slash", tone: "dim", pressed: false, label: "Notifications are not available here. Tap for help." },
});

export function bellView(kind) {
  return Object.hasOwn(BELLS, kind) ? BELLS[kind] : { icon: "bell", tone: "dim", pressed: false, label: "Checking notifications" };
}

export function bellTap(kind) {
  switch (kind) {
    case "on":
      return "disable";
    case "off":
      return "enable";
    case "ios-tab":
      return "home-screen";
    case "blocked":
    case "unsupported":
      return "explain";
    default:
      return "wait";
  }
}

export function liveState({ stream, connected }) {
  if (!stream) return { tone: "flake", text: "reconnecting" };
  if (!connected) return { tone: "fail", text: "broker offline" };
  return { tone: "pass", text: "live" };
}

export const OPTIONS_MAX_AGE_MS = 100_000;
export const LOGIN_PREFETCH_MS = 90_000;
export const CEREMONY_GONE = "ceremony expired or unknown";

export function prefetcher(fetchFn, { now = Date.now, maxAgeMs = OPTIONS_MAX_AGE_MS } = {}) {
  let slot = null;
  let epoch = 0;
  const startedAt = new WeakMap();
  const fresh = (entry) => now() - entry.at < maxAgeMs;
  return {
    start(key, force = false) {
      if (!force && slot && slot.key === key && fresh(slot)) return slot.promise;
      const keepsCurrent = force && slot !== null && slot.key === key && slot.done && fresh(slot);
      const entry = { key, at: now(), done: false, value: undefined, promise: null, epoch };
      entry.promise = (async () => fetchFn(key))().then((value) => {
        entry.value = value;
        entry.done = true;
        if (value !== null && typeof value === "object") startedAt.set(value, entry.at);
        if (keepsCurrent && entry.epoch === epoch && (slot === null || slot.key === key)) slot = entry;
        return value;
      });
      entry.promise.catch(() => {
        if (slot === entry) slot = null;
      });
      if (!keepsCurrent) slot = entry;
      return entry.promise;
    },
    peek(key) {
      return slot && slot.key === key && slot.done && fresh(slot) ? slot.value : undefined;
    },
    consume(key) {
      if (slot && slot.key === key) slot = null;
    },
    ageOf(value) {
      return startedAt.has(value) ? now() - startedAt.get(value) : undefined;
    },
    clear() {
      slot = null;
      epoch += 1;
    },
  };
}

export class GestureCancelled extends Error {
  constructor() {
    super("Cancelled.");
    this.name = "GestureCancelled";
  }
}

const attempt = (fn) => new Promise((resolve) => resolve(fn()));

export const RETRY_COPY = Object.freeze({ title: "Passkey didn't work", label: "Try again" });
const CONTINUE_COPY = Object.freeze({ title: "Confirm with Face ID", label: "Continue" });

export function gestureCredential({ ready, load, askContinue, get, shouldFallback, shouldRetry }) {
  const retryAfter = (err) => (shouldRetry && shouldRetry(err) ? viaRetry() : Promise.reject(err));
  const viaContinue = () => load().then((options) => askContinue(() => get(options, "continue"))).catch(retryAfter);
  const viaRetry = () => load().then((options) => askContinue(() => get(options, "retry"), RETRY_COPY)).catch(retryAfter);
  if (ready === undefined) return viaContinue();
  return attempt(() => get(ready, "tap")).catch((err) => (shouldFallback && shouldFallback(err) ? viaContinue() : retryAfter(err)));
}

export const FAST_REFUSAL_MS = 500;
export const ELAPSED_MAX_MS = 600_000;
export const ALLOW_COUNT_MAX = 16;

export function isFastRefusal(err, elapsedMs) {
  return Boolean(err) && err.name === "NotAllowedError" && elapsedMs < FAST_REFUSAL_MS;
}

export function gestureProbe(doc, nav, now = Date.now) {
  const startedAt = now();
  const tag = doc?.activeElement?.tagName;
  const snapshot = {
    hasFocus: typeof doc?.hasFocus === "function" ? doc.hasFocus() : undefined,
    visibility: doc?.visibilityState,
    activeTag: typeof tag === "string" ? tag.toUpperCase() : undefined,
    userActivation: nav?.userActivation?.isActive,
  };
  return () => ({ ...snapshot, elapsedMs: now() - startedAt });
}

export function allowCredentialsShape(publicKey) {
  const allowed = Array.isArray(publicKey?.allowCredentials) ? publicKey.allowCredentials : [];
  return { allowCount: allowed.length, allowTransports: allowed.some((c) => Array.isArray(c?.transports) && c.transports.length > 0) };
}

export function releaseFocus(doc) {
  const el = doc?.activeElement;
  if (el && el !== doc.body && typeof el.blur === "function") el.blur();
}

export function continuePrompt(show) {
  return (run, { title, label } = CONTINUE_COPY) =>
    new Promise((resolve, reject) => {
      show({ title, buttons: [{ label, value: true, tone: "phos", onPick: () => resolve(attempt(run)) }] }).then((picked) => {
        if (picked !== true) reject(new GestureCancelled());
      });
    });
}

export function warmsInput({ mode, ended, destroyed, granted }) {
  return !destroyed && !ended && !granted && mode === "view";
}

export function keepAlive(refresh, { doc, intervalMs = LOGIN_PREFETCH_MS, setTimer = setInterval, clearTimer = clearInterval }) {
  let timer = null;
  const tick = () => {
    if (!doc.hidden) refresh(true);
  };
  return {
    start() {
      if (!doc.hidden) refresh(false);
      if (timer !== null) return;
      timer = setTimer(tick, intervalMs);
      doc.addEventListener("visibilitychange", tick);
    },
    stop() {
      if (timer === null) return;
      clearTimer(timer);
      timer = null;
      doc.removeEventListener("visibilitychange", tick);
    },
  };
}

const PASSKEY_MESSAGES = Object.freeze({
  InvalidStateError: "This passkey cannot be used here. It may already be registered, or it was removed from this device.",
  SecurityError: "The browser refused the passkey for this address. Open the app from its own https address.",
  AbortError: "The passkey check was interrupted. Tap again.",
});

export function passkeyMessage(err, phase = "terminal") {
  const name = err && err.name;
  if (name === "NotAllowedError") return `Face ID was cancelled or timed out. Tap ${phase === "login" ? "Unlock " : ""}again.`;
  if (Object.hasOwn(PASSKEY_MESSAGES, name)) return PASSKEY_MESSAGES[name];
  if (err && err.message === CEREMONY_GONE) return "That challenge expired. Tap again";
  return err && err.message ? err.message : "the passkey check failed";
}

export function clientErrorBody(phase, err, prefetched, via, probe = {}) {
  const body = { phase, name: String((err && err.name) || "Error").slice(0, 64), message: String((err && err.message) || "").slice(0, 200) };
  if (typeof prefetched === "boolean") body.prefetched = prefetched;
  if (via === "tap" || via === "continue" || via === "retry") body.via = via;
  const { elapsedMs, hasFocus, visibility, activeTag, userActivation, fallback, optionsAgeMs, allowCount, allowTransports } = probe;
  if (Number.isFinite(elapsedMs) && elapsedMs >= 0 && elapsedMs <= ELAPSED_MAX_MS) body.elapsedMs = Math.round(elapsedMs);
  if (typeof hasFocus === "boolean") body.hasFocus = hasFocus;
  if (visibility === "visible" || visibility === "hidden") body.visibility = visibility;
  if (typeof activeTag === "string" && /^[A-Z]{1,16}$/.test(activeTag)) body.activeTag = activeTag;
  if (typeof userActivation === "boolean") body.userActivation = userActivation;
  if (fallback === "continue") body.fallback = fallback;
  if (Number.isFinite(optionsAgeMs) && optionsAgeMs >= 0 && optionsAgeMs <= ELAPSED_MAX_MS) body.optionsAgeMs = Math.round(optionsAgeMs);
  if (Number.isInteger(allowCount) && allowCount >= 0 && allowCount <= ALLOW_COUNT_MAX) body.allowCount = allowCount;
  if (typeof allowTransports === "boolean") body.allowTransports = allowTransports;
  return body;
}

export function viewportVars(innerHeight, vv) {
  if (!vv || vv.scale > 1) return null;
  return {
    "--vvh": `${vv.height}px`,
    "--vvtop": `${vv.offsetTop}px`,
    "--kb": `${Math.max(0, innerHeight - vv.height - vv.offsetTop)}px`,
  };
}

export const KEYBOARD_MIN_PX = 120;

export function keyboardOpen(vars) {
  return vars !== null && Number.parseFloat(vars["--kb"]) >= KEYBOARD_MIN_PX;
}

export const TABS = Object.freeze(["queue", "sessions", "grants", "activity", "settings", "chat"]);
export const TAB_LABELS = Object.freeze({ queue: "Approvals", sessions: "Sessions", grants: "Grants", activity: "Activity", settings: "Settings", chat: "Chat" });
export const TAB_ICONS = Object.freeze({ queue: "approvals", sessions: "sessions", grants: "grants", activity: "activity", settings: "settings", chat: "chat" });

export function visibleTabs(chatEnabled) {
  return TABS.filter((name) => name !== "chat" || chatEnabled);
}

export const KEY_HINTS = Object.freeze([
  { keys: "a", does: "approve" },
  { keys: "d", does: "deny" },
  { keys: "A", does: "always" },
  { keys: "g", does: "grant…" },
  { keys: "j/k", does: "move" },
  { keys: "1–6", does: "tabs" },
  { keys: "?", does: "help" },
]);

export const KEY_HELP = Object.freeze([
  ["a", "Approve the selected request"],
  ["d", "Deny the selected request"],
  ["A", "Always: shows the rule, then Enter confirms"],
  ["g", "Grant… for the selected request"],
  ["j / k", "Move the selection down or up"],
  ["Enter", "Sessions, Repeats: open the selected row"],
  ["g / J", "Repeats: grant… the selected row, or ask Jev about it"],
  ["n", "Sessions: start a new session"],
  ["1 – 6", "Approvals, Sessions, Grants, Activity, Settings, Chat (when enabled)"],
  ["h", "Terminal, view mode: scrollback history"],
  ["Esc", "Close a sheet, editor, select mode or the history"],
  ["?", "This list"],
]);

export function relTime(from, nowMs) {
  const at = typeof from === "number" ? from : Date.parse(from);
  if (!Number.isFinite(at)) return "";
  const secs = Math.max(0, Math.floor((nowMs - at) / 1000));
  if (secs < 45) return "now";
  const mins = Math.floor(secs / 60);
  if (mins < 60) return `${Math.max(1, mins)}m`;
  const hours = Math.floor(mins / 60);
  if (hours < 24) return `${hours}h`;
  return `${Math.floor(hours / 24)}d`;
}

export const STATUS_CHIPS = Object.freeze({
  verified: { text: "✓ verified", tone: "ok" },
  unverified: { text: "? unverified", tone: "warn" },
  mismatch: { text: "✗ ID mismatch", tone: "bad" },
});

export const NAME_MAX = 48;

export function capName(name, max = NAME_MAX) {
  const chars = Array.from(name);
  return chars.length > max ? `${chars.slice(0, max - 1).join("")}…` : name;
}

export function sessionChips(session) {
  if (!session) return null;
  const status = Object.hasOwn(STATUS_CHIPS, session.status) ? STATUS_CHIPS[session.status] : STATUS_CHIPS.unverified;
  const claimed = session.nameSource === "pane" || session.nameSource === "claims";
  return { name: capName(session.name || "unknown session"), claimed, status, id: session.id || "", claims: session.claims || "", pane: session.pane || "" };
}

export function sessionLine(view) {
  return ["session", view.id || "unknown", ...(view.claims && view.name !== view.claims ? [`claims ${view.claims}`] : []), ...(view.pane ? [`pane ${view.pane}`] : [])];
}

export function alwaysSheet(req) {
  if (!req.allowAlways || !req.allowAlwaysRule) return null;
  return { title: "Always allow", body: `Allow Always installs: ${req.allowAlwaysRule}`, label: "Always allow" };
}

export function alwaysRefusal(req) {
  return req.allowAlways && !req.allowAlwaysRule && req.allowAlwaysNote ? req.allowAlwaysNote : "";
}

export function alwaysToast(req) {
  return `approved · Always rule requested: ${req.allowAlwaysRule}`;
}

export const BATCH_MAX = 100;
export const OFFLINE_ERROR = "broker is not connected";

export function enterAction({ armed, focusMoved, elapsedMs, repeat }) {
  if (!armed || repeat || elapsedMs < ENTER_GUARD_MS) return "ignore";
  return focusMoved ? "native" : "confirm";
}

export const ENTER_GUARD_MS = 300;

export function batchItems(pending, ids) {
  return pending.filter((p) => ids.has(p.id)).map((p) => ({ id: p.id, fingerprint: p.fingerprint }));
}

export function batchSelection(select, change) {
  return change.changed ? { ...select, ids: new Set() } : select;
}

export function batchOutcome(results) {
  const denied = results.filter((r) => r.ok).map((r) => r.id);
  const kept = results.filter((r) => !r.ok);
  const offline = kept.filter((r) => r.error === OFFLINE_ERROR).length;
  const changed = kept.length - offline;
  const parts = [];
  if (changed > 0) parts.push(`${changed} changed or gone`);
  if (offline > 0) parts.push(`${offline} not sent, broker offline`);
  if (kept.length === 0) return { denied, kept, text: `${denied.length} denied`, tone: "fail" };
  if (denied.length === 0) return { denied, kept, text: `${parts.join(", ")}, none denied. Look again.`, tone: "flake" };
  return { denied, kept, text: `${denied.length} denied, ${parts.join(", ")} and not denied`, tone: "flake" };
}

export const TOMBSTONE_MS = 1500;
export const URGENT_MS = 30_000;
export const MOVED_MS = 1000;
export const STREAM_SILENT_MS = 35_000;
export const DECIDE_HINT = "approve is a, deny is d";
export const MOVED_TEXT = "That request just moved. Look again.";
export const SCROLLED_TEXT = "Scrolled to that request. Check it, then press again.";

export function trackMoves(prevTops, nextTops, movedAt, nowMs) {
  const out = {};
  for (const [id, top] of Object.entries(nextTops)) {
    if (Object.hasOwn(prevTops, id) && prevTops[id] !== top) out[id] = nowMs;
    else if (Object.hasOwn(movedAt, id)) out[id] = movedAt[id];
  }
  return out;
}

export function movedBlock(movedAt, id, nowMs) {
  return Object.hasOwn(movedAt, id) && nowMs - movedAt[id] < MOVED_MS;
}

export function tombstoneVerb(req, intent, nowMs) {
  if (intent) return intent;
  if (req.expiresAt > 0 && req.expiresAt - nowMs < 2000) return "timed out";
  return "gone";
}

export function tombstoneText(id, verb) {
  switch (verb) {
    case "approved":
      return { text: `✓ #${id} approved`, tone: "pass" };
    case "denied":
      return { text: `✗ #${id} denied`, tone: "fail" };
    case "timed out":
      return { text: `#${id} timed out`, tone: "flake" };
    default:
      return { text: `#${id} is no longer waiting`, tone: "dim" };
  }
}

export function settleTombstones(tombstones, nowMs, nextPending) {
  const alive = (t) => nowMs - t.at < TOMBSTONE_MS && !nextPending.some((p) => p.id === t.req.id);
  const dropped = tombstones.filter((t) => !alive(t));
  const shift = (t, heightKey, indexKey) =>
    t[heightKey] === null || t[heightKey] === undefined ? t[indexKey] : t[indexKey] - dropped.filter((d) => d[heightKey] !== null && d[heightKey] !== undefined && d[indexKey] < t[indexKey]).length;
  return tombstones.filter(alive).map((t) => ({ ...t, queueIndex: shift(t, "queueHeight", "queueIndex"), dockIndex: shift(t, "dockHeight", "dockIndex") }));
}

export function openTombstones({ prevPending, nextPending, existing, geometry, intents, nowMs }) {
  const kept = settleTombstones(existing, nowMs, nextPending);
  const added = [];
  for (const req of prevPending) {
    if (nextPending.some((p) => p.id === req.id) || kept.some((t) => t.req.id === req.id)) continue;
    const seen = geometry(req.id);
    if (seen === null) continue;
    added.push({ req, verb: tombstoneVerb(req, intents.get(req.id), nowMs), at: nowMs, ...seen });
  }
  return [...kept, ...added];
}

export function withTombstones(cards, tombstones, heightKey, indexKey) {
  const items = cards.slice();
  const placed = tombstones.filter((t) => t[heightKey] !== null && t[heightKey] !== undefined).sort((a, b) => a[indexKey] - b[indexKey]);
  for (const t of placed) items.splice(Math.min(t[indexKey], items.length), 0, t);
  return items;
}

export function streamStale(lastEventAt, nowMs, limitMs = STREAM_SILENT_MS) {
  return nowMs - lastEventAt > limitMs;
}

export function fullyInView(rect, viewportHeight, insets = { top: 0, bottom: 0 }) {
  return rect.top >= insets.top && rect.bottom <= viewportHeight - insets.bottom;
}

// TABS is the shortcut order: the digits 1 to 6 index it, and nothing may
// reorder it. The phone's bottom nav is a separate list. With chat
// there is room for five slots, so Grants and Settings sit behind "more"; with
// chat off all five tabs fit and keep their old order.
export const NAV_MORE = Object.freeze(["grants", "settings"]);
export const NAV_LABELS = Object.freeze({ ...TAB_LABELS, more: "More" });
export const NAV_ICONS = Object.freeze({ ...TAB_ICONS, more: "more" });

export function navItems(chatEnabled) {
  return chatEnabled ? ["queue", "chat", "sessions", "activity", "more"] : visibleTabs(false);
}

// navKey is the slot a tab lights up: itself, or "more" when the nav has one
// and the tab lives behind it.
export function navKey(tab, items) {
  return items.includes("more") && NAV_MORE.includes(tab) ? "more" : tab;
}

// stepTab is the arrow-key step along the order on screen, the nav's or the
// tab row's. A "more" slot stands for the More tab visited last.
export function stepTab(items, tab, step, moreTab = NAV_MORE[0]) {
  const at = items.indexOf(navKey(tab, items));
  const next = items[(Math.max(0, at) + step + items.length) % items.length];
  return next === "more" ? moreTab : next;
}

// navBadge is what a slot shows. Only things to act on get one: the count of
// approvals waiting, and a dot for sessions that wait on the person or alerts
// not read yet. Grants never do: a grant that is live is not a thing to do.
export function navBadge(name, counts) {
  const n = Number(counts[name]) || 0;
  if (n <= 0) return { kind: "none", text: "", label: "" };
  switch (name) {
    case "queue":
      return { kind: "count", text: n > 9 ? "9+" : String(n), label: `${n} waiting` };
    case "sessions":
      return { kind: "dot", text: "", label: `${n} waiting for you` };
    case "activity":
      return { kind: "dot", text: "", label: n === 1 ? "1 unread alert" : `${n} unread alerts` };
    default:
      return { kind: "none", text: "", label: "" };
  }
}

export function navLabel(name, badge) {
  return badge.label === "" ? NAV_LABELS[name] : `${NAV_LABELS[name]}, ${badge.label}`;
}

// centerOffset is the scrollLeft that puts an item in the middle of a
// horizontally scrolling row, held inside what the row can scroll to.
export function centerOffset(itemLeft, itemWidth, viewWidth, contentWidth) {
  const target = itemLeft + itemWidth / 2 - viewWidth / 2;
  return Math.round(Math.min(Math.max(0, target), Math.max(0, contentWidth - viewWidth)));
}

// scrollEdges says which ends of a scrolling row are in view, so the row can
// fade the end that has more behind it.
export function scrollEdges(scrollLeft, viewWidth, contentWidth, slack = 2) {
  return { start: scrollLeft <= slack, end: scrollLeft + viewWidth >= contentWidth - slack };
}

// A command as runs of whitespace and arguments, so the card can break lines
// between arguments and keep each flag whole. A long argument carries the
// places it may break when it has to: after a slash.
export const LONG_ARG = 20;

export function commandParts(text) {
  const parts = [];
  for (const piece of String(text).split(/(\s+)/)) {
    if (piece === "") continue;
    if (/^\s+$/.test(piece)) {
      parts.push({ kind: "space", text: piece });
      continue;
    }
    const slashes = piece.length > LONG_ARG ? piece.match(/[^/]*\/|[^/]+$/g) : [piece];
    parts.push({ kind: "arg", text: piece, pieces: slashes });
  }
  return parts;
}

const FIELD_SELECTOR = 'input, textarea, select, dialog[open], [contenteditable]:not([contenteditable="false"])';

export function isFieldTarget(target) {
  if (!target || typeof target.closest !== "function") return false;
  return target.isContentEditable === true || target.closest(FIELD_SELECTOR) !== null;
}

export function isTypingTarget(target) {
  if (!target) return false;
  return target.isContentEditable === true || ["INPUT", "TEXTAREA", "SELECT"].includes(target.tagName);
}

export function keyAction(e, ctx) {
  if (e.metaKey || e.ctrlKey || e.altKey) return null;
  if (e.key === "Escape") {
    if (ctx.dialogOpen) return null;
    if (ctx.editorOpen) return { type: "closeEditor" };
    return ctx.selectMode ? { type: "endSelect" } : null;
  }
  if (ctx.dialogOpen || ctx.inField || !ctx.hasSnap) return null;
  const tabIndex = ["1", "2", "3", "4", "5", "6"].indexOf(e.key);
  if (tabIndex >= 0) return !ctx.tabs || ctx.tabs.includes(TABS[tabIndex]) ? { type: "tab", name: TABS[tabIndex] } : null;
  if (e.key === "?") return { type: "help" };
  switch (e.key) {
    case "ArrowLeft":
    case "ArrowRight":
      return ctx.onTabs ? { type: "tabStep", step: e.key === "ArrowRight" ? 1 : -1 } : null;
    case "j":
    case "ArrowDown":
      return { type: "move", step: 1 };
    case "k":
    case "ArrowUp":
      return { type: "move", step: -1 };
  }
  if (e.repeat) return null;
  const onQueue = ctx.tab === "queue";
  const deciding = onQueue && ctx.hasSelected && !ctx.editorOpen && !ctx.selectMode;
  switch (e.key) {
    case "Enter":
      if (ctx.repeats && ctx.onBody) return ctx.hasRepeat ? { type: "repeatOpen" } : null;
      return ctx.tab === "sessions" && ctx.onBody ? { type: "open" } : null;
    case "a":
      return deciding ? { type: "approve" } : null;
    case "d":
      return deciding ? { type: "deny" } : null;
    case "A":
      return deciding ? { type: "always" } : null;
    case "g":
      if (ctx.repeats) return ctx.repeatGrantable ? { type: "repeatGrant" } : null;
      return deciding && ctx.selectedGrantable ? { type: "grant" } : null;
    case "J":
      return ctx.repeats && ctx.repeatAdvisable ? { type: "repeatAdvise" } : null;
    case "n":
      if (ctx.tab === "sessions") return ctx.canStartSession ? { type: "newSession" } : null;
      return onQueue && !ctx.editorOpen && !ctx.selectMode ? { type: "hint" } : null;
    case "y":
      return onQueue && !ctx.editorOpen && !ctx.selectMode ? { type: "hint" } : null;
    default:
      return null;
  }
}

export function terminalKeyAction(e, mode) {
  if (e.ctrlKey && !e.metaKey && !e.altKey && e.key === "]") return { type: "close" };
  if (mode !== "view" || e.ctrlKey || e.metaKey || e.altKey) return null;
  if (e.key === "Escape") return { type: "close" };
  const tabIndex = ["1", "2", "3", "4", "5", "6"].indexOf(e.key);
  return tabIndex >= 0 ? { type: "closeToTab", name: TABS[tabIndex] } : null;
}

export function flatSessions(data) {
  return sessionGroups(data).flatMap((g) => g.rows);
}

export function splitCreds(text) {
  return text
    .split(",")
    .map((part) => part.trim())
    .filter((part) => part !== "");
}
