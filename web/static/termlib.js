
export const FONT_STACK = '"JetBrains Mono", ui-monospace, "SF Mono", Menlo, Consolas, monospace';
export const SCROLLBACK = 2000;
export const INPUT_CHUNK_BYTES = 8192;
export const MIN_COLS = 2;
export const MIN_ROWS = 2;
export const MAX_COLS = 500;
export const MAX_ROWS = 200;
export const CLAIMED_PANE_NOTE = "pane claimed by the requester";
export const APPROVAL_TUI_AGENT = "broker-approve";

export const ONE_DARK = Object.freeze({
  background: "#282c34",
  foreground: "#abb2bf",
  cursor: "#61afef",
  cursorAccent: "#282c34",
  selectionBackground: "#3e4451",
  black: "#282c34",
  red: "#e06c75",
  green: "#98c379",
  yellow: "#e5c07b",
  blue: "#61afef",
  magenta: "#c678dd",
  cyan: "#56b6c2",
  white: "#abb2bf",
  brightBlack: "#5c6370",
  brightRed: "#e06c75",
  brightGreen: "#98c379",
  brightYellow: "#e5c07b",
  brightBlue: "#61afef",
  brightMagenta: "#c678dd",
  brightCyan: "#56b6c2",
  brightWhite: "#ffffff",
});

export function terminalOptions(mode) {
  return {
    allowProposedApi: false,
    scrollback: SCROLLBACK,
    cursorBlink: false,
    convertEol: false,
    disableStdin: mode !== "input",
    fontFamily: FONT_STACK,
    fontSize: 14,
    theme: { ...ONE_DARK },
    linkHandler: { activate() {}, hover() {}, leave() {}, allowNonHttpProtocols: false },
    windowOptions: {},
    screenReaderMode: false,
    macOptionIsMeta: false,
    rightClickSelectsWord: false,
    altClickMovesCursor: false,
    logLevel: "off",
  };
}

export const SWALLOWED_OSC = Object.freeze([4, 8, 10, 11, 12, 52]);

export const SWALLOWED_CSI = Object.freeze([
  { final: "c" },
  { prefix: ">", final: "c" },
  { prefix: "=", final: "c" },
  { final: "n" },
  { prefix: "?", final: "n" },
  { intermediates: "$", final: "p" },
  { prefix: "?", intermediates: "$", final: "p" },
  { prefix: "?", final: "u" },
  { prefix: ">", final: "q" },
  { final: "x" },
]);

export const SWALLOWED_DCS = Object.freeze([{ intermediates: "$", final: "q" }]);

export function hardenTerminal(term) {
  const swallow = () => true;
  for (const id of SWALLOWED_OSC) term.parser.registerOscHandler(id, swallow);
  for (const id of SWALLOWED_CSI) term.parser.registerCsiHandler({ ...id }, swallow);
  for (const id of SWALLOWED_DCS) term.parser.registerDcsHandler({ ...id }, swallow);
}

export const USER_EVENTS = Object.freeze(["keydown", "keyup", "input", "paste", "compositionstart", "compositionupdate", "compositionend", "mousedown", "mouseup", "wheel", "touchstart", "touchend"]);
export const USER_INPUT_WINDOW_MS = 150;

export function createInputGate(clock = () => Date.now(), windowMs = USER_INPUT_WINDOW_MS) {
  let until = 0;
  return {
    userEvent() {
      until = clock() + windowMs;
    },
    allowed() {
      return clock() <= until;
    },
  };
}

export function styleNonce(doc) {
  const meta = doc.querySelector('meta[name="style-nonce"]');
  const value = meta ? meta.getAttribute("content") : "";
  return /^[A-Za-z0-9_-]{16,}$/.test(value || "") ? value : "";
}

export function installStyleNonce(doc, nonce) {
  if (nonce === "") return false;
  const create = doc.createElement.bind(doc);
  doc.createElement = (tag, options) => {
    const el = create(tag, options);
    if (String(tag).toLowerCase() === "style") el.setAttribute("nonce", nonce);
    return el;
  };
  return true;
}

export function validPaneId(s) {
  return typeof s === "string" && /^[A-Za-z0-9:_.-]{1,64}$/.test(s) && !s.startsWith("-");
}

export function paneLabel(machine, pane) {
  return `${machine === "" ? "local" : machine}:${pane}`;
}

export function banner(machine, pane, mode) {
  if (mode === "input") return { text: `TYPING into ${machine === "" ? "local" : machine} ${pane}`, tone: "fail" };
  return { text: "viewing · view only", tone: "phos" };
}

export const HEADER_ACTIONS = Object.freeze({
  history: { text: "History", label: "Scrollback history", icon: "history" },
  smaller: { text: "A-", label: "Smaller text", icon: "text-smaller" },
  larger: { text: "A+", label: "Larger text", icon: "text-larger" },
  latest: { text: "Latest", label: "Jump to the latest output", icon: "latest" },
});

export const FONT_MIN = 10;
export const FONT_MAX = 20;
export const FONT_DEFAULT = 14;
export const FONT_KEY = "broker-web-terminal-font";

export function stepFont(size, dir) {
  return Math.min(FONT_MAX, Math.max(FONT_MIN, size + dir));
}

export function storedFont(storage) {
  try {
    const n = Number(storage.getItem(FONT_KEY));
    return Number.isInteger(n) && n >= FONT_MIN && n <= FONT_MAX ? n : FONT_DEFAULT;
  } catch {
    return FONT_DEFAULT;
  }
}

export function saveFont(storage, size) {
  try {
    storage.setItem(FONT_KEY, String(size));
  } catch {
    return;
  }
}

export function resizeFrame(cols, rows) {
  const ok = (n, lo, hi) => Number.isInteger(n) && n >= lo && n <= hi;
  if (!ok(cols, MIN_COLS, MAX_COLS) || !ok(rows, MIN_ROWS, MAX_ROWS)) return null;
  return JSON.stringify({ t: "resize", cols, rows });
}

export function encodeInput(text, size = INPUT_CHUNK_BYTES) {
  const bytes = new TextEncoder().encode(text);
  const chunks = [];
  for (let at = 0; at < bytes.length; ) {
    let end = Math.min(at + size, bytes.length);
    while (end < bytes.length && end > at && (bytes[end] & 0xc0) === 0x80) end--;
    if (end === at) {
      end = at + 1;
      while (end < bytes.length && (bytes[end] & 0xc0) === 0x80) end++;
    }
    chunks.push(bytes.slice(at, end));
    at = end;
  }
  return chunks;
}

const KEYBAR = Object.freeze({
  Esc: "\x1b",
  CtrlC: "\x03",
  Tab: "\t",
  Up: "\x1b[A",
  Down: "\x1b[B",
  Right: "\x1b[C",
  Left: "\x1b[D",
  Pipe: "|",
  Tilde: "~",
  Slash: "/",
  Dash: "-",
  Dollar: "$",
});

export const KEYBAR_KEYS = Object.freeze([
  { name: "Esc", label: "Esc" },
  { name: "Ctrl", label: "Ctrl" },
  { name: "CtrlC", label: "^C" },
  { name: "Tab", label: "Tab" },
  { name: "Left", label: "←" },
  { name: "Up", label: "↑" },
  { name: "Down", label: "↓" },
  { name: "Right", label: "→" },
  { name: "Pipe", label: "|" },
  { name: "Tilde", label: "~" },
  { name: "Slash", label: "/" },
  { name: "Dash", label: "-" },
  { name: "Dollar", label: "$" },
]);

export const PASTE_KEYS = Object.freeze({
  paste: { label: "Paste", aria: "Paste from the clipboard" },
  attach: { label: "Attach", aria: "Attach a file and paste its path" },
});

export const PASTE_MAX_BYTES = 1 << 20;
export const NOTICE_MS = 4000;
export const NOTICE_LONG_MS = 8000;
export const PASTE_NO_TEXT = "The clipboard has no text. To send an image or a file, use Attach.";
export const PASTE_NOT_TYPING = "Switch to Input mode to paste.";

const PASTE_UNSAFE = /[\x00-\x08\x0b\x0c\x0e-\x1f\x7f-\x9f]/g;

// preparePaste cleans text on its way to term.paste. Escape and the other
// control characters go, so pasted text can neither end a bracketed paste
// early nor smuggle in terminal commands; tabs and line breaks stay.
export function preparePaste(text) {
  if (typeof text !== "string") return { ok: false, text: "", reason: PASTE_NO_TEXT };
  const cleaned = text.replace(PASTE_UNSAFE, "");
  if (cleaned.trim() === "") return { ok: false, text: "", reason: PASTE_NO_TEXT };
  if (new TextEncoder().encode(cleaned).length > PASTE_MAX_BYTES) return { ok: false, text: "", reason: "That is over 1 MB, too much to paste into a session." };
  return { ok: true, text: cleaned, reason: "" };
}

export function canTypeNow({ mode, ended, open }) {
  return mode === "input" && ended !== true && open === true;
}

export function keybarBytes(name) {
  return Object.hasOwn(KEYBAR, name) ? KEYBAR[name] : "";
}

export function ctrlChar(data) {
  if (typeof data !== "string" || data.length !== 1) return data;
  const code = data.toUpperCase().charCodeAt(0);
  if (code >= 0x40 && code <= 0x5f) return String.fromCharCode(code - 0x40);
  return data;
}

export function approvalsForPane(pending, machine, pane, sources) {
  if (typeof machine !== "string" || machine === "" || typeof pane !== "string" || pane === "") return [];
  if (!Array.isArray(sources) || !sources.includes(machine)) return [];
  return pending.filter((p) => p.session && p.session.pane === pane);
}

export function waitingCount(panes) {
  return panes.filter((p) => p.state === "blocked" && p.agent !== APPROVAL_TUI_AGENT).length;
}

export function stateTone(state) {
  switch (state) {
    case "blocked":
      return "flake";
    case "working":
      return "running";
    case "done":
      return "pass";
    default:
      return "dim";
  }
}

export function stateText(state) {
  return state === "blocked" ? "waiting for input" : state;
}

export function wsUrl(loc, ticket) {
  const scheme = loc.protocol === "https:" ? "wss:" : "ws:";
  return `${scheme}//${loc.host}/api/terminal?ticket=${encodeURIComponent(ticket)}`;
}

const CLOSE_TEXT = Object.freeze({
  locked: "The app was locked.",
  "unlock expired": "The unlock timed out.",
  "replaced by a newer attach": "Another attach took over this session.",
  "server stopping": "broker-web is stopping.",
  "client closed": "Closed.",
  "session ended": "The session ended.",
  "protocol error": "The connection broke the protocol and was closed.",
  "connection lost": "The connection was lost.",
  "client too slow": "The connection was too slow and was closed.",
  "audit log unavailable": "The audit log is unavailable, so the session was refused.",
});

const MUX_NAMES = Object.freeze(["herdr", "rex"]);

export function muxName(mux) {
  return MUX_NAMES.includes(mux) ? mux : "herdr";
}

export function closeText(reason, mux) {
  if (reason === "could not start the session") return `${muxName(mux)} could not attach to that session.`;
  return Object.hasOwn(CLOSE_TEXT, reason) ? CLOSE_TEXT[reason] : "The connection closed.";
}
