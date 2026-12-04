import { composerState } from "./chatlib.js";

export const UPLOAD_MAX_BYTES = 25 * 1024 * 1024;
export const ATTACH_MAX = 10;
export const UPLOAD_SLOTS = 2;
export const NAME_SHOWN = 28;
export const GENERIC_TYPE = "application/octet-stream";

const DOT_SEGMENT = /(?:^|\/)\.{1,2}(?:\/|$)/;
const SAFE_PATH = /^(?:\/[A-Za-z0-9._-]+)*\/web-uploads\/[0-9]{8}\/[0-9a-f]{8}-[A-Za-z0-9._-]{1,80}$/;

export function formatSize(bytes) {
  const n = Number(bytes);
  if (!Number.isFinite(n) || n < 0) return "";
  if (n < 1024) return `${Math.floor(n)} B`;
  if (n < 10 * 1024) return `${(n / 1024).toFixed(1)} kB`;
  if (n < 1024 * 1024 - 512) return `${Math.floor((n + 512) / 1024)} kB`;
  if (n < 1024 * 1024) return "1.0 MB";
  if (n < 10 * 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`;
  return `${Math.floor((n + 512 * 1024) / (1024 * 1024))} MB`;
}

// Long names keep both ends, so the extension stays visible on a phone.
export function displayName(name, max = NAME_SHOWN) {
  const text = typeof name === "string" ? name.replace(/[\r\n\t]+/g, " ").trim() : "";
  if (text === "") return "file";
  const chars = Array.from(text);
  if (chars.length <= max) return text;
  const dot = chars.lastIndexOf(".");
  const ext = dot > 0 && chars.length - dot <= 8 ? chars.slice(dot) : [];
  const head = chars.slice(0, Math.max(1, max - ext.length - 1));
  return `${head.join("")}…${ext.join("")}`;
}

export function uploadQuery(name) {
  try {
    return `?name=${encodeURIComponent(String(name || "").slice(-200))}`;
  } catch {
    return "";
  }
}

export function transferFiles(data) {
  if (!data || !data.files) return [];
  return Array.from(data.files).filter((f) => f && typeof f.size === "number");
}

export function carriesFiles(data) {
  return !!data && Array.from(data.types || []).includes("Files");
}

// precheck splits picked files into those worth uploading and those refused
// at once, so an oversize file never starts a transfer. `taken` is how many
// attachments the message already holds.
export function precheck(files, taken = 0, { maxFiles = ATTACH_MAX, maxBytes = UPLOAD_MAX_BYTES } = {}) {
  const accepted = [];
  const rejected = [];
  let over = 0;
  for (const file of files) {
    const name = displayName(file.name);
    if (file.size === 0) rejected.push({ name, reason: "is empty" });
    else if (file.size > maxBytes) rejected.push({ name, reason: `is ${formatSize(file.size)}, over the ${formatSize(maxBytes)} limit` });
    else if (taken + accepted.length >= maxFiles) over += 1;
    else accepted.push(file);
  }
  const lines = rejected.map((r) => `${r.name} ${r.reason}.`);
  if (over > 0) lines.push(`Only ${maxFiles} files fit in one message; ${over} not added.`);
  return { accepted, rejected, over, message: lines.join(" ") };
}

export function uploadErrorText(err) {
  const status = err && err.status;
  if (status === 413) return "Over the 25 MB limit.";
  if (status === 429) return "Two uploads are already running. Retry in a moment.";
  if (status === 401) return "The app is locked.";
  if (status === 404) return "Uploads are not available.";
  if (status === 504) return "Timed out after 2 minutes.";
  if (status === 0) return "Could not reach broker-web.";
  return (err && err.message) || "The upload failed.";
}

let chipSeq = 0;

export function newChipId() {
  chipSeq += 1;
  return `c${chipSeq}`;
}

export function chipFor(id, file) {
  return { id, name: displayName(file.name === "" || file.name === undefined ? "pasted file" : file.name, 120), size: file.size, type: file.type || GENERIC_TYPE, state: "uploading", error: "", path: "" };
}

export function reduceChips(chips, action) {
  const at = chips.findIndex((c) => c.id === action.id);
  const swap = (next) => chips.map((c, i) => (i === at ? next : c));
  switch (action.type) {
    case "add":
      return at >= 0 ? chips : [...chips, action.chip];
    case "done":
      if (at < 0 || chips[at].state !== "uploading") return chips;
      return swap({ ...chips[at], name: action.file.name || chips[at].name, size: action.file.size ?? chips[at].size, type: action.file.type || chips[at].type, path: action.file.path, state: "ready", error: "" });
    case "fail":
      if (at < 0 || chips[at].state !== "uploading") return chips;
      return swap({ ...chips[at], state: "failed", error: action.error || "The upload failed." });
    case "retry":
      if (at < 0 || chips[at].state !== "failed") return chips;
      return swap({ ...chips[at], state: "uploading", error: "" });
    case "remove":
      return at < 0 ? chips : chips.filter((_, i) => i !== at);
    case "clear":
      return [];
    default:
      return chips;
  }
}

export function chipCounts(chips) {
  const count = (state) => chips.filter((c) => c.state === state).length;
  return { uploading: count("uploading"), ready: count("ready"), failed: count("failed") };
}

// composeState is composerState plus the attachments: Send waits for every
// upload still running, ignores failed ones, and accepts a message that is
// only files.
export function composeState(text, chips) {
  const base = composerState(text);
  const { uploading, ready, failed } = chipCounts(chips);
  const waiting = uploading > 0 ? `Uploading ${uploading} ${uploading === 1 ? "file" : "files"}…` : "";
  const skipped = uploading === 0 && failed > 0 ? `${failed} failed ${failed === 1 ? "file is" : "files are"} not sent.` : "";
  return { ...base, uploading, ready, failed, waiting, skipped, canSend: !base.tooLong && uploading === 0 && (!base.empty || ready > 0) };
}

export function attachmentsFor(chips) {
  return chips.filter((c) => c.state === "ready").map((c) => ({ path: c.path, name: c.name, size: c.size, type: c.type }));
}

export function chipStatus(chip) {
  if (chip.state === "uploading") return "uploading…";
  if (chip.state === "failed") return chip.error;
  return formatSize(chip.size);
}

export function sentChipLabel(att) {
  return { name: displayName(att.name), size: formatSize(att.size), title: att.name };
}

export function safeUploadPath(text) {
  return typeof text === "string" && text.length <= 512 && SAFE_PATH.test(text) && !DOT_SEGMENT.test(text);
}

// terminalPaste is the text typed into a session for finished uploads: each
// absolute path, space separated and trailing-spaced so the next word starts
// clean. Anything that is not the exact shape the server hands out is left out.
export function terminalPaste(paths) {
  const safe = paths.filter(safeUploadPath);
  return safe.length === 0 ? "" : `${safe.join(" ")} `;
}

// createQueue runs at most `limit` tasks at once and starts the rest in
// order, so ten pasted files do not all hit the server's two-at-a-time cap.
export function createQueue(limit = UPLOAD_SLOTS) {
  let running = 0;
  const waiting = [];
  const next = () => {
    while (running < limit && waiting.length > 0) {
      const job = waiting.shift();
      running += 1;
      job
        .task()
        .then(job.resolve, job.reject)
        .finally(() => {
          running -= 1;
          next();
        });
    }
  };
  return {
    add(task) {
      return new Promise((resolve, reject) => {
        waiting.push({ task, resolve, reject });
        next();
      });
    },
    size: () => running + waiting.length,
  };
}

// pasteIntent decides what a paste into a text field means. Files win over a
// bare name riding along, since a file copied in a file manager also carries
// its name as text. Text wins when it comes as rich text (HTML plus plain
// text), since a copy from a spreadsheet or a web page also carries a picture
// of the selection, and the person meant the text.
export function pasteIntent(data) {
  const files = transferFiles(data);
  if (files.length === 0) return { kind: "text", files: [] };
  const types = Array.from(data.types || []);
  const plain = types.includes("text/plain") && typeof data.getData === "function" ? String(data.getData("text/plain") || "") : "";
  if (types.includes("text/html") && plain.trim() !== "") return { kind: "text", files: [] };
  return { kind: "files", files };
}
