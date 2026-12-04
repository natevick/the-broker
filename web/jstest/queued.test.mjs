import assert from "node:assert/strict";
import test from "node:test";
import { COLLAPSE_LINES, clipLines, queuedTombstones, sizeText } from "../static/queued.js";

const lines = (n) => Array.from({ length: n }, (_, i) => `l${i + 1}`).join("\n");

test("content up to the limit is shown whole and longer content is cut with the hidden count", () => {
  assert.deepEqual(clipLines(lines(COLLAPSE_LINES), false), { text: lines(COLLAPSE_LINES), hidden: 0 });
  const cut = clipLines(lines(COLLAPSE_LINES + 7), false);
  assert.equal(cut.hidden, 7);
  assert.equal(cut.text, lines(COLLAPSE_LINES));
});

test("expanding shows every line", () => {
  assert.deepEqual(clipLines(lines(100), true), { text: lines(100), hidden: 0 });
});

test("size reads in bytes under 1 KB and in KB above", () => {
  assert.equal(sizeText(512), "512 B");
  assert.equal(sizeText(2048), "2.0 KB");
});

const q = (id) => ({ id });
const base = { existing: [], intents: new Map(), heights: new Map([[1, 120], [2, 90]]), nowMs: 10_000 };

test("a decided item leaves a tombstone with its verb, height and place", () => {
  const out = queuedTombstones({ ...base, prev: [q(1), q(2)], next: [q(1)], intents: new Map([[2, "approved"]]) });
  assert.deepEqual(out, [{ id: 2, verb: "approved", at: 10_000, height: 90, index: 1 }]);
});

test("an item that vanished without a tap reads as gone, and one that was never drawn leaves nothing", () => {
  const out = queuedTombstones({ ...base, prev: [q(1), q(3)], next: [], heights: new Map([[1, 120]]) });
  assert.deepEqual(out.map((t) => [t.id, t.verb]), [[1, "gone"]]);
});

test("a tombstone is dropped after its time, or when its item is back", () => {
  const old = { id: 1, verb: "denied", at: 1_000, height: 10, index: 0 };
  assert.deepEqual(queuedTombstones({ ...base, prev: [], next: [], existing: [old] }), []);
  const fresh = { ...old, at: 9_900 };
  assert.deepEqual(queuedTombstones({ ...base, prev: [], next: [], existing: [fresh] }), [fresh]);
  assert.deepEqual(queuedTombstones({ ...base, prev: [], next: [q(1)], existing: [fresh] }), []);
});
