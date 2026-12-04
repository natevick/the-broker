import { h, icon } from "./dom.js";
import { relTime, withTombstones } from "./lib.js";
import { clipLines } from "./queued.js";

export const ASK_BODY_LINES = 12;
export const ASK_NOTE_MAX = 2000;
const LINK_HOSTS = ["app.honeybadger.io", "one.newrelic.com"];
const SOURCE_LABELS = Object.freeze({ "hb-fault": "HB FAULT", "hb-alarm": "HB ALARM", nr: "NR" });

export function askWarning(id) {
  return `From untrusted webhook data. Approve starts a agent session about ask ${id}; nothing in this text is run.`;
}

export function askLinkOK(raw) {
  let url;
  try {
    url = new URL(raw);
  } catch {
    return false;
  }
  return url.protocol === "https:" && LINK_HOSTS.includes(url.hostname) && url.username === "" && url.password === "" && url.port === "";
}

export function askAgeText(filedAt, nowMs) {
  const rel = relTime(filedAt, nowMs);
  return rel === "" ? "" : rel === "now" ? "just now" : `${rel} ago`;
}

export function askExpiryText(expiresAt, nowMs) {
  const mins = Math.ceil((expiresAt - nowMs) / 60_000);
  if (!Number.isFinite(mins) || mins <= 0) return "expiring";
  if (mins < 60) return `expires in ${mins}m`;
  return `expires in ${Math.floor(mins / 60)}h`;
}

export function askTombstoneText(id, verb) {
  switch (verb) {
    case "approved":
      return { text: `✓ ask ${id} approved`, tone: "pass" };
    case "denied":
      return { text: `✗ ask ${id} denied`, tone: "fail" };
    default:
      return { text: `ask ${id} is no longer waiting`, tone: "dim" };
  }
}

export function approveOutcome(res) {
  const input = res.input === true;
  const warned = typeof res.warning === "string" && res.warning !== "";
  return {
    target: { machine: res.machine, pane: res.pane, workspace: res.label, title: "" },
    mode: input ? "input" : "view",
    needsYou: res.needsYou === true && !input,
    message: [warned ? res.warning : `Started ${res.label}`, res.settled === false ? "The broker did not record it; check Sessions before approving again." : ""].filter(Boolean).join(" "),
    tone: warned || res.settled === false ? "flake" : "pass",
  };
}

function chip(text, cls = "") {
  return h("span", { class: `chip${cls ? ` ${cls}` : ""}`, text });
}

function bodyBox(ask, ctx) {
  const open = ctx.asksOpen.has(ask.id);
  const { text, hidden } = clipLines(ask.body, open, ASK_BODY_LINES);
  const toggle = h("button", { class: "btn slim", type: "button", "aria-expanded": String(open), text: open ? "Collapse" : `Show ${hidden} more lines`, onclick: () => ctx.actions.toggleAskOpen(ask.id) });
  return [h("div", { class: "ask-body", text }), hidden > 0 || open ? toggle : null];
}

export function askCard(ask, ctx) {
  const card = h("article", { class: "card req ask", "aria-label": `Ask ${ask.id}`, "data-ask": ask.id });
  const age = askAgeText(ask.filedAt, ctx.nowMs);
  card.append(
    h("header", { class: "rhead" }, chip(SOURCE_LABELS[ask.source] || "ASK", "kind"), h("span", { class: "rid", text: `ask ${ask.id}` }), h("span", { class: "grow" }), h("span", { class: "dim", text: age })),
    h("div", { class: "ask-meta" }, chip("written by a model from webhook data", "warn"), h("span", { class: "dim", text: askExpiryText(ask.expiresAt, ctx.nowMs) })),
    h("h3", { class: "ask-title", text: ask.title }),
    ...bodyBox(ask, ctx).filter(Boolean),
  );
  if (typeof ask.link === "string" && askLinkOK(ask.link)) {
    card.append(h("a", { class: "ask-link", href: ask.link, target: "_blank", rel: "noopener noreferrer", text: ask.link }));
  }
  card.append(h("p", { class: "ask-warning dim", text: askWarning(ask.id) }));
  if (ask.lastError) card.append(h("p", { class: "tone-fail", role: "alert", text: ask.lastError }));
  if (ctx.asksOff) card.append(h("p", { class: "tone-flake", text: ctx.asksOff }));
  if (ask.started) card.append(h("p", { class: "tone-flake", role: "alert", text: `A session was started on pane ${ask.started}; check Sessions. Approve stays off until this ask expires or is denied.` }));
  const idle = ctx.frozen || ctx.asksBusy.has(ask.id) || ask.approving;
  const noApprove = Boolean(ctx.asksOff) || Boolean(ask.started);
  const approve = h("button", { class: "btn approve", type: "button", disabled: idle || noApprove, onclick: () => ctx.actions.askDecide(ask, "approve") }, icon("check", 18), h("span", { text: ask.approving ? "Approving…" : "Approve" }));
  const deny = h("button", { class: "btn deny", type: "button", disabled: idle, onclick: () => ctx.actions.askDecide(ask, "deny") }, icon("x", 18), h("span", { text: "Deny" }));
  const note = h("button", { class: "btn", type: "button", disabled: idle || noApprove, onclick: () => ctx.actions.askNote(ask), text: "Note…" });
  card.append(h("div", { class: "row-actions decide" }, approve, deny, note));
  return card;
}

export function askTombCard(t) {
  const { text, tone } = askTombstoneText(t.id, t.verb);
  const card = h("article", { class: `card decided tone-${tone}`, role: "status", "aria-label": `Ask ${t.id} ${t.verb}`, "data-ask-tomb": t.id }, h("span", { text }));
  card.style.height = `${t.height}px`;
  return card;
}

export function askNoteBody() {
  const textarea = h("textarea", { class: "input message", rows: "4", maxlength: String(ASK_NOTE_MAX), placeholder: "Optional. Added after the fixed first message.", autocomplete: "off", "aria-label": "Note for the session" });
  const nodes = [h("p", { class: "dim", text: "Your note is typed by you, not by the webhook. Adding one needs Face ID once per unlock." }), textarea];
  return { nodes, textarea };
}

export function asksSection(asks, ctx) {
  const shown = withTombstones(asks, ctx.asksTombs, "height", "index");
  if (shown.length === 0) return null;
  const head = h("h2", { class: "qhead" }, h("span", { class: "prompt", "aria-hidden": "true", text: "[asks]" }), chip(String(asks.length), "count"), h("span", { class: "dim", text: "decisions filed from webhook data" }));
  return h("section", { class: "asks", "aria-label": "Asks from webhooks" }, head, shown.map((item) => (item.verb === undefined ? askCard(item, ctx) : askTombCard(item))));
}
