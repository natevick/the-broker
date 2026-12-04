import { h } from "./dom.js";
import { extendPlan, grantClock, grantLive, relTime } from "./lib.js";
import { durationPicker } from "./screens.js";
import { chip } from "./views.js";

function row(label, ...content) {
  return h("div", { class: "row" }, h("dt", { text: label }), h("dd", {}, ...content));
}

export function grantDetail(g, deps, form) {
  const uses = h("span", {});
  const expiry = h("span", { class: "g-expiry" });
  const created = h("time", { datetime: new Date(g.createdAt).toISOString(), title: new Date(g.createdAt).toISOString(), text: relTime(g.createdAt, Date.now()) });
  const rows = [row("Scope", chip(g.scope), g.profile ? chip(g.profile) : null), row("Creds", g.creds.length > 0 ? g.creds.map((c) => chip(c)) : h("span", { class: "dim", text: "none" }))];
  if (g.context) rows.push(row("Context", g.context));
  if (g.note) rows.push(row("Note", g.note));
  rows.push(row("Created", created), row("Uses", uses), row("Expires", expiry));

  let latest = g;
  const picker = durationPicker({
    value: form.duration,
    onChange: (v) => {
      form.duration = v;
      paintPlan(Date.now());
    },
    label: "Expire in",
  });
  const plan = h("p", { class: "callout warn", role: "status", hidden: true });
  const extendButton = h("button", { class: "btn sheet-btn tone-btn-phos", type: "button", text: "Extend", onclick: () => deps.extend(latest, form.duration) });
  const extendBox = h("div", { class: "field extend" }, h("span", { class: "dim", text: "Expire in (from now)" }), picker.el, plan, extendButton);
  function paintPlan(nowMs) {
    const next = extendPlan(latest, form.duration, nowMs);
    extendButton.textContent = next.label;
    extendButton.disabled = !next.valid;
    extendButton.classList.toggle("tone-btn-flake", next.shorter);
    extendButton.classList.toggle("tone-btn-phos", !next.shorter);
    plan.textContent = next.note;
    plan.hidden = next.note === "";
  }

  const pattern = h("textarea", { class: "input pattern", rows: "2", maxlength: "500", spellcheck: "false", autocomplete: "off", autocapitalize: "none", enterkeyhint: "done", "aria-label": "Pattern" });
  pattern.value = form.pattern;
  pattern.addEventListener("input", () => {
    if (pattern.value.includes("\n")) pattern.value = pattern.value.replace(/\n/g, " ");
    form.pattern = pattern.value;
  });
  pattern.addEventListener("keydown", (e) => {
    if (e.key === "Enter") {
      e.preventDefault();
      pattern.blur();
    }
  });
  const note = h("input", { class: "input", value: form.note, maxlength: "200", autocomplete: "off", enterkeyhint: "done", "aria-label": "Note" });
  note.addEventListener("input", () => (form.note = note.value));
  const editBox = h(
    "div",
    { class: "editbox", hidden: form.mode !== "edit" },
    h("label", { class: "field" }, h("span", { class: "dim", text: "Pattern" }), pattern),
    h("label", { class: "field" }, h("span", { class: "dim", text: "Note" }), note),
    h("div", { class: "row-actions" }, h("button", { class: "btn approve", type: "button", text: "Save", onclick: () => deps.save(g, { match: form.pattern, note: form.note }) }), h("button", { class: "btn", type: "button", text: "Cancel", onclick: () => toggleEdit(false) })),
  );
  const editButton = h("button", { class: "btn", type: "button", text: "Edit", onclick: () => toggleEdit(form.mode !== "edit") });
  const revokeButton = h("button", { class: "btn deny", type: "button", text: "Revoke", onclick: () => deps.revoke(g) });
  function toggleEdit(on) {
    form.mode = on ? "edit" : null;
    if (!on) {
      form.pattern = g.match;
      form.note = g.note;
      pattern.value = g.match;
      note.value = g.note;
    }
    editBox.hidden = !on;
    editButton.setAttribute("aria-pressed", String(on));
  }
  editButton.setAttribute("aria-pressed", String(form.mode === "edit"));
  const nodes = [h("pre", { class: "code", text: g.match }), h("dl", { class: "kv" }, rows), extendBox, h("div", { class: "row-actions" }, editButton, revokeButton), editBox];
  function paint(next, nowMs) {
    latest = next;
    paintPlan(nowMs);
    uses.textContent = String(next.uses);
    const clock = grantClock(next.expiresAt, nowMs);
    expiry.textContent = next.expiresAt === null ? "∞ never" : clock.text;
    expiry.className = `g-expiry tone-${clock.tone}`;
    extendBox.hidden = !grantLive(next, nowMs);
  }
  paint(g, Date.now());
  return { nodes, paint };
}
