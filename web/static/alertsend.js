import { sessionGroups } from "./lib.js";
import { LABEL_MAX, PROMPT_MAX, cleanLabel, promptError } from "./newsession.js";

export const DECISION_GUARD_MS = 500;
const BLOCKED_NOTE = "Waiting on you. Answer it in its terminal first.";
const UNKNOWN_NOTE = "Its state is unknown.";
const UNSAFE_KEEPING_NEWLINES = /(?![\n\t])[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/gu;

const pad = (n) => String(n).padStart(2, "0");

export function alertLocalTime(ms) {
  if (!Number.isFinite(ms) || ms <= 0) return "unknown time";
  const d = new Date(ms);
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function alertCaller(a) {
  return a.status === "verified" && a.pane !== "" ? `verified pane ${a.pane}` : "unknown";
}

export function alertMessage(a) {
  const head = `agent alert ${a.id} (${alertLocalTime(a.at)}, caller: ${alertCaller(a)}):\n\n`;
  const text = a.text.replace(/\r\n?/g, "\n").replace(UNSAFE_KEEPING_NEWLINES, "").trim();
  const room = Math.max(0, PROMPT_MAX - Array.from(head).length);
  const chars = Array.from(text);
  return head + (chars.length > room ? `${chars.slice(0, Math.max(0, room - 1)).join("")}…` : text);
}

export function alertLabel(a) {
  return Array.from(cleanLabel(`alert-${a.id}`).trim()).slice(0, LABEL_MAX).join("");
}

function targetNote(p) {
  if (p.state === "blocked") return BLOCKED_NOTE;
  if (p.state === "unknown") return UNKNOWN_NOTE;
  return "";
}

export function sendTargets(data) {
  return sessionGroups(data)
    .map((g) => ({ machine: g.machine, title: g.title, rows: g.rows.filter((p) => data.agents.includes(p.agent)).map((p) => ({ p, note: targetNote(p), sendable: targetNote(p) === "" })) }))
    .filter((g) => g.rows.length > 0);
}

export const sameTarget = (a, b) => Boolean(a) && Boolean(b) && a.machine === b.machine && a.pane === b.pane;

export function targetRow(groups, target) {
  return groups.flatMap((g) => g.rows).find((r) => sameTarget(r.p, target)) || null;
}

export function preselectTarget(a, groups, approvalMachines) {
  if (a.status !== "verified" || a.pane === "") return null;
  let hits = groups.flatMap((g) => g.rows).filter((r) => r.p.pane === a.pane);
  if (hits.length > 1) hits = hits.filter((r) => approvalMachines.includes(r.p.machine));
  return hits.length === 1 && hits[0].sendable ? { machine: hits[0].p.machine, pane: hits[0].p.pane } : null;
}

export function sendState(a, groups, approvalMachines) {
  return { alert: a, groups, text: alertMessage(a), target: preselectTarget(a, groups, approvalMachines), busy: false, error: "", errors: {} };
}

export function applySendChange(state, patch) {
  const errors = { ...state.errors };
  if ("target" in patch) delete errors.target;
  if ("text" in patch) delete errors.text;
  return { ...state, ...patch, errors, error: "" };
}

export function validateSend(state) {
  const text = state.text.replace(/\r\n?/g, "\n").trim();
  const errors = {};
  if (text === "") errors.text = "Write the message.";
  else if (promptError(text)) errors.text = promptError(text).replace(/^First message/, "Message");
  if (!targetRow(state.groups, state.target)?.sendable) errors.target = "Pick a session.";
  if (Object.keys(errors).length > 0) return { ok: false, errors, body: null };
  const { machine, pane } = state.target;
  return { ok: true, errors, body: { machine: machine === "" ? "local" : machine, pane, prompt: text, alertId: state.alert.id } };
}

export function sendOutcome(err) {
  const data = (err && err.data) || {};
  if (err && err.status === 409 && data.inputRequired === true) return { kind: "input" };
  if (err && (err.status === 404 || err.status === 422)) return { kind: "gone", message: err.message };
  return { kind: "form", message: (err && err.message) || "request failed" };
}
