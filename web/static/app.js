import { api, ApiError, observeBuildHeader } from "./api.js";
import { createBuildWatch, metaBuild } from "./build.js";
import { createChat } from "./chat.js";
import { h, icon, reconcile, replaceChildren } from "./dom.js";
import {
  DECIDE_HINT,
  KEY_HELP,
  KEY_HINTS,
  MOVED_TEXT,
  SCROLLED_TEXT,
  SETTLE_MS,
  NAV_ICONS,
  NAV_LABELS,
  NAV_MORE,
  TABS,
  TAB_LABELS,
  TOMBSTONE_MS,
  BATCH_MAX,
  alwaysRefusal,
  alwaysSheet,
  alwaysToast,
  bypassDurationError,
  clockText,
  batchItems,
  batchOutcome,
  batchSelection,
  bellTap,
  bellView,
  filterActivity,
  flatSessions,
  sessionHeadline,
  fullyInView,
  grantClock,
  paneGrants,
  refusalKind,
  submitStep,
  splitCreds,
  isFieldTarget,
  keyAction,
  layoutKey,
  liveState,
  modeStripLabel,
  movedBlock,
  openTombstones,
  settleTombstones,
  GestureCancelled,
  continuePrompt,
  keepAlive,
  passkeyMessage,
  pruneExpired,
  pushPhase,
  queueChange,
  selectionFromSearch,
  streamStale,
  tapBlock,
  terminalKeyAction,
  trackMoves,
  validSelection,
  navBadge,
  navItems,
  navKey,
  navLabel,
  stepTab,
  visibleTabs,
} from "./lib.js";
import { clearPrefetch, inputStepUp, prefetchInput, prefetchLogin, setContinuePrompt, terminalTicket, unlock } from "./passkey.js";
import { grantEditorBody } from "./grantform.js";
import { applyChange, createOutcome, missingPaneText, newSessionAvailable, newSessionState, pickMachine, validateNewSession } from "./newsession.js";
import { newSessionBody } from "./newsessionsheet.js";
import { DECISION_GUARD_MS, alertLabel, alertMessage, applySendChange, sendOutcome, sendState, sendTargets, targetRow, validateSend } from "./alertsend.js";
import { sendBody } from "./alertsendsheet.js";
import { grantDetail } from "./grantsheet.js";
import { grantEditorFor, keepSelection, moveRepeat, repeatActions } from "./repeats.js";
import { repeatSheet, repeatsRefresh, repeatsView } from "./repeatscreen.js";
import { disablePush, enablePush, pushEnvironment, sendTestPush } from "./push.js";
import { sheet } from "./sheet.js";
import { trackViewport } from "./viewport.js";
import { activityControls, activityRows, revealFilter, grantsView, pageHead, sessionsView, settingsView } from "./screens.js";
import { approvalsForPane, muxName, paneLabel, waitingCount } from "./termlib.js";
import { dockArmed, dockElapsed, dockKey, freshDock, nextDock, pinDock } from "./docklib.js";
import { alertsBadge, keepFocus } from "./alertslib.js";
import { alertsView } from "./alertsscreen.js";
import { askNoteBody, approveOutcome } from "./asks.js";
import { queuedTombstones } from "./queued.js";
import { CLAIMED_HELP, armDecisions, cardBody, cardsWithTombstones, chip, commandNodes, compactCard, dockBar, laterStrip, paintQueue, paintTimeout } from "./views.js";

const $ = (id) => document.getElementById(id);
const PING_EVERY_MS = 60_000;
const PREVIEW_DELAY_MS = 150;
const SESSIONS_EVERY_MS = 10_000;
const wideQuery = window.matchMedia("(min-width: 1024px)");

const state = {
  snap: null,
  stream: false,
  tab: "queue",
  offset: 0,
  selected: 0,
  editor: null,
  editorView: null,
  editorRev: 0,
  previewSeq: 0,
  previewTimer: null,
  activity: { kind: "all", q: "" },
  repeats: { data: null, error: "", sel: 0, loading: false },
  alerts: { items: [], loaded: false, error: "", rev: -1 },
  alertsBusy: new Set(),
  codeInputs: new Map(),
  codeBusy: new Set(),
  grantForm: null,
  grantSheet: null,
  bypassOpen: false,
  about: null,
  dock: freshDock(),
  dockOpen: false,
  modeDuration: "15m",
  layoutKey: "",
  quietUntil: 0,
  wantSelect: "",
  sessions: null,
  sessionSel: 0,
  terminal: null,
  later: new Set(),
  tombs: [],
  queuedTombs: [],
  queuedIntents: new Map(),
  queuedOpen: new Set(),
  queuedBusy: new Set(),
  asksTombs: [],
  asksIntents: new Map(),
  asksOpen: new Set(),
  asksBusy: new Set(),
  intents: new Map(),
  inflight: new Set(),
  tops: { queue: {}, dock: {} },
  moved: { queue: {}, dock: {} },
  lastEventAt: 0,
  reveal: false,
  select: { on: false, ids: new Set() },
  last: null,
  push: { kind: "loading", text: "" },
  sheetGuard: null,
  inputGranted: false,
  newSession: null,
  alertSend: null,
  chat: { enabled: false },
  moreTab: NAV_MORE[0],
};
const signatures = {};
let chatShown = false;
let source = null;
let flashTimer = null;
let lastPing = 0;
let lastSessions = 0;
const loginKeep = keepAlive(prefetchLogin, { doc: document });
const buildWatch = createBuildWatch({
  own: metaBuild(document),
  storage: { getItem: (key) => window.sessionStorage.getItem(key), setItem: (key, value) => window.sessionStorage.setItem(key, value) },
  busy: () => Boolean(state.terminal || state.editor || sheet.isOpen),
  reload: () => location.reload(),
  toast: (text) => flash(text, "pass"),
  banner: (show) => {
    $("update").hidden = !show;
  },
});
setContinuePrompt(continuePrompt((options) => sheet.show(options)));

const nowMs = () => Date.now() + state.offset;
const chat = createChat({ flash, onLocked: () => showLock("Locked. Unlock to continue.") });

function flash(text, tone = "fail") {
  const els = [$("term-flash") || $("flash")];
  for (const el of els) {
    el.className = `toast tone-${tone}`;
    el.textContent = text;
  }
  clearTimeout(flashTimer);
  flashTimer = setTimeout(() => {
    for (const el of els) el.textContent = "";
  }, 8000);
}

async function guarded(promise) {
  try {
    return await promise;
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) {
      showLock("Locked. Unlock to continue.");
      return null;
    }
    flash(err && err.message ? err.message : "request failed");
    return null;
  }
}

async function confirmAction(message, label = "Confirm", tone = "phos") {
  return (await sheet.show({ body: h("p", { text: message }), buttons: [{ label, value: true, tone }] })) === true;
}

function guardSheet(items) {
  state.sheetGuard = items;
}

function sheetGuardBroken(pending) {
  const guard = state.sheetGuard;
  if (!guard || !sheet.isOpen) return false;
  return guard.some((item) => !pending.some((p) => p.id === item.id && p.fingerprint === item.fingerprint));
}

async function copyCommand(req) {
  try {
    await navigator.clipboard.writeText(req.action);
    flash("command copied", "pass");
  } catch {
    flash("Copy is not available here.", "flake");
  }
}

function tapsBlocked(settleUntil = 0) {
  const reason = tapBlock({ stream: state.stream, connected: Boolean(state.snap && state.snap.connected), nowMs: Date.now(), quietUntil: Math.max(state.quietUntil, settleUntil) });
  if (reason === "offline") flash("Not live. Wait for the connection before acting.");
  if (reason === "settling") flash("The queue just changed. Look again, then tap.", "flake");
  return reason !== "";
}

function movedRecently(req) {
  const now = Date.now();
  return movedBlock(state.moved.queue, req.id, now) || movedBlock(state.moved.dock, req.id, now);
}

async function decideWith(req, verb, tone, call, said = verb) {
  if (state.inflight.has(req.id)) return;
  state.inflight.add(req.id);
  const done = await guarded(call());
  state.inflight.delete(req.id);
  if (!done) return;
  state.last = { id: req.id, verb, at: Date.now() };
  state.intents.set(req.id, verb);
  const tomb = state.tombs.find((t) => t.req.id === req.id);
  if (tomb && tomb.verb !== verb) {
    tomb.verb = verb;
    renderPanel(false);
    renderDock();
  }
  flash(`#${req.id} ${said}`, tone);
}

async function queuedDecide(item, verb) {
  if (tapsBlocked() || state.queuedBusy.has(item.id)) return;
  state.queuedBusy.add(item.id);
  state.queuedIntents.set(item.id, verb === "approve" ? "approved" : "denied");
  const done = await guarded(api(`/api/queue/${verb}`, { id: item.id }));
  state.queuedBusy.delete(item.id);
  if (!done) return state.queuedIntents.delete(item.id);
  if (verb === "deny") return flash(`queued #${item.id} denied`, "fail");
  const failed = Number.isInteger(done.exitCode) && done.exitCode !== 0;
  flash(`queued #${item.id} ran${Number.isInteger(done.exitCode) ? ` (exit ${done.exitCode})` : ""}`, failed ? "flake" : "pass");
}

async function queuedDenyAll(ids) {
  if (tapsBlocked() || ids.length === 0) return;
  if (ids.length > BATCH_MAX) return flash(`Deny at most ${BATCH_MAX} queued requests at a time.`, "flake");
  const count = `${ids.length} queued request${ids.length === 1 ? "" : "s"}`;
  const ok = await sheet.show({ title: `Deny all ${count}?`, body: h("p", { text: `${count} will be denied and never run. Anything queued after this screen drew stays queued.` }), buttons: [{ label: `Deny ${ids.length}`, value: true, tone: "fail" }] });
  if (ok !== true || tapsBlocked()) return;
  for (const id of ids) state.queuedIntents.set(id, "denied");
  const res = await guarded(api("/api/queue/deny-batch", { ids }));
  if (!res) return ids.forEach((id) => state.queuedIntents.delete(id));
  const outcome = batchOutcome(res.results);
  for (const r of outcome.kept) state.queuedIntents.delete(r.id);
  flash(outcome.text, outcome.tone);
}

function queuedHeights() {
  return new Map([...document.querySelectorAll("#panel [data-queued]")].map((el) => [Number(el.dataset.queued), el.offsetHeight]));
}

function collapseQueuedTombs() {
  const now = Date.now();
  const kept = state.queuedTombs.filter((t) => now - t.at < TOMBSTONE_MS);
  if (kept.length === state.queuedTombs.length) return;
  for (const t of state.queuedTombs) if (!kept.includes(t)) state.queuedIntents.delete(t.id);
  state.queuedTombs = kept;
  renderPanel(false);
}

function asksHeights() {
  return new Map([...document.querySelectorAll("#panel [data-ask]")].map((el) => [el.dataset.ask, el.offsetHeight]));
}

function collapseAskTombs() {
  const now = Date.now();
  const kept = state.asksTombs.filter((t) => now - t.at < TOMBSTONE_MS);
  if (kept.length === state.asksTombs.length) return;
  for (const t of state.asksTombs) if (!kept.includes(t)) state.asksIntents.delete(t.id);
  state.asksTombs = kept;
  renderPanel(false);
}

function askFailed(ask, err) {
  state.asksBusy.delete(ask.id);
  state.asksIntents.delete(ask.id);
  renderPanel(true);
  if (err instanceof GestureCancelled) return;
  if (!(err instanceof ApiError)) return flash(passkeyMessage(err));
  if (err.status === 401) return showLock("Locked. Unlock to continue.");
  if (err.status === 409 && err.data && err.data.inputRequired === true) {
    state.inputGranted = false;
    return flash("Face ID is needed again. Tap Note again.", "flake");
  }
  flash(err.message);
}

async function askDecide(ask, verb, note = "") {
  if (tapsBlocked() || state.asksBusy.has(ask.id)) return;
  state.asksBusy.add(ask.id);
  state.asksIntents.set(ask.id, verb === "approve" ? "approved" : "denied");
  renderPanel(true);
  let res;
  try {
    if (note !== "") await ensureInputGrant();
    res = await api(`/api/asks/${verb}`, note === "" ? { id: ask.id } : { id: ask.id, note });
  } catch (err) {
    return askFailed(ask, err);
  }
  state.asksBusy.delete(ask.id);
  if (verb === "deny") return flash(`ask ${ask.id} denied`, "fail");
  const outcome = approveOutcome(res);
  flash(outcome.message, outcome.tone);
  await refreshSessions();
  if (!state.terminal) await openAskSession(outcome);
}

async function openAskSession(outcome) {
  let mode = outcome.mode;
  if (outcome.needsYou) {
    let granted = null;
    if (!state.inputGranted) prefetchInput();
    const picked = await sheet.show({
      title: "Session needs you",
      body: h("p", { text: "The session is waiting for an answer in its terminal. Continue with Face ID to type in it." }),
      buttons: [{ label: "Continue with Face ID", value: true, tone: "phos", onPick: () => (granted = ensureInputGrant().then(() => true, () => false)) }],
      cancelLabel: "View only",
    });
    mode = picked === true && (await granted) ? "input" : "view";
  }
  if (!state.terminal) await actions.openPane(outcome.target, { mode });
}

async function askNote(ask) {
  if (tapsBlocked() || state.asksBusy.has(ask.id)) return;
  const body = askNoteBody();
  if (!state.inputGranted) prefetchInput();
  const picked = await sheet.show({ title: `Approve ask ${ask.id} with a note`, body: body.nodes, buttons: [{ label: "Approve", value: true, tone: "phos" }], tall: true });
  const note = body.textarea.value.trim();
  if (picked === true) await askDecide(ask, "approve", note);
}

const actions = {
  queuedDecide,
  queuedDenyAll,
  askDecide,
  askNote,
  toggleAskOpen(id) {
    if (!state.asksOpen.delete(id)) state.asksOpen.add(id);
    renderPanel(true);
  },
  toggleQueuedOpen(id) {
    if (!state.queuedOpen.delete(id)) state.queuedOpen.add(id);
    renderPanel(true);
  },
  approve: async (req, { settleUntil = 0 } = {}) => {
    if (tapsBlocked(settleUntil)) return;
    if (movedRecently(req)) return flash(MOVED_TEXT, "flake");
    await decideWith(req, "approved", "pass", () => api("/api/approve", { id: req.id, fingerprint: req.fingerprint }));
  },
  deny: async (req, { settleUntil = 0 } = {}) => {
    if (tapsBlocked(settleUntil)) return;
    await decideWith(req, "denied", "fail", () => api("/api/deny", { id: req.id, fingerprint: req.fingerprint }));
  },
  async always(req, { viaKey = false } = {}) {
    const view = alwaysSheet(req);
    if (!view) return flash(alwaysRefusal(req) ? `Always is not available: ${alwaysRefusal(req)}` : "Always is not available for this request.", "flake");
    if (tapsBlocked()) return;
    guardSheet([{ id: req.id, fingerprint: req.fingerprint }]);
    const body = [h("pre", { class: "code prompted" }, commandNodes(req.action)), h("p", { class: "tone-flake", text: view.body })];
    const ok = await sheet.show({ title: view.title, body, buttons: [{ label: view.label, value: true, tone: "flake" }], enterConfirms: viaKey ? true : undefined });
    state.sheetGuard = null;
    if (ok !== true || tapsBlocked()) return;
    await decideWith(req, "approved", "pass", () => api("/api/always", { id: req.id, fingerprint: req.fingerprint }), alwaysToast(req));
  },
  async openMore(req) {
    const items = [];
    if (req.grantable) items.push({ label: "Grant…", value: "grant" });
    if (alwaysSheet(req)) items.push({ label: "Always…", value: "always" });
    items.push({ label: "Details", value: "details" }, { label: "Copy command", value: "copy" });
    guardSheet([{ id: req.id, fingerprint: req.fingerprint }]);
    const choice = await sheet.show({ title: `#${req.id}`, body: h("pre", { class: "code clamp" }, commandNodes(req.action)), buttons: items });
    state.sheetGuard = null;
    if (choice === "grant") actions.openEditor(req);
    else if (choice === "always") await actions.always(req);
    else if (choice === "details") await actions.details(req);
    else if (choice === "copy") await copyCommand(req);
  },
  async details(req) {
    const row = (label, ...content) => h("div", { class: "row" }, h("dt", { text: label }), h("dd", {}, ...content));
    const rows = [row("Command", h("pre", { class: "code" }, commandNodes(req.action)))];
    if (req.argv.length > 0) rows.push(row("Argv", h("pre", { class: "code", text: req.argv.join("\n") })));
    if (req.session) rows.push(row("Session", req.session.phrase));
    if (req.context) rows.push(row("Context", req.context));
    if (alwaysRefusal(req)) rows.push(row("Always", h("span", { class: "tone-flake", text: `not available: ${alwaysRefusal(req)}` })));
    guardSheet([{ id: req.id, fingerprint: req.fingerprint }]);
    await sheet.show({ title: `#${req.id} details`, body: h("dl", { class: "kv" }, rows), cancelLabel: "Close" });
    state.sheetGuard = null;
  },
  toggleSelect() {
    state.select = state.select.on ? { on: false, ids: new Set() } : { on: true, ids: new Set() };
    renderPanel(true);
  },
  endSelect() {
    state.select = { on: false, ids: new Set() };
    renderPanel(true);
  },
  pick(req, on) {
    if (tapsBlocked()) {
      renderPanel(true);
      return;
    }
    if (on) state.select.ids.add(req.id);
    else state.select.ids.delete(req.id);
    renderPanel(false);
  },
  pickAll(on) {
    if (tapsBlocked()) return;
    state.select.ids = new Set(on ? state.snap.pending.map((p) => p.id) : []);
    renderPanel(false);
  },
  async denyPicked() {
    if (tapsBlocked() || !state.snap) return;
    const items = batchItems(state.snap.pending, state.select.ids);
    if (items.length === 0) return;
    if (items.length > BATCH_MAX) return flash(`Select at most ${BATCH_MAX} requests at a time.`, "flake");
    guardSheet(items);
    const ok = await sheet.show({ title: `Deny ${items.length} request${items.length === 1 ? "" : "s"}?`, body: h("p", { text: items.map((i) => `#${i.id}`).join(" ") }), buttons: [{ label: `Deny ${items.length}`, value: true, tone: "fail" }] });
    state.sheetGuard = null;
    if (ok !== true || tapsBlocked()) return;
    const res = await guarded(api("/api/deny-batch", { items }));
    if (!res) return;
    const outcome = batchOutcome(res.results);
    for (const id of outcome.denied) state.intents.set(id, "denied");
    flash(outcome.text, outcome.tone);
    actions.endSelect();
  },
  async lockNow() {
    await api("/api/lock", {}).catch(() => null);
    showLock("Locked.");
  },
  openEditor(req) {
    if (tapsBlocked()) return;
    state.editor = {
      kind: "request",
      requestId: req.id,
      fingerprint: req.fingerprint,
      pattern: req.prefill,
      prefill: req.prefill,
      duration: "15m",
      note: "",
      scopeThis: req.scopeThisAllowed,
      scopeThisAllowed: req.scopeThisAllowed,
      prefillNote: req.prefillNote,
      submitLabel: "Grant + approve",
      title: `Grant from #${req.id}`,
      summary: "",
      warn: "",
      scopeLine: "",
      context: [],
      error: "",
      contextError: "",
      refused: false,
    };
    showEditorSheet([{ id: req.id, fingerprint: req.fingerprint }]);
  },
  newGrant(init = {}) {
    if (tapsBlocked()) return;
    state.editor = {
      kind: "new",
      pattern: "",
      duration: "15m",
      note: "",
      creds: "",
      profile: "",
      awsProfile: "",
      submitLabel: "Create grant",
      title: "New grant",
      summary: "",
      warn: "",
      scopeLine: "",
      context: [],
      error: "",
      contextError: "",
      refused: false,
      ...init,
    };
    showEditorSheet(null);
  },
  openRepeat(index) {
    return openRepeat(index);
  },
  grantRepeat(g) {
    actions.newGrant(grantEditorFor(g));
  },
  async adviseRepeat(g) {
    flash("asking Jev…", "flake");
    const res = await guarded(api("/api/repeat-asks/advise", { shape: g.shape, again: Boolean(g.advice) }));
    if (!res) return false;
    g.advice = res.advice;
    flash(`Jev: ${res.advice.choice}`, "pass");
    return true;
  },
  closeEditor() {
    sheet.close();
  },
  editorChanged(patch) {
    if (!state.editor) return;
    const editor = state.editor;
    Object.assign(editor, patch);
    state.previewSeq++;
    editor.summary = "";
    editor.error = "";
    if ("pattern" in patch) editor.refused = false;
    if ("creds" in patch || "profile" in patch || "awsProfile" in patch) editor.contextError = "";
    paintEditor();
    schedulePreview(PREVIEW_DELAY_MS);
  },
  async submitGrant() {
    const editor = state.editor;
    if (!editor) return;
    if (tapsBlocked()) return;
    if (submitStep(editor) === "preview") {
      await runPreview();
      return;
    }
    editor.error = "";
    try {
      if (editor.kind === "new") await api("/api/grant/new", { ...newGrantBody(editor), summary: editor.summary });
      else await api("/api/grant/create", { ...requestGrantBody(editor), summary: editor.summary });
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) return showLock("Locked. Unlock to continue.");
      const kind = err instanceof ApiError && err.status === 422 ? refusalKind(err.message) : "general";
      editor.error = kind === "context" ? "" : err.message;
      editor.contextError = kind === "context" ? err.message : "";
      editor.refused = kind === "pattern";
      paintEditor();
      return;
    }
    flash(editor.kind === "new" ? "grant created" : `grant created and #${editor.requestId} approved`, "pass");
    actions.closeEditor();
  },
  async openGrant(g) {
    const form = state.grantForm && state.grantForm.id === g.id ? state.grantForm : { id: g.id, mode: null, pattern: g.match, note: g.note, duration: "15m" };
    state.grantForm = form;
    const view = grantDetail(g, grantDeps, form);
    state.grantSheet = { id: g.id, view };
    await sheet.show({ title: `Grant ${g.id}`, body: view.nodes, cancelLabel: "Close", tall: true });
    state.grantSheet = null;
  },
  sessionDetail(p) {
    return showSessionDetail(p);
  },
  explainClaim() {
    flash(CLAIMED_HELP, "flake");
  },
  selectRequest(id) {
    const index = state.snap ? state.snap.pending.findIndex((p) => p.id === id) : -1;
    if (index < 0) return;
    state.selected = index;
    state.reveal = true;
    renderPanel(false);
  },
  toggleBypass() {
    state.bypassOpen = !state.bypassOpen;
    renderPanel(true);
  },
  toggleBell() {
    onBell();
  },
  async sendTest() {
    if (await guarded(sendTestPush())) flash("test notification sent", "pass");
  },
  newSession(seed = null) {
    if (state.terminal) {
      flash("Close the open terminal first.", "flake");
      return;
    }
    if (state.newSession || !state.sessions) return;
    const data = state.sessions;
    state.newSession = {
      cfg: { machines: data.machines, agents: data.agents, panes: data.panes, faceId: () => !state.inputGranted },
      form: { ...newSessionState(data), ...seed },
      armedAt: Date.now() + (seed ? DECISION_GUARD_MS : 0),
      view: null,
      open: false,
      gen: 0,
      warm: keepAlive((force) => prefetchInput(force), { doc: document }),
    };
    showNewSession();
  },
  async openPane(p, { mode = "view", missing = "" } = {}) {
    if (state.terminal) {
      flash("Close the open terminal first.", "flake");
      return;
    }
    const target = { machine: p.machine, pane: p.pane };
    const ticket = await terminalGuard(() => withReplaceConfirm(target, (replace) => terminalTicket({ ...target, mode, replace })), missing);
    if (!ticket) return;
    const { openTerminalView } = await import("./terminal.js");
    state.terminal = openTerminalView(terminalDeps(target), { ...target, title: p.workspace || p.title || p.pane }, ticket);
    state.tops.dock = {};
    state.moved.dock = {};
    watchDock(state.terminal.approvalsRoot);
    renderDock();
  },
  refreshSessions() {
    return refreshSessions();
  },
  modeDurationChanged(value) {
    state.modeDuration = value;
  },
  async setMode(mode) {
    const current = state.snap ? state.snap.mode.mode : "";
    if (mode === "lockdown") {
      state.bypassOpen = false;
      if (await guarded(api("/api/mode", { mode }))) flash("lockdown on", "fail");
      return;
    }
    if (mode === "normal") {
      if (current !== "normal") {
        const ok = await confirmAction(`Leave ${current || "the current mode"} and return to normal? Normal mode lets policy allow commands again.`, "Set normal", "flake");
        if (!ok) return;
      }
      if (await guarded(api("/api/mode", { mode, confirm: current !== "normal" }))) flash("mode normal", "pass");
      return;
    }
    const duration = state.modeDuration;
    const problem = bypassDurationError(duration);
    if (problem) return flash(problem, "flake");
    const ok = await confirmAction(`Bypass approvals for ${duration || "(blank)"}? Commands that would ask are allowed without asking until it ends.`, "Start bypass", "flake");
    if (!ok) return;
    if (await guarded(api("/api/mode", { mode, duration, confirm: true }))) {
      state.bypassOpen = false;
      flash(`bypass for ${duration}`, "flake");
    }
  },
};

const dockActions = {
  ...actions,
  approve: (req) => actions.approve(req, { settleUntil: state.dock.settleUntil }).then(returnFocus),
  deny: (req) => actions.deny(req, { settleUntil: state.dock.settleUntil }).then(returnFocus),
};

const grantDeps = {
  async extend(g, duration) {
    if (await guarded(api("/api/grant/extend", { id: g.id, duration }))) flash(`grant ${g.id} extended`, "pass");
  },
  async save(g, edit) {
    if (await guarded(api("/api/grant/edit", { id: g.id, match: edit.match, note: edit.note }))) {
      state.grantForm = null;
      sheet.close();
      flash(`grant ${g.id} edited`, "pass");
    }
  },
  async revoke(g, back) {
    const body = [h("pre", { class: "code", text: g.match }), h("p", {}, chip(g.scope), ` ${g.uses} use${g.uses === 1 ? "" : "s"}`), h("p", { class: "dim", text: "It stops skipping approval at once." })];
    const ok = await sheet.show({ title: "Revoke this grant?", body, buttons: [{ label: "Revoke", value: true, tone: "fail" }] });
    if (ok !== true) {
      const again = state.snap && state.snap.grants.find((x) => x.id === g.id);
      if (back) back();
      else if (again) actions.openGrant(again);
      return;
    }
    if (await guarded(api("/api/grant/revoke", { id: g.id }))) {
      state.grantForm = null;
      flash(`grant ${g.id} revoked`, "pass");
    }
    if (back) back();
  },
};

function requestGrantBody(editor) {
  return {
    requestId: editor.requestId,
    fingerprint: editor.fingerprint,
    pattern: editor.pattern,
    duration: editor.duration,
    note: editor.note,
    scopeThis: editor.scopeThis,
  };
}

function newGrantBody(editor) {
  return { pattern: editor.pattern, duration: editor.duration, note: editor.note, creds: splitCreds(editor.creds), profile: editor.profile.trim(), awsProfile: editor.awsProfile.trim() };
}

function editorModel(editor) {
  return { ...editor, frozen: !state.stream || !(state.snap && state.snap.connected) };
}

function showEditorSheet(guard) {
  const editor = state.editor;
  state.editorRev++;
  const view = grantEditorBody(editorModel(editor), { change: (patch) => actions.editorChanged(patch), submit: () => actions.submitGrant() });
  state.editorView = view;
  guardSheet(guard);
  sheet
    .show({ title: editor.title, body: view.nodes, tall: true })
    .then(() => {
      state.sheetGuard = null;
      if (state.editor !== editor) return;
      state.editor = null;
      state.editorView = null;
      state.editorRev++;
      renderPanel(false);
    });
  if (editor.kind === "request" || editor.pattern.trim() !== "") schedulePreview(0);
}

async function showSessionDetail(p) {
  const snap = state.snap;
  const data = state.sessions;
  if (!snap || !data) return;
  const claim = approvalsForPane(snap.pending, p.machine, p.pane, data.approvalMachines).find((req) => req.session && req.session.id && req.session.status === "verified");
  const label = claim ? claim.session.id : "";
  const now = nowMs();
  const { everywhere, pinned } = paneGrants(snap.grants, label, now);
  const grantRow = (g) => h("div", { class: "drow" }, h("span", { class: "pat", text: g.match }), h("span", { class: `tone-${grantClock(g.expiresAt, now).tone}`, text: grantClock(g.expiresAt, now).text }), h("button", { class: "btn deny slim", type: "button", text: "Revoke", onclick: () => grantDeps.revoke(g, () => showSessionDetail(p)) }));
  const last = label === "" ? null : [...snap.activity].reverse().find((row) => row.sessionId === label && row.command);
  const row = (name, ...content) => h("div", { class: "row" }, h("dt", { text: name }), h("dd", {}, ...content));
  const body = [
    h("dl", { class: "kv" }, row("Machine", p.machine === "" ? "local" : p.machine), row("Pane", p.pane), row("Agent", p.agent), row("State", p.state), p.title ? row("Title", p.title) : null, label ? row("Session", label, chip("✓ verified", "ok")) : null, last ? row("Last call", last.command) : null),
    h("h3", { class: "ghead", text: "# SKIPS APPROVAL" }),
    everywhere.length + pinned.length === 0 ? h("p", { class: "dim", text: "No grant applies here." }) : null,
    everywhere.length > 0 ? h("p", { class: "dim", text: "All sessions" }) : null,
    ...everywhere.map(grantRow),
    pinned.length > 0 ? h("p", { class: "dim", text: `Pinned to ${label}` }) : null,
    ...pinned.map(grantRow),
    label === "" ? h("p", { class: "dim", text: "Session-pinned grants are matched only while a verified session's pending request names this pane." }) : null,
  ];
  const buttons = [{ label: "Open terminal", value: "open", tone: "phos" }];
  if (pinned.length > 0) buttons.push({ label: `Revoke all pinned (${pinned.length})`, value: "revoke", tone: "fail" });
  const choice = await sheet.show({ title: p.workspace || p.title || p.pane, body, buttons, cancelLabel: "Close" });
  if (choice === "open") actions.openPane(p);
  else if (choice === "revoke") await revokePinned(p, pinned);
}

async function revokePinned(p, pinned) {
  const ok = await sheet.show({ title: `Revoke ${pinned.length} grant${pinned.length === 1 ? "" : "s"}?`, body: pinned.map((g) => h("pre", { class: "code", text: g.match })), buttons: [{ label: "Revoke all", value: true, tone: "fail" }] });
  if (ok !== true) return;
  for (const g of pinned) await guarded(api("/api/grant/revoke", { id: g.id }));
  flash(`${pinned.length} revoked`, "pass");
}

function showNewSession() {
  const ns = state.newSession;
  const mine = ++ns.gen;
  ns.view = newSessionBody(ns.cfg, ns.form, {
    machine: (machine) => paintNewSession(pickMachine(ns.form, machine, ns.cfg.panes)),
    change: (patch) => paintNewSession(applyChange(ns.form, patch)),
    submit: () => submitNewSession(),
  });
  ns.open = true;
  if (!state.inputGranted) ns.warm.start();
  const closed = sheet.show({ title: "New session", body: ns.view.nodes, tall: true });
  closed.then(() => {
    if (ns.gen !== mine) return;
    ns.open = false;
    ns.warm.stop();
    if (!ns.form.busy && state.newSession === ns) state.newSession = null;
  });
  $("sheet").scrollTop = 0;
  if (window.matchMedia("(pointer: fine)").matches) ns.view.focusName();
}

function paintNewSession(form) {
  const ns = state.newSession;
  if (!ns || ns.form.busy) return;
  ns.form = form;
  ns.view.paint(form);
}

function settleNewSession(ns, patch) {
  ns.form = { ...ns.form, busy: false, ...patch };
  if (!ns.open) showNewSession();
  else ns.view.paint(ns.form);
}

async function submitNewSession() {
  const ns = state.newSession;
  if (!ns || ns.form.busy || Date.now() < ns.armedAt) return;
  const check = validateNewSession(ns.form);
  if (!check.ok) {
    ns.form = { ...ns.form, errors: check.errors, error: "" };
    ns.view.paint(ns.form);
    ns.view.focusError(ns.form);
    return;
  }
  ns.form = { ...ns.form, busy: true, errors: {}, error: "" };
  ns.view.paint(ns.form);
  let made;
  try {
    await ensureInputGrant();
    if (!ns.open) showNewSession();
    made = await api("/api/sessions/new", check.body);
  } catch (err) {
    await failNewSession(ns, err);
    return;
  }
  const watching = ns.open;
  state.newSession = null;
  sheet.close();
  flash(`Started ${made.label}`, "pass");
  await refreshSessions();
  if (watching && !state.terminal) actions.openPane({ machine: made.machine, pane: made.pane, workspace: made.label, title: "" }, { mode: "input" });
}

async function failNewSession(ns, err) {
  if (err instanceof GestureCancelled) return settleNewSession(ns, {});
  if (!(err instanceof ApiError)) return settleNewSession(ns, { error: passkeyMessage(err) });
  if (err.status === 401) {
    state.newSession = null;
    sheet.close();
    return showLock("Locked. Unlock to continue.");
  }
  const outcome = createOutcome(err);
  if (outcome.kind === "input") {
    state.inputGranted = false;
    return settleNewSession(ns, { error: "Face ID is needed again. Tap Create." });
  }
  if (outcome.kind === "form") return settleNewSession(ns, { error: outcome.message });
  const watching = ns.open;
  state.newSession = null;
  sheet.close();
  flash(outcome.message, outcome.tone || "fail");
  await refreshSessions();
  if (outcome.kind === "open" && watching && !state.terminal) actions.openPane({ machine: outcome.machine, pane: outcome.pane, workspace: outcome.label, title: "" }, { mode: "input", missing: outcome.missing });
}

async function freshSessions() {
  await refreshSessions();
  return state.sessions;
}

async function newSessionFromAlert(a) {
  const data = await freshSessions();
  if (!newSessionAvailable(data)) return flash("New sessions are not available here.", "flake");
  actions.newSession({ label: alertLabel(a), prompt: alertMessage(a) });
}

async function sendAlert(a) {
  if (state.terminal) return flash("Close the open terminal first.", "flake");
  if (state.alertSend || state.newSession) return;
  const data = await freshSessions();
  if (!data || state.alertSend || state.newSession) return;
  const groups = sendTargets(data);
  if (groups.length === 0) {
    const picked = await sheet.show({ title: "Send to session", body: h("p", { text: "No agent sessions are running." }), buttons: [{ label: "New session", value: "new", tone: "phos" }], cancelLabel: "Close", guardMs: DECISION_GUARD_MS });
    if (picked === "new") newSessionFromAlert(a);
    return;
  }
  state.alertSend = {
    form: sendState(a, groups, data.approvalMachines),
    armedAt: Date.now() + DECISION_GUARD_MS,
    view: null,
    open: false,
    gen: 0,
    warm: keepAlive((force) => prefetchInput(force), { doc: document }),
  };
  showSend();
}

function showSend() {
  const st = state.alertSend;
  const mine = ++st.gen;
  st.view = sendBody({ faceId: () => !state.inputGranted }, st.form, {
    pick: (target) => paintSend(applySendChange(st.form, { target })),
    change: (patch) => paintSend(applySendChange(st.form, patch)),
    submit: () => submitSend(),
  });
  st.open = true;
  if (!state.inputGranted) st.warm.start();
  const closed = sheet.show({ title: "Send to session", body: st.view.nodes, tall: true });
  closed.then(() => {
    if (st.gen !== mine) return;
    st.open = false;
    st.warm.stop();
    if (!st.form.busy && state.alertSend === st) state.alertSend = null;
  });
  $("sheet").scrollTop = 0;
}

function paintSend(form) {
  const st = state.alertSend;
  if (!st || st.form.busy) return;
  st.form = form;
  st.view.paint(form);
}

function settleSend(st, patch) {
  st.form = { ...st.form, busy: false, ...patch };
  if (!st.open) showSend();
  else st.view.paint(st.form);
}

async function submitSend() {
  const st = state.alertSend;
  if (!st || st.form.busy || Date.now() < st.armedAt) return;
  const check = validateSend(st.form);
  if (!check.ok) {
    st.form = { ...st.form, errors: check.errors, error: "" };
    st.view.paint(st.form);
    st.view.focusError(st.form);
    return;
  }
  st.form = { ...st.form, busy: true, errors: {}, error: "" };
  st.view.paint(st.form);
  try {
    await ensureInputGrant();
    if (!st.open) showSend();
    await api("/api/sessions/prompt", check.body);
  } catch (err) {
    await failSend(st, err);
    return;
  }
  const row = targetRow(st.form.groups, st.form.target);
  const watching = st.open;
  state.alertSend = null;
  sheet.close();
  if (watching) await confirmSent(st.form.alert, row.p);
  else flash(`Sent alert ${st.form.alert.id} to ${sessionHeadline(row.p).name}`, "pass");
}

async function confirmSent(a, p) {
  const picked = await sheet.show({ title: "Sent", body: h("p", { text: `Alert ${a.id} was sent to ${sessionHeadline(p).name}.` }), buttons: [{ label: "Open terminal", value: "open", tone: "phos" }], cancelLabel: "Done", guardMs: DECISION_GUARD_MS });
  if (picked === "open" && !state.terminal) actions.openPane(p);
}

async function failSend(st, err) {
  if (err instanceof GestureCancelled) return settleSend(st, {});
  if (!(err instanceof ApiError)) return settleSend(st, { error: passkeyMessage(err) });
  if (err.status === 401) {
    state.alertSend = null;
    sheet.close();
    return showLock("Locked. Unlock to continue.");
  }
  const outcome = sendOutcome(err);
  if (outcome.kind === "input") {
    state.inputGranted = false;
    return settleSend(st, { error: "Face ID is needed again. Tap Send." });
  }
  if (outcome.kind === "gone") {
    await refreshSessions();
    return settleSend(st, { error: outcome.message, target: null, groups: state.sessions ? sendTargets(state.sessions) : st.form.groups });
  }
  return settleSend(st, { error: outcome.message });
}

async function ensureInputGrant() {
  if (!state.inputGranted) {
    await inputStepUp();
    state.inputGranted = true;
  }
}

function terminalDeps(target) {
  return {
    input: async () => {
      await ensureInputGrant();
      try {
        return await terminalTicket({ ...target, mode: "input", replace: true });
      } catch (err) {
        if (err instanceof ApiError && err.data && err.data.inputRequired === true) state.inputGranted = false;
        throw err;
      }
    },
    view: () => terminalTicket({ ...target, mode: "view", replace: true }),
    inputGranted: () => state.inputGranted,
    mux: () => muxName(state.about && state.about.mux),
    prefetchInput,
    reopen: async () => {
      const ticket = await withReplaceConfirm(target, (replace) => terminalTicket({ ...target, mode: "view", replace }));
      if (!ticket) throw new Error("Cancelled.");
      return ticket;
    },
    fail: handleTerminalError,
    onOverlay: () => renderDock(),
    onDestroy: () => {
      state.terminal = null;
      state.tops.dock = {};
      state.moved.dock = {};
      renderDock();
    },
  };
}

async function withReplaceConfirm(target, run) {
  let replace = false;
  for (;;) {
    try {
      return await run(replace);
    } catch (err) {
      const occupied = err instanceof ApiError && err.status === 409 && err.data && err.data.occupied === true;
      if (replace || !occupied) throw err;
      const label = paneLabel(target.machine, target.pane);
      if (!(await confirmAction(`${label} is already open in the web app, maybe on another device. Replace that connection?`, "Replace", "flake"))) return null;
      replace = true;
    }
  }
}

function handleTerminalError(err) {
  if (err instanceof GestureCancelled) return null;
  if (err instanceof ApiError && err.status === 401) return showLock("Locked. Unlock to continue.");
  flash(passkeyMessage(err), err && err.name === "NotAllowedError" ? "flake" : "fail");
  return null;
}

async function terminalGuard(run, missing = "") {
  try {
    return await run();
  } catch (err) {
    const text = missingPaneText(err, missing);
    if (text !== "") {
      flash(text, "flake");
      return null;
    }
    handleTerminalError(err);
    return null;
  }
}

const dockRoot = () => (state.terminal ? state.terminal.approvalsRoot : $("dock"));
const dockSize = new ResizeObserver(() => syncDockHeight());
let dockTimer = null;
let dockReturn = null;

function syncDockHeight() {
  const root = dockRoot();
  const height = root.hidden || root.childElementCount === 0 ? 0 : root.offsetHeight + 8;
  document.documentElement.style.setProperty("--dock-h", `${height}px`);
}

function watchDock(root) {
  dockSize.observe(root);
  root.addEventListener("focusin", (e) => {
    if (e.relatedTarget && !root.contains(e.relatedTarget)) dockReturn = e.relatedTarget;
  });
  root.addEventListener("focusout", (e) => {
    if (e.relatedTarget && !root.contains(e.relatedTarget)) dockReturn = null;
  });
  root.addEventListener("mousedown", (e) => {
    if (e.target.closest("button")) e.preventDefault();
  });
}

function returnFocus() {
  const to = dockReturn;
  dockReturn = null;
  const now = document.activeElement;
  if (!to || !to.isConnected || (now && now !== document.body && !dockRoot().contains(now))) return;
  to.focus({ preventScroll: true });
}

function renderDock() {
  const root = dockRoot();
  if (state.terminal) {
    replaceChildren($("dock"));
    delete $("dock").dataset.sig;
  }
  const snap = state.snap;
  const now = Date.now();
  const frozen = !state.stream || !(snap && snap.connected);
  const tomb = state.tombs.findLast((t) => t.dockHeight !== null && t.dockHeight !== undefined);
  const overlay = sheet.isOpen || Boolean(state.terminal && state.terminal.historyOpen());
  const open = state.terminal ? true : state.dockOpen;
  const placement = `${state.terminal ? (state.terminal.keybarShown() ? "tk" : "t") : "p"}:${document.documentElement.classList.contains("kb-open") ? "k" : ""}:${frozen ? "f" : ""}${state.terminal || !open ? "" : ":o"}`;
  const next = nextDock(state.dock, { pending: snap ? snap.pending : [], later: state.later, tab: state.tab, terminal: Boolean(state.terminal), overlay, tomb: snap ? tomb : undefined, placement }, now);
  const { view } = next;
  state.dock = next.dock;
  clearTimeout(dockTimer);
  if (!view.show) {
    if (!snap || snap.pending.length === 0) state.dockOpen = false;
    delete root.dataset.sig;
    replaceChildren(root);
    $("dock").hidden = true;
    syncDockHeight();
    return;
  }
  const armed = dockArmed(state.dock, now);
  const sig = JSON.stringify([view.key, view.tomb ? view.tomb.verb : view.req, view.index, view.list.map(dockKey), view.laterCount, frozen, state.dock.settleUntil, open]);
  $("dock").hidden = Boolean(state.terminal);
  if (root.dataset.sig !== sig) {
    root.dataset.sig = sig;
    const nodes = [];
    if (view.tomb) nodes.push(...cardsWithTombstones([], [view.tomb], "dock"));
    else if (view.laterOnly) nodes.push(laterStrip(dockCtx(view, frozen, armed, now)));
    else if (!open) nodes.push(dockBar(view.req, dockCtx(view, frozen, armed, now)));
    else nodes.push(compactCard(view.req, dockCtx(view, frozen, armed, now)));
    replaceChildren(root, nodes);
    noteMoves("dock", root);
  }
  if (armed) armDecisions(root, frozen);
  else dockTimer = setTimeout(renderDock, state.dock.settleUntil - now + 20);
  syncDockHeight();
}

function setDockOpen(open) {
  state.dockOpen = open;
  renderDock();
  const root = dockRoot();
  const target = root.querySelector(open ? ".dock-collapse" : ".dock-bar");
  if (target) target.focus({ preventScroll: true });
}

function dockCtx(view, frozen, armed, now) {
  const pinTo = (index) => {
    state.dock = pinDock(state.dock, dockKey(view.list[index]), index);
    renderDock();
  };
  return {
    nowMs: nowMs(),
    actions: dockActions,
    selected: false,
    frozen,
    settling: !armed,
    settleElapsed: dockElapsed(state.dock, now),
    pager: { index: view.index, total: view.list.length, go: (step) => pinTo(Math.min(view.list.length - 1, Math.max(0, view.index + step))) },
    laterCount: view.laterCount,
    expand: () => setDockOpen(true),
    collapse: state.terminal ? null : () => setDockOpen(false),
    openFull: (full) => {
      state.dock = pinDock(state.dock, dockKey(full), view.index);
      return showFullCard(full);
    },
    later: (later) => {
      state.later.add(dockKey(later));
      renderDock();
    },
    showLater: () => {
      state.later.clear();
      renderDock();
    },
  };
}

async function showFullCard(req) {
  guardSheet([{ id: req.id, fingerprint: req.fingerprint }]);
  const choice = await sheet.show({ title: `#${req.id}`, body: cardBody(req), buttons: req.grantable ? [{ label: "Grant…", value: "grant" }] : [], cancelLabel: "Close" });
  state.sheetGuard = null;
  if (choice === "grant") actions.openEditor(req);
}

function paintGrantSheet() {
  const open = state.grantSheet;
  if (!open || !state.snap || !sheet.isOpen) return;
  const g = state.snap.grants.find((x) => x.id === open.id);
  if (!g) {
    sheet.close();
    flash("That grant is gone.", "flake");
    return;
  }
  open.view.paint(g, nowMs());
}

async function refreshAbout() {
  const about = await guarded(api("/api/about"));
  if (!about) return;
  state.about = about;
  if (state.tab === "settings") renderPanel(false);
}

async function refreshSessions() {
  lastSessions = Date.now();
  const data = await guarded(api("/api/sessions"));
  if (!data) return;
  const before = state.sessions ? waitingCount(state.sessions.panes) : -1;
  state.sessions = data;
  state.sessionSel = Math.min(state.sessionSel, Math.max(0, flatSessions(data).length - 1));
  if (before !== waitingCount(data.panes)) renderChrome();
  if (state.tab === "sessions") renderPanel(false);
}

function paintEditor() {
  const view = state.editorView;
  const editor = state.editor;
  if (!view || !editor) return;
  view.paint(editorModel(editor));
}

function schedulePreview(delay) {
  clearTimeout(state.previewTimer);
  state.previewTimer = setTimeout(runPreview, delay);
}

async function runPreview() {
  const editor = state.editor;
  if (!editor) return;
  if (editor.kind === "new" && editor.pattern.trim() === "") {
    paintEditor();
    return;
  }
  const seq = ++state.previewSeq;
  try {
    const res = editor.kind === "new" ? await api("/api/grant/new/preview", newGrantBody(editor)) : await api("/api/grant/preview", requestGrantBody(editor));
    if (seq !== state.previewSeq || state.editor !== editor) return;
    Object.assign(editor, { summary: res.summary, warn: res.warn, scopeLine: res.scope || "", context: res.context || [], error: "" });
  } catch (err) {
    if (seq !== state.previewSeq || state.editor !== editor) return;
    if (err instanceof ApiError && err.status === 401) return showLock("Locked. Unlock to continue.");
    Object.assign(editor, { summary: "", warn: "", error: err.message });
  }
  paintEditor();
}

function tabCount(name) {
  const snap = state.snap;
  if (!snap) return 0;
  if (name === "queue") return snap.pending.length + snap.queue.length + snap.asks.length;
  if (name === "sessions" && state.sessions) return waitingCount(state.sessions.panes);
  if (name === "activity") return alertsBadge(snap);
  return 0;
}

function tabBadge(name) {
  return navBadge(name, { [name]: tabCount(name) });
}

function paintBadge(host, badge) {
  const old = host.querySelector(".badge");
  if (badge.kind === "none") {
    if (old) old.remove();
    return;
  }
  const cls = `badge badge-${badge.kind}`;
  if (old && old.className === cls) {
    old.textContent = badge.text;
    return;
  }
  const next = h("span", { class: cls, "aria-hidden": "true", text: badge.text });
  if (old) old.replaceWith(next);
  else host.append(next);
}

function navItemKey(slot) {
  return navKey(state.tab, navItems(state.chat.enabled)) === slot;
}

function createNavItem(slot) {
  const more = slot === "more";
  const attrs = more ? { class: "nav-item more", type: "button", "aria-haspopup": "dialog", onclick: () => openMore() } : { class: "nav-item", type: "button", "aria-keyshortcuts": String(TABS.indexOf(slot) + 1), onclick: () => switchTab(slot) };
  return h("button", attrs, h("span", { class: "nav-pill" }, icon(NAV_ICONS[slot], 22)), h("span", { class: "nav-label", text: NAV_LABELS[slot] }));
}

function paintNavItem(el, slot) {
  const badge = slot === "more" ? navBadge(slot, {}) : tabBadge(slot);
  el.setAttribute("aria-label", navLabel(slot, badge));
  if (navItemKey(slot)) el.setAttribute("aria-current", "page");
  else el.removeAttribute("aria-current");
  paintBadge(el.querySelector(".nav-pill"), badge);
}

function createTab(name) {
  return h("button", { class: "tab", type: "button", "aria-keyshortcuts": String(TABS.indexOf(name) + 1), onclick: () => switchTab(name) }, h("span", { class: "tab-key", "aria-hidden": "true", text: String(TABS.indexOf(name) + 1) }), h("span", { class: "tab-label", text: TAB_LABELS[name] }));
}

function paintTab(el, name) {
  const badge = tabBadge(name);
  el.setAttribute("aria-label", navLabel(name, badge));
  if (name === state.tab) el.setAttribute("aria-current", "page");
  else el.removeAttribute("aria-current");
  paintBadge(el, badge);
}

async function openMore() {
  const picked = await sheet.show({
    title: "More",
    buttons: NAV_MORE.map((name) => ({ label: TAB_LABELS[name], value: name, tone: name === state.tab ? "phos" : undefined })),
    cancelLabel: "Close",
    keys: { 3: "grants", 5: "settings" },
  });
  if (picked) switchTab(picked);
}

function paintStrip() {
  const snap = state.snap;
  const label = snap ? modeStripLabel(snap.mode.mode, snap.mode.expiresAt, nowMs()) : { text: "…", tone: "dim" };
  const mode = $("mode");
  mode.className = `pill tone-${label.tone}`;
  mode.textContent = `● ${label.text}`;
  mode.setAttribute("aria-label", `Mode ${label.text}. Open settings.`);
  const live = liveState({ stream: state.stream, connected: Boolean(snap && snap.connected) });
  const el = $("live");
  el.className = `live tone-${live.tone}`;
  el.replaceChildren(h("span", { class: "live-dot", "aria-hidden": "true" }), h("span", { class: "live-text", text: live.text }));
  el.setAttribute("aria-label", live.text);
}

function paintBell() {
  const view = bellView(state.push.kind);
  const bell = $("bell");
  bell.className = `iconbtn tone-${view.tone}`;
  bell.setAttribute("aria-pressed", String(view.pressed));
  bell.setAttribute("aria-label", view.label);
  bell.replaceChildren(icon(view.icon, 20));
}

async function refreshBell() {
  const env = await pushEnvironment().catch(() => null);
  state.push = env ? pushPhase(env) : { kind: "unsupported", text: "Could not read the notification state." };
  paintBell();
  if (state.tab === "settings") renderPanel(false);
}

async function runBell(work, done) {
  if (await guarded(work.then(() => true))) flash(done, "pass");
  refreshBell();
}

function onBell() {
  switch (bellTap(state.push.kind)) {
    case "enable":
      runBell(enablePush(), "notifications on");
      break;
    case "disable":
      runBell(disablePush(), "notifications off");
      break;
    case "home-screen":
      sheet.show({
        title: "Add to Home Screen",
        body: [h("p", { text: state.push.text }), h("p", { class: "dim", text: "Share, then Add to Home Screen, then open broker from its icon and tap the bell." })],
        cancelLabel: "Got it",
      });
      break;
    case "explain":
      flash(state.push.text, "flake");
      break;
    default:
  }
}

function renderChrome() {
  const snap = state.snap;
  paintStrip();
  reconcile($("nav"), navItems(state.chat.enabled), (slot) => slot, createNavItem, paintNavItem);
  reconcile($("tabrow"), visibleTabs(state.chat.enabled), (name) => name, createTab, paintTab);
  const waiting = snap ? snap.pending.length : 0;
  document.title = waiting > 0 ? `(${waiting}) broker` : "broker";
}

function renderHints() {
  const parts = [];
  KEY_HINTS.forEach((hint, i) => {
    if (i > 0) parts.push(h("span", { class: "dim", "aria-hidden": "true", text: "·" }));
    parts.push(h("span", {}, h("span", { class: "hint-key", text: hint.keys }), ` ${hint.does}`));
  });
  replaceChildren($("hints"), parts);
}

function switchTab(name) {
  if (!visibleTabs(state.chat.enabled).includes(name)) return;
  state.tab = name;
  if (NAV_MORE.includes(name)) state.moreTab = name;
  state.select = { on: false, ids: new Set() };
  state.tops.queue = {};
  state.dockOpen = false;
  renderChrome();
  renderPanel(true);
  renderDock();
  if (name === "sessions") refreshSessions();
  if (name === "activity" && state.activity.kind === "repeats") loadRepeats();
  if (name === "activity" && state.activity.kind === "alerts") loadAlerts();
}

function signatureFor(tab) {
  const snap = state.snap;
  switch (tab) {
    case "queue":
      return JSON.stringify([snap.pending, snap.queue, snap.asks, snap.asksOff, state.asksTombs.map((t) => [t.id, t.verb]), [...state.asksOpen], [...state.asksBusy], Math.floor(nowMs() / 60_000), state.queuedTombs.map((t) => [t.id, t.verb]), [...state.queuedOpen], snap.connected, state.stream, state.editorRev, state.selected, state.tombs.map((t) => [t.req.id, t.verb]), state.select.on, [...state.select.ids], state.last, wideQuery.matches]);
    case "grants":
      return JSON.stringify(snap.grants);
    case "activity":
      return JSON.stringify([snap.activity, snap.alerts, snap.deviceCodes, state.alerts, [...state.alertsBusy], !state.stream || !snap.connected, Math.floor(nowMs() / 60_000)]);
    case "sessions":
      return JSON.stringify([state.sessions, snap.pending.map((p) => [p.id, p.session && p.session.pane]), state.sessionSel]);
    case "chat":
      return JSON.stringify(["chat", wideQuery.matches]);
    default:
      return JSON.stringify([snap.mode, snap.notice, snap.connected, state.push, state.about, state.bypassOpen]);
  }
}

function syncChat() {
  const shown = state.tab === "chat" && state.chat.enabled;
  if (shown === chatShown) return;
  chatShown = shown;
  if (shown) chat.activate();
  else chat.deactivate();
}

function renderPanel(force) {
  const snap = state.snap;
  if (!snap) return;
  syncChat();
  const sig = signatureFor(state.tab);
  if (!force && signatures[state.tab] === sig) return;
  signatures[state.tab] = sig;
  const ctx = {
    nowMs: nowMs(),
    actions,
    wide: wideQuery.matches,
    selectedIndex: state.selected,
    modeDuration: state.modeDuration,
    bypassOpen: state.bypassOpen,
    push: state.push,
    about: state.about,
    tombstones: state.tombs,
    queuedTombs: state.queuedTombs,
    queuedOpen: state.queuedOpen,
    asksTombs: state.asksTombs,
    asksOpen: state.asksOpen,
    asksBusy: state.asksBusy,
    asksOff: snap.asksOff,
    select: state.select,
    last: state.last,
    lastActivity: [...snap.activity].reverse().find((row) => !row.raw && row.command),
    brokerOffline: !snap.connected,
    frozen: !state.stream || !snap.connected,
  };
  const panel = $("panel");
  switch (state.tab) {
    case "queue":
      paintQueue(panel, snap, ctx);
      noteMoves("queue", queueList());
      break;
    case "grants":
      replaceChildren(panel, grantsView(snap, ctx));
      paintGrantSheet();
      break;
    case "activity":
      renderActivityPanel(panel, force);
      break;
    case "chat":
      if (panel.firstElementChild !== chat.root) replaceChildren(panel, chat.root);
      break;
    case "sessions":
      replaceChildren(panel, state.sessions ? sessionsView(state.sessions, { ...ctx, pending: snap.pending, selectedIndex: state.sessionSel }) : h("p", { class: "empty dim", text: "Loading sessions…" }));
      break;
    default:
      replaceChildren(panel, settingsView(snap, ctx));
  }
  document.body.dataset.tab = state.tab;
  if (state.tab !== "queue") state.tops.queue = {};
  if (state.reveal) revealSelected();
}

const queueList = () => $("panel").querySelector("[data-cards]");

function measureTops(root) {
  const tops = {};
  if (!root) return tops;
  for (const card of root.querySelectorAll(":scope > .card[data-request]")) tops[card.dataset.request] = card.offsetTop;
  return tops;
}

function noteMoves(list, root) {
  const next = measureTops(root);
  state.moved[list] = trackMoves(state.tops[list], next, state.moved[list], Date.now());
  state.tops[list] = next;
}

function measureCard(root, id) {
  if (!root) return null;
  const cards = [...root.querySelectorAll(":scope > .card[data-request]")];
  const index = cards.findIndex((card) => card.dataset.request === String(id));
  return index < 0 ? null : { height: cards[index].offsetHeight, index };
}

function cardGeometry(id) {
  const queue = state.tab === "queue" ? measureCard(queueList(), id) : null;
  const dock = measureCard(dockRoot(), id);
  if (!queue && !dock) return null;
  return {
    queueHeight: queue ? queue.height : null,
    queueIndex: queue ? queue.index : 0,
    dockHeight: dock ? dock.height : null,
    dockIndex: dock ? dock.index : 0,
  };
}

function revealSelected() {
  state.reveal = false;
  const card = document.querySelector(wideQuery.matches && state.tab === "queue" ? "#panel .mini.selected" : "#panel .card.selected, #panel .srow-wrap.selected");
  if (card) card.scrollIntoView({ block: "nearest" });
}

function collapseTombstones() {
  const now = Date.now();
  const pending = state.snap ? state.snap.pending : [];
  const kept = settleTombstones(state.tombs, now, pending);
  if (kept.length === state.tombs.length) return;
  for (const t of state.tombs) if (!kept.some((k) => k.req.id === t.req.id)) state.intents.delete(t.req.id);
  state.tombs = kept;
  renderPanel(false);
  renderDock();
}

function alertsActive() {
  return state.tab === "activity" && state.activity.kind === "alerts";
}

async function loadAlerts() {
  const alerts = state.alerts;
  try {
    const data = await api("/api/alerts");
    alerts.items = data.alerts;
    alerts.error = "";
    alerts.loaded = true;
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) return showLock("Locked. Unlock to continue.");
    alerts.error = err && err.message ? err.message : "could not load alerts";
  }
  if (alertsActive()) paintActivity();
}

async function dismissAlert(a) {
  if (state.alertsBusy.has(a.id)) return;
  state.alertsBusy.add(a.id);
  paintActivity();
  const done = await guarded(api("/api/alerts/dismiss", { id: a.id }));
  state.alertsBusy.delete(a.id);
  if (done) await loadAlerts();
  else paintActivity();
}

function codeInput(id) {
  let input = state.codeInputs.get(id);
  if (!input) {
    input = h("input", { class: "input", type: "text", "aria-label": "Verification code", placeholder: "Paste the code", autocomplete: "off", autocapitalize: "off", autocorrect: "off", spellcheck: "false" });
    state.codeInputs.set(id, input);
  }
  return input;
}

const focusedCodeInput = () => [...state.codeInputs.values()].find((input) => input === document.activeElement);

function forgetCodeInputs(keep) {
  for (const [id, input] of state.codeInputs) {
    if (keep.has(id)) continue;
    input.value = "";
    state.codeInputs.delete(id);
  }
}

function codeFieldGone() {
  if (sheet.isOpen) return;
  sheet.show({ title: "Sign-in link gone", body: h("p", { text: "It was used, withdrawn or expired while you were in its code field. Activity has the outcome." }), cancelLabel: "Close" });
}

async function sendSignInCode(id) {
  const input = codeInput(id);
  const code = input.value.trim();
  if (code === "" || state.codeBusy.has(id)) return;
  input.value = "";
  input.blur();
  state.codeBusy.add(id);
  paintActivity();
  const done = await guarded(api("/api/gcp/login/code", { id, code }));
  state.codeBusy.delete(id);
  if (done) flash("Code handed to gcloud. The requester gets the result.", "pass");
  paintActivity();
  if (!done && !sheet.isOpen) input.focus();
}

function repeatsActive() {
  return state.tab === "activity" && state.activity.kind === "repeats";
}

const repeatList = () => (state.repeats.data ? state.repeats.data.groups : []);
const repeatSelected = () => repeatList()[state.repeats.sel];
const repeatAdvisor = () => Boolean(state.repeats.data && state.repeats.data.advisor);

async function loadRepeats() {
  const repeats = state.repeats;
  const keep = repeatSelected() ? repeatSelected().shape : "";
  repeats.loading = true;
  try {
    const data = await api("/api/repeat-asks?days=7");
    repeats.data = data;
    repeats.error = "";
    repeats.sel = keepSelection(data.groups, keep);
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) return showLock("Locked. Unlock to continue.");
    repeats.error = err && err.message ? err.message : "could not load repeats";
  } finally {
    repeats.loading = false;
  }
  if (repeatsActive()) paintActivity();
}

async function openRepeat(index) {
  state.repeats.sel = index;
  paintActivity();
  for (;;) {
    const g = repeatSelected();
    if (!g) return;
    const choice = await sheet.show(repeatSheet(g, { advisor: repeatAdvisor(), nowMs: nowMs() }));
    if (choice === "grant") return actions.grantRepeat(g);
    if (choice === "jev") {
      await actions.adviseRepeat(g);
      paintActivity();
    } else {
      return;
    }
  }
}

function renderActivityPanel(panel, rebuild) {
  keepFocus(focusedCodeInput, () => buildActivityPanel(panel, rebuild), codeFieldGone);
}

function buildActivityPanel(panel, rebuild) {
  let list = panel.querySelector(".activity-list");
  const unread = state.snap.alerts.unread;
  if (!list || rebuild || panel.dataset.unread !== String(unread)) {
    panel.dataset.unread = String(unread);
    list = h("div", { class: "activity-list" });
    const controls = activityControls(state.activity, {
      unread,
      setKind: (kind) => {
        state.activity.kind = kind;
        if (kind === "repeats") loadRepeats();
        if (kind === "alerts") loadAlerts();
        renderActivityPanel(panel, true);
      },
      setQuery: (q) => {
        state.activity.q = q;
        paintActivity();
      },
    });
    const refresh = state.activity.kind === "repeats" ? repeatsRefresh({ reload: loadRepeats }) : null;
    replaceChildren(panel, pageHead("Activity", refresh), controls, list);
    revealFilter(controls);
  }
  paintActivity();
}

function paintActivity() {
  keepFocus(focusedCodeInput, paintActivityList, codeFieldGone);
}

function paintActivityList() {
  const list = $("panel").querySelector(".activity-list");
  if (!list || !state.snap) return;
  if (state.activity.kind === "repeats") {
    const sig = JSON.stringify([state.repeats.data, state.repeats.error, state.repeats.sel, Math.floor(nowMs() / 60_000)]);
    if (list.dataset.sig === sig) return;
    list.dataset.sig = sig;
    replaceChildren(list, repeatsView(state.repeats, { nowMs: nowMs(), open: (i) => openRepeat(i), reload: loadRepeats }));
    return;
  }
  if (state.activity.kind === "alerts") {
    const sig = JSON.stringify([state.alerts, state.snap.deviceCodes, [...state.alertsBusy], [...state.codeBusy], Math.floor(nowMs() / 60_000)]);
    if (list.dataset.sig === sig) return;
    list.dataset.sig = sig;
    forgetCodeInputs(new Set(state.snap.deviceCodes.map((d) => d.id)));
    replaceChildren(list, alertsView(state.alerts, state.snap.deviceCodes, { nowMs: nowMs(), busy: state.alertsBusy, frozen: !state.stream || !state.snap.connected, dismiss: dismissAlert, newSession: newSessionFromAlert, send: sendAlert, reload: loadAlerts, codeInput, codeBusy: state.codeBusy, sendCode: sendSignInCode }));
    return;
  }
  delete list.dataset.sig;
  replaceChildren(list, activityRows(filterActivity(state.snap.activity, state.activity), nowMs()));
}

function render() {
  renderChrome();
  renderPanel(false);
  renderDock();
}

function applyQueue(previous, pending) {
  const change = queueChange({ pending: previous, selected: state.selected, layoutKey: state.layoutKey, quietUntil: state.quietUntil }, pending, Date.now());
  state.selected = change.selected;
  state.layoutKey = change.layoutKey;
  state.quietUntil = change.quietUntil;
  const hadPicks = state.select.ids.size > 0;
  state.select = batchSelection(state.select, change);
  if (hadPicks && state.select.ids.size === 0) flash("The queue changed. Selection cleared.", "flake");
  const before = state.tombs.length;
  state.tombs = openTombstones({ prevPending: previous, nextPending: pending, existing: state.tombs, geometry: cardGeometry, intents: state.intents, nowMs: Date.now() });
  if (state.tombs.length > before) setTimeout(collapseTombstones, TOMBSTONE_MS + 30);
  if (state.editor && state.editor.kind === "request" && !pending.some((p) => p.id === state.editor.requestId && p.fingerprint === state.editor.fingerprint)) {
    state.editor = null;
    state.editorView = null;
    state.editorRev++;
  }
}

function consumeWantedSelection(pending, asks) {
  if (state.wantSelect === "") return false;
  const wanted = state.wantSelect;
  const index = pending.findIndex((p) => String(p.id) === wanted);
  state.wantSelect = "";
  if (index < 0 && asks.some((a) => a.id === wanted)) {
    state.tab = "queue";
    return true;
  }
  if (index < 0) return false;
  state.selected = index;
  state.tab = "queue";
  state.reveal = true;
  return true;
}

function onState(snap) {
  if (snap.inputGranted === true) state.inputGranted = true;
  applyQueue(state.snap ? state.snap.pending : [], snap.pending);
  if (sheetGuardBroken(snap.pending)) {
    sheet.close();
    flash("That request changed or is gone. Look again.", "flake");
  }
  consumeWantedSelection(snap.pending, snap.asks);
  const queuedBefore = state.queuedTombs.length;
  state.queuedTombs = queuedTombstones({ prev: state.snap ? state.snap.queue : [], next: snap.queue, existing: state.queuedTombs, intents: state.queuedIntents, heights: state.tab === "queue" ? queuedHeights() : new Map(), nowMs: Date.now() });
  if (state.queuedTombs.length > queuedBefore) setTimeout(collapseQueuedTombs, TOMBSTONE_MS + 30);
  const asksBefore = state.asksTombs.length;
  state.asksTombs = queuedTombstones({ prev: state.snap ? state.snap.asks : [], next: snap.asks, existing: state.asksTombs, intents: state.asksIntents, heights: state.tab === "queue" ? asksHeights() : new Map(), nowMs: Date.now() });
  if (state.asksTombs.length > asksBefore) setTimeout(collapseAskTombs, TOMBSTONE_MS + 30);
  if (snap.alerts.rev !== state.alerts.rev) {
    state.alerts.rev = snap.alerts.rev;
    if (alertsActive()) loadAlerts();
  }
  state.snap = snap;
  state.offset = snap.serverNow - Date.now();
  render();
  buildWatch.seen(snap.build);
}

function startStream() {
  stopStream();
  state.lastEventAt = Date.now();
  source = new EventSource("/api/events");
  source.onopen = () => {
    state.lastEventAt = Date.now();
    state.stream = true;
    paintStrip();
    renderPanel(false);
    renderDock();
  };
  source.addEventListener("state", (e) => {
    state.lastEventAt = Date.now();
    onState(JSON.parse(e.data));
  });
  source.addEventListener("ping", () => {
    state.lastEventAt = Date.now();
  });
  source.addEventListener("locked", () => showLock("Locked. Unlock to continue."));
  source.onerror = async () => {
    state.stream = false;
    paintStrip();
    renderPanel(false);
    renderDock();
    if (source && source.readyState === EventSource.CLOSED) {
      const status = await api("/api/auth/status").catch(() => null);
      if (status && !status.unlocked) showLock("Locked. Unlock to continue.");
    }
  };
}

function stopStream() {
  if (source) source.close();
  source = null;
  state.stream = false;
}

function showLock(message) {
  stopStream();
  chat.reset();
  chatShown = false;
  state.chat.enabled = false;
  if (state.tab === "chat") state.tab = "queue";
  if (state.terminal) state.terminal.destroy();
  state.snap = null;
  state.sessions = null;
  state.repeats = { data: null, error: "", sel: 0, loading: false };
  state.alerts = { items: [], loaded: false, error: "", rev: -1 };
  state.alertsBusy.clear();
  forgetCodeInputs(new Set());
  state.codeBusy.clear();
  state.inputGranted = false;
  state.editor = null;
  state.select = { on: false, ids: new Set() };
  state.sheetGuard = null;
  sheet.close();
  state.tombs = [];
  state.queuedTombs = [];
  state.queuedIntents.clear();
  state.queuedOpen.clear();
  state.queuedBusy.clear();
  state.asksTombs = [];
  state.asksIntents.clear();
  state.asksOpen.clear();
  state.asksBusy.clear();
  state.intents.clear();
  state.inflight.clear();
  clearPrefetch();
  state.tops = { queue: {}, dock: {} };
  state.moved = { queue: {}, dock: {} };
  state.later.clear();
  state.dock = freshDock();
  renderDock();
  $("app").hidden = true;
  $("lockscreen").hidden = false;
  $("lock-message").textContent = message;
  $("unlock").focus();
  loginKeep.start();
}

async function enter() {
  loginKeep.stop();
  $("lockscreen").hidden = true;
  $("app").hidden = false;
  const snap = await guarded(api("/api/state"));
  if (snap) onState(snap);
  startStream();
  refreshSessions();
  refreshBell();
  refreshAbout();
  refreshChat();
}

async function refreshChat() {
  const data = await guarded(api("/api/chat"));
  if (!data || (data.enabled === true) === state.chat.enabled) return;
  state.chat.enabled = data.enabled === true;
  if (!state.chat.enabled && state.tab === "chat") state.tab = "queue";
  renderChrome();
  renderPanel(true);
}

async function doUnlock() {
  const button = $("unlock");
  button.disabled = true;
  try {
    await unlock();
    await enter();
  } catch (err) {
    if (!(err instanceof GestureCancelled)) $("lock-message").textContent = passkeyMessage(err, "login");
    prefetchLogin();
  } finally {
    button.disabled = false;
  }
}

function viewInsets() {
  const top = Math.max(0, $("hdr").getBoundingClientRect().bottom);
  const bar = [$("nav"), $("hints")].find((el) => getComputedStyle(el).display !== "none");
  const bottom = bar ? Math.max(0, window.innerHeight - bar.getBoundingClientRect().top) : 0;
  return { top, bottom };
}

function decideByKey(kind) {
  const req = state.snap.pending[state.selected];
  const card = document.querySelector("#panel .card.selected");
  if (!req || !card) return;
  if (!fullyInView(card.getBoundingClientRect(), window.innerHeight, viewInsets())) {
    card.scrollIntoView({ block: "nearest" });
    flash(SCROLLED_TEXT, "flake");
    return;
  }
  if (kind === "always") actions.always(req, { viaKey: true });
  else actions[kind](req);
}

function moveSelection(step) {
  if (state.tab === "queue") {
    const next = state.selected + step;
    if (next < 0 || next >= state.snap.pending.length) return;
    state.selected = next;
  } else if (state.tab === "sessions" && state.sessions) {
    const next = state.sessionSel + step;
    if (next < 0 || next >= flatSessions(state.sessions).length) return;
    state.sessionSel = next;
  } else if (repeatsActive()) {
    state.repeats.sel = moveRepeat(state.repeats.sel, step, repeatList().length);
    paintActivity();
    const row = document.querySelector("#panel .rrow.selected");
    if (row) row.scrollIntoView({ block: "nearest" });
    return;
  } else {
    return;
  }
  state.reveal = true;
  renderPanel(false);
}

function handleTerminalKey(e) {
  const action = terminalKeyAction(e, state.terminal.mode());
  if (!action) return;
  e.preventDefault();
  state.terminal.destroy();
  if (action.type === "closeToTab") switchTab(action.name);
}

function onKey(e) {
  if (sheet.isOpen) return;
  if (state.terminal) {
    if (!state.terminal.historyOpen()) handleTerminalKey(e);
    return;
  }
  const selected = state.snap ? state.snap.pending[state.selected] : undefined;
  const action = keyAction(e, {
    inField: isFieldTarget(e.target),
    hasSnap: Boolean(state.snap),
    dialogOpen: sheet.isOpen,
    selectMode: state.select.on,
    editorOpen: Boolean(state.editor),
    tab: state.tab,
    tabs: visibleTabs(state.chat.enabled),
    onTabs: e.target instanceof HTMLElement && e.target.closest("#tabrow, #nav") !== null,
    onBody: e.target === document.body,
    hasSelected: Boolean(selected),
    selectedGrantable: Boolean(selected && selected.grantable),
    canStartSession: newSessionAvailable(state.sessions),
    repeats: repeatsActive(),
    hasRepeat: Boolean(repeatSelected()),
    repeatGrantable: Boolean(repeatSelected() && repeatSelected().grantable),
    repeatAdvisable: Boolean(repeatSelected() && repeatActions(repeatSelected(), repeatAdvisor()).advise),
  });
  if (!action) return;
  switch (action.type) {
    case "tab":
      switchTab(action.name);
      break;
    case "tabStep": {
      const order = e.target.closest("#nav") ? navItems(state.chat.enabled) : visibleTabs(state.chat.enabled);
      switchTab(stepTab(order, state.tab, action.step, state.moreTab));
      e.preventDefault();
      break;
    }
    case "move":
      if (e.key.startsWith("Arrow") && (state.tab === "queue" || state.tab === "sessions" || repeatsActive())) e.preventDefault();
      moveSelection(action.step);
      break;
    case "newSession":
      actions.newSession();
      break;
    case "open":
      if (state.sessions && flatSessions(state.sessions)[state.sessionSel]) actions.openPane(flatSessions(state.sessions)[state.sessionSel]);
      break;
    case "repeatOpen":
      e.preventDefault();
      openRepeat(state.repeats.sel);
      break;
    case "repeatGrant":
      actions.grantRepeat(repeatSelected());
      break;
    case "repeatAdvise":
      actions.adviseRepeat(repeatSelected()).then(() => paintActivity());
      break;
    case "approve":
      decideByKey("approve");
      break;
    case "deny":
      decideByKey("deny");
      break;
    case "always":
      decideByKey("always");
      break;
    case "help":
      sheet.show({ title: "Keyboard", body: h("dl", { class: "kv" }, KEY_HELP.map(([keys, does]) => h("div", { class: "row" }, h("dt", { text: keys }), h("dd", { text: does })))), cancelLabel: "Close" });
      break;
    case "endSelect":
      actions.endSelect();
      break;
    case "grant":
      actions.openEditor(selected);
      break;
    case "hint":
      flash(DECIDE_HINT, "flake");
      break;
    case "closeEditor":
      actions.closeEditor();
      break;
    default:
  }
}

function touch() {
  const now = Date.now();
  if (now - lastPing < PING_EVERY_MS || !state.snap) return;
  lastPing = now;
  guarded(api("/api/ping", {}));
}

function tick() {
  buildWatch.recheck();
  if (!state.snap) return;
  if (streamStale(state.lastEventAt, Date.now())) {
    startStream();
    paintStrip();
    renderPanel(false);
    renderDock();
  }
  if (Date.now() - lastSessions > SESSIONS_EVERY_MS) refreshSessions();
  const now = nowMs();
  const live = pruneExpired(state.snap.pending, now);
  if (live.length !== state.snap.pending.length) {
    applyQueue(state.snap.pending, live);
    state.snap.pending = live;
    render();
    return;
  }
  for (const node of document.querySelectorAll(".req[data-expires]")) paintTimeout(node, now);
  for (const node of document.querySelectorAll(".expiry")) {
    const raw = node.dataset.expires;
    const clock = grantClock(raw === "" ? null : Number(raw), now);
    node.textContent = clock.text;
    node.className = `expiry gclock tone-${clock.tone}`;
  }
  for (const node of document.querySelectorAll(".mode-countdown[data-expires]")) {
    const raw = node.dataset.expires;
    if (raw !== "") node.textContent = `bypass ends in ${clockText(Number(raw) - now)}`;
  }
  paintGrantSheet();
  paintStrip();
}

$("unlock").addEventListener("click", doUnlock);
observeBuildHeader((build) => buildWatch.seen(build));
$("update-reload").addEventListener("click", () => location.reload());
$("mode").addEventListener("click", () => switchTab("settings"));
$("bell").addEventListener("click", onBell);
document.addEventListener("keydown", () => document.body.classList.add("kbd"));
document.addEventListener("pointerdown", () => document.body.classList.remove("kbd"));
wideQuery.addEventListener("change", () => renderPanel(true));
sheet.watch(renderDock);
watchDock($("dock"));
trackViewport(renderDock);
renderHints();
paintBell();
document.addEventListener("visibilitychange", async () => {
  if (document.hidden) return;
  if (!state.snap) {
    await api("/api/auth/status").catch(() => null);
    return;
  }
  refreshBell();
  const snap = await guarded(api("/api/state"));
  if (!state.snap) return;
  if (snap) onState(snap);
  startStream();
});
document.addEventListener("keydown", onKey);
document.addEventListener("pointerdown", touch);
document.addEventListener("keydown", touch);
setInterval(tick, 1000);

state.wantSelect = selectionFromSearch(location.search);
if (state.wantSelect !== "") history.replaceState(null, "", "/");

if ("serviceWorker" in navigator) {
  navigator.serviceWorker.register("/sw.js", { type: "module" }).catch(() => null);
  navigator.serviceWorker.addEventListener("message", (event) => {
    const id = event.data && event.data.type === "select" ? validSelection(event.data.id) : "";
    if (id === "" || !state.snap) return;
    state.wantSelect = id;
    if (consumeWantedSelection(state.snap.pending, state.snap.asks)) {
      renderChrome();
      renderPanel(true);
      renderDock();
    }
  });
}

(async () => {
  const status = await api("/api/auth/status").catch(() => null);
  if (!status) return showLock("Cannot reach broker-web.");
  if (status.unlocked) return enter();
  if (!status.enrolled) return showLock("No passkey is enrolled. Run broker-web enroll on the host, then open /enroll here.");
  showLock("Locked.");
})();
