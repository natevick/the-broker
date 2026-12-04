import assert from "node:assert/strict";
import test from "node:test";

const BUILD = "0123456789ab";
globalThis.document = { querySelector: () => ({ getAttribute: () => BUILD }) };
const { api, apiUpload } = await import("../static/api.js");

test("every API call, GET or POST, carries this page's build id", async () => {
  const sent = [];
  globalThis.fetch = async (path, init) => {
    sent.push({ path, headers: init.headers });
    return { ok: true, status: 200, json: async () => ({}) };
  };
  await api("/api/state");
  await api("/api/ping", {});
  assert.equal(sent[0].headers["X-Broker-Web-Build"], BUILD);
  assert.equal(sent[1].headers["X-Broker-Web-Build"], BUILD);
  assert.equal(sent[1].headers["X-Broker-Web"], "1");
});

test("the build header is observed on every response, including a 401 and other errors, and never when absent", async () => {
  const { observeBuildHeader } = await import("../static/api.js");
  const seen = [];
  observeBuildHeader((build) => seen.push(build));
  const respond = (status, headers) => async () => ({ ok: status < 400, status, headers: { get: (name) => headers[name] ?? null }, json: async () => ({}) });
  const next = "bbbbbbbbbbbb";
  globalThis.fetch = respond(200, { "X-Broker-Web-Build": next });
  await api("/api/state");
  globalThis.fetch = respond(401, { "X-Broker-Web-Build": next });
  await assert.rejects(api("/api/state"));
  globalThis.fetch = respond(500, { "X-Broker-Web-Build": next });
  await assert.rejects(api("/api/ping", {}));
  globalThis.fetch = respond(200, {});
  await api("/api/state");
  assert.deepEqual(seen, [next, next, next]);
});

test("a resumed stale page whose state call gets 401 reloads once before the lock screen, and shows the banner if the build still differs after that reload", async () => {
  const { observeBuildHeader } = await import("../static/api.js");
  const { RELOAD_KEY, createBuildWatch } = await import("../static/build.js");
  const data = new Map();
  const out = { reloads: 0, banners: [] };
  const page = () =>
    createBuildWatch({
      own: BUILD,
      storage: { getItem: (k) => data.get(k) ?? null, setItem: (k, v) => data.set(k, v) },
      busy: () => false,
      reload: () => out.reloads++,
      toast: () => {},
      banner: (show) => out.banners.push(show),
    });
  const next = "cccccccccccc";
  globalThis.fetch = async () => ({ ok: false, status: 401, headers: { get: () => next }, json: async () => ({ error: "locked" }) });
  const firstLoad = page();
  observeBuildHeader((build) => firstLoad.seen(build));
  await assert.rejects(api("/api/state"), { status: 401 });
  assert.equal(out.reloads, 1);
  assert.equal(data.get(RELOAD_KEY), next);
  const afterReload = page();
  observeBuildHeader((build) => afterReload.seen(build));
  await assert.rejects(api("/api/state"), { status: 401 });
  assert.equal(out.reloads, 1);
  assert.equal(out.banners.at(-1), true);
});

test("apiText returns the body as text, stamps the build, and throws the server's error message on a failure", async () => {
  const { apiText, ApiError } = await import("../static/api.js");
  const sent = [];
  globalThis.fetch = async (path, init) => {
    sent.push({ path, init });
    return { ok: true, status: 200, text: async () => "\u001b[31mred\u001b[0m\r\n" };
  };
  assert.equal(await apiText("/api/terminal/history?machine=&pane=w1%3Ap1"), "\u001b[31mred\u001b[0m\r\n");
  assert.equal(sent[0].init.method, "GET");
  assert.equal(sent[0].init.headers["X-Broker-Web-Build"], BUILD);
  globalThis.fetch = async () => ({ ok: false, status: 429, statusText: "Too Many Requests", json: async () => ({ ok: false, error: "too many history requests; wait and retry" }) });
  await assert.rejects(apiText("/api/terminal/history"), (err) => err instanceof ApiError && err.status === 429 && err.message === "too many history requests; wait and retry");
  globalThis.fetch = async () => ({ ok: false, status: 502, statusText: "Bad Gateway", json: async () => Promise.reject(new Error("not json")) });
  await assert.rejects(apiText("/api/terminal/history"), { status: 502, message: "Bad Gateway" });
});

test("an upload sends the file itself with its own type, the request header and the build id, and no JSON wrapping", async () => {
  const sent = [];
  globalThis.fetch = async (path, init) => {
    sent.push({ path, init });
    return { ok: true, status: 200, json: async () => ({ ok: true, file: { path: "/x" } }) };
  };
  const blob = { type: "image/png", size: 3 };
  const out = await apiUpload("/api/chat/upload?name=a.png", blob);
  assert.deepEqual(out, { ok: true, file: { path: "/x" } });
  assert.equal(sent[0].path, "/api/chat/upload?name=a.png");
  assert.equal(sent[0].init.method, "POST");
  assert.equal(sent[0].init.body, blob);
  assert.deepEqual(sent[0].init.headers, { "X-Broker-Web": "1", "Content-Type": "image/png", "X-Broker-Web-Build": BUILD });
  await apiUpload("/api/chat/upload", { type: "", size: 1 });
  assert.equal(sent[1].init.headers["Content-Type"], "application/octet-stream");
});

test("an upload refused by the server rejects with its status and message, and an abort is told apart from a lost connection", async () => {
  globalThis.fetch = async () => ({ ok: false, status: 413, statusText: "Too Large", json: async () => ({ error: "the file is over 25 MB" }) });
  await assert.rejects(apiUpload("/api/chat/upload", { type: "x/y" }), { status: 413, message: "the file is over 25 MB" });
  globalThis.fetch = async () => {
    throw Object.assign(new Error("aborted"), { name: "AbortError" });
  };
  await assert.rejects(apiUpload("/api/chat/upload", { type: "x/y" }), { status: 0, message: "cancelled" });
  globalThis.fetch = async () => {
    throw new TypeError("network");
  };
  await assert.rejects(apiUpload("/api/chat/upload", { type: "x/y" }), { status: 0, message: "cannot reach broker-web" });
});
