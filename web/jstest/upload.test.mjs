import assert from "node:assert/strict";
import test from "node:test";
import {
  ATTACH_MAX,
  GENERIC_TYPE,
  UPLOAD_MAX_BYTES,
  attachmentsFor,
  carriesFiles,
  chipCounts,
  chipFor,
  chipStatus,
  composeState,
  createQueue,
  displayName,
  formatSize,
  pasteIntent,
  precheck,
  reduceChips,
  safeUploadPath,
  sentChipLabel,
  terminalPaste,
  transferFiles,
  uploadErrorText,
  uploadQuery,
} from "../static/uploadlib.js";

const MB = 1024 * 1024;
const file = (name, size, type = "image/png") => ({ name, size, type });
const GOOD = "/home/agent/web-uploads/20261109/ab12cd34-shot.png";

test("sizes are shown the way the server writes them in the prompt", () => {
  const table = new Map([
    [0, "0 B"],
    [1, "1 B"],
    [1023, "1023 B"],
    [1024, "1.0 kB"],
    [1536, "1.5 kB"],
    [10239, "10.0 kB"],
    [10 * 1024, "10 kB"],
    [412 * 1024, "412 kB"],
    [MB - 513, "1023 kB"],
    [MB - 512, "1.0 MB"],
    [MB - 1, "1.0 MB"],
    [MB, "1.0 MB"],
    [2.5 * MB, "2.5 MB"],
    [10 * MB, "10 MB"],
    [UPLOAD_MAX_BYTES, "25 MB"],
  ]);
  for (const [n, want] of table) assert.equal(formatSize(n), want, String(n));
  assert.equal(formatSize(-1), "");
  assert.equal(formatSize(NaN), "");
  assert.equal(formatSize(undefined), "");
});

test("a long name keeps its start and its extension, a short one is untouched", () => {
  assert.equal(displayName("shot.png"), "shot.png");
  assert.equal(displayName(""), "file");
  assert.equal(displayName(undefined), "file");
  const long = displayName("a-very-long-screenshot-name-from-the-phone.png");
  assert.equal(long, "a-very-long-screenshot-….png");
  assert.ok(Array.from(long).length <= 28);
  const noExt = displayName("x".repeat(100));
  assert.equal(Array.from(noExt).length, 28);
  assert.ok(noExt.endsWith("…"));
  assert.equal(displayName("y".repeat(60) + ".verylongextension").endsWith("…"), true);
  assert.equal(displayName("line\nbreak\ttab"), "line break tab");
  assert.equal(displayName("😀".repeat(40), 10), "😀".repeat(9) + "…");
  assert.equal(displayName("n".repeat(40) + ".tar.gz", 20), "n".repeat(16) + "….gz");
});

test("the pre-checks refuse an empty file, a file over 25 MB and more than ten files, all without uploading", () => {
  let r = precheck([file("a.png", 10), file("b.png", 20)]);
  assert.deepEqual(
    r.accepted.map((f) => f.name),
    ["a.png", "b.png"],
  );
  assert.equal(r.message, "");
  r = precheck([file("huge.mov", 26 * MB, "video/quicktime"), file("ok.png", 5), file("none.txt", 0, "text/plain")]);
  assert.deepEqual(
    r.accepted.map((f) => f.name),
    ["ok.png"],
  );
  assert.deepEqual(r.rejected, [
    { name: "huge.mov", reason: "is 26 MB, over the 25 MB limit" },
    { name: "none.txt", reason: "is empty" },
  ]);
  assert.equal(r.message, "huge.mov is 26 MB, over the 25 MB limit. none.txt is empty.");
  assert.equal(precheck([file("edge.bin", UPLOAD_MAX_BYTES)]).accepted.length, 1);
  assert.equal(precheck([file("edge.bin", UPLOAD_MAX_BYTES + 1)]).accepted.length, 0);
  const twelve = Array.from({ length: 12 }, (_, i) => file(`f${i}.png`, 1));
  r = precheck(twelve);
  assert.equal(r.accepted.length, ATTACH_MAX);
  assert.equal(r.over, 2);
  assert.equal(r.message, "Only 10 files fit in one message; 2 not added.");
  r = precheck(twelve.slice(0, 3), 8);
  assert.equal(r.accepted.length, 2);
  assert.equal(r.over, 1);
  assert.equal(precheck(twelve.slice(0, 1), 10).accepted.length, 0);
  assert.equal(precheck([]).message, "");
});

test("a chip goes from uploading to ready or failed, retries from failed only, and a stale answer is ignored", () => {
  const chip = chipFor("c1", file("shot.png", 421888));
  assert.deepEqual(chip, { id: "c1", name: "shot.png", size: 421888, type: "image/png", state: "uploading", error: "", path: "" });
  let chips = reduceChips([], { type: "add", id: "c1", chip });
  assert.equal(chips.length, 1);
  assert.equal(reduceChips(chips, { type: "add", id: "c1", chip }), chips);
  chips = reduceChips(chips, { type: "done", id: "c1", file: { path: GOOD, name: "shot.png", size: 421888, type: "image/png" } });
  assert.equal(chips[0].state, "ready");
  assert.equal(chips[0].path, GOOD);
  assert.equal(reduceChips(chips, { type: "fail", id: "c1", error: "late" }), chips);
  assert.equal(reduceChips(chips, { type: "retry", id: "c1" }), chips);

  let second = reduceChips([], { type: "add", id: "c2", chip: chipFor("c2", file("a.pdf", 5, "application/pdf")) });
  second = reduceChips(second, { type: "fail", id: "c2", error: "Over the 25 MB limit." });
  assert.equal(second[0].state, "failed");
  assert.equal(second[0].error, "Over the 25 MB limit.");
  assert.equal(chipStatus(second[0]), "Over the 25 MB limit.");
  assert.equal(reduceChips(second, { type: "done", id: "c2", file: { path: GOOD } }), second);
  second = reduceChips(second, { type: "retry", id: "c2" });
  assert.deepEqual([second[0].state, second[0].error], ["uploading", ""]);
  assert.equal(chipStatus(second[0]), "uploading…");
  assert.equal(reduceChips(second, { type: "fail", id: "nope", error: "x" }), second);
  assert.deepEqual(reduceChips(second, { type: "remove", id: "c2" }), []);
  assert.equal(reduceChips(second, { type: "remove", id: "nope" }), second);
  assert.deepEqual(reduceChips(second, { type: "clear" }), []);
  assert.equal(reduceChips(second, { type: "wat", id: "c2" }), second);
  assert.equal(chipStatus(chips[0]), "412 kB");
});

test("a pasted image with no name gets a readable chip name and the server's cleaned name replaces the guess", () => {
  const chip = chipFor("c9", { name: "", size: 10, type: "" });
  assert.equal(chip.name, "pasted file");
  assert.equal(chip.type, GENERIC_TYPE);
  const done = reduceChips([chip], { type: "done", id: "c9", file: { path: GOOD, name: "paste-120000.png", size: 10, type: "image/png" } });
  assert.equal(done[0].name, "paste-120000.png");
  assert.equal(done[0].type, "image/png");
});

test("Send waits for running uploads, ignores failed chips, and accepts a message that is only files", () => {
  const up = { ...chipFor("a", file("a.png", 1)) };
  const ready = { ...chipFor("b", file("b.png", 2)), state: "ready", path: GOOD };
  const failed = { ...chipFor("c", file("c.png", 3)), state: "failed", error: "nope" };
  assert.deepEqual(chipCounts([up, ready, failed]), { uploading: 1, ready: 1, failed: 1 });

  let s = composeState("hello", [up, ready]);
  assert.equal(s.canSend, false);
  assert.equal(s.waiting, "Uploading 1 file…");
  s = composeState("hello", [{ ...up, id: "x" }, up]);
  assert.equal(s.waiting, "Uploading 2 files…");
  s = composeState("hello", [ready, failed]);
  assert.equal(s.canSend, true);
  assert.equal(s.skipped, "1 failed file is not sent.");
  assert.equal(composeState("hello", [failed, { ...failed, id: "d" }]).skipped, "2 failed files are not sent.");
  s = composeState("", [ready]);
  assert.equal(s.canSend, true);
  assert.equal(composeState("   ", [ready]).canSend, true);
  assert.equal(composeState("", []).canSend, false);
  assert.equal(composeState("", [failed]).canSend, false);
  assert.equal(composeState("", [up]).canSend, false);
  assert.equal(composeState("hello", []).canSend, true);
  assert.equal(composeState("x".repeat(1 << 20) + "y", [ready]).canSend, false);
  assert.equal(composeState("x", []).waiting, "");
});

test("only ready chips are sent, with exactly the four fields the server checks", () => {
  const ready = { ...chipFor("b", file("b.png", 2)), state: "ready", path: GOOD, error: "" };
  const failed = { ...chipFor("c", file("c.png", 3)), state: "failed" };
  const up = chipFor("a", file("a.png", 1));
  assert.deepEqual(attachmentsFor([up, ready, failed]), [{ path: GOOD, name: "b.png", size: 2, type: "image/png" }]);
  assert.deepEqual(attachmentsFor([]), []);
});

test("a sent attachment shows a short name and size, with the full name as its title", () => {
  const label = sentChipLabel({ name: "n".repeat(60) + ".png", size: 2 * MB });
  assert.equal(label.size, "2.0 MB");
  assert.equal(label.title, "n".repeat(60) + ".png");
  assert.ok(Array.from(label.name).length <= 28 && label.name.endsWith(".png"));
});

test("upload failures read as plain sentences", () => {
  assert.equal(uploadErrorText({ status: 413 }), "Over the 25 MB limit.");
  assert.match(uploadErrorText({ status: 429 }), /Two uploads are already running/);
  assert.equal(uploadErrorText({ status: 401 }), "The app is locked.");
  assert.equal(uploadErrorText({ status: 504 }), "Timed out after 2 minutes.");
  assert.equal(uploadErrorText({ status: 0, message: "cannot reach broker-web" }), "Could not reach broker-web.");
  assert.equal(uploadErrorText({ status: 502, message: "Permission denied" }), "Permission denied");
  assert.equal(uploadErrorText(null), "The upload failed.");
});

test("only the exact upload path shape is ever typed into a terminal", () => {
  assert.equal(safeUploadPath(GOOD), true);
  assert.equal(safeUploadPath("/web-uploads/20261109/00000000-a"), true);
  for (const bad of ["", null, undefined, 5, "web-uploads/20261109/ab12cd34-x", "/home/agent/web-uploads/20261109/ab12cd34-a b", "/home/agent/web-uploads/20261109/ab12cd34-x;id", "/home/agent/web-uploads/20261109/ab12cd34-$(id)", "/home/agent/web-uploads/20261109/ab12cd34-x\n", "/home/agent/../web-uploads/20261109/ab12cd34-x", "/home/agent/./web-uploads/20261109/ab12cd34-x", "/home/agent/web-uploads/20261109/ab12cd34-x/..", "/home/agent/web-uploads/2026/ab12cd34-x", "/etc/passwd", "/home/agent/web-uploads/20261109/AB12CD34-x", "/" + "a/".repeat(300) + "web-uploads/20261109/ab12cd34-x"]) {
    assert.equal(safeUploadPath(bad), false, String(bad));
  }
  assert.equal(terminalPaste([GOOD]), `${GOOD} `);
  assert.equal(terminalPaste([GOOD, "/home/agent/web-uploads/20261109/0badf00d-n.pdf"]), `${GOOD} /home/agent/web-uploads/20261109/0badf00d-n.pdf `);
  assert.equal(terminalPaste([GOOD, "rm -rf ~; "]), `${GOOD} `);
  assert.equal(terminalPaste(["evil"]), "");
  assert.equal(terminalPaste([]), "");
});

test("the upload name travels as a query value that cannot break the URL", () => {
  assert.equal(uploadQuery("shot.png"), "?name=shot.png");
  assert.equal(uploadQuery("a b&c=d#e.png"), "?name=a%20b%26c%3Dd%23e.png");
  assert.equal(uploadQuery(""), "?name=");
  assert.equal(uploadQuery(undefined), "?name=");
  assert.equal(uploadQuery("\ud800.png"), "");
  assert.equal(uploadQuery("x".repeat(500)).length, "?name=".length + 200);
  assert.ok(uploadQuery("a".repeat(300) + ".png").endsWith(".png"));
});

test("files come from a drop or a paste, files win over text, and plain text stays a text paste", () => {
  const a = file("a.png", 1);
  assert.deepEqual(transferFiles({ files: [a] }), [a]);
  assert.deepEqual(transferFiles({ files: [] }), []);
  assert.deepEqual(transferFiles(null), []);
  assert.deepEqual(transferFiles({}), []);
  assert.deepEqual(transferFiles({ files: [null, a, {}] }), [a]);
  assert.equal(carriesFiles({ types: ["text/plain", "Files"] }), true);
  assert.equal(carriesFiles({ types: ["text/plain"] }), false);
  assert.equal(carriesFiles(null), false);
  assert.deepEqual(pasteIntent({ files: [a], types: ["Files", "text/plain"] }), { kind: "files", files: [a] });
  assert.deepEqual(pasteIntent({ files: [], types: ["text/plain"] }), { kind: "text", files: [] });
  const rich = (plain) => ({ files: [a], types: ["Files", "text/html", "text/plain"], getData: (t) => (t === "text/plain" ? plain : "<table></table>") });
  assert.deepEqual(pasteIntent(rich("A1\tB1")), { kind: "text", files: [] });
  assert.deepEqual(pasteIntent(rich("  ")), { kind: "files", files: [a] });
  assert.deepEqual(pasteIntent({ files: [a], types: ["Files", "text/html"], getData: () => "" }), { kind: "files", files: [a] });
  assert.deepEqual(pasteIntent(null), { kind: "text", files: [] });
});

test("the queue runs two uploads at once, starts the rest in order, and survives a failure", async () => {
  const q = createQueue(2);
  const log = [];
  const gates = [];
  const task = (name, fail = false) => () =>
    new Promise((resolve, reject) => {
      log.push(`start ${name}`);
      gates.push(() => (fail ? reject(new Error(name)) : resolve(name)));
    });
  const results = [q.add(task("a")), q.add(task("b", true)), q.add(task("c")), q.add(task("d"))];
  assert.deepEqual(log, ["start a", "start b"]);
  assert.equal(q.size(), 4);
  gates[1]();
  await assert.rejects(results[1], { message: "b" });
  await Promise.resolve();
  assert.deepEqual(log, ["start a", "start b", "start c"]);
  gates[0]();
  assert.equal(await results[0], "a");
  await Promise.resolve();
  assert.deepEqual(log, ["start a", "start b", "start c", "start d"]);
  gates[2]();
  gates[3]();
  assert.deepEqual(await Promise.all([results[2], results[3]]), ["c", "d"]);
  assert.equal(q.size(), 0);
});
