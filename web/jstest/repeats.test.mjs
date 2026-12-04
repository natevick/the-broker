import assert from "node:assert/strict";
import test from "node:test";
import { ACTIVITY_FILTERS, isTypingTarget, keyAction } from "../static/lib.js";
import {
  ADVICE_NOTE,
  REPEAT_DURATION,
  adviceChip,
  adviceDetail,
  actsOnText,
  breakdownText,
  grantEditorFor,
  keepSelection,
  lastText,
  moveRepeat,
  repeatActions,
  repeatChip,
  repeatRow,
  repeatSummary,
  windowText,
} from "../static/repeats.js";

const NOW = Date.parse("2026-10-19T12:00:00Z");
const ago = (ms) => new Date(NOW - ms).toISOString();
const HOUR = 3_600_000;

const group = (over = {}) => ({
  shape: "kubectl get pods",
  tool: "kubectl",
  count: 12,
  approved: 9,
  denied: 2,
  timedOut: 1,
  firstAt: ago(5 * 24 * HOUR),
  lastAt: ago(2 * HOUR),
  distinct: 3,
  examples: [],
  command: "kubectl get pods -n web",
  latest: "kubectl get pods -n z",
  argvCount: 9,
  argv: ["kubectl", "get", "pods", "-n", "web"],
  creds: [],
  profile: "",
  awsProfile: "",
  session: null,
  autoNow: false,
  refusal: "not a known read",
  refusalFull: "kubectl get is not an allowlisted read prefix",
  grantable: true,
  grantRefusal: "",
  prefill: "kubectl get pods -n web",
  prefillNote: "",
  advice: null,
  ...over,
});

test("a row shows the shape, the count, the three outcomes and how long ago, in that order", () => {
  const row = repeatRow(group(), NOW);
  assert.equal(row.shape, "kubectl get pods");
  assert.equal(row.count, "12×");
  assert.equal(row.counts, "9 approved · 2 denied · 1 timed out · last 2h ago");
});

test("an outcome that never happened is left out of the row", () => {
  assert.equal(breakdownText(group({ approved: 4, denied: 0, timedOut: 0 })), "4 approved");
  assert.equal(breakdownText(group({ approved: 0, denied: 3, timedOut: 1 })), "3 denied · 1 timed out");
  assert.equal(repeatRow(group({ approved: 2, denied: 0, timedOut: 0, count: 2 }), NOW).counts, "2 approved · last 2h ago");
});

test("last seen reads as a relative time, and just now under a minute", () => {
  assert.equal(lastText(ago(30_000), NOW), "last just now");
  assert.equal(lastText(ago(5 * 60_000), NOW), "last 5m ago");
  assert.equal(lastText(ago(3 * 24 * HOUR), NOW), "last 3d ago");
  assert.equal(lastText("not a time", NOW), "");
  assert.equal(repeatRow(group({ lastAt: "" }), NOW).counts, "9 approved · 2 denied · 1 timed out");
});

test("a row that would auto-approve today is a green auto now chip", () => {
  assert.deepEqual(repeatChip(group({ autoNow: true, refusal: "" })), { text: "auto now", cls: "ok" });
});

test("a row that would still ask is a dim chip with the short refusal", () => {
  assert.deepEqual(repeatChip(group()), { text: "asks: not a known read", cls: "dim" });
  assert.deepEqual(repeatChip(group({ refusal: "" })), { text: "asks", cls: "dim" });
});

test("the row shows the latest command, quoted", () => {
  assert.equal(repeatRow(group(), NOW).command, '"kubectl get pods -n z"');
  assert.equal(repeatRow(group({ latest: "" }), NOW).command, '"kubectl get pods -n web"');
});

test("the sheet says Grant and Jev use the most asked command, and notes when the latest differs", () => {
  assert.equal(actsOnText(group()), "Grant and Jev use the most asked one, 9×; the latest differs");
  assert.equal(actsOnText(group({ latest: "kubectl get pods -n web" })), "Grant and Jev use the most asked one, 9×");
  assert.equal(actsOnText(group({ command: "" })), "");
});

test("the accessible label says what the row means without the chip colours", () => {
  assert.match(repeatRow(group(), NOW).label, /^kubectl get pods, asked 12 times, last 2h ago, would still ask$/);
  assert.match(repeatRow(group({ autoNow: true }), NOW).label, /would auto-approve now$/);
});

test("text from the agent stays text: the presenter never builds markup", () => {
  const row = repeatRow(group({ shape: "<img src=x onerror=alert(1)>", latest: "<b>x</b>" }), NOW);
  assert.equal(row.shape, "<img src=x onerror=alert(1)>");
  assert.equal(row.command, '"<b>x</b>"');
  for (const value of Object.values(row)) assert.ok(typeof value === "string" || value === null || typeof value === "object");
});

test("the Jev chip shows the choice and its probability to two places, toned by the choice", () => {
  assert.deepEqual(adviceChip({ choice: "read-only", p: 0.94, confidence: 0.81 }), { text: "Jev: read-only · 0.94", cls: "ok" });
  assert.deepEqual(adviceChip({ choice: "writes", p: 0.9, confidence: 0.7 }), { text: "Jev: writes · 0.90", cls: "bad" });
  assert.deepEqual(adviceChip({ choice: "reveals-secret", p: 0.6, confidence: 0.5 }), { text: "Jev: reveals-secret · 0.60", cls: "bad" });
  assert.deepEqual(adviceChip({ choice: "unsure", p: 0.5, confidence: 0.2 }), { text: "Jev: unsure · 0.50", cls: "warn" });
  assert.equal(adviceChip(null), null);
  assert.equal(repeatRow(group({ advice: { choice: "read-only", p: 0.94, confidence: 0.81 } }), NOW).advice.text, "Jev: read-only · 0.94");
});

test("the advice detail line carries the confidence, and the note says the table decides", () => {
  assert.equal(adviceDetail({ choice: "read-only", p: 0.94, confidence: 0.81 }), "probability 0.94 · confidence 0.81");
  assert.equal(adviceDetail(null), "");
  assert.equal(ADVICE_NOTE, "advice only — nothing auto-approves on Jev's answer");
});

test("the sheet offers Grant when the command is grantable and nothing else without Jev", () => {
  assert.deepEqual(repeatActions(group(), false), { grant: true, advise: false });
  assert.deepEqual(repeatActions(group({ grantable: false }), false), { grant: false, advise: false });
});

test("Ask Jev shows only with a key on the server and only for a row that would still ask", () => {
  assert.equal(repeatActions(group(), true).advise, true);
  assert.equal(repeatActions(group({ autoNow: true }), true).advise, false);
  assert.equal(repeatActions(group({ argv: [] }), true).advise, false);
  assert.equal(repeatActions(group(), false).advise, false);
});

test("there is no way to add to an auto-read list from a row, whatever Jev said", () => {
  const earned = { choice: "read-only", p: 0.99, confidence: 0.99 };
  assert.deepEqual(Object.keys(repeatActions(group({ advice: earned }), true)).sort(), ["advise", "grant"]);
});

test("Grant opens the editor on the exact pattern with the request's creds and profile, and 8h", () => {
  const editor = grantEditorFor(group({ creds: ["KUBE_TOKEN", "OTHER"], profile: "globex", awsProfile: "ops-ro", prefill: 'psql -c "select * from t"', prefillNote: "note" }));
  assert.equal(editor.pattern, 'psql -c "select * from t"');
  assert.equal(editor.prefill, editor.pattern);
  assert.equal(editor.prefillNote, "note");
  assert.equal(editor.duration, "8h");
  assert.equal(REPEAT_DURATION, "8h");
  assert.equal(editor.creds, "KUBE_TOKEN, OTHER");
  assert.equal(editor.profile, "globex");
  assert.equal(editor.awsProfile, "ops-ro");
  assert.equal(editor.title, "Grant for kubectl get pods");
});

test("the editor never widens the pattern: no star is inserted", () => {
  const editor = grantEditorFor(group({ prefill: "kubectl get pods -n web" }));
  assert.equal(editor.pattern.includes("*"), false);
  assert.equal(editor.pattern, group().prefill);
});

test("the list header counts asks and shapes", () => {
  assert.equal(repeatSummary({ days: 7, total: 334, groups: new Array(40).fill(1) }), "334 decided asks in 7 days · 40 shapes");
  assert.equal(repeatSummary({ days: 7, total: 1, groups: [1] }), "1 decided ask in 7 days · 1 shape");
  assert.equal(repeatSummary(null), "");
});

test("the window reads as first and last relative times", () => {
  assert.equal(windowText(group(), NOW), "first 5d ago · last 2h ago");
  assert.equal(windowText(group({ firstAt: ago(2 * HOUR) }), NOW), "2h ago");
  assert.equal(windowText(group({ firstAt: "", lastAt: "" }), NOW), "");
});

test("j and k stop at the ends and an empty list stays at zero", () => {
  assert.equal(moveRepeat(0, -1, 3), 0);
  assert.equal(moveRepeat(2, 1, 3), 2);
  assert.equal(moveRepeat(0, 1, 3), 1);
  assert.equal(moveRepeat(5, 1, 0), 0);
});

test("a reload keeps the selection on the same shape, or falls back to the top", () => {
  const groups = [group({ shape: "a b" }), group({ shape: "c d" })];
  assert.equal(keepSelection(groups, "c d"), 1);
  assert.equal(keepSelection(groups, "gone"), 0);
  assert.equal(keepSelection(groups, ""), 0);
});

test("Repeats is a segment next to the existing filters", () => {
  const ids = ACTIVITY_FILTERS.map((f) => f.id);
  assert.deepEqual(ids, ["all", "alerts", "allowed", "denied", "grants", "timeouts", "repeats"]);
  assert.equal(ACTIVITY_FILTERS.at(1).label, "Alerts");
  assert.equal(ACTIVITY_FILTERS.at(-1).label, "Repeats");
});

const base = { inField: false, hasSnap: true, dialogOpen: false, selectMode: false, editorOpen: false, tab: "activity", onTabs: false, onBody: true, hasSelected: false, selectedGrantable: false, repeats: true, hasRepeat: true, repeatGrantable: true, repeatAdvisable: true };
const press = (key, extra = {}) => ({ key, repeat: false, metaKey: false, ctrlKey: false, altKey: false, ...extra });
const route = (key, ctx = {}, extra = {}) => keyAction(press(key, extra), { ...base, ...ctx });

test("on Repeats j and k move, Enter opens, g grants and J asks Jev", () => {
  assert.deepEqual(route("j"), { type: "move", step: 1 });
  assert.deepEqual(route("k"), { type: "move", step: -1 });
  assert.deepEqual(route("Enter"), { type: "repeatOpen" });
  assert.deepEqual(route("g"), { type: "repeatGrant" });
  assert.deepEqual(route("J"), { type: "repeatAdvise" });
});

test("those keys do nothing a row cannot do", () => {
  assert.equal(route("g", { repeatGrantable: false }), null);
  assert.equal(route("J", { repeatAdvisable: false }), null);
  assert.equal(route("Enter", { hasRepeat: false }), null);
  assert.equal(route("Enter", { onBody: false }), null);
});

test("outside the Repeats segment g and J are not shortcuts and a on Repeats never approves", () => {
  assert.equal(route("J", { repeats: false }), null);
  assert.equal(route("g", { repeats: false, tab: "activity" }), null);
  assert.equal(route("a"), null);
  assert.equal(route("d"), null);
  assert.equal(route("A"), null);
});

test("typing in a field, a held key and a modifier never trigger them", () => {
  for (const key of ["g", "J", "Enter"]) {
    assert.equal(route(key, { inField: true }), null, key);
    assert.equal(route(key, {}, { repeat: true }), null, `${key} repeating`);
    assert.equal(route(key, {}, { ctrlKey: true }), null, `${key} with ctrl`);
  }
});

test("a sheet shortcut ignores a field being typed in but not a button inside the dialog", () => {
  assert.equal(isTypingTarget({ tagName: "INPUT" }), true);
  assert.equal(isTypingTarget({ tagName: "TEXTAREA" }), true);
  assert.equal(isTypingTarget({ tagName: "SELECT" }), true);
  assert.equal(isTypingTarget({ tagName: "DIV", isContentEditable: true }), true);
  assert.equal(isTypingTarget({ tagName: "BUTTON" }), false);
  assert.equal(isTypingTarget(null), false);
});
