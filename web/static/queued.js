import { h, icon } from "./dom.js";
import { TOMBSTONE_MS, relTime, tombstoneText, withTombstones } from "./lib.js";

export const COLLAPSE_LINES = 40;

export function clipLines(content, expanded, limit = COLLAPSE_LINES) {
  const lines = content.split("\n");
  if (expanded || lines.length <= limit) return { text: content, hidden: 0 };
  return { text: lines.slice(0, limit).join("\n"), hidden: lines.length - limit };
}

export function sizeText(bytes) {
  return bytes < 1024 ? `${bytes} B` : `${(bytes / 1024).toFixed(1)} KB`;
}

export function queuedTombstones({ prev, next, existing, intents, heights, nowMs }) {
  const kept = existing.filter((t) => nowMs - t.at < TOMBSTONE_MS && !next.some((q) => q.id === t.id));
  const added = prev
    .map((q, index) => ({ q, index }))
    .filter(({ q }) => !next.some((n) => n.id === q.id) && !kept.some((t) => t.id === q.id) && heights.has(q.id))
    .map(({ q, index }) => ({ id: q.id, verb: intents.get(q.id) || "gone", at: nowMs, height: heights.get(q.id), index }));
  return [...kept, ...added];
}

function kvRow(label, ...content) {
  return h("div", { class: "row" }, h("dt", { text: label }), h("dd", {}, ...content));
}

function chip(text, cls = "") {
  return h("span", { class: `chip${cls ? ` ${cls}` : ""}`, text });
}

function rows(item) {
  const out = [];
  if (item.kind === "write") out.push(kvRow("Path", item.path), kvRow("Size", sizeText(item.bytes)));
  if (item.cwd) out.push(kvRow("Cwd", item.cwd));
  if (item.profile) out.push(kvRow("Profile", chip(item.profile)));
  if (item.creds.length > 0) out.push(kvRow("Creds", item.creds.map((c) => chip(c))));
  if (item.awsProfile) out.push(kvRow("AWS", chip(item.awsProfile)));
  if (item.reason) out.push(kvRow("Reason", h("span", { class: "tone-flake", text: item.reason })));
  return out;
}

function contentBox(item, ctx) {
  const open = ctx.queuedOpen.has(item.id);
  const { text, hidden } = clipLines(item.content, open);
  const toggle = h("button", { class: "btn slim", type: "button", "aria-expanded": String(open), text: open ? "Collapse" : `Show ${hidden} more lines`, onclick: () => ctx.actions.toggleQueuedOpen(item.id) });
  return [h("pre", { class: "code qcontent", text: text === "" ? " " : text }), hidden > 0 || open ? toggle : null];
}

export function queuedCard(item, ctx) {
  const card = h("article", { class: "card req queued", "aria-label": `Queued ${item.id}`, "data-queued": String(item.id) });
  const age = relTime(item.queuedAt, ctx.nowMs);
  card.append(
    h("header", { class: "rhead" }, chip(item.kind === "write" ? "WRITE FILE" : "COMMAND", "kind"), h("span", { class: "rid", text: `#${item.id}` }), h("span", { class: "grow" }), h("span", { class: "dim", text: age === "" ? "queued" : `queued ${age} ago` })),
    h("pre", { class: `code${item.kind === "command" ? " prompted" : ""}`, text: item.action }),
    h("dl", { class: "kv" }, rows(item)),
  );
  if (item.kind === "write") card.append(...contentBox(item, ctx));
  const approve = h("button", { class: "btn approve", type: "button", disabled: ctx.frozen, onclick: () => ctx.actions.queuedDecide(item, "approve") }, icon("check", 18), h("span", { text: "Approve" }));
  const deny = h("button", { class: "btn deny", type: "button", disabled: ctx.frozen, onclick: () => ctx.actions.queuedDecide(item, "deny") }, icon("x", 18), h("span", { text: "Deny" }));
  card.append(h("div", { class: "row-actions decide two" }, approve, deny));
  return card;
}

export function queuedTombCard(t) {
  const { text, tone } = tombstoneText(t.id, t.verb);
  const card = h("article", { class: `card decided tone-${tone}`, role: "status", "aria-label": `Queued ${t.id} ${t.verb}`, "data-queued-tomb": String(t.id) }, h("span", { text }));
  card.style.height = `${t.height}px`;
  return card;
}

export function queuedSection(items, ctx) {
  const shown = withTombstones(items, ctx.queuedTombs, "height", "index");
  if (shown.length === 0) return null;
  const ids = items.map((item) => item.id);
  const denyAll = ids.length > 0 ? h("button", { class: "btn slim deny qdenyall", type: "button", disabled: ctx.frozen, onclick: () => ctx.actions.queuedDenyAll(ids), text: ["Deny all", `(${ids.length})`].join(" ") }) : null;
  const head = h("h2", { class: "qhead" }, h("span", { class: "prompt", "aria-hidden": "true", text: "[queued]" }), chip(String(items.length), "count"), h("span", { class: "dim", text: "held while nobody was at the prompt" }), denyAll);
  return h("section", { class: "queued", "aria-label": "Queued while unattended" }, head, shown.map((item) => (item.verb === undefined ? queuedCard(item, ctx) : queuedTombCard(item))));
}
