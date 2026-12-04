import assert from "node:assert/strict";
import test from "node:test";
import { ApiError } from "../static/api.js";
import { alertCaller, alertLabel, alertLocalTime, alertMessage, applySendChange, preselectTarget, sendOutcome, sendState, sendTargets, targetRow, validateSend } from "../static/alertsend.js";
import { PROMPT_MAX, validateNewSession, newSessionState } from "../static/newsession.js";

const AT = new Date(2026, 10, 26, 9, 5).getTime();
const alert = (over = {}) => ({ id: "ab12cd34ef", at: AT, text: "Deploy failed", session: "p3r8d2ne", status: "verified", pane: "w2:p1", read: false, ...over });
const pane = (machine, id, agent, state, workspace = id) => ({ machine, pane: id, agent, state, workspace, title: "", cwd: "" });
const data = (panes, over = {}) => ({ panes, errors: [], agents: ["claude", "codex"], machines: ["", "agent"], approvalMachines: ["agent"], ...over });

test("the prefilled message names the alert, its local time and a verified caller pane, then the text", () => {
  assert.equal(alertMessage(alert()), "agent alert ab12cd34ef (2026-11-26 09:05, caller: verified pane w2:p1):\n\nDeploy failed");
});

test("a caller that is not verified is unknown, even when it claims a pane", () => {
  assert.equal(alertCaller(alert({ status: "mismatch" })), "unknown");
  assert.equal(alertCaller(alert({ status: "unverified" })), "unknown");
  assert.equal(alertCaller(alert({ pane: "" })), "unknown");
  assert.match(alertMessage(alert({ status: "mismatch" })), /caller: unknown\):/);
});

test("a missing time reads unknown and does not print NaN", () => {
  assert.equal(alertLocalTime(0), "unknown time");
  assert.equal(alertLocalTime(NaN), "unknown time");
});

test("the message always fits the server's limit, cutting the alert text and not the header", () => {
  const long = alertMessage(alert({ text: "é".repeat(PROMPT_MAX * 2) }));
  assert.equal(Array.from(long).length, PROMPT_MAX);
  assert.ok(long.startsWith("agent alert ab12cd34ef"));
  assert.ok(long.endsWith("…"));
  assert.equal(alertMessage(alert({ text: "x".repeat(100) })).endsWith("…"), false);
});

test("control characters in the alert text are dropped but lines and tabs stay", () => {
  assert.ok(alertMessage(alert({ text: "a\r\nb\tc\u001b[31m\u202ed" })).endsWith("\n\na\nb\tc[31md"));
});

test("the suggested session name is alert- plus the id, and fits a name", () => {
  assert.equal(alertLabel(alert()), "alert-ab12cd34ef");
  assert.equal(Array.from(alertLabel(alert({ id: "x".repeat(80) }))).length, 48);
});

test("the new-session form takes the prefilled name and message and sends them as its first message", () => {
  const form = { ...newSessionState({ machines: [""], agents: ["claude"], panes: [{ machine: "", cwd: "/srv/app" }] }), label: alertLabel(alert()), prompt: alertMessage(alert()) };
  const check = validateNewSession(form);
  assert.equal(check.ok, true);
  assert.equal(check.body.label, "alert-ab12cd34ef");
  assert.equal(check.body.prompt, alertMessage(alert()));
});

const panes = [
  pane("", "w1:p1", "claude", "working", "acme"),
  pane("", "w2:p1", "codex", "idle", "infra"),
  pane("", "w9:p9", "broker-approve", "idle"),
  pane("", "w8:p1", "grok", "idle"),
  pane("agent", "w2:p1", "claude", "idle", "release-bot"),
  pane("agent", "w3:p1", "claude", "blocked", "stuck"),
  pane("agent", "w4:p1", "claude", "unknown", "odd"),
];

test("the picker lists only configured agent kinds, grouped by machine, and marks the ones that cannot take a message", () => {
  const groups = sendTargets(data(panes));
  assert.deepEqual(groups.map((g) => [g.machine, g.rows.map((r) => r.p.workspace)]), [
    ["", ["acme", "infra"]],
    ["agent", ["stuck", "release-bot", "odd"]],
  ]);
  const rows = Object.fromEntries(groups.flatMap((g) => g.rows).map((r) => [r.p.workspace, r.sendable]));
  assert.deepEqual(rows, { acme: true, infra: true, "release-bot": true, odd: false, stuck: false });
  assert.match(groups[1].rows.find((r) => r.p.workspace === "stuck").note, /Waiting on you/);
});

test("a machine with no agent sessions is left out, and no sessions at all is an empty list", () => {
  assert.deepEqual(sendTargets(data([pane("", "w1:p1", "claude", "idle")])).map((g) => g.machine), [""]);
  assert.deepEqual(sendTargets(data([pane("", "w8:p1", "grok", "idle")])), []);
  assert.deepEqual(sendTargets(data([])), []);
});

test("a verified alert preselects its pane when that pane is listed once", () => {
  const groups = sendTargets(data([pane("", "w2:p1", "claude", "idle"), pane("", "w1:p1", "claude", "idle")]));
  assert.deepEqual(preselectTarget(alert({ pane: "w2:p1" }), groups, []), { machine: "", pane: "w2:p1" });
});

test("a pane id listed on two machines is preselected only on the machine the agent runs on", () => {
  const groups = sendTargets(data(panes));
  assert.deepEqual(preselectTarget(alert({ pane: "w2:p1" }), groups, ["agent"]), { machine: "agent", pane: "w2:p1" });
  assert.equal(preselectTarget(alert({ pane: "w2:p1" }), groups, []), null);
  assert.equal(preselectTarget(alert({ pane: "w2:p1" }), groups, ["agent", ""]), null);
});

test("nothing is preselected for an unverified or mismatched alert, an unlisted pane or one that cannot take a message", () => {
  const groups = sendTargets(data(panes));
  assert.equal(preselectTarget(alert({ pane: "w1:p1", status: "unverified" }), groups, ["agent"]), null);
  assert.equal(preselectTarget(alert({ pane: "w1:p1", status: "mismatch" }), groups, ["agent"]), null);
  assert.equal(preselectTarget(alert({ pane: "w7:p7" }), groups, ["agent"]), null);
  assert.equal(preselectTarget(alert({ pane: "w3:p1" }), groups, ["agent"]), null);
  assert.equal(preselectTarget(alert({ pane: "" }), groups, ["agent"]), null);
});

test("the send form starts with the message and the preselected session", () => {
  const form = sendState(alert({ pane: "w1:p1" }), sendTargets(data(panes)), ["agent"]);
  assert.equal(form.text, alertMessage(alert({ pane: "w1:p1" })));
  assert.deepEqual(form.target, { machine: "", pane: "w1:p1" });
});

test("sending needs a session that can take a message and a non-empty message that fits", () => {
  const groups = sendTargets(data(panes));
  const form = (over) => ({ ...sendState(alert({ pane: "" }), groups, []), ...over });
  assert.deepEqual(Object.keys(validateSend(form({})).errors), ["target"]);
  assert.deepEqual(Object.keys(validateSend(form({ target: { machine: "agent", pane: "w3:p1" } })).errors), ["target"]);
  assert.deepEqual(Object.keys(validateSend(form({ target: { machine: "", pane: "w1:p1" }, text: " \n " })).errors), ["text"]);
  assert.match(validateSend(form({ target: { machine: "", pane: "w1:p1" }, text: "a".repeat(PROMPT_MAX + 1) })).errors.text, /^Message is at most/);
  assert.match(validateSend(form({ target: { machine: "", pane: "w1:p1" }, text: "a\u001bb" })).errors.text, /^Message has a control character/);
});

test("the request body names local as local, trims the message and carries the alert id", () => {
  const groups = sendTargets(data(panes));
  const base = sendState(alert({ pane: "" }), groups, []);
  assert.deepEqual(validateSend({ ...base, target: { machine: "", pane: "w1:p1" }, text: "  hi\r\nthere \n" }).body, { machine: "local", pane: "w1:p1", prompt: "hi\nthere", alertId: "ab12cd34ef" });
  assert.deepEqual(validateSend({ ...base, target: { machine: "agent", pane: "w2:p1" }, text: "hi" }).body, { machine: "agent", pane: "w2:p1", prompt: "hi", alertId: "ab12cd34ef" });
});

test("editing the message or the session clears only that error", () => {
  const form = { ...sendState(alert(), sendTargets(data(panes)), []), errors: { text: "x", target: "y" }, error: "boom" };
  assert.deepEqual(applySendChange(form, { text: "hi" }).errors, { target: "y" });
  assert.deepEqual(applySendChange(form, { target: null }).errors, { text: "x" });
  assert.equal(applySendChange(form, { text: "hi" }).error, "");
});

test("a target that is gone is found again by machine and pane, and not by pane alone", () => {
  const groups = sendTargets(data(panes));
  assert.equal(targetRow(groups, { machine: "agent", pane: "w2:p1" }).p.workspace, "release-bot");
  assert.equal(targetRow(groups, { machine: "", pane: "w2:p1" }).p.workspace, "infra");
  assert.equal(targetRow(groups, { machine: "agent", pane: "w1:p1" }), null);
  assert.equal(targetRow(groups, null), null);
});

test("the server's answers become a re-login, a refreshed picker or a message on the form", () => {
  assert.deepEqual(sendOutcome(new ApiError(409, "Face ID first", { inputRequired: true })), { kind: "input" });
  assert.deepEqual(sendOutcome(new ApiError(404, "no such session", {})), { kind: "gone", message: "no such session" });
  assert.deepEqual(sendOutcome(new ApiError(422, "that pane is not an agent session", {})), { kind: "gone", message: "that pane is not an agent session" });
  assert.deepEqual(sendOutcome(new ApiError(429, "too many messages", {})), { kind: "form", message: "too many messages" });
  assert.deepEqual(sendOutcome(new ApiError(502, "the message was not sent", { step: "prompt" })), { kind: "form", message: "the message was not sent" });
});
