import assert from "node:assert/strict";
import test from "node:test";
import { HISTORY_LINES, HISTORY_SCROLLBACK, countLines, createHistoryModel, historyOptions, historyShortcut, historyStatus, historyTitle, historyUrl } from "../static/historylib.js";
import { ONE_DARK, SCROLLBACK, terminalOptions } from "../static/termlib.js";

const deferred = () => {
  const d = {};
  d.promise = new Promise((resolve, reject) => Object.assign(d, { resolve, reject }));
  return d;
};

const modelWith = (load) => {
  const seen = [];
  const model = createHistoryModel(load, (state) => seen.push(state.phase));
  return { model, seen };
};

test("the history url escapes the machine and pane and asks for the most lines the server allows", () => {
  assert.equal(HISTORY_LINES, 5000);
  assert.equal(historyUrl("", "w1:p2"), "/api/terminal/history?machine=&pane=w1%3Ap2&lines=5000");
  assert.equal(historyUrl("a&b", "x y", 300), "/api/terminal/history?machine=a%26b&pane=x%20y&lines=300");
});

test("lines are counted by newline, with a final unterminated line counting once", () => {
  assert.equal(countLines(""), 0);
  assert.equal(countLines("one"), 1);
  assert.equal(countLines("one\r\n"), 1);
  assert.equal(countLines("one\r\ntwo\r\n"), 2);
  assert.equal(countLines("one\r\ntwo"), 2);
  assert.equal(countLines("\n\n"), 2);
  assert.equal(countLines(undefined), 0);
});

test("the history terminal is the hardened view-mode terminal, read-only, with room for every line and the live font and theme", () => {
  const live = terminalOptions("view");
  const options = historyOptions(17);
  assert.equal(options.disableStdin, true);
  assert.equal(options.fontSize, 17);
  assert.deepEqual(options.theme, live.theme);
  assert.deepEqual(options.theme, ONE_DARK);
  assert.equal(options.allowProposedApi, false);
  assert.equal(options.linkHandler.allowNonHttpProtocols, false);
  assert.deepEqual(options.windowOptions, {});
  assert.equal(options.fontFamily, live.fontFamily);
  assert.equal(options.scrollback, HISTORY_SCROLLBACK);
  assert.ok(options.scrollback >= HISTORY_LINES && options.scrollback > SCROLLBACK);
});

test("the header names the session and shows the line count only once the history is loaded", () => {
  assert.equal(historyTitle("Fix login", { phase: "loading", lines: 0 }), "History · Fix login");
  assert.equal(historyTitle("Fix login", { phase: "ready", lines: 1234 }), "History · Fix login · 1234 lines");
  assert.equal(historyTitle("Fix login", { phase: "ready", lines: 1 }), "History · Fix login · 1 line");
  assert.equal(historyTitle("Fix login", { phase: "error", lines: 0 }), "History · Fix login");
});

test("the status line says loading, the error, or an empty history, and is blank otherwise", () => {
  assert.equal(historyStatus({ phase: "loading" }), "Loading history…");
  assert.equal(historyStatus({ phase: "error", error: "too many history requests; wait and retry" }), "too many history requests; wait and retry");
  assert.equal(historyStatus({ phase: "ready", lines: 0 }), "Nothing to show yet.");
  assert.equal(historyStatus({ phase: "ready", lines: 3 }), "");
  assert.equal(historyStatus({ phase: "idle" }), "");
});

test("h opens the history only in view mode with no modifier, and Escape closes it", () => {
  const key = (k, extra = {}) => ({ key: k, ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, repeat: false, ...extra });
  assert.equal(historyShortcut(key("h"), { mode: "view", open: false }), "open");
  assert.equal(historyShortcut(key("h"), { mode: "input", open: false }), null);
  for (const extra of [{ ctrlKey: true }, { metaKey: true }, { altKey: true }, { shiftKey: true }, { repeat: true }]) assert.equal(historyShortcut(key("h", extra), { mode: "view", open: false }), null);
  assert.equal(historyShortcut(key("H"), { mode: "view", open: false }), null);
  assert.equal(historyShortcut(key("Escape"), { mode: "view", open: true }), "close");
  assert.equal(historyShortcut(key("Escape"), { mode: "input", open: true }), "close");
  assert.equal(historyShortcut(key("Escape"), { mode: "view", open: false }), null);
  assert.equal(historyShortcut(key("h"), { mode: "view", open: true }), null);
});

test("the sheet model goes loading then ready with the text and its line count", async () => {
  const { model, seen } = modelWith(async () => "a\r\nb\r\nc\r\n");
  assert.equal(model.state().phase, "idle");
  await model.load();
  assert.deepEqual(seen, ["loading", "ready"]);
  assert.deepEqual(model.state(), { phase: "ready", text: "a\r\nb\r\nc\r\n", lines: 3, error: "" });
});

test("a failed load shows the server's message and a later reload can recover", async () => {
  let fail = true;
  const { model } = modelWith(async () => {
    if (fail) throw Object.assign(new Error("too many history requests; wait and retry"), { status: 429 });
    return "ok\r\n";
  });
  await model.load();
  assert.deepEqual(model.state(), { phase: "error", text: "", lines: 0, error: "too many history requests; wait and retry" });
  fail = false;
  await model.load();
  assert.equal(model.state().phase, "ready");
  assert.equal(model.state().error, "");
});

test("an error with no message still says something", async () => {
  const { model } = modelWith(async () => {
    throw null;
  });
  await model.load();
  assert.equal(model.state().error, "could not load the history");
});

test("a reload supersedes an earlier load that finishes later", async () => {
  const first = deferred();
  const second = deferred();
  const queue = [first, second];
  const { model, seen } = modelWith(() => queue.shift().promise);
  const a = model.load();
  const b = model.load();
  second.resolve("new\r\n");
  await b;
  first.resolve("old\r\n");
  await a;
  assert.equal(model.state().text, "new\r\n");
  assert.deepEqual(seen, ["loading", "loading", "ready"]);
});

test("closing drops a load that is still in flight and a late failure", async () => {
  const slow = deferred();
  const { model, seen } = modelWith(() => slow.promise);
  const pending = model.load();
  model.close();
  slow.resolve("late\r\n");
  await pending;
  assert.equal(model.state().phase, "idle");
  assert.deepEqual(seen, ["loading", "idle"]);
  const failing = deferred();
  const second = modelWith(() => failing.promise);
  const again = second.model.load();
  second.model.close();
  failing.reject(new Error("late failure"));
  await again;
  assert.equal(second.model.state().phase, "idle");
});

import { FLICK_STALE_MS, MOMENTUM_MIN, createMomentum, createTouchScroll } from "../static/historylib.js";

test("dragging a finger down scrolls up one line per cell height and carries the remainder", () => {
  const scroll = createTouchScroll();
  scroll.start(100, 0);
  assert.equal(scroll.move(110, 16, 20), 0);
  assert.equal(scroll.move(130, 32, 20), -1);
  assert.equal(scroll.move(150, 48, 20), -1);
  assert.equal(scroll.move(200, 64, 20), -3);
  assert.equal(scroll.move(190, 80, 20), 0);
  assert.equal(scroll.move(170, 96, 20), 1);
});

test("dragging up scrolls toward the newest lines", () => {
  const scroll = createTouchScroll();
  scroll.start(500, 0);
  assert.equal(scroll.move(440, 16, 20), 3);
});

test("a move before a start, or with no measurable cell, scrolls nothing", () => {
  const scroll = createTouchScroll();
  assert.equal(scroll.move(10, 1, 20), 0);
  scroll.start(100, 0);
  assert.equal(scroll.move(0, 16, 0), 0);
  assert.equal(scroll.move(0, 16, NaN), 0);
});

test("lifting the finger right after a fast drag returns its velocity, and a pause or a new start does not", () => {
  const scroll = createTouchScroll();
  scroll.start(500, 0);
  scroll.move(480, 16, 20);
  scroll.move(460, 32, 20);
  const v = scroll.end(40);
  assert.ok(v > MOMENTUM_MIN, String(v));
  scroll.start(500, 0);
  scroll.move(480, 16, 20);
  assert.equal(scroll.end(16 + FLICK_STALE_MS + 1), 0);
  assert.equal(scroll.end(0), 0);
});

test("momentum glides in the flick direction, slows down and stops", () => {
  const glide = createMomentum(0.05);
  let total = 0;
  let frames = 0;
  while (!glide.done() && frames < 1000) {
    total += glide.step(16);
    frames++;
  }
  assert.ok(glide.done() && frames < 1000);
  assert.ok(total > 3 && total < 40, String(total));
  const back = createMomentum(-0.05);
  let up = 0;
  for (let i = 0; i < 20; i++) up += back.step(16);
  assert.ok(up < 0);
  assert.equal(createMomentum(0).done(), true);
});
