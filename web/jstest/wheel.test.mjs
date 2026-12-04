import assert from "node:assert/strict";
import test from "node:test";
import { MOMENTUM_MIN, createMomentum, createTouchScroll } from "../static/historylib.js";
import {
  TOUCH_SLOP_PX,
  WHEEL_LATEST_MARGIN,
  WHEEL_MAX,
  WHEEL_NET_MAX,
  createDragGate,
  createScrollTracker,
  createWheelAccumulator,
  createWheelBatcher,
  isTyping,
  WHEEL_BACKLOG_MAX,
  latestSteps,
  parseWheelNotice,
  stepCell,
  wheelFrame,
  wheelFrames,
} from "../static/wheellib.js";

const CELL = 20;
const VIEW = { cell: CELL, rows: 40 };

test("a wheel frame is the exact JSON the relay parses and nothing else", () => {
  assert.equal(wheelFrame("up", 1), '{"t":"wheel","dir":"up","n":1}');
  assert.equal(wheelFrame("down", WHEEL_MAX), `{"t":"wheel","dir":"down","n":${WHEEL_MAX}}`);
  for (const [dir, n] of [["left", 1], ["UP", 1], ["", 1], ["up", 0], ["up", -1], ["up", WHEEL_MAX + 1], ["up", 1.5], ["up", "2"], ["up", NaN], [undefined, 1]]) {
    assert.equal(wheelFrame(dir, n), null, `${dir} ${n}`);
  }
});

test("a long run splits into frames of at most the relay maximum and keeps the total", () => {
  const total = (frames) => frames.reduce((sum, f) => sum + JSON.parse(f).n, 0);
  assert.deepEqual(wheelFrames("up", 0), []);
  assert.deepEqual(wheelFrames("up", -5), []);
  assert.equal(wheelFrames("up", WHEEL_MAX).length, 1);
  const frames = wheelFrames("down", 2 * WHEEL_MAX + 3);
  assert.equal(frames.length, 3);
  assert.equal(total(frames), 2 * WHEEL_MAX + 3);
  assert.ok(frames.every((f) => JSON.parse(f).dir === "down" && JSON.parse(f).n <= WHEEL_MAX));
});

test("a finger drag of three rows is one step and dragging down scrolls back to older output", () => {
  const scroll = createTouchScroll();
  scroll.start(100, 0);
  assert.equal(scroll.move(100 + 3 * CELL - 1, 10, stepCell(CELL)), 0);
  assert.equal(scroll.move(100 + 3 * CELL, 20, stepCell(CELL)), -1);
  assert.equal(scroll.move(100 + 9 * CELL, 30, stepCell(CELL)), -2);
  scroll.start(500, 100);
  assert.equal(scroll.move(500 - 6 * CELL, 110, stepCell(CELL)), 2);
});

test("a flick keeps gliding in the direction of the drag and fades out", () => {
  const scroll = createTouchScroll();
  scroll.start(300, 0);
  for (let t = 10; t <= 50; t += 10) scroll.move(300 - t * 3, t, stepCell(CELL));
  const velocity = scroll.end(55);
  assert.ok(velocity > MOMENTUM_MIN);
  const glide = createMomentum(velocity);
  let steps = 0;
  for (let i = 0; i < 300 && !glide.done(); i++) steps += glide.step(16);
  assert.ok(steps > 0 && glide.done());
});

test("the drag gate stays shut inside the slop and for a mostly horizontal swipe, then latches", () => {
  const gate = createDragGate();
  gate.start(100, 100);
  assert.equal(gate.move(100, 100 + TOUCH_SLOP_PX), false);
  assert.equal(gate.move(100 + 40, 100 + TOUCH_SLOP_PX + 1), false);
  assert.equal(gate.dragging(), false);
  gate.start(100, 100);
  assert.equal(gate.move(102, 100 - TOUCH_SLOP_PX - 1), true);
  assert.equal(gate.move(200, 100), true);
  gate.start(100, 100);
  assert.equal(gate.dragging(), false);
});

test("wheel deltas in pixels, lines and pages all become steps of three rows", () => {
  const px = createWheelAccumulator();
  assert.equal(px.add(3 * CELL, 0, VIEW), 1);
  assert.equal(px.add(-6 * CELL, 0, VIEW), -2);
  const lines = createWheelAccumulator();
  assert.equal(lines.add(3, 1, VIEW), 1);
  assert.equal(lines.add(-9, 1, VIEW), -3);
  const pages = createWheelAccumulator();
  assert.equal(pages.add(1, 2, VIEW), Math.trunc(VIEW.rows / 3));
  assert.equal(createWheelAccumulator().add(5, 7, VIEW), 0);
});

test("small trackpad deltas accumulate across events and reversing cancels them", () => {
  const acc = createWheelAccumulator();
  let steps = 0;
  for (let i = 0; i < 10; i++) steps += acc.add(CELL / 3, 0, VIEW);
  assert.equal(steps, 1);
  assert.equal(acc.add(CELL / 2, 0, VIEW), 0);
  assert.equal(acc.add(-CELL / 2, 0, VIEW), 0);
  acc.add(CELL, 0, VIEW);
  acc.reset();
  assert.equal(acc.add(2 * CELL, 0, VIEW), 0);
});

test("a zero or broken cell height falls back instead of producing NaN steps", () => {
  const acc = createWheelAccumulator();
  assert.equal(acc.add(48, 0, { cell: 0, rows: 24 }), 1);
  assert.equal(acc.add(NaN, 0, VIEW), 0);
  assert.equal(acc.add(Infinity, 1, VIEW), 0);
});

test("the batcher sends at most one relay-sized frame per take, merges opposite moves and keeps the rest", () => {
  const batch = createWheelBatcher();
  assert.equal(batch.take(), null);
  batch.add(-(WHEEL_MAX + 5));
  assert.deepEqual(batch.take(), { dir: "up", n: WHEEL_MAX });
  assert.equal(batch.pending(), -5);
  assert.deepEqual(batch.take(), { dir: "up", n: 5 });
  assert.equal(batch.take(), null);
  batch.add(4);
  batch.add(-1);
  assert.deepEqual(batch.take(), { dir: "down", n: 3 });
  batch.add(2);
  batch.add(-2);
  assert.equal(batch.take(), null);
});

test("the batcher bounds its backlog and can be cleared", () => {
  const batch = createWheelBatcher();
  batch.add(10 * WHEEL_BACKLOG_MAX);
  assert.equal(batch.pending(), WHEEL_BACKLOG_MAX);
  batch.add(-10 * WHEEL_BACKLOG_MAX);
  assert.equal(batch.pending(), -WHEEL_BACKLOG_MAX);
  batch.add(1.9);
  assert.equal(batch.pending(), -WHEEL_BACKLOG_MAX + 1);
  batch.clear();
  assert.equal(batch.take(), null);
});

test("the tracker counts net steps above the bottom, clamps at both ends and resets", () => {
  const t = createScrollTracker();
  assert.equal(t.above(), 0);
  t.sent("down", 5);
  assert.equal(t.above(), 0);
  t.sent("up", 7);
  t.sent("down", 2);
  assert.equal(t.above(), 5);
  t.sent("down", 20);
  assert.equal(t.above(), 0);
  t.sent("up", 10 * WHEEL_NET_MAX);
  assert.equal(t.above(), WHEEL_NET_MAX);
  t.reset();
  assert.equal(t.above(), 0);
});

test("Latest asks for the net steps plus a margin, and the batcher paces them out in relay-sized frames", () => {
  assert.equal(latestSteps(45), 45 + WHEEL_LATEST_MARGIN);
  assert.equal(latestSteps(0), WHEEL_LATEST_MARGIN);
  const batch = createWheelBatcher();
  batch.add(latestSteps(WHEEL_NET_MAX));
  assert.equal(batch.pending(), WHEEL_BACKLOG_MAX);
  let frames = 0;
  let total = 0;
  for (let next = batch.take(); next !== null; next = batch.take()) {
    assert.ok(next.dir === "down" && next.n <= WHEEL_MAX);
    frames += 1;
    total += next.n;
  }
  assert.equal(total, WHEEL_BACKLOG_MAX);
  assert.equal(frames, Math.ceil(WHEEL_BACKLOG_MAX / WHEEL_MAX));
});

test("the server's wheel notice is read strictly and anything else is ignored", () => {
  assert.equal(parseWheelNotice('{"t":"wheel","ok":true}'), true);
  assert.equal(parseWheelNotice('{"t":"wheel","ok":false}'), false);
  assert.equal(parseWheelNotice('{"ok":false,"t":"wheel"}'), false);
  for (const bad of ["", "wheel", "null", "[]", "[true,false]", '{"t":"wheel"}', '{"t":"wheel","ok":1}', '{"t":"wheel","ok":"false"}', '{"t":"resize","ok":true}', '{"t":"wheel","ok":true,"x":1}', '{"t":"Wheel","ok":true}', `{"t":"wheel","ok":true,"pad":"${"x".repeat(80)}"}`, undefined, 5]) {
    assert.equal(parseWheelNotice(bad), null, String(bad));
  }
});

test("only keystrokes count as typing; mouse and focus reports do not", () => {
  for (const data of ["a", "\r", "\x03", "\x1b", "\x1b[A", "\x1b[5~", "ls -la\n", "é"]) assert.equal(isTyping(data), true, JSON.stringify(data));
  for (const data of ["", "\x1b[<35;10;4M", "\x1b[<0;1;1m", "\x1b[M !!", "\x1b[I", "\x1b[O", undefined, 3]) assert.equal(isTyping(data), false, JSON.stringify(data));
});
