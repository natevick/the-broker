import { h, icon } from "./dom.js";
import { chip } from "./views.js";
import { ADVICE_NOTE, actsOnText, adviceChip, adviceDetail, repeatActions, repeatRow, repeatSummary, windowText } from "./repeats.js";

function listRow(g, index, ctx) {
  const row = repeatRow(g, ctx.nowMs);
  return h(
    "button",
    { class: `rrow${index === ctx.selected ? " selected" : ""}`, type: "button", "aria-label": row.label, onclick: () => ctx.open(index) },
    h("span", { class: "rtop" }, h("span", { class: "rshape", text: row.shape }), chip(row.chip.text, row.chip.cls)),
    h("span", { class: "rcounts" }, h("b", { class: "rcount", text: row.count }), row.counts ? ` · ${row.counts}` : ""),
    h("span", { class: "pat rcmd", text: row.command }),
    row.advice ? h("span", { class: "rjev" }, chip(row.advice.text, row.advice.cls)) : null,
  );
}

export function repeatsView(repeats, ctx) {
  if (repeats.error) {
    return [h("p", { class: "empty tone-fail", role: "alert", text: repeats.error }), h("div", { class: "row-actions" }, h("button", { class: "btn", type: "button", text: "Try again", onclick: () => ctx.reload() }))];
  }
  if (!repeats.data) return [h("p", { class: "empty dim", text: "Loading repeats…" })];
  const { data } = repeats;
  if (data.groups.length === 0) return [h("p", { class: "empty dim", text: `Nothing was asked and decided in the last ${data.days} days.` })];
  return [h("p", { class: "psub dim", text: repeatSummary(data) }), h("section", { class: "glist rlist", "aria-label": "Repeated asks" }, data.groups.map((g, i) => listRow(g, i, { ...ctx, selected: repeats.sel })))];
}

function kv(label, ...content) {
  return h("div", { class: "row" }, h("dt", { text: label }), h("dd", {}, ...content));
}

function sessionText(s) {
  if (!s) return h("span", { class: "dim", text: "none" });
  const status = s.status === "verified" ? "ok" : s.status === "mismatch" ? "bad" : "warn";
  return [s.name || "unnamed", " ", chip(s.status === "verified" ? "✓ verified" : s.status === "mismatch" ? "✗ ID mismatch" : "? unverified", status)];
}

export function repeatSheet(g, ctx) {
  const actions = repeatActions(g, ctx.advisor);
  const status = g.autoNow ? chip("auto now", "ok") : chip(g.refusal ? `asks: ${g.refusal}` : "asks", "dim");
  const jev = adviceChip(g.advice);
  const rows = [
    kv("Asked", `${g.count}× · ${g.approved} approved · ${g.denied} denied · ${g.timedOut} timed out`),
    windowText(g, ctx.nowMs) ? kv("When", windowText(g, ctx.nowMs)) : null,
    kv("Creds", g.creds.length > 0 ? g.creds.map((c) => chip(c)) : h("span", { class: "dim", text: "none" })),
    g.profile ? kv("Profile", chip(g.profile)) : null,
    g.awsProfile ? kv("AWS", chip(g.awsProfile)) : null,
    kv("Session", sessionText(g.session)),
    kv("Commands", `${g.distinct} distinct`),
  ];
  const body = [
    h("pre", { class: "code prompted", text: g.command || g.latest }),
    g.command ? h("p", { class: "dim", text: actsOnText(g) }) : null,
    g.latest && g.latest !== g.command ? h("div", { class: "rlatest" }, h("span", { class: "dim", text: "latest" }), h("pre", { class: "code", text: g.latest })) : null,
    h("div", { class: "rstatus" }, status, g.autoNow ? h("span", { class: "dim", text: "this would run without asking today" }) : h("span", { class: "dim", text: g.refusalFull || "this would ask" })),
    h("dl", { class: "kv" }, rows),
    g.examples.length > 1 ? h("ul", { class: "rexamples" }, g.examples.map((e) => h("li", {}, h("span", { class: "dim", text: `${e.count}× ` }), e.command))) : null,
  ];
  if (jev) body.push(h("div", { class: "rstatus" }, chip(jev.text, jev.cls), h("span", { class: "dim", text: adviceDetail(g.advice) })));
  if (jev || ctx.advisor) body.push(h("p", { class: "dim", text: ADVICE_NOTE }));
  if (!g.grantable) body.push(h("p", { class: "callout", text: `Can't be granted: ${g.grantRefusal || "this command is not grantable"}` }));
  const buttons = [];
  if (actions.grant) buttons.push({ label: "Grant…", value: "grant", tone: "phos", hint: "g" });
  if (actions.advise) buttons.push({ label: g.advice ? "Ask Jev again" : "Ask Jev", value: "jev", tone: "item", hint: "J" });
  return { title: g.shape, body, buttons, cancelLabel: "Close", tall: true, keys: { g: actions.grant ? "grant" : undefined, J: actions.advise ? "jev" : undefined } };
}

export function repeatsRefresh(ctx) {
  return h("button", { class: "btn icon slim", type: "button", "aria-label": "Refresh repeats", onclick: () => ctx.reload() }, icon("refresh", 18));
}
