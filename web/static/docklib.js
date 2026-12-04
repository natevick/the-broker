export const DOCK_SETTLE_MS = 800;

export const NO_DOCK = Object.freeze({ show: false, list: [], index: 0, req: null, tomb: null, laterCount: 0, laterOnly: false, key: "" });

const NO_PIN = Object.freeze({ key: "", index: 0 });

export function dockKey(req) {
  return `${req.id}:${req.fingerprint}`;
}

function expiry(req) {
  return req.expiresAt > 0 ? req.expiresAt : Number.POSITIVE_INFINITY;
}

export function dockOrder(pending, later) {
  return pending
    .filter((req) => !later.has(dockKey(req)))
    .sort((a, b) => {
      const by = expiry(a) - expiry(b);
      if (by !== 0 && !Number.isNaN(by)) return by < 0 ? -1 : 1;
      return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
    });
}

function pinned(list, pin) {
  if (pin.key === "") return 0;
  const at = list.findIndex((req) => dockKey(req) === pin.key);
  return at >= 0 ? at : Math.min(pin.index, list.length - 1);
}

function viewOf({ pending, later, tomb }, pin) {
  const list = dockOrder(pending, later);
  const laterCount = pending.length - list.length;
  if (tomb) return { show: true, list, index: 0, req: null, tomb, laterCount, laterOnly: false, key: `tomb:${tomb.req.id}` };
  if (list.length === 0) return laterCount > 0 ? { show: true, list, index: 0, req: null, tomb: null, laterCount, laterOnly: true, key: `later:${laterCount}` } : NO_DOCK;
  const index = pinned(list, pin);
  return { show: true, list, index, req: list[index], tomb: null, laterCount, laterOnly: false, key: dockKey(list[index]) };
}

export function nextDock(prev, input, nowMs) {
  const { tab, terminal, overlay, placement } = input;
  const approvalsPage = tab === "queue" && !terminal;
  const view = overlay || approvalsPage ? NO_DOCK : viewOf(input, prev.pin);
  let pin = prev.pin;
  if (approvalsPage || (input.pending.length === 0 && !input.tomb)) pin = NO_PIN;
  else if (view.req) pin = { key: view.key, index: view.index };
  const shown = view.show ? `${placement}|${view.key}` : "";
  const settleUntil = shown === prev.shown ? prev.settleUntil : shown === "" ? 0 : nowMs + DOCK_SETTLE_MS;
  return { dock: { shown, settleUntil, pin }, view };
}

export function pinDock(dock, key, index) {
  return { ...dock, pin: { key, index } };
}

export function dockArmed(dock, nowMs) {
  return nowMs >= dock.settleUntil;
}

export function dockElapsed(dock, nowMs) {
  return Math.min(DOCK_SETTLE_MS, Math.max(0, nowMs - (dock.settleUntil - DOCK_SETTLE_MS)));
}

export function freshDock() {
  return { shown: "", settleUntil: 0, pin: NO_PIN };
}
