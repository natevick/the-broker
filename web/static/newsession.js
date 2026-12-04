export const LABEL_MAX = 48;
export const CWD_MAX = 256;
export const PROMPT_MAX = 4000;
export const CWD_CHIPS_MAX = 6;
export const CUSTOM = "custom";
export const WAITING_TEXT = "The agent is waiting for you — answer its prompt in the terminal";
const WAITING_CODES = ["agent_not_ready", "agent_blocked"];

const UNSAFE = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/u;
const UNSAFE_EACH = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/gu;

export const machineName = (machine) => (machine === "" ? "local" : machine);

export function cleanLabel(text) {
  return text.replace(/[\r\n\t]+/g, " ").replace(UNSAFE_EACH, "");
}

export function labelError(text) {
  const label = cleanLabel(text).trim();
  if (label === "") return "Name the session.";
  if (Array.from(label).length > LABEL_MAX) return `Name is at most ${LABEL_MAX} characters.`;
  if (label.startsWith("-")) return "Name cannot start with -.";
  return "";
}

export function cwdError(text) {
  const cwd = text.trim();
  if (cwd === "") return "Pick a directory.";
  if (UNSAFE.test(cwd)) return "Directory has a control character.";
  if (!cwd.startsWith("/")) return "Directory must be an absolute path.";
  if (Array.from(cwd).length > CWD_MAX) return `Directory is at most ${CWD_MAX} characters.`;
  if (cwd.split("/").includes("..")) return "Directory cannot contain a .. segment.";
  return "";
}

export function promptError(text) {
  if (Array.from(text).length > PROMPT_MAX) return `First message is at most ${PROMPT_MAX} characters.`;
  if (UNSAFE.test(text.replace(/[\n\t]/g, ""))) return "First message has a control character.";
  return "";
}

export function cwdChoices(panes, machine) {
  const counts = new Map();
  for (const p of panes) {
    if (p.machine === machine && typeof p.cwd === "string" && cwdError(p.cwd) === "") counts.set(p.cwd, (counts.get(p.cwd) || 0) + 1);
  }
  return [...counts.entries()]
    .map(([path, count]) => ({ path, count }))
    .sort((a, b) => b.count - a.count || (a.path < b.path ? -1 : a.path > b.path ? 1 : 0))
    .slice(0, CWD_CHIPS_MAX);
}

function defaultCwd(panes, machine) {
  const top = cwdChoices(panes, machine)[0];
  return top ? top.path : CUSTOM;
}

export function newSessionState({ machines, agents, panes }) {
  const machine = machines[0] ?? "";
  return { machine, label: "", cwd: defaultCwd(panes, machine), customCwd: "", kind: agents[0] ?? "", prompt: "", busy: false, error: "", errors: {} };
}

export function pickMachine(state, machine, panes) {
  if (machine === state.machine) return state;
  return { ...state, machine, cwd: defaultCwd(panes, machine), customCwd: "", errors: { ...state.errors, cwd: "" } };
}

const CHANGE_CLEARS = { label: "label", cwd: "cwd", customCwd: "cwd", prompt: "prompt" };

export function applyChange(state, patch) {
  const errors = { ...state.errors };
  for (const key of Object.keys(patch)) delete errors[CHANGE_CLEARS[key]];
  return { ...state, ...patch, errors, error: "" };
}

export function chosenCwd(state) {
  return state.cwd === CUSTOM ? state.customCwd.trim() : state.cwd;
}

export function validateNewSession(state) {
  const errors = {};
  const label = labelError(state.label);
  const cwd = cwdError(chosenCwd(state));
  const prompt = promptError(state.prompt.replace(/\r\n?/g, "\n"));
  if (label) errors.label = label;
  if (cwd) errors.cwd = cwd;
  if (prompt) errors.prompt = prompt;
  if (Object.keys(errors).length > 0) return { ok: false, errors, body: null };
  const body = { machine: state.machine === "" ? "local" : state.machine, label: cleanLabel(state.label).trim(), cwd: chosenCwd(state), kind: state.kind };
  const message = state.prompt.replace(/\r\n?/g, "\n").trim();
  if (message !== "") body.prompt = message;
  return { ok: true, errors, body };
}

export function newSessionAvailable(data) {
  return Boolean(data) && Array.isArray(data.agents) && data.agents.length > 0 && Array.isArray(data.machines) && data.machines.length > 0;
}

export function waitingMissingText(machine, pane) {
  return `The agent is waiting in ${machineName(machine)}:${pane} — open it from Sessions once it appears`;
}

export function missingPaneText(err, missing) {
  return missing && err && err.status === 404 ? missing : "";
}

export function createOutcome(err) {
  const data = (err && err.data) || {};
  if (err && err.status === 409 && data.inputRequired === true) return { kind: "input" };
  if (err && err.status === 400) return { kind: "form", message: err.message };
  if (err && err.status === 429) return { kind: "form", message: err.message };
  if (data.pane && data.step === "prompt") return { kind: "open", message: err.message, tone: "fail", machine: data.machine, pane: data.pane, label: data.label };
  if (data.pane && data.step === "agent" && WAITING_CODES.includes(data.code)) return { kind: "open", message: WAITING_TEXT, tone: "flake", missing: waitingMissingText(data.machine, data.pane), machine: data.machine, pane: data.pane, label: data.label };
  if (data.step) return { kind: "partial", message: err.message };
  return { kind: "form", message: (err && err.message) || "request failed" };
}
