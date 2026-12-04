import { h } from "./dom.js";
import { CUSTOM, CWD_MAX, LABEL_MAX, PROMPT_MAX, chosenCwd, cleanLabel, cwdChoices, machineName } from "./newsession.js";

function field(label, ...children) {
  return h("div", { class: "field" }, h("span", { class: "dim", text: label }), ...children);
}

function chipButton(text, onclick, extra = "") {
  return h("button", { class: `btn chipbtn${extra}`, type: "button", text, onclick });
}

function setText(el, text) {
  el.textContent = text || "";
  el.hidden = !text;
}

export function newSessionBody(config, initial, handlers) {
  const { machines, agents, panes } = config;
  const machineButtons = machines.map((m) => chipButton(machineName(m), () => handlers.machine(m)));
  const kindButtons = agents.map((k) => chipButton(k, () => handlers.change({ kind: k })));
  const label = h("input", { class: "input", value: initial.label, maxlength: String(LABEL_MAX), autocomplete: "off", autocapitalize: "none", spellcheck: "false", enterkeyhint: "next", "aria-label": "Name" });
  label.addEventListener("input", () => {
    const cleaned = cleanLabel(label.value);
    if (cleaned !== label.value) label.value = cleaned;
    handlers.change({ label: cleaned });
  });
  const custom = h("input", { class: "input", value: initial.customCwd, maxlength: String(CWD_MAX), placeholder: "/absolute/path", autocomplete: "off", autocapitalize: "none", spellcheck: "false", enterkeyhint: "next", "aria-label": "Directory, custom" });
  custom.addEventListener("input", () => handlers.change({ customCwd: custom.value }));
  const prompt = h("textarea", { class: "input message", rows: "4", maxlength: String(PROMPT_MAX), placeholder: "Optional. Sent once the agent is ready.", autocomplete: "off", "aria-label": "First message" });
  prompt.value = initial.prompt;
  prompt.addEventListener("input", () => handlers.change({ prompt: prompt.value }));
  const cwdList = h("div", { class: "chips stack", role: "group", "aria-label": "Directory" });
  const labelError = h("p", { class: "callout bad", role: "alert" });
  const cwdError = h("p", { class: "callout bad", role: "alert" });
  const promptError = h("p", { class: "callout bad", role: "alert" });
  const failure = h("p", { class: "callout bad", role: "alert" });
  const status = h("p", { class: "tone-flake", role: "status" });
  const faceId = h("p", { class: "dim" });
  const create = h("button", { class: "btn sheet-btn tone-btn-phos", type: "button", onclick: () => handlers.submit() });
  const nodes = [
    field("Machine", h("div", { class: "chips wrap", role: "group", "aria-label": "Machine" }, machineButtons)),
    field("Name", label, labelError),
    field("Directory", cwdList, custom, cwdError),
    field("Agent", h("div", { class: "chips wrap", role: "group", "aria-label": "Agent" }, kindButtons)),
    field("First message", prompt, promptError),
    failure,
    status,
    faceId,
    create,
  ];
  let listed = null;
  let cwdButtons = [];

  function pickCwd(value) {
    handlers.change({ cwd: value });
    if (value === CUSTOM) custom.focus();
  }

  function paintCwd(next) {
    if (listed !== next.machine) {
      listed = next.machine;
      const choices = cwdChoices(panes, next.machine).map((c) => ({ value: c.path, text: c.path }));
      cwdButtons = [...choices, { value: CUSTOM, text: "custom…" }].map((c) => ({ value: c.value, el: chipButton(c.text, () => pickCwd(c.value), " path") }));
      cwdList.replaceChildren(...cwdButtons.map((b) => b.el));
    }
    for (const b of cwdButtons) {
      b.el.setAttribute("aria-pressed", String(next.cwd === b.value));
      b.el.disabled = next.busy;
    }
  }

  function paint(next) {
    machines.forEach((m, i) => {
      machineButtons[i].setAttribute("aria-pressed", String(next.machine === m));
      machineButtons[i].disabled = next.busy;
    });
    agents.forEach((k, i) => {
      kindButtons[i].setAttribute("aria-pressed", String(next.kind === k));
      kindButtons[i].disabled = next.busy;
    });
    paintCwd(next);
    custom.hidden = next.cwd !== CUSTOM;
    if (custom.value !== next.customCwd) custom.value = next.customCwd;
    for (const el of [label, custom, prompt]) el.disabled = next.busy;
    setText(labelError, next.errors.label);
    setText(cwdError, next.errors.cwd);
    setText(promptError, next.errors.prompt);
    setText(failure, next.error);
    label.setAttribute("aria-invalid", String(Boolean(next.errors.label)));
    custom.setAttribute("aria-invalid", String(Boolean(next.errors.cwd)));
    prompt.setAttribute("aria-invalid", String(Boolean(next.errors.prompt)));
    setText(status, next.busy ? `Starting ${next.kind} in ${chosenCwd(next) || "…"}. This can take up to a minute.` : "");
    setText(faceId, config.faceId() && !next.busy ? "Starting a session types into a terminal: one Face ID per unlock." : "");
    create.disabled = next.busy;
    create.textContent = next.busy ? "Starting…" : "Create";
  }

  function focusError(next) {
    const target = next.errors.label ? label : next.errors.cwd ? (next.cwd === CUSTOM ? custom : null) : prompt;
    if (target) target.focus();
  }

  paint(initial);
  return { nodes, paint, focusError, focusName: () => label.focus() };
}
