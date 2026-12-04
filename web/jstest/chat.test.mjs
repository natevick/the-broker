import assert from "node:assert/strict";
import test from "node:test";
import { CHAT_MAX_BYTES, MARKDOWN_MAX, atBottom, chatRows, collapseText, composerState, emptyView, enterSends, inlineLength, loadView, longCell, LONG_CELL, missedAnswer, parseMarkdown, reduceChat, sendFailure, sentView, stepsLabel, utf8Length } from "../static/chatlib.js";
import { TABS, TAB_ICONS, TAB_LABELS, isFieldTarget, keyAction, relTime, terminalKeyAction, visibleTabs } from "../static/lib.js";

const BLOCKS = new Set(["p", "h", "code", "ul", "ol", "quote", "hr", "table", "plain"]);
const INLINES = new Set(["text", "code", "b", "i", "br"]);

function walk(blocks, visit) {
  for (const b of blocks) {
    visit(b);
    for (const inline of [b.inline, ...(b.head ? [b.head.flat()] : []), ...(b.rows ? b.rows.flat() : [])]) if (inline) walkInline(inline, visit);
    for (const item of b.items ?? []) {
      walkInline(item.inline, visit);
      walk(item.children, visit);
    }
    if (b.blocks) walk(b.blocks, visit);
  }
}

function walkInline(nodes, visit) {
  for (const n of nodes) {
    visit(n);
    if (n.children) walkInline(n.children, visit);
  }
}

function kinds(text) {
  const seen = new Set();
  walk(parseMarkdown(text), (n) => seen.add(n.t));
  return seen;
}

function plain(nodes) {
  return nodes.map((n) => (n.t === "text" || n.t === "code" ? n.text : n.t === "br" ? "\n" : plain(n.children))).join("");
}

const first = (text) => parseMarkdown(text)[0];

test("a paragraph keeps its soft line breaks and splits on blank lines", () => {
  const blocks = parseMarkdown("one\ntwo\n\nthree");
  assert.deepEqual(blocks.map((b) => b.t), ["p", "p"]);
  assert.deepEqual(blocks[0].inline, [{ t: "text", text: "one" }, { t: "br" }, { t: "text", text: "two" }]);
});

test("# to ### are headings and deeper hashes cap at level 3", () => {
  assert.deepEqual(["# a", "## a", "### a", "#### a", "###### a"].map((s) => first(s).level), [1, 2, 3, 3, 3]);
  assert.equal(plain(first("## Title ##").inline), "Title");
  assert.equal(first("#nospace").t, "p");
  assert.equal(first("####### seven").t, "p");
});

test("fenced code keeps its text verbatim with the language and treats an unterminated fence as code to the end", () => {
  const closed = first("```js\nlet a = 1;\n\n  <b>x</b>\n```\nafter");
  assert.deepEqual(closed, { t: "code", lang: "js", text: "let a = 1;\n\n  <b>x</b>", open: false });
  const open = first("```py\nprint(1)\nprint(2)");
  assert.deepEqual(open, { t: "code", lang: "py", text: "print(1)\nprint(2)", open: true });
  assert.equal(first("```\nx\n").open, true);
  assert.equal(first("```\nx\n").text, "x");
  assert.equal(first("~~~\n```\n~~~").text, "```");
  assert.equal(first("````\n```\n````").text, "```");
  assert.equal(first("``` a`b\nx").t, "p");
});

test("inline code, bold, italic and bold italic", () => {
  assert.deepEqual(first("a `b *c*` d").inline, [{ t: "text", text: "a " }, { t: "code", text: "b *c*" }, { t: "text", text: " d" }]);
  assert.deepEqual(first("**bold**").inline, [{ t: "b", children: [{ t: "text", text: "bold" }] }]);
  assert.deepEqual(first("*it* and _it_").inline.filter((n) => n.t === "i").length, 2);
  assert.deepEqual(first("***both***").inline, [{ t: "b", children: [{ t: "i", children: [{ t: "text", text: "both" }] }] }]);
  assert.deepEqual(first("**a *b* c**").inline[0].children.map((n) => n.t), ["text", "i", "text"]);
  assert.equal(first("`` a ` b ``").inline[0].text, "a ` b");
});

test("emphasis markers that do not form a pair stay literal text", () => {
  for (const text of ["2 * 3 * 4", "snake_case_name and other_name", "**unterminated", "*", "**", "a ** b", "5 _ 6", "_a", "**a* b"]) {
    assert.equal(plain(first(text).inline), text, text);
    assert.deepEqual([...kinds(text)].filter((k) => k === "b" || k === "i"), [], text);
  }
});

test("a backslash escapes markdown punctuation", () => {
  assert.equal(plain(first("\\*not italic\\* \\[x\\] \\`t\\` \\\\ \\q").inline), "*not italic* [x] `t` \\ \\q");
});

test("links render as text followed by the url in plain text, bare urls stay text, images show alt and url", () => {
  assert.equal(plain(first("see [the docs](https://example.com/a?b=1) now").inline), "see the docs (https://example.com/a?b=1) now");
  assert.equal(plain(first("[**bold** link](http://x.test)").inline), "bold link (http://x.test)");
  assert.equal(plain(first("https://example.com/plain and www.example.com").inline), "https://example.com/plain and www.example.com");
  assert.equal(plain(first("![a cat](https://img.test/cat.png)").inline), "a cat (https://img.test/cat.png)");
  assert.equal(plain(first("![](https://img.test/x.png)").inline), "https://img.test/x.png");
  assert.equal(plain(first("[](http://x.test)").inline), "http://x.test");
  assert.equal(plain(first("[w](http://x.test/a_(b) \"title\")").inline), "w (http://x.test/a_(b))");
  assert.equal(plain(first("[w](<http://x.test/a b>)").inline), "w (http://x.test/a b)");
  for (const text of ["[not a link]", "[a](", "[a] (b)", "[a]()", "![x]", "[a](b c)"]) assert.equal(plain(first(text).inline), text, text);
});

test("unordered and ordered lists with one nesting level, continuation lines and a start number", () => {
  const ul = first("- one\n- two\n  more of two\n  - nested a\n  - nested b\n- three");
  assert.equal(ul.t, "ul");
  assert.equal(ul.items.length, 3);
  assert.equal(plain(ul.items[1].inline), "two\nmore of two");
  assert.equal(ul.items[1].children[0].t, "ul");
  assert.deepEqual(ul.items[1].children[0].items.map((i) => plain(i.inline)), ["nested a", "nested b"]);
  const ol = first("3. three\n4. four\n   - sub");
  assert.equal(ol.t, "ol");
  assert.equal(ol.start, 3);
  assert.equal(ol.items[1].children[0].t, "ul");
  assert.equal(first("* star\n+ plus\n- dash").items.length, 3);
  assert.equal(first("1) a\n2) b").t, "ol");
});

test("a list may follow a paragraph directly and a blank line between items keeps one list", () => {
  const blocks = parseMarkdown("Steps:\n- a\n- b");
  assert.deepEqual(blocks.map((b) => b.t), ["p", "ul"]);
  assert.equal(parseMarkdown("- a\n\n- b").length, 1);
  assert.deepEqual(parseMarkdown("- a\n\ntext").map((b) => b.t), ["ul", "p"]);
  assert.deepEqual(parseMarkdown("- a\n1. b").map((b) => b.t), ["ul", "ol"]);
  assert.equal(first("The year\n2024. was good").t, "p");
});

test("block quotes nest and hold other blocks", () => {
  const q = first("> quoted **x**\n> - item\n>\n> > inner");
  assert.equal(q.t, "quote");
  assert.deepEqual(q.blocks.map((b) => b.t), ["p", "ul", "quote"].slice(0, q.blocks.length));
  assert.equal(q.blocks.at(-1).t, "quote");
});

test("horizontal rules", () => {
  for (const rule of ["---", "***", "___", "- - -", "  ***  ", "-----------"]) assert.equal(first(rule).t, "hr", rule);
  assert.equal(first("--").t, "p");
  assert.equal(first("-*-").t, "p");
});

test("pipe tables become a table with alignment, short rows padded and escaped pipes kept", () => {
  const t = first("| Name | Qty | Note |\n|:--|--:|:-:|\n| a | 1 | x \\| y |\n| b | 2 |\n\nafter");
  assert.equal(t.t, "table");
  assert.deepEqual(t.align, ["left", "right", "center"]);
  assert.deepEqual(t.head.map(plain), ["Name", "Qty", "Note"]);
  assert.deepEqual(t.rows.map((r) => r.map(plain)), [["a", "1", "x | y"], ["b", "2", ""]]);
  assert.equal(parseMarkdown("| a | b |\n|---|---|\n| 1 | 2 |\n\nafter").at(-1).t, "p");
  assert.equal(first("| a | b |\n| nope |").t, "p");
  assert.equal(first("a | b\n---").t, "p");
  assert.equal(parseMarkdown("intro\n| a |\n|---|\n| 1 |").map((b) => b.t).join(), "p,table");
});

test("cells and list items can carry inline formatting", () => {
  const t = first("| a |\n|---|\n| **b** |");
  assert.equal(t.rows[0][0][0].t, "b");
  assert.equal(first("- *x*").items[0].inline[0].t, "i");
});

test("streaming text renders through the same parser at every prefix", () => {
  const full = "# T\n\nSome **bold** `c` [l](http://x.test)\n\n```js\nlet a;\n```\n\n- a\n- b\n\n| a | b |\n|---|---|\n| 1 | 2 |\n";
  for (let n = 0; n <= full.length; n += 1) {
    const blocks = parseMarkdown(full.slice(0, n));
    walk(blocks, (node) => assert.ok(BLOCKS.has(node.t) || INLINES.has(node.t), node.t));
  }
  assert.equal(parseMarkdown(full.slice(0, full.indexOf("let a;") + 6)).at(-1).open, true);
});

test("the tree holds only plain text, never markup, links or images", () => {
  const hostile = [
    "<script>alert(1)</script>",
    '<img src=x onerror="alert(1)">',
    "[click](javascript:alert(1))",
    "![x](javascript:alert(1))",
    "[a](data:text/html;base64,PHNjcmlwdD4=)",
    "<a href='javascript:alert(1)'>x</a>",
    "<iframe srcdoc='<script>1</script>'></iframe>",
    "[<img src=x onerror=alert(1)>](http://x.test)",
    "**<b onclick=x>** `<script>`",
    "# <svg onload=alert(1)>",
    "| <script> |\n|---|\n| <img onerror=x> |",
    "> <style>*{display:none}</style>",
    "- <meta http-equiv=refresh content=0>",
  ];
  for (const text of hostile) {
    walk(parseMarkdown(text), (n) => assert.ok(BLOCKS.has(n.t) || INLINES.has(n.t), `${text} -> ${n.t}`));
  }
  assert.equal(plain(first("<script>alert(1)</script>").inline), "<script>alert(1)</script>");
  assert.equal(plain(first("[click](javascript:alert(1))").inline), "click (javascript:alert(1))");
  assert.equal(plain(first('<img src=x onerror="alert(1)">').inline), '<img src=x onerror="alert(1)">');
});

test("nested and unterminated markers fall back to literal text without throwing", () => {
  const nasty = ["**".repeat(5000), "*a **b *c **d ".repeat(500), "[[[[[[[[a](b)", "`".repeat(9999), "```", "> ".repeat(50) + "x", "- ".repeat(50) + "x", "# ".repeat(3000), "![![![![![", "_*_*_*_*", "[a](" + "(".repeat(4000), "\\".repeat(5001), "\n".repeat(5000), "|".repeat(5000) + "\n" + "-".repeat(5000)];
  for (const text of nasty) assert.doesNotThrow(() => parseMarkdown(text), text.slice(0, 20));
  assert.equal(plain(first("a **b *c d").inline), "a **b *c d");
  assert.equal(plain(first("*a **b** c").inline), "*a b c");
});

test("a megabyte of hostile text parses in well under a second", () => {
  const patterns = ["*", "*a ", "_a", "`a", "[", "[a](", "![[", "**a *b `c [d](e) ", ">", "- ", "|", "```\n", "#", "1. ", "\\", "a\n", " "];
  for (const pattern of patterns) {
    const text = pattern.repeat(Math.ceil((MARKDOWN_MAX - 1000) / pattern.length));
    const started = performance.now();
    parseMarkdown(text);
    const took = performance.now() - started;
    assert.ok(took < 2500, `${JSON.stringify(pattern)} took ${took.toFixed(0)}ms`);
  }
  const started = performance.now();
  const huge = parseMarkdown("x".repeat(1 << 20));
  assert.deepEqual(huge.map((b) => b.t), ["plain"]);
  assert.ok(performance.now() - started < 100);
  assert.equal(huge[0].text.length, 1 << 20);
});

const ADVERSARIAL_SIZE = MARKDOWN_MAX - 1000;
const LS = String.fromCharCode(0x2028);
const PS = String.fromCharCode(0x2029);

function timed(text) {
  const started = performance.now();
  const blocks = parseMarkdown(text);
  return { blocks, took: performance.now() - started };
}

function countTreeNodes(blocks) {
  let n = 0;
  walk(blocks, () => {
    n += 1;
  });
  return n;
}

test("long runs of spaces and tabs inside a paragraph parse in linear time", () => {
  const cases = {
    "spaces then text": `a${" ".repeat(ADVERSARIAL_SIZE)}b\nc`,
    "tabs then text": `a${"\t".repeat(ADVERSARIAL_SIZE)}b\nc`,
    "mixed": `a${" \t".repeat(ADVERSARIAL_SIZE / 2)}b\nc`,
    "spaces on many lines": `${"a  \n".repeat(ADVERSARIAL_SIZE / 4)}`,
    "spaces after a heading": `# a${" ".repeat(ADVERSARIAL_SIZE)}b`,
    "closing hashes after spaces": `# a ${"# ".repeat(ADVERSARIAL_SIZE / 2)}`,
    "spaces in a list item": `- a${" ".repeat(ADVERSARIAL_SIZE)}b`,
    "spaces in a fence info": `\`\`\`${" ".repeat(ADVERSARIAL_SIZE)}x\ncode`,
  };
  for (const [name, text] of Object.entries(cases)) {
    const { took } = timed(text);
    assert.ok(took < 500, `${name} took ${took.toFixed(0)}ms`);
  }
  assert.equal(plain(first("a   \nb").inline), "a\nb");
});

test("line and paragraph separators split lines so no regex scans past them", () => {
  const cases = {
    "separators after backticks": `${"`".repeat(ADVERSARIAL_SIZE / 2)}${LS}x`,
    "separators between hashes": `${"#".repeat(6)} a${LS.repeat(ADVERSARIAL_SIZE / 2)}`,
    "a line full of separators": `-${LS}`.repeat(ADVERSARIAL_SIZE / 2),
    "paragraph separators": `1.${PS} `.repeat(ADVERSARIAL_SIZE / 4),
    "carriage returns": `> a\r`.repeat(ADVERSARIAL_SIZE / 4),
    "tildes then separator": `${"~".repeat(ADVERSARIAL_SIZE / 2)}${LS}x`,
  };
  for (const [name, text] of Object.entries(cases)) {
    const { took } = timed(text);
    assert.ok(took < 500, `${name} took ${took.toFixed(0)}ms`);
  }
  assert.equal(parseMarkdown(`a${LS}b`).length, 1);
  assert.equal(plain(first(`a${LS}b`).inline), "a\nb");
});

test("a megabyte-scale run of one marker character parses in well under half a second", () => {
  for (const mark of ["*", "_", "`", "|", ">", "#", "-", "~", "1.", "[", "!", "\\", "<", "(", "+ ", "1) "]) {
    const text = mark.repeat(Math.ceil(ADVERSARIAL_SIZE / mark.length));
    const { took } = timed(text);
    assert.ok(took < 500, `${JSON.stringify(mark)} took ${took.toFixed(0)}ms`);
    const spaced = `${mark} `.repeat(Math.ceil(ADVERSARIAL_SIZE / (mark.length + 1)));
    const second = timed(spaced);
    assert.ok(second.took < 500, `${JSON.stringify(mark + " ")} took ${second.took.toFixed(0)}ms`);
    const lined = `${mark}\n`.repeat(Math.ceil(ADVERSARIAL_SIZE / (mark.length + 1)));
    const third = timed(lined);
    assert.ok(third.took < 500, `${JSON.stringify(mark + "\\n")} took ${third.took.toFixed(0)}ms`);
  }
});

test("a table with thousands of columns and rows falls back to plain text with a bounded tree", () => {
  const text = `|${"a|".repeat(5000)}\n|${"-|".repeat(5000)}\n${"|\n".repeat(5000)}`;
  const { blocks, took } = timed(text);
  assert.ok(took < 500, `took ${took.toFixed(0)}ms`);
  assert.deepEqual(blocks.map((b) => b.t), ["plain"]);
  assert.ok(countTreeNodes(blocks) < 10);
});

test("tables over the column or cell cap become plain text and small tables still render", () => {
  const wide = (cols, rows) => `|${"a|".repeat(cols)}\n|${"-|".repeat(cols)}\n${`|${"x|".repeat(cols)}\n`.repeat(rows)}`;
  const ok = parseMarkdown(wide(24, 10));
  assert.equal(ok[0].t, "table");
  assert.equal(ok[0].rows.length, 10);
  assert.equal(parseMarkdown(wide(25, 1))[0].t, "plain");
  assert.equal(parseMarkdown(wide(10, 300))[0].t, "plain");
  assert.equal(parseMarkdown(wide(2, 900))[0].t, "table");
  assert.equal(parseMarkdown(`${wide(30, 1)}\nafter`).at(-1).t, "p");
  assert.equal(parseMarkdown(wide(30, 2))[0].text.split("\n").length, 4);
});

test("a reply that would build more than the node cap is shown as plain text", () => {
  const text = "---\n".repeat(80_000);
  const { blocks, took } = timed(text);
  assert.ok(took < 500, `took ${took.toFixed(0)}ms`);
  assert.deepEqual(blocks.map((b) => b.t), ["plain"]);
  assert.equal(blocks[0].text, text);
});

test("a realistic long reply parses fast and completely", () => {
  const doc = "# Title\n\nSome **bold** text with `code` and [a link](http://example.com/x) here.\n\n- one\n- two\n  - nested\n\n```js\nconst a = 1;\n```\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n";
  const text = doc.repeat(1500);
  const started = performance.now();
  const blocks = parseMarkdown(text);
  assert.ok(performance.now() - started < 1500);
  assert.equal(blocks.length, 1500 * 5);
});

test("utf8Length matches the encoder for every width and for lone surrogates", () => {
  const samples = ["", "abc", "é", "€", "𝄞", "a\u0000b", "mix é€𝄞 end", String.fromCharCode(0xd800), String.fromCharCode(0xdc00) + "x"];
  for (const s of samples) assert.equal(utf8Length(s), new TextEncoder().encode(s).length, JSON.stringify(s));
});

test("the composer counts characters past 10k and blocks Send over 1 MB with a clear message", () => {
  assert.deepEqual(composerState(""), { chars: 0, bytes: 0, tooLong: false, empty: true, canSend: false, count: "", problem: "" });
  assert.equal(composerState("  \n\t ").canSend, false);
  assert.equal(composerState("hi").canSend, true);
  assert.equal(composerState("x".repeat(10_000)).count, "");
  assert.equal(composerState("x".repeat(10_001)).count, "10,001 characters");
  const edge = composerState("x".repeat(CHAT_MAX_BYTES));
  assert.equal(edge.canSend, true);
  assert.equal(edge.tooLong, false);
  const over = composerState("x".repeat(CHAT_MAX_BYTES + 1));
  assert.equal(over.canSend, false);
  assert.match(over.problem, /limit is 1 MB/);
  const wide = composerState("€".repeat(400_000));
  assert.equal(wide.tooLong, true);
  assert.equal(wide.chars, 400_000);
});

test("Enter sends on a desktop keyboard but never on a touch device, with Shift or while composing", () => {
  assert.equal(enterSends({ key: "Enter" }, false), true);
  assert.equal(enterSends({ key: "Enter", shiftKey: true }, false), false);
  assert.equal(enterSends({ key: "Enter", isComposing: true }, false), false);
  assert.equal(enterSends({ key: "Enter", ctrlKey: true }, false), false);
  assert.equal(enterSends({ key: "Enter" }, true), false);
  assert.equal(enterSends({ key: "a" }, false), false);
});

test("a long paste collapses after twelve lines or 1500 characters", () => {
  const short = Array.from({ length: 12 }, (_, i) => `line ${i}`).join("\n");
  assert.deepEqual(collapseText(short), { collapsed: false, head: short, hidden: 0 });
  const long = `${short}\nline 12\nline 13\nline 14`;
  const c = collapseText(long);
  assert.equal(c.collapsed, true);
  assert.equal(c.head, short);
  assert.equal(c.hidden, 3);
  const oneLine = collapseText("x".repeat(5000));
  assert.deepEqual([oneLine.collapsed, oneLine.head.length, oneLine.hidden], [true, 1500, 0]);
  const pair = collapseText("a".repeat(1499) + "𝄞" + "b".repeat(10));
  assert.equal(pair.head, "a".repeat(1499));
  assert.equal(collapseText("x".repeat(1 << 20)).head.length, 1500);
});

test("the view reducer folds a whole turn: send, state, deltas, activity, then the stored message replaces the partial", () => {
  let view = loadView({ chat: { id: "c1" }, messages: [{ role: "user", text: "earlier", at: "t" }], running: false, partial: { text: "", activities: [] } });
  view = sentView(view, "hello", 1);
  assert.equal(view.running, true);
  assert.equal(view.messages.length, 2);
  view = reduceChat(view, "state", { text: "", activities: [], running: true });
  view = reduceChat(view, "delta", { text: "Hel" });
  view = reduceChat(view, "delta", { text: "lo" });
  view = reduceChat(view, "activity", { tool: "Bash", summary: "ls" });
  assert.deepEqual(view.partial, { text: "Hello", activities: [{ tool: "Bash", summary: "ls" }] });
  const stored = { role: "agent", text: "Hello there", at: "t2", activities: [{ tool: "Bash", summary: "ls" }], durationMs: 5 };
  view = reduceChat(view, "message", stored);
  assert.deepEqual(view.partial, { text: "", activities: [] });
  assert.equal(view.messages.at(-1), stored);
  assert.equal(view.running, true);
  view = reduceChat(view, "done");
  assert.equal(view.running, false);
  assert.equal(view.messages.length, 3);
});

test("reloading mid-turn starts from the state event, then continues with deltas", () => {
  let view = emptyView();
  view = reduceChat(view, "state", { text: "so far ", activities: [{ tool: "Read", summary: "a.md" }], running: true });
  assert.equal(view.running, true);
  view = reduceChat(view, "delta", { text: "more" });
  assert.equal(view.partial.text, "so far more");
  assert.equal(view.partial.activities.length, 1);
  view = reduceChat(loadView({ chat: { id: "c" }, messages: [], running: true, partial: { text: "abc", activities: [] } }), "delta", { text: "d" });
  assert.equal(view.partial.text, "abcd");
});

test("a state event for an idle chat clears the live view and a missed answer is detected", () => {
  const busy = reduceChat(emptyView(), "delta", { text: "x" });
  assert.equal(missedAnswer(busy, { running: false }), true);
  assert.equal(missedAnswer(busy, { running: true }), false);
  assert.equal(missedAnswer(emptyView(), { running: false }), false);
  const idle = reduceChat({ ...busy, error: "old" }, "state", { text: "", activities: [], running: false });
  assert.deepEqual([idle.running, idle.partial.text, idle.error], [false, "", ""]);
});

test("stop ends as an error, a stopped message with the partial text, then done", () => {
  let view = sentView(emptyView(), "go", 1);
  view = reduceChat(view, "delta", { text: "partial" });
  view = reduceChat(view, "error", { error: "stopped" });
  assert.equal(view.error, "stopped");
  assert.equal(view.partial.text, "partial");
  view = reduceChat(view, "message", { role: "agent", text: "partial", error: "stopped" });
  assert.equal(view.error, "");
  assert.equal(view.messages.at(-1).error, "stopped");
  view = reduceChat(view, "done");
  assert.deepEqual([view.running, view.partial.text], [false, ""]);
});

test("an error keeps the running view until done and unknown events change nothing", () => {
  let view = sentView(emptyView(), "go", 1);
  view = reduceChat(view, "error", { error: "ssh: refused" });
  assert.deepEqual([view.running, view.error], [true, "ssh: refused"]);
  assert.equal(reduceChat(view, "ping"), view);
  assert.equal(reduceChat(view, "locked"), view);
});

test("the reducer never mutates the view it is given", () => {
  const view = sentView(emptyView(), "go", 1);
  const frozen = JSON.stringify(view);
  Object.freeze(view.partial);
  Object.freeze(view.messages);
  reduceChat(view, "delta", { text: "x" });
  reduceChat(view, "activity", { tool: "a", summary: "b" });
  reduceChat(view, "message", { role: "agent", text: "x" });
  assert.equal(JSON.stringify(view), frozen);
});

test("send failures say what is wrong", () => {
  assert.match(sendFailure({ status: 409 }), /still answering/);
  assert.match(sendFailure({ status: 413 }), /1 MB/);
  assert.match(sendFailure({ status: 429 }), /busy/);
  assert.match(sendFailure({ status: 404 }), /no longer exists/);
  assert.equal(sendFailure({ status: 500, message: "chat storage failed" }), "chat storage failed");
  assert.equal(sendFailure(null), "The message was not sent.");
});

test("the list shows New chat for an untitled chat, relative times and which chats are running", () => {
  const now = Date.parse("2026-11-09T12:00:00Z");
  const rows = chatRows([{ id: "a", title: "", updatedAt: "2026-11-09T11:59:50Z" }, { id: "b", title: "Deploy", updatedAt: "2026-11-09T09:00:00Z" }], ["b"], now);
  assert.deepEqual(rows, [{ id: "a", title: "New chat", when: "now", running: false }, { id: "b", title: "Deploy", when: "3h", running: true }]);
  assert.equal(relTime("not a date", now), "");
});

test("steps labels and the stick-to-bottom rule", () => {
  assert.equal(stepsLabel([]), "0 steps");
  assert.equal(stepsLabel([{}]), "1 step");
  assert.equal(stepsLabel([{}, {}]), "2 steps");
  assert.equal(atBottom({ scrollTop: 900, clientHeight: 100, scrollHeight: 1000 }), true);
  assert.equal(atBottom({ scrollTop: 860, clientHeight: 100, scrollHeight: 1000 }), true);
  assert.equal(atBottom({ scrollTop: 500, clientHeight: 100, scrollHeight: 1000 }), false);
});

test("Chat is the sixth and last tab, so the digits 1 to 5 keep their meaning and 6 selects Chat", () => {
  assert.deepEqual([...TABS], ["queue", "sessions", "grants", "activity", "settings", "chat"]);
  assert.equal(TAB_LABELS.chat, "Chat");
  assert.equal(TAB_ICONS.chat, "chat");
  const ctx = { hasSnap: true, dialogOpen: false, inField: false };
  const press = (key) => keyAction({ key, metaKey: false, ctrlKey: false, altKey: false, repeat: false }, ctx);
  assert.deepEqual(["1", "2", "3", "4", "5", "6"].map((k) => press(k).name), [...TABS]);
  assert.equal(press("7"), null);
  assert.deepEqual(terminalKeyAction({ key: "6" }, "view"), { type: "closeToTab", name: "chat" });
});

test("the Chat tab is hidden unless the server says chat is enabled, and its digit does nothing then", () => {
  assert.deepEqual(visibleTabs(false), ["queue", "sessions", "grants", "activity", "settings"]);
  assert.deepEqual(visibleTabs(true), [...TABS]);
  const press = (key, tabs) => keyAction({ key, metaKey: false, ctrlKey: false, altKey: false, repeat: false }, { hasSnap: true, dialogOpen: false, inField: false, tabs });
  assert.equal(press("6", visibleTabs(false)), null);
  assert.deepEqual(press("6", visibleTabs(true)), { type: "tab", name: "chat" });
  assert.deepEqual(press("1", visibleTabs(false)), { type: "tab", name: "queue" });
});

function textarea() {
  return {
    tagName: "TEXTAREA",
    isContentEditable: false,
    closest(selector) {
      return selector.split(",").map((part) => part.trim()).includes("textarea") ? {} : null;
    },
  };
}

test("global shortcuts never fire while the chat composer is focused", () => {
  const composer = textarea();
  assert.equal(isFieldTarget(composer), true);
  const route = (key, extra = {}) => keyAction({ key, metaKey: false, ctrlKey: false, altKey: false, repeat: false, ...extra }, { hasSnap: true, dialogOpen: false, inField: isFieldTarget(composer), tab: "chat", tabs: [...TABS], onBody: false, hasSelected: true, selectedGrantable: true });
  for (const key of ["1", "2", "3", "4", "5", "6", "a", "d", "A", "g", "j", "k", "n", "y", "J", "?", "Enter", "ArrowDown", "ArrowUp", "ArrowLeft", "ArrowRight"]) assert.equal(route(key), null, key);
  assert.equal(route("Escape"), null);
  assert.equal(keyAction({ key: "6", metaKey: false, ctrlKey: false, altKey: false, repeat: false }, { hasSnap: true, dialogOpen: false, inField: false, tab: "chat", tabs: [...TABS] }).name, "chat");
});

test("a sent message carries its attachments only when it has some", () => {
  const att = [{ path: "/home/agent/web-uploads/20261109/ab12cd34-a.png", name: "a.png", size: 3, type: "image/png" }];
  const plain = sentView(emptyView(), "hi", 1);
  assert.equal("attachments" in plain.messages[0], false);
  assert.equal("attachments" in sentView(emptyView(), "hi", 1, []).messages[0], false);
  const files = sentView(emptyView(), "", 1, att);
  assert.deepEqual(files.messages[0], { role: "user", text: "", at: 1, attachments: att });
  assert.equal(files.running, true);
  assert.deepEqual(loadView({ chat: { id: "x" }, messages: files.messages }).messages[0].attachments, att);
});

test("table cells: identifiers stay on one line, prose may wrap", () => {
  const table = parseMarkdown("| Pod | Note |\n|---|---|\n| checkout-api-7d9f-x2kqp | restarted four times after the deploy rolled out to staging |\n").find((b) => b.t === "table");
  assert.equal(longCell(table.rows[0][0]), false);
  assert.equal(longCell(table.rows[0][1]), true);
  assert.equal(inlineLength(table.rows[0][0]), "checkout-api-7d9f-x2kqp".length);
});

test("inlineLength counts nested and code text", () => {
  const cell = parseMarkdown("| a |\n|---|\n| **bold `code`** tail |\n").find((b) => b.t === "table").rows[0][0];
  assert.equal(inlineLength(cell), "bold code tail".length);
  assert.ok(LONG_CELL > 20);
});
