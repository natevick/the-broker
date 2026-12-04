import { relTime } from "./lib.js";

export const CHAT_MAX_BYTES = 1 << 20;
export const CHAT_COUNT_FROM = 10_000;
export const COLLAPSE_LINES = 12;
export const COLLAPSE_CHARS = 1500;
export const MARKDOWN_MAX = 400_000;
export const NEW_CHAT_TITLE = "New chat";

const NODE_MAX = 40_000;
const TABLE_COLS = 24;
const TABLE_CELLS = 2000;
const MAX_DEPTH = 3;
const INLINE_DEPTH = 4;
const BUDGET = 4_000_000;
const EMPHASIS_WINDOW = 1500;
const LABEL_WINDOW = 300;
const URL_WINDOW = 2000;
const CODE_WINDOW = 4000;
const SPECIAL = /[\\`*_[!\n]/g;
const TICKS = /`+/g;
const ESCAPABLE = "!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~";

const isSpace = (c) => c === " " || c === "\t" || c === "\n" || c === "";
const isAlnum = (c) => c !== "" && /[\p{L}\p{N}]/u.test(c);
const trimEnd = (text) => {
  let end = text.length;
  while (end > 0 && (text[end - 1] === " " || text[end - 1] === "\t")) end -= 1;
  return end === text.length ? text : text.slice(0, end);
};
const indentOf = (line) => line.length - line.trimStart().length;
const isBlank = (line) => line.trim() === "";

// A table cell longer than this reads as prose and may wrap; a shorter one is
// an identifier or a number and stays on one line, so a narrow table scrolls
// sideways inside its block instead of breaking words apart.
export const LONG_CELL = 36;

export function inlineLength(nodes) {
  let n = 0;
  for (const node of nodes) n += node.children ? inlineLength(node.children) : node.t === "br" ? 1 : (node.text || "").length;
  return n;
}

export function longCell(nodes) {
  return inlineLength(nodes) > LONG_CELL;
}

function parseInline(src, depth, ctx) {
  if (depth >= INLINE_DEPTH) return [{ t: "text", text: src }];
  const out = [];
  let buf = "";
  let i = 0;
  const flush = () => {
    if (buf !== "") out.push({ t: "text", text: buf });
    buf = "";
  };
  while (i < src.length) {
    if (ctx.budget <= 0) {
      buf += src.slice(i);
      break;
    }
    SPECIAL.lastIndex = i;
    const hit = SPECIAL.exec(src);
    if (hit === null) {
      buf += src.slice(i);
      break;
    }
    buf += src.slice(i, hit.index);
    i = hit.index;
    ctx.budget -= 1;
    const c = src[i];
    if (c === "\\") {
      if (i + 1 < src.length && ESCAPABLE.includes(src[i + 1])) {
        buf += src[i + 1];
        i += 2;
      } else {
        buf += c;
        i += 1;
      }
    } else if (c === "\n") {
      buf = trimEnd(buf);
      flush();
      out.push({ t: "br" });
      i += 1;
    } else if (c === "`") {
      i = codeSpan(src, i, ctx, out, flush, (text) => {
        buf += text;
      });
    } else if (c === "*" || c === "_") {
      i = emphasis(src, i, depth, ctx, out, flush, (text) => {
        buf += text;
      });
    } else {
      i = link(src, i, depth, ctx, out, flush, (text) => {
        buf += text;
      });
    }
  }
  flush();
  return out;
}

function codeSpan(src, at, ctx, out, flush, literal) {
  let after = at;
  while (src[after] === "`") after += 1;
  const size = after - at;
  TICKS.lastIndex = after;
  for (let run = TICKS.exec(src); run !== null; run = TICKS.exec(src)) {
    ctx.budget -= run.index - after + 1;
    if (run.index - after > CODE_WINDOW || ctx.budget <= 0) break;
    if (run[0].length !== size) continue;
    let text = src.slice(after, run.index).replace(/\n/g, " ");
    if (text.length > 1 && text.startsWith(" ") && text.endsWith(" ") && text.trim() !== "") text = text.slice(1, -1);
    flush();
    out.push({ t: "code", text });
    return run.index + size;
  }
  literal(src.slice(at, after));
  return after;
}

function closerOf(src, from, mark, size, ctx) {
  const limit = Math.min(src.length, from + EMPHASIS_WINDOW);
  let k = from;
  while (k < limit) {
    const ch = src[k];
    if (ch === "\\") {
      k += 2;
    } else if (ch === "`") {
      let end = k;
      while (src[end] === "`") end += 1;
      const next = src.indexOf(src.slice(k, end), end);
      k = next > 0 && next < limit ? next + (end - k) : end;
    } else if (ch === mark) {
      let end = k;
      while (src[end] === mark) end += 1;
      const run = end - k;
      const after = end < src.length ? src[end] : "";
      const closes = run >= size && !isSpace(src[k - 1]) && (mark === "*" || !isAlnum(after));
      if (closes && (size > 1 || run === 1)) {
        ctx.budget -= k - from;
        return k;
      }
      k = end;
    } else {
      k += 1;
    }
  }
  ctx.budget -= limit - from;
  return -1;
}

function emphasis(src, at, depth, ctx, out, flush, literal) {
  const mark = src[at];
  let after = at;
  while (src[after] === mark) after += 1;
  const run = after - at;
  const before = at > 0 ? src[at - 1] : "";
  const next = after < src.length ? src[after] : "";
  const opens = !isSpace(next) && (mark === "*" || !isAlnum(before));
  if (opens) {
    const size = Math.min(run, 3);
    const close = closerOf(src, after, mark, size, ctx);
    if (close > after) {
      const children = parseInline(src.slice(after, close), depth + 1, ctx);
      flush();
      if (size === 1) out.push({ t: "i", children });
      else if (size === 2) out.push({ t: "b", children });
      else out.push({ t: "b", children: [{ t: "i", children }] });
      return close + size;
    }
  }
  literal(src.slice(at, after));
  return after;
}

function readLink(src, open, ctx) {
  const limit = Math.min(src.length, open + LABEL_WINDOW);
  let depth = 1;
  let k = open + 1;
  while (k < limit) {
    const ch = src[k];
    if (ch === "\\") k += 1;
    else if (ch === "[") depth += 1;
    else if (ch === "]" && --depth === 0) break;
    k += 1;
  }
  ctx.budget -= k - open;
  if (k >= limit || src[k] !== "]" || src[k + 1] !== "(") return null;
  const label = src.slice(open + 1, k);
  let p = k + 2;
  while (src[p] === " ") p += 1;
  let url = "";
  if (src[p] === "<") {
    const end = src.indexOf(">", p);
    if (end < 0 || end - p > URL_WINDOW || src.slice(p, end).includes("\n")) return null;
    url = src.slice(p + 1, end);
    p = end + 1;
  } else {
    let parens = 0;
    const stop = Math.min(src.length, p + URL_WINDOW);
    const start = p;
    while (p < stop && !isSpace(src[p]) && (src[p] !== ")" || parens > 0)) {
      if (src[p] === "(") parens += 1;
      else if (src[p] === ")") parens -= 1;
      p += 1;
    }
    url = src.slice(start, p);
  }
  while (src[p] === " ") p += 1;
  if (src[p] === '"' || src[p] === "'") {
    const end = src.indexOf(src[p], p + 1);
    if (end < 0 || end - p > LABEL_WINDOW) return null;
    p = end + 1;
    while (src[p] === " ") p += 1;
  }
  if (src[p] !== ")" || url === "") return null;
  return { label, url, end: p + 1, spent: p - open };
}

function link(src, at, depth, ctx, out, flush, literal) {
  const image = src[at] === "!";
  if (image && src[at + 1] !== "[") {
    literal("!");
    return at + 1;
  }
  const open = image ? at + 1 : at;
  const found = readLink(src, open, ctx);
  if (found === null) {
    literal(src.slice(at, open + 1));
    return open + 1;
  }
  flush();
  const label = found.label.trim();
  if (label === "") out.push({ t: "text", text: found.url });
  else if (image) out.push({ t: "text", text: `${label} (${found.url})` });
  else out.push(...parseInline(label, depth + 1, ctx), { t: "text", text: ` (${found.url})` });
  return found.end;
}

function openFence(line) {
  const m = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(line);
  if (m === null) return null;
  const info = m[2].trim();
  if (m[1][0] === "`" && info.includes("`")) return null;
  const lang = /^[A-Za-z0-9_+#.-]{1,24}/.exec(info);
  return { mark: m[1][0], size: m[1].length, lang: lang === null ? "" : lang[0] };
}

function closesFence(line, fence) {
  const m = /^ {0,3}(`{3,}|~{3,})[ \t]*$/.exec(line);
  return m !== null && m[1][0] === fence.mark && m[1].length >= fence.size;
}

function readFence(lines, start, fence) {
  const body = [];
  let i = start + 1;
  while (i < lines.length && !closesFence(lines[i], fence)) {
    body.push(lines[i]);
    i += 1;
  }
  const open = i >= lines.length;
  if (open && body[body.length - 1] === "") body.pop();
  return { block: { t: "code", lang: fence.lang, text: body.join("\n"), open }, next: i + 1 };
}

function stripClosingHashes(text) {
  let end = trimEnd(text).length;
  let k = end;
  while (k > 0 && text[k - 1] === "#") k -= 1;
  if (k < end && (k === 0 || text[k - 1] === " " || text[k - 1] === "\t")) {
    end = trimEnd(text.slice(0, k)).length;
  }
  return text.slice(0, end);
}

function headingOf(line) {
  const m = /^ {0,3}(#{1,6})[ \t]+(.*)$/.exec(line);
  return m === null ? null : { level: Math.min(m[1].length, 3), text: stripClosingHashes(m[2]) };
}

function isRule(line) {
  const text = line.trim();
  if (text.length < 3 || indentOf(line) > 3 || !"-*_".includes(text[0])) return false;
  let count = 0;
  for (const c of text) {
    if (c === text[0]) count += 1;
    else if (c !== " " && c !== "\t") return false;
  }
  return count >= 3;
}

const isQuote = (line) => /^ {0,3}>/.test(line);

function listItem(line) {
  const m = /^( {0,3})([-*+]|\d{1,9}[.)])[ \t]+(.*)$/.exec(line);
  if (m === null) return null;
  const ordered = m[2].length > 1 || /\d/.test(m[2]);
  return { indent: m[1].length, ordered, start: ordered ? Number.parseInt(m[2], 10) : 1, text: m[3], content: m[1].length + m[2].length + 1 };
}

function splitRow(line) {
  let text = line.trim();
  if (text.startsWith("|")) text = text.slice(1);
  if (text.endsWith("|") && !text.endsWith("\\|")) text = text.slice(0, -1);
  const cells = [];
  let cell = "";
  for (let i = 0; i < text.length; i += 1) {
    if (text[i] === "\\" && text[i + 1] === "|") {
      cell += "|";
      i += 1;
    } else if (text[i] === "|") {
      cells.push(cell.trim());
      cell = "";
    } else {
      cell += text[i];
    }
  }
  cells.push(cell.trim());
  return cells;
}

function tableAt(lines, i, ctx) {
  const head = lines[i];
  const rule = lines[i + 1];
  if (rule === undefined || !head.includes("|") || !rule.includes("|")) return null;
  const heads = splitRow(head);
  const rules = splitRow(rule);
  if (rules.length !== heads.length || !rules.every((cell) => /^:?-+:?$/.test(cell))) return null;
  let next = i + 2;
  while (next < lines.length && !isBlank(lines[next]) && lines[next].includes("|")) next += 1;
  if (heads.length > TABLE_COLS || heads.length * (next - i - 1) > TABLE_CELLS) return { block: { t: "plain", text: lines.slice(i, next).join("\n") }, next };
  const align = rules.map((cell) => (cell.startsWith(":") && cell.endsWith(":") ? "center" : cell.endsWith(":") ? "right" : "left"));
  const rows = [];
  for (let r = i + 2; r < next; r += 1) {
    const cells = splitRow(lines[r]);
    ctx.budget -= heads.length;
    rows.push(heads.map((_, c) => parseInline(cells[c] ?? "", 0, ctx)));
  }
  return { block: { t: "table", align, head: heads.map((cell) => parseInline(cell, 0, ctx)), rows }, next };
}

function startsBlock(line, ahead, ctx) {
  return openFence(line) !== null || headingOf(line) !== null || isRule(line) || isQuote(line) || tableAt([line, ahead ?? ""], 0, ctx) !== null;
}

function readList(lines, start, depth, ctx) {
  const first = listItem(lines[start]);
  const list = { t: first.ordered ? "ol" : "ul", start: first.start, items: [] };
  let item = null;
  let body = [];
  const close = () => {
    if (item === null) return;
    list.items.push({ inline: parseInline(item.head.join("\n"), 0, ctx), children: body.length > 0 ? parseBlocks(body, depth + 1, ctx) : [] });
    item = null;
    body = [];
  };
  let i = start;
  while (i < lines.length) {
    const line = lines[i];
    if (isBlank(line)) {
      let j = i;
      while (j < lines.length && isBlank(lines[j])) j += 1;
      const next = j < lines.length ? lines[j] : "";
      const sibling = listItem(next);
      const nested = item !== null && indentOf(next) >= first.indent + 2;
      if (j >= lines.length || (!nested && !(sibling !== null && sibling.ordered === first.ordered && sibling.indent < first.indent + 2))) break;
      if (nested) body.push("");
      i = j;
      continue;
    }
    const m = listItem(line);
    if (isRule(line)) break;
    if (m !== null && m.indent < first.indent + 2) {
      if (m.ordered !== first.ordered) break;
      close();
      item = { head: [m.text], content: m.content };
      i += 1;
      continue;
    }
    if (item === null) break;
    if (indentOf(line) >= first.indent + 2) {
      const inner = line.slice(Math.min(indentOf(line), item.content));
      if (body.length === 0 && listItem(inner) === null && !startsBlock(inner, lines[i + 1], ctx)) item.head.push(inner.trim());
      else body.push(inner);
    } else if (startsBlock(line, lines[i + 1], ctx)) {
      break;
    } else if (body.length === 0) {
      item.head.push(line.trim());
    } else {
      body.push(line);
    }
    i += 1;
  }
  close();
  return { block: list, next: i };
}

function parseBlocks(lines, depth, ctx) {
  const blocks = [];
  let para = [];
  const flush = () => {
    if (para.length > 0) blocks.push({ t: "p", inline: parseInline(para.join("\n"), 0, ctx) });
    para = [];
  };
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (isBlank(line)) {
      flush();
      i += 1;
      continue;
    }
    const fence = openFence(line);
    if (fence !== null) {
      flush();
      const read = readFence(lines, i, fence);
      blocks.push(read.block);
      i = read.next;
      continue;
    }
    const heading = headingOf(line);
    if (heading !== null) {
      flush();
      blocks.push({ t: "h", level: heading.level, inline: parseInline(heading.text, 0, ctx) });
      i += 1;
      continue;
    }
    if (isRule(line)) {
      flush();
      blocks.push({ t: "hr" });
      i += 1;
      continue;
    }
    if (depth < MAX_DEPTH && isQuote(line)) {
      flush();
      const inner = [];
      while (i < lines.length && isQuote(lines[i])) {
        inner.push(lines[i].replace(/^ {0,3}> ?/, ""));
        i += 1;
      }
      blocks.push({ t: "quote", blocks: parseBlocks(inner, depth + 1, ctx) });
      continue;
    }
    const table = depth < MAX_DEPTH ? tableAt(lines, i, ctx) : null;
    if (table !== null) {
      flush();
      blocks.push(table.block);
      i = table.next;
      continue;
    }
    const item = listItem(line);
    if (item !== null && depth < MAX_DEPTH && (para.length === 0 || item.ordered === false || item.start === 1)) {
      flush();
      const read = readList(lines, i, depth, ctx);
      blocks.push(read.block);
      i = read.next;
      continue;
    }
    para.push(line);
    i += 1;
  }
  flush();
  return blocks;
}

function countNodes(blocks) {
  let n = 0;
  const inlines = (list) => {
    for (const node of list) {
      n += 1;
      if (node.children) inlines(node.children);
    }
  };
  const walk = (list) => {
    for (const b of list) {
      n += 1;
      if (b.inline) inlines(b.inline);
      if (b.head) for (const cell of [...b.head, ...b.rows.flat()]) inlines(cell);
      for (const item of b.items ?? []) {
        n += 1;
        inlines(item.inline);
        walk(item.children);
      }
      if (b.blocks) walk(b.blocks);
    }
  };
  walk(blocks);
  return n;
}

export function parseMarkdown(text) {
  if (text.length > MARKDOWN_MAX) return [{ t: "plain", text }];
  const blocks = parseBlocks(text.replace(/\r\n?|[\u2028\u2029]/g, "\n").split("\n"), 0, { budget: BUDGET });
  return countNodes(blocks) > NODE_MAX ? [{ t: "plain", text }] : blocks;
}

export function utf8Length(text) {
  let bytes = 0;
  for (let i = 0; i < text.length; i += 1) {
    const c = text.charCodeAt(i);
    if (c < 0x80) bytes += 1;
    else if (c < 0x800) bytes += 2;
    else if (c >= 0xd800 && c <= 0xdbff && i + 1 < text.length && (text.charCodeAt(i + 1) & 0xfc00) === 0xdc00) {
      bytes += 4;
      i += 1;
    } else bytes += 3;
  }
  return bytes;
}

export function composerState(text) {
  const chars = text.length;
  const bytes = chars * 3 <= CHAT_MAX_BYTES ? chars : utf8Length(text);
  const tooLong = bytes > CHAT_MAX_BYTES;
  const empty = text.trim() === "";
  return {
    chars,
    bytes,
    tooLong,
    empty,
    canSend: !empty && !tooLong,
    count: chars > CHAT_COUNT_FROM ? `${chars.toLocaleString("en-US")} characters` : "",
    problem: tooLong ? `Too long to send: ${(bytes / CHAT_MAX_BYTES).toFixed(2)} MB, the limit is 1 MB.` : "",
  };
}

export function enterSends({ key, shiftKey = false, ctrlKey = false, metaKey = false, altKey = false, isComposing = false }, touch) {
  return key === "Enter" && !touch && !shiftKey && !ctrlKey && !metaKey && !altKey && !isComposing;
}

export function collapseText(text, maxLines = COLLAPSE_LINES, maxChars = COLLAPSE_CHARS) {
  let cut = Math.min(text.length, maxChars);
  let lines = 1;
  for (let i = 0; i < cut; i += 1) {
    if (text[i] === "\n" && (lines += 1) > maxLines) cut = i;
  }
  if (cut >= text.length) return { collapsed: false, head: text, hidden: 0 };
  const last = text.charCodeAt(cut - 1);
  const head = text.slice(0, last >= 0xd800 && last <= 0xdbff ? cut - 1 : cut);
  let hidden = 0;
  for (let at = text.indexOf("\n", head.length); at >= 0; at = text.indexOf("\n", at + 1)) hidden += 1;
  return { collapsed: true, head, hidden };
}

export function atBottom({ scrollTop, clientHeight, scrollHeight }, slack = 48) {
  return scrollHeight - scrollTop - clientHeight <= slack;
}

export function stepsLabel(activities) {
  const n = activities.length;
  return `${n} ${n === 1 ? "step" : "steps"}`;
}

export function chatRows(chats, running, nowMs) {
  const live = new Set(running);
  return chats.map((c) => ({ id: c.id, title: c.title === "" ? NEW_CHAT_TITLE : c.title, when: relTime(c.updatedAt, nowMs), running: live.has(c.id) }));
}

export function emptyView() {
  return { chat: null, messages: [], running: false, partial: { text: "", activities: [] }, error: "" };
}

export function loadView(data) {
  const partial = data.partial || {};
  return { chat: data.chat, messages: data.messages || [], running: data.running === true, partial: { text: partial.text || "", activities: partial.activities || [] }, error: "" };
}

export function sentView(view, text, at, attachments = []) {
  const message = attachments.length === 0 ? { role: "user", text, at } : { role: "user", text, at, attachments };
  return { ...view, messages: [...view.messages, message], running: true, partial: { text: "", activities: [] }, error: "" };
}

export function reduceChat(view, name, data = {}) {
  switch (name) {
    case "state":
      return { ...view, running: data.running === true, partial: { text: data.text || "", activities: data.activities || [] }, error: data.running === true ? view.error : "" };
    case "delta":
      return { ...view, running: true, partial: { ...view.partial, text: view.partial.text + (data.text || "") } };
    case "activity":
      return { ...view, running: true, partial: { ...view.partial, activities: [...view.partial.activities, { tool: data.tool, summary: data.summary }] } };
    case "message":
      return { ...view, messages: [...view.messages, data], partial: { text: "", activities: [] }, error: "" };
    case "error":
      return { ...view, error: data.error || "" };
    case "done":
      return { ...view, running: false, partial: { text: "", activities: [] } };
    default:
      return view;
  }
}

export function missedAnswer(view, state) {
  return view.running && state.running !== true;
}

export function sendFailure(err) {
  const status = err && err.status;
  if (status === 409) return "The agent is still answering this chat.";
  if (status === 413) return "That message is over 1 MB.";
  if (status === 429) return "The agent is busy with other chats. Try again in a moment.";
  if (status === 404) return "That chat no longer exists.";
  return (err && err.message) || "The message was not sent.";
}
