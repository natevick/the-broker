import { h } from "./dom.js";
import { createReady } from "./lib.js";
import { durationPicker } from "./screens.js";

function field(label, input) {
  return h("label", { class: "field" }, h("span", { class: "dim", text: label }), input);
}

export function grantEditorBody(model, handlers) {
  const pattern = h("textarea", { class: "input pattern", rows: "2", maxlength: "500", spellcheck: "false", autocomplete: "off", autocapitalize: "none", autocorrect: "off", enterkeyhint: "done", "aria-label": "Pattern" });
  pattern.value = model.pattern;
  pattern.addEventListener("input", () => {
    if (pattern.value.includes("\n")) pattern.value = pattern.value.replace(/\n/g, " ");
    handlers.change({ pattern: pattern.value });
  });
  pattern.addEventListener("keydown", (e) => {
    if (e.key === "Enter") {
      e.preventDefault();
      pattern.blur();
    }
  });
  const picker = durationPicker({ value: model.duration, onChange: (duration) => handlers.change({ duration }), label: "Duration" });
  const note = h("input", { class: "input", value: model.note, maxlength: "200", autocomplete: "off", enterkeyhint: "done", "aria-label": "Note" });
  note.addEventListener("input", () => handlers.change({ note: note.value }));
  const contextBad = h("p", { class: "callout bad", role: "alert" });
  const warn = h("p", { class: "callout warn", role: "status" });
  const bad = h("p", { class: "callout bad", role: "alert" });
  const prefill = model.prefillNote ? h("p", { class: "callout warn", text: model.prefillNote }) : null;
  const scopeLine = h("p", { class: "tone-flake" });
  const context = h("div", { class: "tone-running" });
  const summary = h("p", { class: "summary" });
  const submit = h("button", { class: `btn sheet-btn ${model.kind === "request" ? "tone-btn-pass" : "tone-btn-phos"}`, type: "button", text: model.submitLabel, onclick: () => handlers.submit() });
  let scope = null;
  if (model.kind === "request" && model.scopeThisAllowed) {
    const thisBtn = h("button", { class: "btn segbtn", type: "button", text: "this session", onclick: () => handlers.change({ scopeThis: true }) });
    const allBtn = h("button", { class: "btn segbtn", type: "button", text: "all sessions", onclick: () => handlers.change({ scopeThis: false }) });
    scope = { el: h("div", { class: "seg", role: "group", "aria-label": "Scope" }, thisBtn, allBtn), thisBtn, allBtn };
  }
  let extra = null;
  if (model.kind === "new") {
    const creds = h("input", { class: "input", value: model.creds, autocomplete: "off", spellcheck: "false", placeholder: "GH_TOKEN, PGPASSWORD", "aria-label": "Credentials" });
    const profile = h("input", { class: "input", value: model.profile, autocomplete: "off", spellcheck: "false", "aria-label": "1Password profile" });
    const aws = h("input", { class: "input", value: model.awsProfile, autocomplete: "off", spellcheck: "false", "aria-label": "AWS profile" });
    creds.addEventListener("input", () => handlers.change({ creds: creds.value }));
    profile.addEventListener("input", () => handlers.change({ profile: profile.value }));
    aws.addEventListener("input", () => handlers.change({ awsProfile: aws.value }));
    extra = h("details", { class: "more" }, h("summary", { text: "Credentials, profile, AWS" }), contextBad, field("Credentials (comma separated)", creds), field("Profile", profile), field("AWS profile", aws));
  }
  const nodes = [
    prefill,
    h("div", { class: "field" }, h("span", { class: "dim", text: "Scope" }), scope ? scope.el : h("span", {}, h("span", { class: "chip", text: "all sessions" }), model.kind === "request" ? h("span", { class: "dim", text: " request unverified" }) : h("span", { class: "dim", text: " a new grant is never pinned" }))),
    scopeLine,
    field("Pattern", pattern),
    warn,
    bad,
    h("div", { class: "field" }, h("span", { class: "dim", text: "Duration" }), picker.el),
    field("Note", note),
    extra,
    context,
    summary,
    submit,
  ];
  function paint(next) {
    summary.textContent = next.summary || "…";
    warn.textContent = next.warn;
    warn.hidden = next.warn === "";
    bad.textContent = next.error;
    bad.hidden = next.error === "";
    scopeLine.textContent = next.scopeLine;
    scopeLine.hidden = next.scopeLine === "";
    context.replaceChildren(...next.context.map((line) => h("div", { text: line })));
    pattern.setAttribute("aria-invalid", String(next.refused));
    pattern.classList.toggle("refused", next.refused);
    contextBad.textContent = next.contextError || "";
    contextBad.hidden = !next.contextError;
    if (next.contextError && extra) extra.open = true;
    submit.disabled = !createReady(next);
    if (prefill) prefill.hidden = next.pattern !== next.prefill;
    if (scope) {
      scope.thisBtn.setAttribute("aria-pressed", String(next.scopeThis));
      scope.allBtn.setAttribute("aria-pressed", String(!next.scopeThis));
    }
    if (next.duration !== shownDuration) {
      shownDuration = next.duration;
      picker.set(next.duration);
    }
  }
  let shownDuration = model.duration;
  paint(model);
  return { nodes, paint };
}
