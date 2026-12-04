import assert from "node:assert/strict";
import test from "node:test";

globalThis.Node = class {};

class Txt extends Node {
  constructor(text) {
    super();
    this.textContent = text;
  }
}

class El extends Node {
  constructor(tag) {
    super();
    this.tagName = tag;
    this.children = [];
    this.attributes = new Map();
    this.className = "";
    this.style = {};
    this.dataset = {};
    this.listeners = {};
    this.own = null;
  }
  setAttribute(key, value) {
    this.attributes.set(key, String(value));
  }
  getAttribute(key) {
    return this.attributes.get(key) ?? null;
  }
  addEventListener(type, fn) {
    this.listeners[type] = fn;
  }
  append(...kids) {
    this.children.push(...kids);
  }
  replaceChildren(...kids) {
    this.children = kids;
  }
  set textContent(text) {
    this.children = [new Txt(String(text))];
  }
  get textContent() {
    return this.children.map((c) => c.textContent).join("");
  }
  set innerHTML(html) {
    this.children = [...html.matchAll(/<(\w+)[^>]*>/g)].map((m) => new El(m[1]));
  }
  get value() {
    return this.own ?? this.textContent;
  }
  set value(v) {
    this.own = v;
  }
}

globalThis.document = {
  createElement: (tag) => new El(tag),
  createElementNS: (_ns, tag) => new El(tag),
  createTextNode: (text) => new Txt(text),
};

const { ASK_BODY_LINES, askCard, askExpiryText, askAgeText, askLinkOK, askNoteBody, askTombstoneText, askWarning, approveOutcome, asksSection } = await import("../static/asks.js");

function all(el, tag) {
  const found = [];
  const walk = (node) => {
    if (!(node instanceof El)) return;
    if (node.tagName === tag) found.push(node);
    node.children.forEach(walk);
  };
  walk(el);
  return found;
}

const NOW = 1_792_800_000_000;
const ask = (over = {}) => ({ id: "A2B3", source: "hb-fault", title: "Deploy failed", body: "line one\nline two", link: "", filedAt: NOW - 3 * 3_600_000, expiresAt: NOW + 19 * 3_600_000, approving: false, lastError: "", ...over });
const ctx = (over = {}) => ({ nowMs: NOW, frozen: false, asksOff: "", asksOpen: new Set(), asksBusy: new Set(), asksTombs: [], actions: { askDecide() {}, askNote() {}, toggleAskOpen() {} }, ...over });
const button = (card, text) => all(card, "button").find((b) => b.textContent.includes(text));

test("a body and title full of HTML render as text and create no elements", () => {
  const card = askCard(ask({ title: "<b>bold</b>", body: "<img src=x onerror=alert(1)>\n<script>alert(2)</script>" }), ctx());
  for (const tag of ["img", "script", "b", "iframe"]) assert.equal(all(card, tag).length, 0, tag);
  assert.equal(all(card, "div").find((d) => d.className === "ask-body").textContent, "<img src=x onerror=alert(1)>\n<script>alert(2)</script>");
  assert.equal(all(card, "h3")[0].textContent, "<b>bold</b>");
});

test("a link becomes an anchor only for an https honeybadger or newrelic address", () => {
  const good = askCard(ask({ link: "https://app.honeybadger.io/projects/1/faults/2" }), ctx());
  const anchors = all(good, "a");
  assert.equal(anchors.length, 1);
  assert.equal(anchors[0].getAttribute("href"), "https://app.honeybadger.io/projects/1/faults/2");
  assert.match(anchors[0].getAttribute("rel"), /noreferrer/);
  assert.equal(all(askCard(ask({ link: "https://one.newrelic.com/x" }), ctx()), "a").length, 1);
  for (const bad of ["https://evil.example/x", "http://app.honeybadger.io/x", "javascript:alert(1)", "https://app.honeybadger.io.evil.example/x", "https://app.honeybadger.io@evil.example/x", "https://user:pw@app.honeybadger.io/x", "https://app.honeybadger.io:8443/x", "not a url", ""]) {
    assert.equal(all(askCard(ask({ link: bad }), ctx()), "a").length, 0, bad);
    assert.equal(askLinkOK(bad), false, bad);
  }
});

test("the note box opens empty whatever the ask says", () => {
  const { textarea, nodes } = askNoteBody(ask({ title: "SECRET-TITLE", body: "SECRET-BODY" }));
  assert.equal(textarea.value, "");
  assert.equal(textarea.textContent, "");
  assert.equal(nodes.map((n) => n.textContent).join(""), "Your note is typed by you, not by the webhook. Adding one needs Face ID once per unlock.");
});

test("the card is marked as model-written from webhook data and carries the fixed warning", () => {
  const card = askCard(ask(), ctx());
  const text = card.textContent;
  assert.ok(card.children.every((c) => c instanceof Node));
  assert.ok(text.includes("HB FAULT") && text.includes("ask A2B3") && text.includes("3h ago") && text.includes("expires in 19h"));
  assert.ok(text.includes("written by a model from webhook data"));
  assert.ok(text.includes(askWarning("A2B3")));
  assert.equal(askWarning("A2B3"), "From untrusted webhook data. Approve starts a agent session about ask A2B3; nothing in this text is run.");
});

test("Approve, Deny and Note call the actions with the ask, and a frozen or busy card disables them", () => {
  const calls = [];
  const actions = { askDecide: (a, verb) => calls.push([a.id, verb]), askNote: (a) => calls.push([a.id, "note"]), toggleAskOpen() {} };
  const card = askCard(ask(), ctx({ actions }));
  for (const label of ["Approve", "Deny", "Note…"]) button(card, label).listeners.click();
  assert.deepEqual(calls, [["A2B3", "approve"], ["A2B3", "deny"], ["A2B3", "note"]]);
  for (const over of [{ frozen: true }, { asksBusy: new Set(["A2B3"]) }]) {
    const idle = askCard(ask(), ctx(over));
    for (const label of ["Approve", "Deny", "Note…"]) assert.notEqual(button(idle, label).getAttribute("disabled"), null, label);
  }
  const approving = askCard(ask({ approving: true }), ctx());
  assert.ok(approving.textContent.includes("Approving…"));
});

test("when Approve is off the card says why and keeps only Deny usable", () => {
  const card = askCard(ask(), ctx({ asksOff: "Approve is off: agent is not listed" }));
  assert.ok(card.textContent.includes("Approve is off: agent is not listed"));
  assert.notEqual(button(card, "Approve").getAttribute("disabled"), null);
  assert.notEqual(button(card, "Note…").getAttribute("disabled"), null);
  assert.equal(button(card, "Deny").getAttribute("disabled"), null);
});

test("a long body is cut at twelve lines with the hidden count, and expands on request", () => {
  const body = Array.from({ length: 20 }, (_, i) => `l${i + 1}`).join("\n");
  const card = askCard(ask({ body }), ctx());
  assert.equal(all(card, "div").find((d) => d.className === "ask-body").textContent.split("\n").length, ASK_BODY_LINES);
  assert.ok(button(card, "Show 8 more lines"));
  const open = askCard(ask({ body }), ctx({ asksOpen: new Set(["A2B3"]) }));
  assert.equal(all(open, "div").find((d) => d.className === "ask-body").textContent, body);
  assert.ok(button(open, "Collapse"));
});

test("a failed approve shows its error in the card", () => {
  const card = askCard(ask({ lastError: "could not create the workspace" }), ctx());
  assert.ok(card.textContent.includes("could not create the workspace"));
});

test("the section is empty with no asks and no tombstones, and a tombstone holds the place of a decided ask", () => {
  assert.equal(asksSection([], ctx()), null);
  const tomb = { id: "A2B3", verb: "approved", at: NOW, height: 90, index: 0 };
  const section = asksSection([ask({ id: "C4D5" })], ctx({ asksTombs: [tomb] }));
  const text = section.textContent;
  assert.ok(text.includes("✓ ask A2B3 approved") && text.includes("ask C4D5") && text.includes("[asks]"));
  assert.deepEqual(askTombstoneText("A2B3", "denied"), { text: "✗ ask A2B3 denied", tone: "fail" });
  assert.equal(askTombstoneText("A2B3", "gone").tone, "dim");
});

test("expiry and age read in minutes, then hours", () => {
  assert.equal(askExpiryText(NOW + 19 * 3_600_000, NOW), "expires in 19h");
  assert.equal(askExpiryText(NOW + 90_000, NOW), "expires in 2m");
  assert.equal(askExpiryText(NOW - 1, NOW), "expiring");
  assert.equal(askAgeText(NOW - 10_000, NOW), "just now");
  assert.equal(askAgeText(NOW - 7_200_000, NOW), "2h ago");
});

test("an approved ask opens view-only unless the unlock already holds input, and a blocked session without it needs you", () => {
  const base = { ok: true, machine: "agent", pane: "w7:p1", label: "ask-A2B3", settled: true };
  assert.deepEqual(approveOutcome({ ...base, input: false, needsYou: false }), { target: { machine: "agent", pane: "w7:p1", workspace: "ask-A2B3", title: "" }, mode: "view", needsYou: false, message: "Started ask-A2B3", tone: "pass" });
  const held = approveOutcome({ ...base, input: true, needsYou: true });
  assert.equal(held.mode, "input");
  assert.equal(held.needsYou, false);
  const blocked = approveOutcome({ ...base, input: false, needsYou: true, warning: "the agent was blocked" });
  assert.equal(blocked.mode, "view");
  assert.equal(blocked.needsYou, true);
  assert.equal(blocked.message, "the agent was blocked");
  assert.equal(blocked.tone, "flake");
  const unrecorded = approveOutcome({ ...base, input: false, settled: false });
  assert.equal(unrecorded.tone, "flake");
  assert.equal(unrecorded.message, "Started ask-A2B3 The broker did not record it; check Sessions before approving again.");
  assert.equal(approveOutcome({ ...base, input: false, settled: false, warning: "the agent was blocked" }).message, "the agent was blocked The broker did not record it; check Sessions before approving again.");
});

test("a card whose session was started but never recorded names the pane and keeps Approve and Note off", () => {
  const card = askCard(ask({ started: "w7:p1" }), ctx());
  assert.ok(card.textContent.includes("A session was started on pane w7:p1; check Sessions. Approve stays off until this ask expires or is denied."));
  assert.notEqual(button(card, "Approve").getAttribute("disabled"), null);
  assert.notEqual(button(card, "Note…").getAttribute("disabled"), null);
  assert.equal(button(card, "Deny").getAttribute("disabled"), null);
  const clean = askCard(ask({ started: "" }), ctx());
  assert.ok(!clean.textContent.includes("check Sessions"));
  assert.equal(button(clean, "Approve").getAttribute("disabled"), null);
});
