import { h } from "./dom.js";
import { sessionHeadline, stateWord } from "./lib.js";
import { PROMPT_MAX, machineName } from "./newsession.js";
import { sameTarget } from "./alertsend.js";
import { stateTone } from "./termlib.js";

function field(label, ...children) {
  return h("div", { class: "field" }, h("span", { class: "dim", text: label }), ...children);
}

function setText(el, text) {
  el.textContent = text || "";
  el.hidden = !text;
}

function targetButton(r, onpick) {
  const { p } = r;
  const { name, sub } = sessionHeadline(p);
  return h(
    "button",
    { class: `srow target state-${p.state}`, type: "button", disabled: !r.sendable, "aria-pressed": "false", onclick: () => onpick({ machine: p.machine, pane: p.pane }) },
    h("span", { class: `sq tone-${stateTone(p.state)}`, "aria-hidden": "true" }),
    h(
      "span",
      { class: "smain" },
      h("span", { class: "sline" }, h("span", { class: "sname1", text: name })),
      sub ? h("span", { class: "stitle", text: sub }) : null,
      r.note ? h("span", { class: "stitle", text: r.note }) : null,
      h("span", { class: "smeta" }, h("span", { class: `tone-${stateTone(p.state)}`, text: stateWord(p.state) }), ` · ${p.agent} · ${machineName(p.machine)} ${p.pane}`),
    ),
  );
}

export function sendBody(config, initial, handlers) {
  const text = h("textarea", { class: "input message", rows: "8", maxlength: String(PROMPT_MAX), autocomplete: "off", "aria-label": "Message" });
  text.value = initial.text;
  text.addEventListener("input", () => handlers.change({ text: text.value }));
  const picker = h("div", { class: "sgroups", role: "group", "aria-label": "Session" });
  const textError = h("p", { class: "callout bad", role: "alert" });
  const targetError = h("p", { class: "callout bad", role: "alert" });
  const failure = h("p", { class: "callout bad", role: "alert" });
  const faceId = h("p", { class: "dim" });
  const send = h("button", { class: "btn sheet-btn tone-btn-phos", type: "button", onclick: () => handlers.submit() });
  const nodes = [field("Message", text, textError), field("Send to", picker, targetError), failure, faceId, send];
  let listed = null;
  let rows = [];

  function paintPicker(groups) {
    if (listed === groups) return;
    listed = groups;
    rows = [];
    const sections = groups.map((g) =>
      h(
        "section",
        { class: "sgroup", "aria-label": g.title },
        h("h2", { class: "ghead", text: `# ${g.title}` }),
        g.rows.map((r) => {
          const el = targetButton(r, handlers.pick);
          rows.push({ p: r.p, sendable: r.sendable, el });
          return el;
        }),
      ),
    );
    picker.replaceChildren(...(sections.length > 0 ? sections : [h("p", { class: "empty dim", text: "No agent sessions are running." })]));
  }

  function paint(next) {
    paintPicker(next.groups);
    for (const r of rows) {
      r.el.setAttribute("aria-pressed", String(sameTarget(r.p, next.target)));
      r.el.disabled = next.busy || !r.sendable;
    }
    text.disabled = next.busy;
    if (text.value !== next.text) text.value = next.text;
    setText(textError, next.errors.text);
    setText(targetError, next.errors.target);
    setText(failure, next.error);
    text.setAttribute("aria-invalid", String(Boolean(next.errors.text)));
    setText(faceId, config.faceId() && !next.busy ? "Sending types into a terminal: one Face ID per unlock." : "");
    send.disabled = next.busy;
    send.textContent = next.busy ? "Sending…" : "Send";
  }

  function focusError(next) {
    if (next.errors.text) text.focus();
  }

  paint(initial);
  return { nodes, paint, focusError };
}
