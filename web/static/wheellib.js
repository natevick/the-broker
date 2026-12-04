export const WHEEL_MAX = 20;
export const WHEEL_ROWS_PER_STEP = 3;
export const WHEEL_NET_MAX = 2000;
export const WHEEL_LATEST_MARGIN = 20;
export const WHEEL_BACKLOG_MAX = WHEEL_NET_MAX + WHEEL_LATEST_MARGIN;
export const TOUCH_SLOP_PX = 8;
export const FALLBACK_CELL_PX = 16;
export const WHEEL_MIN_INTERVAL_MS = 16;
export const WHEEL_HINT = "Switch to Input to scroll this session";

const DELTA_PIXEL = 0;
const DELTA_LINE = 1;
const DELTA_PAGE = 2;

export function wheelFrame(dir, n) {
  if ((dir !== "up" && dir !== "down") || !Number.isInteger(n) || n < 1 || n > WHEEL_MAX) return null;
  return JSON.stringify({ t: "wheel", dir, n });
}

export function wheelFrames(dir, total) {
  const frames = [];
  for (let left = Math.max(0, Math.trunc(total) || 0); left > 0; left -= WHEEL_MAX) {
    frames.push(wheelFrame(dir, Math.min(left, WHEEL_MAX)));
  }
  return frames;
}

export function stepCell(cell) {
  return cell * WHEEL_ROWS_PER_STEP;
}

export function createWheelAccumulator() {
  let carry = 0;
  return {
    add(deltaY, deltaMode, { cell, rows }) {
      const px = cell > 0 ? cell : FALLBACK_CELL_PX;
      const lines = deltaMode === DELTA_LINE ? deltaY : deltaMode === DELTA_PAGE ? deltaY * rows : deltaMode === DELTA_PIXEL ? deltaY / px : 0;
      carry += (Number.isFinite(lines) ? lines : 0) / WHEEL_ROWS_PER_STEP;
      const steps = Math.trunc(carry) || 0;
      carry -= steps;
      return steps;
    },
    reset() {
      carry = 0;
    },
  };
}

export function createWheelBatcher() {
  let pending = 0;
  return {
    add(steps) {
      pending = Math.max(-WHEEL_BACKLOG_MAX, Math.min(WHEEL_BACKLOG_MAX, pending + (Math.trunc(steps) || 0)));
    },
    take() {
      if (pending === 0) return null;
      const n = Math.min(WHEEL_MAX, Math.abs(pending));
      const dir = pending < 0 ? "up" : "down";
      pending += pending < 0 ? n : -n;
      return { dir, n };
    },
    pending: () => pending,
    clear() {
      pending = 0;
    },
  };
}

export function createScrollTracker() {
  let above = 0;
  return {
    sent(dir, n) {
      above = Math.max(0, Math.min(WHEEL_NET_MAX, above + (dir === "up" ? n : -n)));
    },
    above: () => above,
    reset() {
      above = 0;
    },
  };
}

export function latestSteps(above) {
  return above + WHEEL_LATEST_MARGIN;
}

export function parseWheelNotice(text) {
  if (typeof text !== "string" || text.length > 64) return null;
  let value;
  try {
    value = JSON.parse(text);
  } catch {
    return null;
  }
  const keys = value !== null && typeof value === "object" && !Array.isArray(value) ? Object.keys(value) : [];
  if (keys.length !== 2 || value.t !== "wheel" || typeof value.ok !== "boolean") return null;
  return value.ok;
}

export function createDragGate(slop = TOUCH_SLOP_PX) {
  let x0 = 0;
  let y0 = 0;
  let dragging = false;
  return {
    start(x, y) {
      x0 = x;
      y0 = y;
      dragging = false;
    },
    move(x, y) {
      if (!dragging && Math.abs(y - y0) > slop && Math.abs(y - y0) > Math.abs(x - x0)) dragging = true;
      return dragging;
    },
    dragging: () => dragging,
  };
}

export function isTyping(data) {
  return typeof data === "string" && data !== "" && !/^\x1b\[(?:<|M|I$|O$)/.test(data);
}
