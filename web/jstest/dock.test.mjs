import assert from "node:assert/strict";
import test from "node:test";
import { DOCK_SETTLE_MS, NO_DOCK, dockArmed, dockElapsed, dockKey, dockOrder, freshDock, nextDock, pinDock } from "../static/docklib.js";
import { KEYBOARD_MIN_PX, TOMBSTONE_MS, keyAction, keyboardOpen, openTombstones, settleTombstones, tapBlock, viewportVars } from "../static/lib.js";

const req = (id, expiresAt = 0, fingerprint = `fp${id}`) => ({ id, expiresAt, fingerprint });
const A = req(1, 3000);
const B = req(2, 5000);
const C = req(3, 9000);

const base = { pending: [A, B, C], later: new Set(), tab: "sessions", terminal: false, overlay: false, tomb: undefined, placement: "p::" };
const step = (dock, over, now) => nextDock(dock, { ...base, ...over }, now);
const shownIds = (v) => v.list.map((r) => r.id);

test("dock shows the soonest-expiring request first with its place in the pager", () => {
  const { view } = step(freshDock(), { pending: [C, B, A] }, 1000);
  assert.equal(view.req.id, 1);
  assert.equal(view.index, 0);
  assert.deepEqual(shownIds(view), [1, 2, 3]);
});

test("dock puts requests without an expiry last and breaks ties by id", () => {
  const order = dockOrder([req(9, 0), req(7, 0), req(8, 100), req(6, 100)], new Set());
  assert.deepEqual(order.map((r) => r.id), [6, 8, 7, 9]);
});

test("dock shows on every tab except Approvals", () => {
  for (const tab of ["sessions", "grants", "activity", "settings"]) assert.equal(step(freshDock(), { tab }, 1000).view.show, true, tab);
  assert.equal(step(freshDock(), { tab: "queue" }, 1000).view, NO_DOCK);
});

test("dock shows in the terminal even over the Approvals tab, for requests of any pane", () => {
  const { view } = step(freshDock(), { tab: "queue", terminal: true, pending: [{ ...req(50), session: { pane: "other" } }] }, 1000);
  assert.equal(view.show, true);
  assert.equal(view.req.id, 50);
});

test("dock is hidden while a sheet or the history overlay is open, even in the terminal", () => {
  assert.equal(step(freshDock(), { overlay: true }, 1000).view, NO_DOCK);
  assert.equal(step(freshDock(), { overlay: true, terminal: true }, 1000).view, NO_DOCK);
});

test("dock is hidden when nothing is pending", () => {
  assert.equal(step(freshDock(), { pending: [] }, 1000).view, NO_DOCK);
});

test("Later hides one request keyed by fingerprint, counts it, and a replaced request comes back", () => {
  const later = new Set([dockKey(A)]);
  const { view } = step(freshDock(), { later }, 1000);
  assert.deepEqual(shownIds(view), [2, 3]);
  assert.equal(view.laterCount, 1);
  const replaced = step(freshDock(), { later, pending: [req(1, 3000, "changed"), B, C] }, 1000).view;
  assert.deepEqual(shownIds(replaced), [1, 2, 3]);
  assert.equal(replaced.laterCount, 0);
});

test("when every request is on Later the dock stays as a strip that can bring them back", () => {
  const { view } = step(freshDock(), { pending: [A], later: new Set([dockKey(A)]) }, 1000);
  assert.equal(view.show, true);
  assert.equal(view.laterOnly, true);
  assert.equal(view.req, null);
  assert.equal(view.laterCount, 1);
});

test("a paged request survives a sheet open/close", () => {
  let { dock } = step(freshDock(), {}, 1000);
  dock = pinDock(dock, dockKey(C), 2);
  let out = step(dock, {}, 1100);
  assert.equal(out.view.req.id, 3);
  out = step(out.dock, { overlay: true }, 1200);
  assert.equal(out.view.show, false);
  out = step(out.dock, { overlay: false }, 5000);
  assert.equal(out.view.req.id, 3);
  assert.equal(out.view.index, 2);
});

test("a request read in a sheet is the one still shown after the sheet closes, with the settle restarted", () => {
  let out = step(freshDock(), {}, 1000);
  out = step(pinDock(out.dock, dockKey(B), 1), {}, 1100);
  const opened = out.view.req;
  out = step(out.dock, { overlay: true }, 1200);
  out = step(out.dock, { overlay: false }, 4000);
  assert.equal(out.view.req.id, opened.id);
  assert.equal(dockArmed(out.dock, 4000), false);
  assert.equal(dockArmed(out.dock, 4000 + DOCK_SETTLE_MS), true);
});

test("an arrival never replaces the shown request", () => {
  let out = step(freshDock(), {}, 1000);
  assert.equal(out.view.req.id, 1);
  const sooner = req(4, 1000);
  out = step(out.dock, { pending: [A, B, C, sooner] }, 2000);
  assert.equal(out.view.req.id, 1);
  assert.equal(out.view.list.length, 4);
  assert.equal(out.view.index, 1);
});

test("an arrival under an open sheet does not change what the sheet closes onto", () => {
  let out = step(freshDock(), {}, 1000);
  out = step(out.dock, { overlay: true }, 1100);
  out = step(out.dock, { overlay: true, pending: [A, B, C, req(4, 500)] }, 1200);
  out = step(out.dock, { pending: [A, B, C, req(4, 500)] }, 3000);
  assert.equal(out.view.req.id, 1);
});

test("removal of the shown request shows the tombstone, then the next one, and settles it", () => {
  let out = step(freshDock(), {}, 1000);
  assert.equal(out.view.req.id, 1);
  const geometry = () => ({ queueHeight: null, queueIndex: 0, dockHeight: 180, dockIndex: 0 });
  const tombs = openTombstones({ prevPending: [A, B, C], nextPending: [B, C], existing: [], geometry, intents: new Map([[1, "approved"]]), nowMs: 10_000 });
  assert.equal(tombs[0].verb, "approved");

  out = step(out.dock, { pending: [B, C], tomb: tombs[0] }, 10_000);
  assert.equal(out.view.tomb.req.id, 1);
  assert.equal(out.view.req, null);

  assert.equal(settleTombstones(tombs, 10_000 + TOMBSTONE_MS - 1, [B, C]).length, 1);
  assert.equal(settleTombstones(tombs, 10_000 + TOMBSTONE_MS, [B, C]).length, 0);

  out = step(out.dock, { pending: [B, C] }, 10_000 + TOMBSTONE_MS);
  assert.equal(out.view.req.id, 2);
  assert.equal(out.view.index, 0);
  assert.equal(dockArmed(out.dock, 10_000 + TOMBSTONE_MS + 100), false);
  assert.equal(dockArmed(out.dock, 10_000 + TOMBSTONE_MS + DOCK_SETTLE_MS), true);
});

test("removal of a request paged to the end shows the one now at that place", () => {
  let out = step(pinDock(freshDock(), dockKey(B), 1), {}, 1000);
  out = step(out.dock, { pending: [A, C] }, 2000);
  assert.equal(out.view.req.id, 3);
});

test("Later on the shown request moves to the next one and settles it", () => {
  let out = step(freshDock(), {}, 1000);
  out = step(out.dock, { later: new Set([dockKey(A)]) }, 5000);
  assert.equal(out.view.req.id, 2);
  assert.equal(dockArmed(out.dock, 5100), false);
});

test("the pin resets on the Approvals page and when the queue empties, never on a sheet", () => {
  let out = step(pinDock(freshDock(), dockKey(C), 2), {}, 1000);
  assert.equal(out.dock.pin.key, dockKey(C));
  assert.equal(step(out.dock, { overlay: true }, 1100).dock.pin.key, dockKey(C));
  assert.equal(step(out.dock, { tab: "queue" }, 1100).dock.pin.key, "");
  assert.equal(step(out.dock, { pending: [] }, 1100).dock.pin.key, "");
  assert.equal(step(out.dock, { tab: "queue", terminal: true }, 1100).dock.pin.key, dockKey(C));
});

test("Approve and Deny are inert for 800ms after the dock appears", () => {
  const { dock } = step(freshDock(), {}, 1000);
  assert.equal(dock.settleUntil, 1000 + DOCK_SETTLE_MS);
  assert.equal(dockArmed(dock, 1799), false);
  assert.equal(dockArmed(dock, 1800), true);
});

test("the settle clock restarts when the shown request changes, not when it repaints", () => {
  const first = step(freshDock(), {}, 1000).dock;
  assert.deepEqual(step(first, {}, 1500).dock, first);
  const next = step(pinDock(first, dockKey(B), 1), {}, 2000).dock;
  assert.equal(dockArmed(next, 2500), false);
  assert.equal(dockArmed(next, 2800), true);
});

test("the settle clock restarts when the dock reappears after hiding", () => {
  const shown = step(freshDock(), {}, 1000).dock;
  const hidden = step(shown, { overlay: true }, 5000).dock;
  assert.equal(dockArmed(hidden, 5000), true);
  const back = step(hidden, {}, 6000).dock;
  assert.equal(dockArmed(back, 6500), false);
  assert.equal(dockArmed(back, 6800), true);
});

test("the same card moving to a new place re-settles: terminal opens, keyboard toggles, connection returns", () => {
  const rested = step(freshDock(), {}, 1000).dock;
  for (const placement of ["t::", "p:k:", "p::f"]) {
    const moved = step(rested, { placement }, 9000).dock;
    assert.equal(dockArmed(moved, 9100), false, placement);
    assert.equal(dockArmed(moved, 9000 + DOCK_SETTLE_MS), true, placement);
  }
});

test("the key bar showing or hiding under a terminal dock re-settles", () => {
  const rested = step(freshDock(), { terminal: true, placement: "t::" }, 1000).dock;
  assert.equal(dockArmed(rested, 9000), true);
  for (const [from, to] of [["t::", "tk::"], ["tk::", "t::"]]) {
    const before = step(freshDock(), { terminal: true, placement: from }, 1000).dock;
    const moved = step(before, { terminal: true, placement: to }, 9000).dock;
    assert.equal(dockArmed(moved, 9100), false, `${from} -> ${to}`);
    assert.equal(dockArmed(moved, 9000 + DOCK_SETTLE_MS), true, `${from} -> ${to}`);
  }
});

test("the settle bar resumes from the elapsed time when the card is rebuilt mid-settle", () => {
  const { dock } = step(freshDock(), {}, 1000);
  assert.equal(dockElapsed(dock, 1000), 0);
  assert.equal(dockElapsed(dock, 1300), 300);
  assert.equal(dockElapsed(dock, 9000), DOCK_SETTLE_MS);
});

test("the shared tap rules still block a dock tap while settling or offline", () => {
  const { dock } = step(freshDock(), {}, 1000);
  const block = (nowMs, over = {}) => tapBlock({ stream: true, connected: true, nowMs, quietUntil: dock.settleUntil, ...over });
  assert.equal(block(1200), "settling");
  assert.equal(block(1800), "");
  assert.equal(block(1800, { stream: false }), "offline");
  assert.equal(block(1800, { connected: false }), "offline");
});

test("dock keys carry the fingerprint so a replaced request is a different request and settles", () => {
  assert.notEqual(dockKey(req(42, 0, "a")), dockKey(req(42, 0, "b")));
  const a = step(freshDock(), { pending: [req(42, 0, "a")] }, 1000).dock;
  const b = step(a, { pending: [req(42, 0, "b")] }, 3000).dock;
  assert.equal(dockArmed(b, 3100), false);
});

test("the keyboard counts as open from a real keyboard height, not a collapsing URL bar", () => {
  const vv = (height, offsetTop = 0, scale = 1) => ({ height, offsetTop, scale });
  assert.equal(keyboardOpen(viewportVars(844, vv(508))), true);
  assert.equal(keyboardOpen(viewportVars(844, vv(844 - KEYBOARD_MIN_PX))), true);
  assert.equal(keyboardOpen(viewportVars(844, vv(844 - KEYBOARD_MIN_PX + 1))), false);
  assert.equal(keyboardOpen(viewportVars(844, vv(790))), false);
  assert.equal(keyboardOpen(viewportVars(844, vv(508, 0, 2))), false);
});

test("a and d decide only on the Approvals tab, never from the screens that carry the dock", () => {
  const ctx = { inField: false, hasSnap: true, dialogOpen: false, selectMode: false, editorOpen: false, onTabs: false, onBody: true, hasSelected: true, selectedGrantable: true };
  const press = (key, tab) => keyAction({ key, metaKey: false, ctrlKey: false, altKey: false, repeat: false }, { ...ctx, tab });
  for (const tab of ["sessions", "grants", "activity", "settings"]) {
    for (const key of ["a", "d", "A", "g"]) assert.equal(press(key, tab), null, `${key} on ${tab}`);
  }
  assert.equal(press("a", "queue").type, "approve");
  assert.equal(press("d", "queue").type, "deny");
});
