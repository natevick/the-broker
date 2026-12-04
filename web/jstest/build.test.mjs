import assert from "node:assert/strict";
import test from "node:test";
import { RELOAD_KEY, buildAction, createBuildWatch, metaBuild } from "../static/build.js";

const OWN = "aaaaaaaaaaaa";
const NEXT = "bbbbbbbbbbbb";

function harness({ busy = false, stored, failSet = false, failGet = false } = {}) {
  const data = new Map(stored === undefined ? [] : [[RELOAD_KEY, stored]]);
  const out = { reloads: 0, toasts: [], banners: [], busy };
  const storage = {
    getItem(key) {
      if (failGet) throw new Error("no storage");
      return data.has(key) ? data.get(key) : null;
    },
    setItem(key, value) {
      if (failSet) throw new Error("no storage");
      data.set(key, value);
    },
  };
  out.data = data;
  out.watch = createBuildWatch({ own: OWN, storage, busy: () => out.busy, reload: () => out.reloads++, toast: (text) => out.toasts.push(text), banner: (show) => out.banners.push(show) });
  return out;
}

test("the page reads its own build from the meta tag and ignores anything that is not 12 lowercase hex characters", () => {
  const doc = (content) => ({ querySelector: () => (content === null ? null : { getAttribute: () => content }) });
  assert.equal(metaBuild(doc(OWN)), OWN);
  for (const bad of [null, "", "__BUILD__", "AAAAAAAAAAAA", "aaaaaaaaaaa", "aaaaaaaaaaaaa", "aaaaaaaaaaaz"]) assert.equal(metaBuild(doc(bad)), "", String(bad));
});

test("a matching, missing or malformed server build asks for nothing", () => {
  assert.equal(buildAction({ own: OWN, server: OWN, reloadedFor: null, busy: false }), "none");
  assert.equal(buildAction({ own: OWN, server: undefined, reloadedFor: null, busy: false }), "none");
  assert.equal(buildAction({ own: OWN, server: "nope", reloadedFor: null, busy: false }), "none");
  assert.equal(buildAction({ own: "", server: NEXT, reloadedFor: null, busy: false }), "none");
});

test("a newer server build reloads when nothing is open and offers the banner otherwise", () => {
  assert.equal(buildAction({ own: OWN, server: NEXT, reloadedFor: null, busy: false }), "reload");
  assert.equal(buildAction({ own: OWN, server: NEXT, reloadedFor: null, busy: true }), "banner");
  assert.equal(buildAction({ own: OWN, server: NEXT, reloadedFor: "cccccccccccc", busy: false }), "reload");
});

test("a build mismatch with nothing open toasts, records the build id and reloads once", () => {
  const h = harness();
  h.watch.seen(NEXT);
  assert.deepEqual(h.toasts, ["Updated, reloading"]);
  assert.equal(h.reloads, 1);
  assert.equal(h.data.get(RELOAD_KEY), NEXT);
  h.watch.recheck();
  h.watch.seen(NEXT);
  assert.equal(h.reloads, 1);
});

test("a mismatch while a terminal, editor or sheet is open shows the banner and reloads when it closes", () => {
  const h = harness({ busy: true });
  h.watch.seen(NEXT);
  assert.equal(h.reloads, 0);
  assert.deepEqual(h.toasts, []);
  assert.equal(h.banners.at(-1), true);
  h.watch.recheck();
  assert.equal(h.reloads, 0);
  h.busy = false;
  h.watch.recheck();
  assert.equal(h.reloads, 1);
  assert.deepEqual(h.toasts, ["Updated, reloading"]);
  assert.equal(h.banners.at(-1), false);
});

test("the loop guard reloads at most once per server build: a second mismatch for the same build shows the banner", () => {
  const h = harness({ stored: NEXT });
  h.watch.seen(NEXT);
  assert.equal(h.reloads, 0);
  assert.equal(h.banners.at(-1), true);
  h.watch.recheck();
  assert.equal(h.reloads, 0);
});

test("a newer build than the one already reloaded for reloads again", () => {
  const h = harness({ stored: NEXT });
  h.watch.seen("dddddddddddd");
  assert.equal(h.reloads, 1);
  assert.equal(h.data.get(RELOAD_KEY), "dddddddddddd");
});

test("when session storage cannot record the reload the banner replaces it, so a reload loop cannot start", () => {
  const cannotWrite = harness({ failSet: true });
  cannotWrite.watch.seen(NEXT);
  assert.equal(cannotWrite.reloads, 0);
  assert.equal(cannotWrite.banners.at(-1), true);
  const cannotRead = harness({ failGet: true });
  cannotRead.watch.seen(NEXT);
  assert.equal(cannotRead.reloads, 0);
  assert.equal(cannotRead.banners.at(-1), true);
});

test("the banner goes away once the server build matches this page", () => {
  const h = harness({ busy: true });
  h.watch.seen(NEXT);
  assert.equal(h.banners.at(-1), true);
  h.watch.seen(OWN);
  assert.equal(h.banners.at(-1), false);
  assert.equal(h.reloads, 0);
});

test("rechecking before any server build was seen does nothing", () => {
  const h = harness();
  h.watch.recheck();
  assert.deepEqual(h.banners, []);
  assert.equal(h.reloads, 0);
});
