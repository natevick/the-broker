import assert from "node:assert/strict";
import test from "node:test";
import { ApiError } from "../static/api.js";
import { CUSTOM, CWD_CHIPS_MAX, applyChange, chosenCwd, cleanLabel, WAITING_TEXT, createOutcome, missingPaneText, waitingMissingText, cwdChoices, cwdError, labelError, machineName, newSessionAvailable, newSessionState, pickMachine, promptError, validateNewSession } from "../static/newsession.js";

const pane = (machine, cwd) => ({ machine, pane: "w1:p1", cwd });
const panes = [pane("", "/srv/app"), pane("", "/srv/app"), pane("", "/home/n"), pane("", "/srv/app"), pane("", "/home/n"), pane("agent", "/srv/agent"), pane("", ""), pane("", "relative"), pane("", "/a/../b"), pane("", undefined)];
const config = { machines: ["", "agent"], agents: ["claude", "codex"], panes };

test("directory chips are the distinct usable cwds of that machine, most used first, ties by path", () => {
  assert.deepEqual(cwdChoices(panes, ""), [
    { path: "/srv/app", count: 3 },
    { path: "/home/n", count: 2 },
  ]);
  assert.deepEqual(cwdChoices(panes, "agent"), [{ path: "/srv/agent", count: 1 }]);
  assert.deepEqual(cwdChoices(panes, "nowhere"), []);
  assert.deepEqual(cwdChoices([pane("", "/b"), pane("", "/a")], ""), [
    { path: "/a", count: 1 },
    { path: "/b", count: 1 },
  ]);
});

test("there are at most six directory chips", () => {
  const many = Array.from({ length: 12 }, (_, i) => pane("", `/d${String(i).padStart(2, "0")}`));
  assert.equal(cwdChoices(many, "").length, CWD_CHIPS_MAX);
});

test("a new session starts on local, the first agent and the most used directory", () => {
  assert.deepEqual(newSessionState(config), { machine: "", label: "", cwd: "/srv/app", customCwd: "", kind: "claude", prompt: "", busy: false, error: "", errors: {} });
});

test("with no panes to learn from the directory starts on custom", () => {
  assert.equal(newSessionState({ ...config, panes: [] }).cwd, CUSTOM);
});

test("switching machine re-picks that machine's most used directory and drops a typed custom one", () => {
  const typed = { ...newSessionState(config), cwd: CUSTOM, customCwd: "/typed", errors: { cwd: "x" } };
  const agent = pickMachine(typed, "agent", panes);
  assert.equal(agent.machine, "agent");
  assert.equal(agent.cwd, "/srv/agent");
  assert.equal(agent.customCwd, "");
  assert.equal(agent.errors.cwd, "");
  assert.equal(pickMachine(agent, "agent", panes), agent);
  assert.equal(pickMachine(agent, "other", []).cwd, CUSTOM);
});

test("the local machine is named local", () => {
  assert.equal(machineName(""), "local");
  assert.equal(machineName("agent"), "agent");
});

test("a name is cleaned of control and format characters and line breaks", () => {
  assert.equal(cleanLabel("a\nb\r\nc\td"), "a b c d");
  assert.equal(cleanLabel("a\u0000b\u001b[31m\u202e\u200bc\u2028d"), "ab[31mcd");
  assert.equal(cleanLabel("Fix login"), "Fix login");
});

test("name validation: required, at most 48 characters counted as characters, no leading hyphen", () => {
  assert.equal(labelError("Fix login"), "");
  assert.equal(labelError("日本語"), "");
  assert.equal(labelError("é".repeat(48)), "");
  assert.equal(labelError("😀".repeat(48)), "");
  assert.notEqual(labelError(""), "");
  assert.notEqual(labelError("   "), "");
  assert.notEqual(labelError("\u200b"), "");
  assert.notEqual(labelError("a".repeat(49)), "");
  assert.notEqual(labelError("😀".repeat(49)), "");
  assert.notEqual(labelError("-x"), "");
  assert.notEqual(labelError("--label"), "");
});

test("directory validation: absolute, no .. segment, at most 256 characters, no control characters", () => {
  for (const ok of ["/", "/srv/app", "/a b/c", "/a..b", "/srv/app/", `/${"a".repeat(255)}`, "  /srv/app  "]) assert.equal(cwdError(ok), "", ok);
  for (const bad of ["", "  ", "srv/app", "~/app", ".", "..", "/..", "/a/..", "/a/../b", `/${"a".repeat(256)}`, "/a\nb", "/a\u0000b", "/a\u001bb", "/a\u202eb"]) assert.notEqual(cwdError(bad), "", JSON.stringify(bad));
});

test("first message validation: optional, at most 4000 characters, newline and tab only", () => {
  for (const ok of ["", "hi", "a\nb\n\nc", "a\tb", "-x --wait", "a".repeat(4000), "é".repeat(4000)]) assert.equal(promptError(ok), "", ok.slice(0, 12));
  for (const bad of ["a".repeat(4001), "a\u0000", "a\u001b[201~", "a\u202e", "a\u2028"]) assert.notEqual(promptError(bad), "", JSON.stringify(bad.slice(0, 12)));
});

test("the chosen directory is the chip, or the trimmed custom text", () => {
  assert.equal(chosenCwd({ cwd: "/srv/app", customCwd: "/ignored" }), "/srv/app");
  assert.equal(chosenCwd({ cwd: CUSTOM, customCwd: "  /x/y " }), "/x/y");
});

test("a valid form becomes the request body; a blank first message is left out", () => {
  const form = { ...newSessionState(config), label: "  Fix login ", prompt: " \n " };
  const check = validateNewSession(form);
  assert.equal(check.ok, true);
  assert.deepEqual(check.body, { machine: "local", label: "Fix login", cwd: "/srv/app", kind: "claude" });
  const withPrompt = validateNewSession({ ...form, machine: "agent", cwd: CUSTOM, customCwd: " /tmp/x ", kind: "codex", prompt: "line1\r\nline2\n" });
  assert.deepEqual(withPrompt.body, { machine: "agent", label: "Fix login", cwd: "/tmp/x", kind: "codex", prompt: "line1\nline2" });
});

test("an invalid form reports every bad field and sends nothing", () => {
  const form = { ...newSessionState(config), label: "", cwd: CUSTOM, customCwd: "rel", prompt: "a\u0000" };
  const check = validateNewSession(form);
  assert.equal(check.ok, false);
  assert.equal(check.body, null);
  assert.deepEqual(Object.keys(check.errors).sort(), ["cwd", "label", "prompt"]);
});

test("editing a field clears only that field's error and the form error", () => {
  const form = { ...newSessionState(config), error: "boom", errors: { label: "a", cwd: "b", prompt: "c" } };
  assert.deepEqual(applyChange(form, { label: "x" }).errors, { cwd: "b", prompt: "c" });
  assert.deepEqual(applyChange(form, { customCwd: "/x" }).errors, { label: "a", prompt: "c" });
  assert.deepEqual(applyChange(form, { cwd: CUSTOM }).errors, { label: "a", prompt: "c" });
  assert.deepEqual(applyChange(form, { kind: "codex" }).errors, form.errors);
  assert.equal(applyChange(form, { kind: "codex" }).error, "");
  assert.equal(applyChange(form, { kind: "codex" }).kind, "codex");
});

test("the New button needs the server to report machines and agents", () => {
  assert.equal(newSessionAvailable({ machines: [""], agents: ["claude"] }), true);
  assert.equal(newSessionAvailable({ machines: [""], agents: [] }), false);
  assert.equal(newSessionAvailable({ machines: [], agents: ["claude"] }), false);
  assert.equal(newSessionAvailable({ panes: [] }), false);
  assert.equal(newSessionAvailable(null), false);
});

test("a missing input grant asks for Face ID again; validation and rate limits stay in the form", () => {
  assert.deepEqual(createOutcome(new ApiError(409, "needs", { inputRequired: true })), { kind: "input" });
  assert.deepEqual(createOutcome(new ApiError(400, "name is required")), { kind: "form", message: "name is required" });
  assert.deepEqual(createOutcome(new ApiError(429, "too many")), { kind: "form", message: "too many" });
  assert.deepEqual(createOutcome(new ApiError(0, "cannot reach broker-web")), { kind: "form", message: "cannot reach broker-web" });
});

test("a failed step closes the sheet; only a failed first message still opens the running agent", () => {
  const agent = new ApiError(502, "left open", { step: "agent", pane: "w7:p1", machine: "", label: "x" });
  assert.deepEqual(createOutcome(agent), { kind: "partial", message: "left open" });
  const workspace = new ApiError(502, "no workspace", { step: "workspace", pane: "", machine: "", label: "x" });
  assert.deepEqual(createOutcome(workspace), { kind: "partial", message: "no workspace" });
  const prompt = new ApiError(502, "not sent", { step: "prompt", pane: "w7:p1", machine: "agent", label: "x" });
  assert.deepEqual(createOutcome(prompt), { kind: "open", message: "not sent", tone: "fail", machine: "agent", pane: "w7:p1", label: "x" });
});

test("an agent blocked at startup still opens its terminal, with the waiting toast, so the prompt can be answered", () => {
  for (const code of ["agent_not_ready", "agent_blocked"]) {
    const err = new ApiError(502, "left open", { step: "agent", code, pane: "w7:p1", machine: "agent", label: "x" });
    assert.deepEqual(createOutcome(err), { kind: "open", message: WAITING_TEXT, tone: "flake", missing: "The agent is waiting in agent:w7:p1 — open it from Sessions once it appears", machine: "agent", pane: "w7:p1", label: "x" });
  }
});

test("every other agent failure, or a blocked one with no pane, stays a closed sheet with its message", () => {
  for (const code of ["timeout", "agent_pane_not_found", "invalid_agent_name", "", undefined]) {
    const err = new ApiError(502, "left open", { step: "agent", code, pane: "w7:p1", machine: "", label: "x" });
    assert.deepEqual(createOutcome(err), { kind: "partial", message: "left open" });
  }
  const noPane = new ApiError(502, "no workspace", { step: "agent", code: "agent_not_ready", pane: "", machine: "", label: "x" });
  assert.deepEqual(createOutcome(noPane), { kind: "partial", message: "no workspace" });
  const workspace = new ApiError(502, "no workspace", { step: "workspace", code: "agent_not_ready", pane: "w7:p1", machine: "", label: "x" });
  assert.deepEqual(createOutcome(workspace), { kind: "partial", message: "no workspace" });
});

test("a pane that is not listed yet gets the waiting-in text instead of no such session, and only for a 404", () => {
  const missing = waitingMissingText("", "w7:p1");
  assert.equal(missing, "The agent is waiting in local:w7:p1 — open it from Sessions once it appears");
  assert.equal(missingPaneText(new ApiError(404, "no such session"), missing), missing);
  assert.equal(missingPaneText(new ApiError(409, "occupied"), missing), "");
  assert.equal(missingPaneText(new ApiError(404, "no such session"), ""), "");
  assert.equal(missingPaneText(new Error("boom"), missing), "");
  assert.equal(missingPaneText(null, missing), "");
});
