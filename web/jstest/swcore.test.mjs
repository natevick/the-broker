import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { describePush, denyAskFromNotification, denyFromNotification, focusOrOpen, notificationAction, parsePush } from "../static/swcore.js";

const swSource = readFileSync(new URL("../static/sw.js", import.meta.url), "utf8");
const coreSource = readFileSync(new URL("../static/swcore.js", import.meta.url), "utf8");

function response(status, body) {
  return { ok: status >= 200 && status < 300, status, json: async () => body };
}

function fakeFetch(handlers) {
  const calls = [];
  const fn = async (url, init = {}) => {
    calls.push({ url, init });
    const handler = handlers[`${init.method || "GET"} ${url}`];
    if (!handler) throw new Error(`unexpected ${init.method || "GET"} ${url}`);
    return handler(init);
  };
  fn.calls = calls;
  return fn;
}

const pending = { pending: [{ id: 1792000000041, fingerprint: "fp-41", action: "ignored" }, { id: 1792000000042, fingerprint: "fp-42" }] };

test("a push is parsed into a type, an opaque id and a count, and anything else is rejected", () => {
  assert.deepEqual(parsePush('{"t":"approval","id":"1792000000041","n":3}'), { type: "approval", id: "1792000000041", count: 3 });
  assert.deepEqual(parsePush('{"t":"broker"}'), { type: "broker", id: "", count: 1 });
  assert.deepEqual(parsePush('{"t":"grant","id":"g7"}'), { type: "grant", id: "g7", count: 1 });
  for (const bad of ["", "nope", "[]", "null", '"approval"', '{"t":"evil"}', '{"t":1}', "{}"]) assert.equal(parsePush(bad), null, bad);
  assert.equal(parsePush('{"t":"approval","id":"git push origin main"}').id, "");
  assert.equal(parsePush('{"t":"approval","id":"<img src=x>"}').id, "");
  assert.equal(parsePush('{"t":"approval","id":"' + "a".repeat(33) + '"}').id, "");
  assert.equal(parsePush('{"t":"approval","id":"1","n":-4}').count, 1);
  assert.equal(parsePush('{"t":"approval","id":"1","n":"9"}').count, 1);
  assert.equal(parsePush('{"t":"approval","id":"1","n":100000}').count, 1);
});

test("notification text is generic and never echoes anything from the payload", () => {
  const titles = new Map();
  for (const type of ["approval", "grant", "broker", "waiting", "alert", "devicecode", "test"]) {
    const { title, options } = describePush({ type, id: "SECRETID", count: 1 });
    titles.set(type, title);
    assert.ok(!JSON.stringify([title, options.body, options.tag]).includes("SECRETID"), type);
  }
  assert.deepEqual([...titles.values()], ["Approval waiting", "Grant expiring", "Broker disconnected", "Session waiting", "Alert from the agent", "AWS login waiting", "Test notification"]);
  assert.equal(describePush(null).title, "Broker notification");
  assert.equal(describePush({ type: "approval", id: "5", count: 4 }).title, "Approvals waiting");
  assert.match(describePush({ type: "approval", id: "5", count: 4 }).options.body, /^4 requests/);
  assert.equal(describePush({ type: "alert", id: "a1", count: 3 }).title, "Alerts from the agent");
  assert.match(describePush({ type: "alert", id: "a1", count: 3 }).options.body, /^3 new alerts/);
});

test("alert and device code pushes parse by type and id only, and open the app without a Deny", () => {
  assert.deepEqual(parsePush('{"t":"alert","id":"a1","n":2}'), { type: "alert", id: "a1", count: 2 });
  assert.deepEqual(parsePush('{"t":"devicecode","id":"dc7"}'), { type: "devicecode", id: "dc7", count: 1 });
  assert.equal(parsePush('{"t":"alert","id":"not an id"}').id, "");
  for (const type of ["alert", "devicecode"]) {
    assert.deepEqual(describePush({ type, id: "x", count: 1 }).options.actions, [{ action: "open", title: "Open" }]);
  }
});

test("a queued push parses by type and id only, names no command, and opens the app without a Deny", () => {
  assert.deepEqual(parsePush('{"t":"queued","id":"1793000000123"}'), { type: "queued", id: "1793000000123", count: 1 });
  assert.equal(parsePush('{"t":"queued","id":"psql -c drop"}').id, "");
  const { title, options } = describePush({ type: "queued", id: "SECRETID", count: 1 });
  assert.equal(title, "Queued command waiting");
  assert.ok(!JSON.stringify([title, options.body]).includes("SECRETID"));
  assert.deepEqual(options.actions, [{ action: "open", title: "Open" }]);
  assert.equal(notificationAction("deny", { type: "queued", id: "1793000000123", count: 1 }).kind, "open");
  assert.ok(!/approve/i.test(JSON.stringify(describePush({ type: "queued", id: "1", count: 1 }))));
});

test("approval notifications offer Deny and Open, never Approve, and only for a single known request", () => {
  const names = (event) => describePush(event).options.actions.map((a) => a.action);
  assert.deepEqual(describePush({ type: "approval", id: "41", count: 1 }).options.actions, [
    { action: "deny", title: "Deny" },
    { action: "open", title: "Open" },
  ]);
  assert.deepEqual(names({ type: "approval", id: "41", count: 2 }), ["open"]);
  assert.deepEqual(names({ type: "approval", id: "", count: 1 }), ["open"]);
  for (const type of ["grant", "broker", "waiting", "alert", "devicecode", "test"]) assert.deepEqual(names({ type: type, id: "x", count: 1 }), ["open"]);
  assert.deepEqual(names(null), ["open"]);
  const everything = [{ type: "approval", id: "1", count: 1 }, { type: "approval", id: "1", count: 9 }, { type: "grant", id: "g" }, { type: "broker" }, null];
  for (const event of everything) assert.ok(!/approve/i.test(JSON.stringify(describePush(event))));
  const { data } = describePush({ type: "approval", id: "41", count: 1 }).options;
  assert.deepEqual(Object.keys(data).sort(), ["count", "id", "type"]);
});

test("a click is a Deny only for the Deny button on a single approval, and everything else opens the app", () => {
  assert.deepEqual(notificationAction("deny", { type: "approval", id: "41", count: 1 }), { kind: "deny", id: "41" });
  assert.deepEqual(notificationAction("open", { type: "approval", id: "41", count: 1 }), { kind: "open", id: "41" });
  assert.deepEqual(notificationAction("", { type: "approval", id: "41", count: 1 }), { kind: "open", id: "41" });
  assert.deepEqual(notificationAction("approve", { type: "approval", id: "41", count: 1 }), { kind: "open", id: "41" });
  assert.equal(notificationAction("deny", { type: "approval", id: "41", count: 2 }).kind, "open");
  assert.equal(notificationAction("deny", { type: "grant", id: "g7", count: 1 }).kind, "open");
  assert.equal(notificationAction("deny", { type: "approval", id: "", count: 1 }).kind, "open");
  assert.equal(notificationAction("deny", { type: "approval", id: "a b", count: 1 }).kind, "open");
  assert.deepEqual(notificationAction("deny", null), { kind: "open", id: "" });
  assert.deepEqual(notificationAction("deny", undefined), { kind: "open", id: "" });
});

test("Deny fetches the state, sends the fingerprint it found for that id, and reports success", async () => {
  const fetchFn = fakeFetch({
    "GET /api/state": () => response(200, pending),
    "POST /api/deny": () => response(200, { ok: true }),
  });
  assert.equal(await denyFromNotification({ id: "1792000000042", fetchFn }), "denied");
  assert.deepEqual(fetchFn.calls.map((c) => `${c.init.method || "GET"} ${c.url}`), ["GET /api/state", "POST /api/deny"]);
  const post = fetchFn.calls[1].init;
  assert.deepEqual(JSON.parse(post.body), { id: 1792000000042, fingerprint: "fp-42" });
  assert.equal(post.headers["X-Broker-Web"], "1");
  assert.equal(post.headers["Content-Type"], "application/json");
  assert.equal(post.credentials, "same-origin");
  assert.equal(fetchFn.calls[0].init.credentials, "same-origin");
});

test("Deny opens the app instead when the session is locked, the fetch fails, or the request is gone", async () => {
  const locked = fakeFetch({ "GET /api/state": () => response(401, { ok: false }) });
  assert.equal(await denyFromNotification({ id: "1792000000041", fetchFn: locked }), "open");
  assert.equal(locked.calls.length, 1);

  const lockedWithBody = fakeFetch({ "GET /api/state": () => response(401, pending) });
  assert.equal(await denyFromNotification({ id: "1792000000041", fetchFn: lockedWithBody }), "open");
  assert.equal(lockedWithBody.calls.length, 1, "a refused state read must not lead to a deny");

  const offline = async () => {
    throw new TypeError("Failed to fetch");
  };
  assert.equal(await denyFromNotification({ id: "1792000000041", fetchFn: offline }), "open");

  const gone = fakeFetch({ "GET /api/state": () => response(200, pending) });
  assert.equal(await denyFromNotification({ id: "999", fetchFn: gone }), "open");
  assert.equal(gone.calls.length, 1);

  const garbled = fakeFetch({ "GET /api/state": () => ({ ok: true, json: async () => Promise.reject(new SyntaxError("bad")) }) });
  assert.equal(await denyFromNotification({ id: "1792000000041", fetchFn: garbled }), "open");

  for (const snap of [null, {}, { pending: "x" }, { pending: [{ id: 5 }] }, { pending: [{ id: 5, fingerprint: "" }] }]) {
    const f = fakeFetch({ "GET /api/state": () => response(200, snap) });
    assert.equal(await denyFromNotification({ id: "5", fetchFn: f }), "open");
    assert.equal(f.calls.length, 1, "no deny without a fingerprint");
  }
});

test("a stale or refused Deny (409, 401, 5xx, network) opens the app and is never reported as denied", async () => {
  for (const status of [409, 401, 403, 429, 500, 503]) {
    const fetchFn = fakeFetch({
      "GET /api/state": () => response(200, pending),
      "POST /api/deny": () => response(status, { ok: false }),
    });
    assert.equal(await denyFromNotification({ id: "1792000000041", fetchFn }), "open", String(status));
  }
  const broken = fakeFetch({
    "GET /api/state": () => response(200, pending),
    "POST /api/deny": () => {
      throw new TypeError("network down");
    },
  });
  assert.equal(await denyFromNotification({ id: "1792000000041", fetchFn: broken }), "open");
});

test("the service worker never contacts any endpoint but state and deny, and never mentions approving", () => {
  const endpoints = new Set([...(swSource + coreSource).matchAll(/\/api\/[A-Za-z0-9/_-]+/g)].map((m) => m[0]));
  assert.deepEqual([...endpoints].sort(), ["/api/asks/deny", "/api/deny", "/api/state"]);
  assert.ok(!swSource.includes("/api/approve") && !coreSource.includes("/api/approve"));
  assert.ok(!/approve/i.test(swSource) && !/approve/i.test(coreSource));
  assert.ok(!/innerHTML|eval\(|new Function|importScripts|XMLHttpRequest|WebSocket|sendBeacon/.test(swSource + coreSource));
  assert.ok(!/https?:\/\//.test(swSource + coreSource));
});

test("an ask push parses by type and id, offers exactly Deny and Open, and never echoes anything but the id", () => {
  assert.deepEqual(parsePush('{"t":"ask","id":"A2B3"}'), { type: "ask", id: "A2B3", count: 1 });
  assert.equal(parsePush('{"t":"ask","id":"<img src=x>"}').id, "");
  const { title, options } = describePush({ type: "ask", id: "A2B3", count: 1 });
  assert.equal(title, "Ask A2B3 waiting");
  assert.deepEqual(options.actions.map((a) => a.action), ["deny", "open"]);
  assert.ok(!/approve/i.test(JSON.stringify(options)));
  assert.deepEqual(Object.keys(options.data).sort(), ["count", "id", "type"]);
  assert.deepEqual(describePush({ type: "ask", id: "", count: 1 }).options.actions.map((a) => a.action), ["open"]);
});

test("Deny on an ask notification denies that ask by id, and everything else opens the app", async () => {
  assert.deepEqual(notificationAction("deny", { type: "ask", id: "A2B3", count: 1 }), { kind: "denyAsk", id: "A2B3" });
  assert.deepEqual(notificationAction("open", { type: "ask", id: "A2B3", count: 1 }), { kind: "open", id: "A2B3" });
  assert.deepEqual(notificationAction("approve", { type: "ask", id: "A2B3", count: 1 }), { kind: "open", id: "A2B3" });
  assert.equal(notificationAction("deny", { type: "ask", id: "", count: 1 }).kind, "open");
  const fetchFn = fakeFetch({ "POST /api/asks/deny": () => response(200, { ok: true }) });
  assert.equal(await denyAskFromNotification({ id: "A2B3", fetchFn }), "denied");
  const post = fetchFn.calls[0].init;
  assert.deepEqual(JSON.parse(post.body), { id: "A2B3" });
  assert.equal(post.headers["X-Broker-Web"], "1");
  assert.equal(post.credentials, "same-origin");
  const refused = fakeFetch({ "POST /api/asks/deny": () => response(409, { ok: false }) });
  assert.equal(await denyAskFromNotification({ id: "A2B3", fetchFn: refused }), "open");
  assert.equal(await denyAskFromNotification({ id: "A2B3", fetchFn: fakeFetch({}) }), "open");
});

function fakeClients({ windows = [], openFails = false } = {}) {
  const opened = [];
  return {
    opened,
    matchAll: async (query) => {
      assert.deepEqual(query, { type: "window", includeUncontrolled: true });
      return windows;
    },
    openWindow: async (url) => {
      if (openFails) throw new Error("no");
      opened.push(url);
    },
  };
}

function fakeWindow({ focusFails = false } = {}) {
  const win = { focused: 0, messages: [] };
  win.focus = async () => {
    if (focusFails) throw new Error("not allowed");
    win.focused++;
  };
  win.postMessage = (m) => win.messages.push(m);
  return win;
}

test("Open focuses an existing window and selects the request, or opens the queue on that request", async () => {
  const win = fakeWindow();
  const withWindow = fakeClients({ windows: [win] });
  assert.equal(await focusOrOpen({ clientsApi: withWindow, id: "41" }), "focused");
  assert.equal(win.focused, 1);
  assert.deepEqual(win.messages, [{ type: "select", id: "41" }]);
  assert.deepEqual(withWindow.opened, []);

  const none = fakeClients();
  assert.equal(await focusOrOpen({ clientsApi: none, id: "41" }), "opened");
  assert.deepEqual(none.opened, ["/?select=41"]);

  const noId = fakeClients();
  await focusOrOpen({ clientsApi: noId, id: "" });
  assert.deepEqual(noId.opened, ["/"]);

  const stuck = fakeWindow({ focusFails: true });
  const fallback = fakeClients({ windows: [stuck] });
  assert.equal(await focusOrOpen({ clientsApi: fallback, id: "41" }), "opened");
  assert.deepEqual(stuck.messages, []);

  const second = fakeWindow();
  const skipsBroken = fakeClients({ windows: [fakeWindow({ focusFails: true }), second] });
  assert.equal(await focusOrOpen({ clientsApi: skipsBroken, id: "7" }), "focused");
  assert.deepEqual(second.messages, [{ type: "select", id: "7" }]);
});
