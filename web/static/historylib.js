import { terminalOptions } from "./termlib.js";

export const HISTORY_LINES = 5000;
export const HISTORY_SCROLLBACK = 20000;

export function historyUrl(machine, pane, lines = HISTORY_LINES) {
  return `/api/terminal/history?machine=${encodeURIComponent(machine)}&pane=${encodeURIComponent(pane)}&lines=${lines}`;
}

export function countLines(text) {
  if (typeof text !== "string" || text === "") return 0;
  const breaks = text.split("\n").length - 1;
  return text.endsWith("\n") ? breaks : breaks + 1;
}

export function historyOptions(fontSize) {
  return { ...terminalOptions("view"), disableStdin: true, convertEol: true, scrollback: HISTORY_SCROLLBACK, fontSize };
}

export function historyTitle(name, state) {
  const count = state.phase === "ready" ? ` · ${state.lines} ${state.lines === 1 ? "line" : "lines"}` : "";
  return `History · ${name}${count}`;
}

export function historyStatus(state) {
  if (state.phase === "loading") return "Loading history…";
  if (state.phase === "error") return state.error;
  if (state.phase === "ready" && state.lines === 0) return "Nothing to show yet.";
  return "";
}

export function historyShortcut(e, { mode, open }) {
  if (open) return e.key === "Escape" ? "close" : null;
  const plain = !e.ctrlKey && !e.metaKey && !e.altKey && !e.shiftKey && !e.repeat;
  return plain && e.key === "h" && mode === "view" ? "open" : null;
}

const IDLE = Object.freeze({ phase: "idle", text: "", lines: 0, error: "" });

export function createHistoryModel(load, onChange) {
  let generation = 0;
  let state = IDLE;
  const set = (next) => {
    state = next;
    onChange(state);
  };
  return {
    state: () => state,
    async load() {
      const mine = ++generation;
      set({ ...state, phase: "loading", error: "" });
      try {
        const text = await load();
        if (mine === generation) set({ phase: "ready", text, lines: countLines(text), error: "" });
      } catch (err) {
        if (mine === generation) set({ phase: "error", text: "", lines: 0, error: (err && err.message) || "could not load the history" });
      }
    },
    close() {
      generation += 1;
      set(IDLE);
    },
  };
}

export const MOMENTUM_TAU_MS = 325;
export const MOMENTUM_MIN = 0.002;
export const FLICK_STALE_MS = 100;

export function createTouchScroll() {
  let lastY = null;
  let lastAt = 0;
  let carry = 0;
  let velocity = 0;
  return {
    start(y, at) {
      lastY = y;
      lastAt = at;
      carry = 0;
      velocity = 0;
    },
    move(y, at, cell) {
      if (lastY === null || !(cell > 0)) return 0;
      const delta = (lastY - y) / cell;
      const dt = Math.max(1, at - lastAt);
      velocity = 0.5 * velocity + 0.5 * (delta / dt);
      lastY = y;
      lastAt = at;
      carry += delta;
      const lines = Math.trunc(carry) || 0;
      carry -= lines;
      return lines;
    },
    end(at) {
      const flick = lastY !== null && at - lastAt <= FLICK_STALE_MS ? velocity : 0;
      lastY = null;
      carry = 0;
      velocity = 0;
      return flick;
    },
  };
}

export function createMomentum(initial) {
  let velocity = initial;
  let carry = 0;
  return {
    step(dtMs) {
      velocity *= Math.exp(-dtMs / MOMENTUM_TAU_MS);
      carry += velocity * dtMs;
      const lines = Math.trunc(carry) || 0;
      carry -= lines;
      return lines;
    },
    done: () => Math.abs(velocity) < MOMENTUM_MIN,
  };
}
