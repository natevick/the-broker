import { h, icon, reconcile, replaceChildren } from "./dom.js";
import { DOCK_SETTLE_MS } from "./docklib.js";
import { asksSection } from "./asks.js";
import { queuedSection } from "./queued.js";
import { URGENT_MS, capName, clockText, commandParts, countdownFraction, relTime, sessionChips, sessionLine, tombstoneText, withTombstones } from "./lib.js";

// The command as text nodes and one span per argument. The spans keep a flag
// whole when a line wraps; only an argument wider than the line breaks, and
// then after a slash, or anywhere if it has none.
export function commandNodes(action) {
  return commandParts(action).flatMap((part) => {
    if (part.kind === "space") return [document.createTextNode(part.text)];
    return part.pieces.flatMap((piece, i) => [i > 0 ? document.createElement("wbr") : null, h("span", { class: "arg", text: piece })]).filter(Boolean);
  });
}

function diffLine(line) {
  let tone = "dim";
  if (line.startsWith("---") || line.startsWith("+++")) tone = "flake";
  else if (line.startsWith("+")) tone = "pass";
  else if (line.startsWith("-")) tone = "fail";
  return h("div", { class: `diff tone-${tone}`, text: line === "" ? " " : line });
}

export function chip(text, cls = "") {
  return h("span", { class: `chip${cls ? ` ${cls}` : ""}`, text });
}

const KIND_LABELS = Object.freeze({ command: "COMMAND", write: "WRITE FILE", "aws-login": "AWS LOGIN" });

export function paintTimeout(node, nowMs) {
  const expires = Number(node.dataset.expires);
  const timeout = Number(node.dataset.timeout);
  const fill = node.querySelector(".bar-fill");
  if (fill) fill.style.width = `${Math.round(countdownFraction(nowMs, expires, timeout) * 100)}%`;
  const clock = node.querySelector(".timeout-clock");
  if (clock) clock.textContent = clockText(expires - nowMs);
  node.classList.toggle("urgent", expires - nowMs < URGENT_MS);
}

function kvRow(label, ...content) {
  return h("div", { class: "row" }, h("dt", { text: label }), h("dd", {}, ...content));
}

function sessionRow(req) {
  const view = sessionChips(req.session);
  if (!view) return kvRow("Session", h("span", { class: "dim", text: "none" }));
  return kvRow(
    "Session",
    h("div", { class: "sline1" }, h("span", { class: "sname", title: req.session.name, text: view.name }), view.claimed ? chip("claimed", "claimed") : null),
    h("div", { class: "sline2" }, sessionLine(view).join(" "), " ", chip(view.status.text, view.status.tone)),
  );
}

function detailRows(req) {
  const rows = [sessionRow(req)];
  if (req.profile) rows.push(kvRow("Profile", chip(req.profile)));
  rows.push(kvRow("Creds", req.creds.length > 0 ? req.creds.map((c) => chip(c)) : h("span", { class: "dim", text: "none" })));
  if (req.aws) rows.push(kvRow("AWS", chip(req.aws.profile || "no profile"), req.aws.account ? chip(req.aws.account) : null, chip(req.aws.role || "no role"), chip(req.aws.sts ? "STS minted" : "STS not minted", req.aws.sts ? "warn" : "")));
  if (req.cwd) rows.push(kvRow("Cwd", req.cwd));
  if (req.reason) rows.push(kvRow("Reason", h("span", { class: "tone-flake", text: req.reason })));
  return rows;
}

function hint(ctx, key) {
  return ctx.hints ? h("span", { class: "kbd-hint", text: key }) : null;
}

function settleBar(elapsedMs) {
  const bar = h("span", { class: "settle-bar", "aria-hidden": "true" });
  bar.style.animationDuration = `${DOCK_SETTLE_MS}ms`;
  bar.style.animationDelay = `-${elapsedMs}ms`;
  return bar;
}

export function armDecisions(root, frozen) {
  for (const row of root.querySelectorAll(".decide.settling")) {
    row.classList.remove("settling");
    row.querySelector(".settle-bar").remove();
    for (const btn of row.querySelectorAll(".btn.approve, .btn.deny")) btn.disabled = frozen;
  }
}

export function decisionRow(req, ctx, third) {
  const { actions } = ctx;
  const approve = h("button", { class: "btn approve", type: "button", disabled: ctx.frozen || ctx.settling, onclick: () => actions.approve(req) }, icon("check", 18), h("span", { text: "Approve" }), hint(ctx, "a"));
  const deny = h("button", { class: "btn deny", type: "button", disabled: ctx.frozen || ctx.settling, onclick: () => actions.deny(req) }, icon("x", 18), h("span", { text: "Deny" }), hint(ctx, "d"));
  if (ctx.hints) {
    const always = h("button", { class: "btn always", type: "button", disabled: ctx.frozen || !req.allowAlways, onclick: () => actions.always(req) }, h("span", { text: "Always" }), hint(ctx, "A"));
    const grant = h("button", { class: "btn grant", type: "button", disabled: ctx.frozen || !req.grantable, onclick: () => actions.openEditor(req) }, h("span", { text: "Grant…" }), hint(ctx, "g"));
    return h("div", { class: "row-actions decide wide" }, approve, deny, always, grant, third);
  }
  return h("div", { class: `row-actions decide${ctx.settling ? " settling" : ""}` }, approve, deny, third, ctx.settling ? settleBar(ctx.settleElapsed) : null);
}

function moreButton(req, ctx) {
  return h("button", { class: "btn icon", type: "button", "aria-label": `More actions for request ${req.id}`, onclick: () => ctx.actions.openMore(req) }, icon("more", 20));
}

export function requestCard(req, ctx) {
  const { nowMs, selected } = ctx;
  const card = h("article", { class: `card req${selected ? " selected" : ""}${ctx.selectMode ? " picking" : ""}`, "aria-label": `Request ${req.id}`, "data-request": String(req.id) });
  const timed = req.expiresAt > 0;
  const pick = ctx.selectMode ? h("input", { type: "checkbox", class: "pick", "aria-label": `Select request ${req.id}` }) : null;
  card.append(
    h(
      "header",
      { class: "rhead" },
      pick,
      chip(KIND_LABELS[req.kind] || KIND_LABELS.command, "kind"),
      req.root ? chip("ROOT", "root") : null,
      h("span", { class: "rid", text: `#${req.id}` }),
      req.context ? chip(req.context, "ctx") : null,
      h("span", { class: "grow" }),
      timed ? h("span", { class: "timeout-clock" }) : null,
    ),
  );
  if (timed) {
    card.dataset.expires = String(req.expiresAt);
    card.dataset.timeout = String(req.timeoutMs || 0);
    if (req.timeoutMs > 0) card.append(h("div", { class: "bar" }, h("div", { class: "bar-fill" })));
    paintTimeout(card, nowMs);
  }
  card.append(h("pre", { class: `code${req.kind === "command" ? " prompted" : ""}` }, commandNodes(req.action)));
  if (req.details) card.append(h("div", { class: "diffbox" }, req.details.split("\n").map(diffLine)));
  card.append(h("dl", { class: "kv" }, detailRows(req)));
  if (pick) {
    card.addEventListener("click", (e) => {
      if (e.target !== pick) pick.click();
    });
    pick.addEventListener("change", () => ctx.actions.pick(req, pick.checked));
    return card;
  }
  if (ctx.later) {
    card.append(decisionRow(req, ctx, h("button", { class: "btn", type: "button", text: "Later", onclick: () => ctx.later(req) })));
    return card;
  }
  card.append(decisionRow(req, ctx, moreButton(req, ctx)));
  return card;
}

export function cardBody(req) {
  const nodes = [h("pre", { class: `code${req.kind === "command" ? " prompted" : ""}` }, commandNodes(req.action))];
  if (req.details) nodes.push(h("div", { class: "diffbox" }, req.details.split("\n").map(diffLine)));
  nodes.push(h("dl", { class: "kv" }, detailRows(req)));
  return nodes;
}

export const CLAIMED_HELP = "This pane is claimed by the requester, not verified. Check the session before deciding.";

export function compactCard(req, ctx) {
  const { pager } = ctx;
  const timed = req.expiresAt > 0;
  const view = sessionChips(req.session);
  const card = h("article", { class: `card req compact${ctx.frozen ? " is-frozen" : ""}`, "aria-label": `Request ${req.id}`, "data-request": String(req.id) });
  card.append(
    h(
      "header",
      { class: "rhead" },
      chip(KIND_LABELS[req.kind] || KIND_LABELS.command, "kind"),
      req.root ? chip("ROOT", "root") : null,
      h("button", { class: "rid linkid", type: "button", "aria-label": `Show request ${req.id} in full`, text: `#${req.id}`, onclick: () => ctx.openFull(req) }),
      pager.total > 1 ? h("button", { class: "btn icon slim", type: "button", "aria-label": "Previous request", disabled: pager.index === 0, onclick: () => pager.go(-1) }, icon("chevron-left", 16)) : null,
      pager.total > 1 ? h("span", { class: "dim", text: `${pager.index + 1}/${pager.total}` }) : null,
      pager.total > 1 ? h("button", { class: "btn icon slim", type: "button", "aria-label": "Next request", disabled: pager.index === pager.total - 1, onclick: () => pager.go(1) }, icon("chevron-right", 16)) : null,
      h("span", { class: "grow" }),
      timed ? h("span", { class: "timeout-clock" }) : null,
      ctx.collapse ? h("button", { class: "btn icon slim dock-collapse", type: "button", "aria-label": "Collapse the approval bar", "aria-expanded": "true", onclick: () => ctx.collapse() }, icon("chevron-down", 16)) : null,
    ),
  );
  if (timed) {
    card.dataset.expires = String(req.expiresAt);
    card.dataset.timeout = String(req.timeoutMs || 0);
    paintTimeout(card, ctx.nowMs);
  }
  card.append(
    h("button", { class: "code clamp2 prompted", type: "button", "aria-label": "Show the full request", onclick: () => ctx.openFull(req) }, h("span", { class: "clamp-text" }, commandNodes(req.action))),
    h("div", { class: "cline" }, h("span", { class: "ctext" }, h("span", { class: "sname", text: view ? capName(view.name, 28) : "no session" })), view && view.claimed ? h("button", { class: "chip claimed linkchip", type: "button", onclick: () => ctx.actions.explainClaim() }, "claimed pane ", icon("info", 12)) : null, ctx.laterCount > 0 ? h("button", { class: "chip linkchip later", type: "button", "aria-label": `Show ${ctx.laterCount} hidden requests`, onclick: () => ctx.showLater() }, `+${ctx.laterCount} later`) : null),
    h("div", { class: "cline" }, h("span", { class: "ctext" }, view ? `session ${view.id || "unknown"} ` : "", view ? chip(view.status.text, view.status.tone) : null, req.profile ? ` · ${req.profile}` : "", req.creds.length > 0 ? ` · ${req.creds.join(", ")}` : "")),
    h("p", { class: `creason tone-flake${ctx.frozen ? " frozen" : ""}`, role: ctx.frozen ? "status" : null, text: ctx.frozen ? FROZEN_TEXT : req.reason }),
  );
  card.append(decisionRow(req, ctx, h("button", { class: "btn", type: "button", text: "Later", onclick: () => ctx.later(req) })));
  return card;
}

// The collapsed dock: what is waiting, how many, and one line of the request.
// It carries no decision buttons; tapping it opens the full compact card.
export function dockBar(req, ctx) {
  const n = ctx.pager.total;
  const kind = KIND_LABELS[req.kind] || KIND_LABELS.command;
  const timed = req.expiresAt > 0;
  const bar = h(
    "button",
    {
      class: `dock-bar req${ctx.frozen ? " is-frozen" : ""}`,
      type: "button",
      "aria-expanded": "false",
      "aria-label": `${n} ${n === 1 ? "approval" : "approvals"} waiting. Open request ${req.id}, ${kind.toLowerCase()}: ${req.action}`,
      "data-request": String(req.id),
      onclick: () => ctx.expand(),
    },
    h(
      "span",
      { class: "dock-line" },
      h("span", { class: "dock-count tone-flake", text: `${n} waiting` }),
      h("span", { class: "dim dock-what", text: `#${req.id} ${kind}` }),
      req.root ? chip("ROOT", "root") : null,
      h("span", { class: "grow" }),
      timed ? h("span", { class: "timeout-clock" }) : null,
      icon("chevron-up", 16),
    ),
    h("span", { class: "dock-line dock-cmd" }, h("span", { class: "dock-cmd-text", text: req.action })),
  );
  if (timed) {
    bar.dataset.expires = String(req.expiresAt);
    bar.dataset.timeout = String(req.timeoutMs || 0);
    paintTimeout(bar, ctx.nowMs);
  }
  return bar;
}

export function laterStrip(ctx) {
  const n = ctx.laterCount;
  return h("article", { class: "card compact dock-later", "aria-label": "Hidden requests" }, h("span", { class: "ctext", text: `${n} request${n === 1 ? "" : "s"} hidden with Later` }), h("button", { class: "btn", type: "button", text: "Show", onclick: () => ctx.showLater() }));
}

export function miniRow(req, ctx) {
  const view = sessionChips(req.session);
  const row = h("div", { class: `mini req${ctx.selected ? " selected" : ""}`, role: "button", tabindex: "0", "data-id": String(req.id), "aria-label": `Request ${req.id}` });
  if (req.expiresAt > 0) {
    row.dataset.expires = String(req.expiresAt);
    row.dataset.timeout = String(req.timeoutMs || 0);
  }
  const pick = ctx.selectMode ? h("input", { type: "checkbox", class: "pick", "aria-label": `Select request ${req.id}` }) : null;
  row.append(
    h("div", { class: "mini-head" }, pick, h("span", { class: "rid", text: `#${req.id}` }), h("span", { class: "tone-phos mini-kind", text: KIND_LABELS[req.kind] || KIND_LABELS.command }), req.root ? chip("ROOT", "root") : null, h("span", { class: "grow" }), req.expiresAt > 0 ? h("span", { class: "timeout-clock" }) : null),
    h("div", { class: "mini-cmd", text: req.action }),
    h("div", { class: "mini-meta dim", text: [view ? `${capName(view.name, 24)}${view.claimed ? " (claimed)" : ""}` : "no session", view ? `${view.status.text.split(" ")[0]} ${view.id || "no id"}` : null, req.profile, req.creds.length > 0 ? req.creds.join(", ") : "none"].filter(Boolean).join(" · ") }),
  );
  if (req.expiresAt > 0) paintTimeout(row, ctx.nowMs);
  row.addEventListener("click", (e) => {
    if (pick && e.target === pick) return;
    if (pick) pick.click();
    else ctx.actions.selectRequest(req.id);
  });
  row.addEventListener("keydown", (e) => {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      row.click();
    }
  });
  if (pick) pick.addEventListener("change", () => ctx.actions.pick(req, pick.checked));
  return row;
}

export function paintMini(row, req, ctx) {
  row.classList.toggle("selected", Boolean(ctx.selected));
  const pick = row.querySelector(".pick");
  if (pick) pick.checked = ctx.picked;
}

export function paintCard(card, req, ctx) {
  card.classList.toggle("selected", Boolean(ctx.selected));
  for (const btn of card.querySelectorAll(".decide .btn.approve, .decide .btn.deny")) btn.disabled = Boolean(ctx.frozen);
  const pick = card.querySelector(".pick");
  if (pick) pick.checked = ctx.picked;
  for (const btn of card.querySelectorAll(".decide .btn.always")) btn.disabled = Boolean(ctx.frozen) || !req.allowAlways;
  for (const btn of card.querySelectorAll(".decide .btn.grant")) btn.disabled = Boolean(ctx.frozen) || !req.grantable;
}

export function tombstoneCard(t, key) {
  const { text, tone } = tombstoneText(t.req.id, t.verb);
  const card = h("article", { class: `card decided tone-${tone}`, role: "status", "aria-label": `Request ${t.req.id} ${t.verb}`, "data-request": String(t.req.id) }, h("span", { text }));
  card.style.height = `${t[`${key}Height`]}px`;
  return card;
}

export function paintTombstone(card, t) {
  const { text, tone } = tombstoneText(t.req.id, t.verb);
  card.className = `card decided tone-${tone}`;
  card.firstElementChild.textContent = text;
}

export function cardsWithTombstones(cards, tombstones, key) {
  return withTombstones(cards, tombstones, `${key}Height`, `${key}Index`).map((item) => (item.verb === undefined ? item : tombstoneCard(item, key)));
}

export const FROZEN_TEXT = "Not live — reconnecting. Approve and Deny are paused.";

export function frozenBanner() {
  return h("p", { class: "frozen-banner tone-flake", role: "status", text: FROZEN_TEXT });
}

function queueSkeleton() {
  const title = h("h1", { class: "ptitle", "aria-live": "polite" });
  const toggle = h("button", { class: "btn slim", type: "button", "aria-pressed": "false" }, icon("select", 16), h("span", { text: "Select" }));
  const sub = h("p", { class: "psub dim" });
  const banner = h("div", { class: "banner-slot" });
  const list = h("div", { class: "queue-list" });
  const detail = h("div", { class: "queue-detail" });
  const placeholder = h("p", { class: "empty dim detail-empty", text: "Select a request. j and k move." });
  const bar = h("div", { class: "selbar-slot" });
  const asks = h("div", { class: "asks-slot" });
  const queued = h("div", { class: "queued-slot" });
  const root = h("section", { class: "queue", "aria-label": "Approvals" }, h("div", { class: "phead" }, h("span", { class: "prompt", "aria-hidden": "true", text: "❯" }), title, h("span", { class: "grow" }), toggle), sub, banner, h("div", { class: "queue-body" }, list, detail), bar, asks, queued);
  return { root, title, toggle, sub, banner, list, detail, placeholder, bar, asks, queued };
}

function lastDecisionText(ctx) {
  if (ctx.last) return `last: #${ctx.last.id} ${ctx.last.verb} · ${relTime(ctx.last.at, ctx.nowMs)}`;
  const row = ctx.lastActivity;
  if (!row) return "";
  return `last: ${row.glyph || ""} ${row.command.length > 36 ? `${row.command.slice(0, 35)}…` : row.command}${row.timestamp ? ` · ${relTime(row.timestamp, ctx.nowMs)}` : ""}`.replace("  ", " ");
}

function selectionBar(ctx, pending) {
  const picked = pending.filter((p) => ctx.select.ids.has(p.id)).length;
  const all = picked === pending.length && picked > 0;
  return h(
    "div",
    { class: "selbar" },
    h(
      "div",
      { class: "row-actions" },
      h("button", { class: "btn", type: "button", text: all ? "None" : "All", onclick: () => ctx.actions.pickAll(!all) }),
      h("button", { class: "btn deny", type: "button", text: `Deny ${picked}`, disabled: picked === 0 || ctx.frozen, onclick: () => ctx.actions.denyPicked() }),
      h("button", { class: "btn", type: "button", text: "Cancel", onclick: () => ctx.actions.endSelect() }),
    ),
  );
}

const queueParts = new WeakMap();

function queuePartsFor(panel, ctx) {
  let parts = queueParts.get(panel);
  if (parts && panel.firstElementChild === parts.root) return parts;
  parts = queueSkeleton();
  parts.toggle.addEventListener("click", () => ctx.actions.toggleSelect());
  replaceChildren(panel, parts.root);
  queueParts.set(panel, parts);
  return parts;
}

export function paintQueue(panel, snap, ctx) {
  const parts = queuePartsFor(panel, ctx);
  const pending = snap.pending;
  const waiting = pending.length;
  parts.title.textContent = waiting === 0 ? (snap.connected ? "Nothing waiting" : "Broker is offline") : `${waiting} approval${waiting === 1 ? "" : "s"} waiting`;
  parts.sub.textContent = waiting === 0 && snap.connected ? lastDecisionText(ctx) : "";
  parts.sub.hidden = parts.sub.textContent === "";
  parts.toggle.hidden = waiting < 2 && !ctx.select.on;
  parts.toggle.setAttribute("aria-pressed", String(ctx.select.on));
  parts.toggle.classList.toggle("is-on", ctx.select.on);
  replaceChildren(parts.banner, ctx.frozen ? frozenBanner() : null);
  const cards = pending.map((req, i) => ({ type: "req", req, selected: i === ctx.selectedIndex, picked: ctx.select.ids.has(req.id) }));
  const mode = ctx.select.on ? "pick" : "act";
  const cardCtx = (item) => ({ ...ctx, selected: item.selected, picked: item.picked, selectMode: ctx.select.on, hints: ctx.wide });
  const paintItem = (el, item) => {
    if (item.type === "tomb") paintTombstone(el, item.tomb);
    else if (item.type === "mini") paintMini(el, item.req, cardCtx(item));
    else paintCard(el, item.req, cardCtx(item));
  };
  const createItem = (item) => {
    if (item.type === "tomb") return tombstoneCard(item.tomb, "queue");
    if (item.type === "mini") return miniRow(item.req, cardCtx(item));
    return requestCard(item.req, cardCtx(item));
  };
  const keyOf = (item) => {
    if (item.type === "tomb") return `tomb:${item.tomb.req.id}`;
    if (item.type === "mini") return `mini:${item.req.id}:${item.req.fingerprint}:${mode}:${item.req.session ? item.req.session.name : ""}`;
    return `${item.req.id}:${item.req.fingerprint}:${mode}${ctx.wide ? ":wide" : ""}:${item.req.session ? item.req.session.name : ""}`;
  };
  const withTombs = (list) => withTombstones(list, ctx.tombstones || [], "queueHeight", "queueIndex").map((item) => (item.type ? item : { type: "tomb", tomb: item }));
  parts.root.classList.toggle("wide", Boolean(ctx.wide));
  parts.list.removeAttribute("data-cards");
  parts.detail.removeAttribute("data-cards");
  if (ctx.wide) {
    parts.detail.dataset.cards = "1";
    reconcile(parts.list, cards.map((c) => ({ ...c, type: "mini" })), keyOf, createItem, paintItem);
    const shown = cards.filter((c) => c.selected);
    reconcile(parts.detail, withTombs(shown), keyOf, createItem, paintItem);
    if (parts.detail.children.length === 0 && waiting > 0) parts.detail.append(parts.placeholder);
    else if (parts.detail.children.length > 1) parts.placeholder.remove();
  } else {
    parts.list.dataset.cards = "1";
    reconcile(parts.list, withTombs(cards), keyOf, createItem, paintItem);
    replaceChildren(parts.detail);
  }
  replaceChildren(parts.bar, ctx.select.on && waiting > 0 ? selectionBar(ctx, pending) : null);
  replaceChildren(parts.asks, asksSection(snap.asks, ctx));
  replaceChildren(parts.queued, queuedSection(snap.queue, ctx));
}
