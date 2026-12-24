import test from "node:test";
import assert from "node:assert/strict";

class FakeNode {
  constructor(tag = "") {
    this.tag = tag;
    this.attributes = {};
    this.children = [];
    this.listeners = {};
    this.className = "";
    this.textContent = "";
  }
  setAttribute(key, value) {
    this.attributes[key] = value;
  }
  addEventListener(type, fn) {
    this.listeners[type] = fn;
  }
  append(...nodes) {
    this.children.push(...nodes);
  }
}

globalThis.Node = FakeNode;
globalThis.document = {
  createElement: (tag) => new FakeNode(tag),
  createTextNode: (text) => Object.assign(new FakeNode("#text"), { textContent: text }),
};

const { alertsView } = await import("../static/alertsscreen.js");
const { keepFocus } = await import("../static/alertslib.js");
const { describePush } = await import("../static/swcore.js");

const all = (node) => [node, ...node.children.flatMap(all)];
const render = (deviceCodes, ctx) => alertsView({ items: [], loaded: true, error: "" }, deviceCodes, ctx).flatMap(all);

function context(extra = {}) {
  const sent = [];
  const inputs = new Map();
  return {
    sent,
    nowMs: 0,
    busy: new Set(),
    frozen: false,
    codeBusy: new Set(),
    codeInput: (id) => {
      if (!inputs.has(id)) inputs.set(id, new FakeNode("input"));
      return inputs.get(id);
    },
    sendCode: (id) => sent.push(id),
    ...extra,
  };
}

const signIn = { id: "gl7", session: "gcp", kind: "gcp-login", url: "https://accounts.google.com/o/oauth2/auth?x=1", link: true, code: "", expiresAt: 600000 };
const aws = { id: "dc1", session: "ops", url: "https://device.sso.us-east-1.amazonaws.com/", link: true, code: "WXYZ-ABCD", expiresAt: 600000 };

test("a gcloud sign-in shows its link and a code field that survives a redraw", () => {
  const ctx = context();
  const nodes = render([signIn], ctx);
  const link = nodes.find((n) => n.tag === "a");
  assert.equal(link.attributes.href, signIn.url);
  assert.equal(link.attributes.rel, "noopener noreferrer");
  assert.equal(nodes.find((n) => n.tag === "input"), ctx.codeInput("gl7"));
  assert.equal(render([signIn], ctx).find((n) => n.tag === "input"), ctx.codeInput("gl7"));
  assert.ok(!nodes.some((n) => n.tag === "pre"), "a sign-in has no user code to show");
});

test("submitting the sign-in form sends by id and never navigates", () => {
  const ctx = context();
  const form = render([signIn], ctx).find((n) => n.tag === "form");
  assert.ok(!("action" in form.attributes));
  let prevented = false;
  form.listeners.submit({ preventDefault: () => (prevented = true) });
  assert.equal(prevented, true);
  assert.deepEqual(ctx.sent, ["gl7"]);
});

test("the send button is off while a code is going and while the view is stale", () => {
  const button = (ctx) => render([signIn], ctx).find((n) => n.tag === "button");
  assert.ok(!("disabled" in button(context()).attributes));
  assert.ok("disabled" in button(context({ frozen: true })).attributes);
  assert.ok("disabled" in button(context({ codeBusy: new Set(["gl7"]) })).attributes);
});

test("a sign-in link the server did not allow is plain text, and AWS codes keep their own card", () => {
  const nodes = render([{ ...signIn, link: false }, aws], context());
  assert.equal(nodes.filter((n) => n.tag === "a").length, 1);
  assert.equal(nodes.find((n) => n.className === "devurl").textContent, signIn.url);
  assert.equal(nodes.find((n) => n.tag === "pre").textContent, "WXYZ-ABCD");
  assert.equal(nodes.filter((n) => n.tag === "form").length, 1);
});

test("a sign-in push is named for gcloud and an AWS one is unchanged", () => {
  assert.equal(describePush({ type: "devicecode", id: "gl7", count: 1 }).title, "gcloud login waiting");
  assert.equal(describePush({ type: "devicecode", id: "dc7", count: 1 }).title, "AWS login waiting");
  assert.ok(!JSON.stringify(describePush({ type: "devicecode", id: "gl7", count: 1 }).options.body).includes("gl7"));
});

test("a redraw gives the code field its focus back, and says so when the field is gone", () => {
  const run = (attached) => {
    let active = null;
    let lost = 0;
    const field = { focus: () => (active = attached ? field : null) };
    active = field;
    keepFocus(() => active ?? undefined, () => (active = null), () => (lost += 1));
    return { kept: active === field, lost };
  };
  assert.deepEqual(run(true), { kept: true, lost: 0 });
  assert.deepEqual(run(false), { kept: false, lost: 1 });
});

test("a redraw with no code field in focus moves nothing", () => {
  let painted = 0;
  keepFocus(() => undefined, () => (painted += 1), () => assert.fail("nothing was lost"));
  assert.equal(painted, 1);
});
