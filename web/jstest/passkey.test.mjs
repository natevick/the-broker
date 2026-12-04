import assert from "node:assert/strict";
import test from "node:test";
import { GestureCancelled, continuePrompt } from "../static/lib.js";
import { clearPrefetch, inputStepUp, prefetchInput, prefetchLogin, setContinuePrompt, terminalTicket, unlock } from "../static/passkey.js";

const options = { publicKey: { challenge: "AAAA", allowCredentials: [] } };

function fakeCredential() {
  const buf = new Uint8Array([1, 2, 3]).buffer;
  return { id: "id", rawId: buf, type: "public-key", response: { authenticatorData: buf, clientDataJSON: buf, signature: buf, userHandle: null } };
}

function install({ getResult, manual = false }) {
  clearPrefetch();
  const fetches = [];
  const gets = [];
  globalThis.fetch = async (path, init) => {
    fetches.push({ path, body: init && init.body ? JSON.parse(init.body) : null });
    const ok = (data) => ({ ok: true, status: 200, json: async () => data });
    if (path.endsWith("/begin")) return ok(options);
    return ok({ ok: true });
  };
  Object.defineProperty(globalThis, "navigator", {
    configurable: true,
    value: { credentials: { get: (arg) => (gets.push(arg), getResult()) } },
  });
  const prompts = [];
  setContinuePrompt((run) => new Promise((resolve) => (prompts.push({ run, resolve }), manual || resolve(run()))));
  return { fetches, gets, prompts };
}

const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

test("with the login options prefetched, unlock reaches navigator.credentials.get before yielding", async () => {
  const env = install({ getResult: async () => fakeCredential() });
  prefetchLogin(true);
  await settle();
  assert.deepEqual(env.fetches.map((f) => f.path), ["/api/auth/login/begin"]);
  const done = unlock();
  assert.equal(env.gets.length, 1);
  await done;
  assert.deepEqual(env.fetches.map((f) => f.path), ["/api/auth/login/begin", "/api/auth/login/finish"]);
});

test("without prefetched options unlock fetches, prompts, and asks for the passkey only from the prompt's run", async () => {
  const env = install({ manual: true, getResult: async () => fakeCredential() });
  const done = unlock();
  await settle();
  assert.equal(env.gets.length, 0);
  assert.equal(env.prompts.length, 1);
  env.prompts[0].resolve(env.prompts[0].run());
  assert.equal(env.gets.length, 1);
  await done;
  assert.deepEqual(env.fetches.map((f) => f.path), ["/api/auth/login/begin", "/api/auth/login/finish"]);
});

test("an input step-up that misses the prefetch also waits for the prompt before get", async () => {
  const env = install({ manual: true, getResult: async () => fakeCredential() });
  const done = inputStepUp();
  await settle();
  assert.equal(env.gets.length, 0);
  env.prompts[0].resolve(env.prompts[0].run());
  assert.equal(env.gets.length, 1);
  await done;
  assert.deepEqual(env.fetches.map((f) => f.path), ["/api/input/begin", "/api/input/finish"]);
});

test("a terminal ticket for any mode is a plain API call that never reaches navigator.credentials.get or the Continue sheet", async () => {
  const env = install({ getResult: async () => fakeCredential() });
  const target = { machine: "agent", pane: "w1:p1", replace: false };
  await terminalTicket({ ...target, mode: "view" });
  await terminalTicket({ ...target, mode: "input", replace: true });
  assert.equal(env.gets.length, 0);
  assert.equal(env.prompts.length, 0);
  assert.deepEqual(env.fetches, [
    { path: "/api/terminal/ticket", body: { machine: "agent", pane: "w1:p1", mode: "view", replace: false } },
    { path: "/api/terminal/ticket", body: { machine: "agent", pane: "w1:p1", mode: "input", replace: true } },
  ]);
});

test("the finish request says whether get ran inside the tap or from the Continue sheet", async () => {
  const env = install({ getResult: async () => fakeCredential() });
  prefetchLogin(true);
  await settle();
  await unlock();
  prefetchInput(true);
  await settle();
  await inputStepUp();
  clearPrefetch();
  await unlock();
  await inputStepUp();
  const via = (path) => env.fetches.filter((f) => f.path === path).map((f) => f.body.via);
  assert.deepEqual(via("/api/auth/login/finish"), ["tap", "continue"]);
  assert.deepEqual(via("/api/input/finish"), ["tap", "continue"]);
});

test("cancelling the prompt skips get, reports nothing and keeps the options for the next tap", async () => {
  const env = install({ getResult: async () => fakeCredential() });
  const shown = [];
  setContinuePrompt(continuePrompt((spec) => new Promise((resolve) => shown.push({ spec, resolve }))));
  const done = unlock();
  await settle();
  shown[0].resolve(null);
  await assert.rejects(done, GestureCancelled);
  await settle();
  assert.equal(env.gets.length, 0);
  assert.equal(env.fetches.some((f) => f.path === "/api/auth/client-error"), false);
  const next = unlock();
  assert.equal(env.gets.length, 1);
  await next;
  assert.equal(env.fetches.filter((f) => f.path === "/api/auth/login/begin").length, 1);
});

test("a NotAllowedError refetches the options so the next tap finds them ready", async (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  let fail = true;
  const env = install({
    getResult: async () => {
      if (fail) {
        t.mock.timers.tick(600);
        throw Object.assign(new Error("denied"), { name: "NotAllowedError" });
      }
      return fakeCredential();
    },
  });
  prefetchLogin();
  await settle();
  await assert.rejects(unlock(), { name: "NotAllowedError" });
  await settle();
  assert.equal(env.fetches.filter((f) => f.path === "/api/auth/login/begin").length, 2);
  fail = false;
  const retry = unlock();
  assert.equal(env.gets.length, 2);
  await retry;
});

test("other passkey errors do not trigger a refetch", async () => {
  const env = install({
    getResult: async () => {
      throw Object.assign(new Error("gone"), { name: "InvalidStateError" });
    },
  });
  prefetchLogin(true);
  await settle();
  await assert.rejects(unlock(), { name: "InvalidStateError" });
  await settle();
  assert.equal(env.fetches.filter((f) => f.path === "/api/auth/login/begin").length, 1);
});

test("the client error report says whether the failing get had prefetched options", async () => {
  const env = install({
    manual: true,
    getResult: async () => {
      throw Object.assign(new Error("denied"), { name: "InvalidStateError" });
    },
  });
  prefetchLogin(true);
  await settle();
  await assert.rejects(unlock());
  await settle();
  const missed = unlock();
  await settle();
  env.prompts[0].resolve(env.prompts[0].run());
  await assert.rejects(missed);
  await settle();
  const reports = env.fetches.filter((f) => f.path === "/api/auth/client-error").map((f) => [f.body.prefetched, f.body.via]);
  assert.deepEqual(reports, [[true, "tap"], [false, "continue"]]);
});

test("a signed login challenge is never offered twice", async () => {
  const env = install({ getResult: async () => fakeCredential() });
  prefetchLogin(true);
  await settle();
  await unlock();
  const begins = () => env.fetches.filter((f) => f.path === "/api/auth/login/begin").length;
  assert.equal(begins(), 1);
  const again = unlock();
  assert.equal(env.gets.length, 1);
  await again;
  assert.equal(begins(), 2);
});

test("a signed input challenge is never offered twice", async () => {
  const env = install({ getResult: async () => fakeCredential() });
  prefetchInput(true);
  await settle();
  const hit = inputStepUp();
  assert.equal(env.gets.length, 1);
  await hit;
  const begins = () => env.fetches.filter((f) => f.path === "/api/input/begin").length;
  assert.equal(begins(), 1);
  const miss = inputStepUp();
  assert.equal(env.gets.length, 1);
  await miss;
  assert.equal(env.gets.length, 2);
  assert.equal(begins(), 2);
});

test("a browser passkey error is reported with its phase, name and a capped message", async () => {
  const failure = Object.assign(new Error("x".repeat(400)), { name: "NotAllowedError" });
  const env = install({
    getResult: async () => {
      throw failure;
    },
  });
  await assert.rejects(unlock(), failure);
  await settle();
  const report = env.fetches.find((f) => f.path === "/api/auth/client-error");
  assert.equal(report.body.phase, "login");
  assert.equal(report.body.name, "NotAllowedError");
  assert.equal(report.body.message.length, 200);
});

test("locking clears both prefetched challenges so nothing survives into the next unlock", async () => {
  const env = install({ getResult: async () => fakeCredential() });
  prefetchLogin(true);
  prefetchInput(true);
  await settle();
  clearPrefetch();
  const login = unlock();
  assert.equal(env.gets.length, 0);
  await login;
  const step = inputStepUp();
  assert.equal(env.gets.length, 1);
  await step;
  assert.equal(env.gets.length, 2);
  const begins = env.fetches.filter((f) => f.path.endsWith("/begin")).map((f) => f.path);
  assert.equal(begins.filter((p) => p === "/api/auth/login/begin").length, 2);
  assert.equal(begins.filter((p) => p === "/api/input/begin").length, 2);
});

const refused = () => Object.assign(new Error("denied"), { name: "NotAllowedError" });
const reportsOf = (env) => env.fetches.filter((f) => f.path === "/api/auth/client-error").map((f) => f.body);
const stubGlobal = (t, name, value) => {
  const had = Object.getOwnPropertyDescriptor(globalThis, name);
  Object.defineProperty(globalThis, name, { configurable: true, writable: true, value });
  t.after(() => (had ? Object.defineProperty(globalThis, name, had) : delete globalThis[name]));
};

test("a NotAllowedError refused in under 500ms from the tap offers the Continue sheet once with fresh options and reports the fallback", async (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  let attempt = 0;
  const env = install({
    manual: true,
    getResult: async () => {
      if (attempt++ === 0) throw refused();
      return fakeCredential();
    },
  });
  prefetchInput(true);
  await settle();
  const done = inputStepUp();
  await settle();
  assert.equal(env.gets.length, 1);
  assert.equal(env.prompts.length, 1);
  assert.equal(env.fetches.filter((f) => f.path === "/api/input/begin").length, 2);
  const [report] = reportsOf(env);
  assert.equal(report.via, "tap");
  assert.equal(report.fallback, "continue");
  assert.equal(report.elapsedMs, 0);
  env.prompts[0].resolve(env.prompts[0].run());
  assert.equal(env.gets.length, 2);
  await done;
  assert.equal(env.fetches.at(-1).path, "/api/input/finish");
  assert.equal(env.fetches.at(-1).body.via, "continue");
});

test("an unlock refused after 500ms or more is a cancelled prompt and shows no sheet", async (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  const env = install({
    manual: true,
    getResult: async () => {
      t.mock.timers.tick(500);
      throw refused();
    },
  });
  prefetchLogin(true);
  await settle();
  await assert.rejects(unlock(), { name: "NotAllowedError" });
  await settle();
  assert.equal(env.prompts.length, 0);
  assert.equal(env.gets.length, 1);
  const [report] = reportsOf(env);
  assert.equal(report.elapsedMs, 500);
  assert.equal("fallback" in report, false);
});

test("a second fast refusal from the Continue tap is reported and rejected without another sheet", async (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  const env = install({
    manual: true,
    getResult: async () => {
      throw refused();
    },
  });
  prefetchInput(true);
  await settle();
  const done = inputStepUp();
  await settle();
  env.prompts[0].resolve(env.prompts[0].run());
  await assert.rejects(done, { name: "NotAllowedError" });
  await settle();
  assert.equal(env.prompts.length, 1);
  assert.equal(env.gets.length, 2);
  assert.deepEqual(reportsOf(env).map((r) => [r.via, r.fallback]), [["tap", "continue"], ["continue", undefined]]);
});

test("a fast refusal of a non-NotAllowedError does not fall back", async () => {
  const env = install({
    manual: true,
    getResult: async () => {
      throw Object.assign(new Error("gone"), { name: "InvalidStateError" });
    },
  });
  prefetchInput(true);
  await settle();
  await assert.rejects(inputStepUp(), { name: "InvalidStateError" });
  assert.equal(env.prompts.length, 0);
});

test("the input step-up blurs the focused element synchronously, before navigator.credentials.get", async (t) => {
  const order = [];
  stubGlobal(t, "document", { body: {}, activeElement: { tagName: "TEXTAREA", blur: () => order.push("blur") } });
  const env = install({ getResult: async () => (order.push("get"), fakeCredential()) });
  prefetchInput(true);
  await settle();
  const done = inputStepUp();
  assert.deepEqual(order, ["blur", "get"]);
  assert.equal(env.gets.length, 1);
  await done;
});

test("the failure report carries the focus, visibility, active tag and activation seen at the call", async (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  stubGlobal(t, "document", { body: {}, hasFocus: () => false, visibilityState: "visible", activeElement: { tagName: "textarea", blur() {} } });
  const env = install({
    getResult: async () => {
      t.mock.timers.tick(1234);
      throw Object.assign(new Error("x"), { name: "InvalidStateError" });
    },
  });
  navigator.userActivation = { isActive: true };
  prefetchLogin(true);
  await settle();
  await assert.rejects(unlock());
  await settle();
  const [report] = reportsOf(env);
  assert.deepEqual({ ...report, message: "", prefetched: undefined, optionsAgeMs: undefined }, { phase: "login", name: "InvalidStateError", message: "", prefetched: undefined, via: "tap", elapsedMs: 1234, hasFocus: false, visibility: "visible", activeTag: "TEXTAREA", userActivation: true, optionsAgeMs: undefined, allowCount: 0, allowTransports: false });
  assert.ok(Number.isInteger(report.optionsAgeMs) && report.optionsAgeMs >= 0);
});

function distinctChallenges(env) {
  let n = 0;
  const original = globalThis.fetch;
  globalThis.fetch = async (path, init) => {
    if (!path.endsWith("/begin")) return original(path, init);
    env.fetches.push({ path, body: null });
    const publicKey = { challenge: `chal${String(++n).padStart(8, "0")}`, allowCredentials: [{ id: "AAAA", type: "public-key", transports: ["internal", "hybrid"] }] };
    return { ok: true, status: 200, json: async () => ({ publicKey }) };
  };
}

function slowRefusals(t, env, count) {
  let refusals = count;
  env.gets.length = 0;
  Object.defineProperty(globalThis, "navigator", {
    configurable: true,
    value: {
      credentials: {
        get: async (arg) => {
          env.gets.push(arg);
          if (refusals-- <= 0) return fakeCredential();
          t.mock.timers.tick(5000);
          throw refused();
        },
      },
    },
  });
}

test("an input step-up refused after the user interacted offers Try again, and its tap retries with a fresh challenge", async (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  const env = install({ manual: true, getResult: async () => fakeCredential() });
  distinctChallenges(env);
  slowRefusals(t, env, 1);
  prefetchInput(true);
  await settle();
  const done = inputStepUp();
  await settle();
  assert.equal(env.gets.length, 1);
  assert.equal(env.prompts.length, 1);
  assert.equal(env.fetches.filter((f) => f.path === "/api/input/begin").length, 2);
  env.prompts[0].resolve(env.prompts[0].run());
  assert.equal(env.gets.length, 2);
  await done;
  assert.notDeepEqual(env.gets[1].publicKey.challenge, env.gets[0].publicKey.challenge);
  assert.equal(env.fetches.at(-1).path, "/api/input/finish");
  assert.equal(env.fetches.at(-1).body.via, "retry");
});

test("the Try again prompt is the shared sheet with its own copy, and get stays in the prompt's run", async (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  const env = install({ manual: true, getResult: async () => fakeCredential() });
  const copies = [];
  setContinuePrompt((run, copy) => new Promise((resolve) => (copies.push(copy), env.prompts.push({ run, resolve }))));
  slowRefusals(t, env, 1);
  prefetchInput(true);
  await settle();
  const done = inputStepUp();
  await settle();
  assert.deepEqual(copies, [{ title: "Passkey didn't work", label: "Try again" }]);
  assert.equal(env.gets.length, 1);
  env.prompts[0].resolve(env.prompts[0].run());
  await done;
});

test("cancelling Try again ends the step-up with GestureCancelled and asks for nothing more", async (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  const env = install({ getResult: async () => fakeCredential() });
  const shown = [];
  setContinuePrompt(continuePrompt((spec) => new Promise((resolve) => shown.push({ spec, resolve }))));
  slowRefusals(t, env, 1);
  prefetchInput(true);
  await settle();
  const done = inputStepUp();
  await settle();
  assert.equal(shown[0].spec.title, "Passkey didn't work");
  assert.deepEqual(shown[0].spec.buttons.map((b) => b.label), ["Try again"]);
  shown[0].resolve(null);
  await assert.rejects(done, GestureCancelled);
  assert.equal(shown.length, 1);
  assert.equal(env.gets.length, 1);
});

test("a refusal of the Try again tap offers Try again again", async (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  const env = install({ manual: true, getResult: async () => fakeCredential() });
  slowRefusals(t, env, 2);
  prefetchInput(true);
  await settle();
  const done = inputStepUp();
  await settle();
  env.prompts[0].resolve(env.prompts[0].run());
  await settle();
  assert.equal(env.prompts.length, 2);
  env.prompts[1].resolve(env.prompts[1].run());
  await done;
  assert.equal(env.gets.length, 3);
});

test("a slow refusal of a non-NotAllowedError input step-up offers no retry", async (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  const env = install({
    manual: true,
    getResult: async () => {
      t.mock.timers.tick(5000);
      throw Object.assign(new Error("gone"), { name: "InvalidStateError" });
    },
  });
  prefetchInput(true);
  await settle();
  await assert.rejects(inputStepUp(), { name: "InvalidStateError" });
  assert.equal(env.prompts.length, 0);
});

test("after a fast refusal and the Continue tap is refused slowly, Try again is offered", async (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  let attempt = 0;
  const env = install({
    manual: true,
    getResult: async () => {
      if (attempt++ === 0) throw refused();
      t.mock.timers.tick(5000);
      throw refused();
    },
  });
  prefetchInput(true);
  await settle();
  const done = inputStepUp();
  done.catch(() => null);
  await settle();
  env.prompts[0].resolve(env.prompts[0].run());
  await settle();
  assert.equal(env.prompts.length, 2);
  assert.equal(env.gets.length, 2);
});

test("the client error report carries the options age, allowCredentials count and whether it had transports", async (t) => {
  t.mock.timers.enable({ apis: ["Date"] });
  const env = install({ manual: true, getResult: async () => fakeCredential() });
  distinctChallenges(env);
  slowRefusals(t, env, 1);
  prefetchInput(true);
  await settle();
  const done = inputStepUp();
  await settle();
  const [report] = reportsOf(env);
  assert.ok(Number.isInteger(report.optionsAgeMs) && report.optionsAgeMs >= 0);
  assert.equal(report.allowCount, 1);
  assert.equal(report.allowTransports, true);
  assert.equal(report.name, "NotAllowedError");
  assert.equal(report.via, "tap");
  assert.equal(report.prefetched, true);
  env.prompts[0].resolve(env.prompts[0].run());
  await done;
});
