import * as net from "node:net";
import { chmodSync, mkdtempSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { PaneApproval } from "../src/paneapproval.ts";
import { ensureEmptyCwd, verifyPinnedCwd } from "../src/hostexec.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

function currentUmask(): number {
  const prev = process.umask(0o022);
  process.umask(prev);
  return prev;
}

async function until(pred: () => boolean, ms = 1000): Promise<boolean> {
  const start = Date.now();
  while (Date.now() - start < ms) {
    if (pred()) return true;
    await sleep(10);
  }
  return pred();
}

function patchListen(path: string, onListening: (server: net.Server) => void): () => void {
  const orig = net.Server.prototype.listen;
  net.Server.prototype.listen = function (this: net.Server, ...args: unknown[]) {
    if (args[0] === path) this.prependListener("listening", () => onListening(this));
    return orig.apply(this, args as never);
  } as typeof net.Server.prototype.listen;
  return () => { net.Server.prototype.listen = orig; };
}

const savedUmask = currentUmask();

{
  const dir = mkdtempSync(join(tmpdir(), "pane-umask-"));
  const sock = join(dir, "a.sock");
  let modeAtListen = -1;
  let server: net.Server | undefined;
  const unpatch = patchListen(sock, (s) => {
    server = s;
    modeAtListen = statSync(sock).mode & 0o777;
  });
  const before = currentUmask();
  try {
    new PaneApproval(sock).start();
    const saw = await until(() => modeAtListen !== -1);
    const restored = await until(() => currentUmask() === before);
    const finalMode = (statSync(sock).mode & 0o777);
    ok("U4: the socket is 0600 at listen, before chmod", saw && modeAtListen === 0o600, modeAtListen.toString(8));
    ok("U4: chmod leaves 0600 and the process umask is restored", restored && finalMode === 0o600, `mode=${finalMode.toString(8)} umask=${currentUmask().toString(8)}`);
  } finally {
    unpatch();
    await new Promise((resolve) => {
      if (!server) return resolve(undefined);
      server.close(() => resolve(undefined));
    });
    rmSync(dir, { recursive: true, force: true });
    process.umask(before);
  }
}

{
  const dir = mkdtempSync(join(tmpdir(), "pane-chmod-"));
  const sock = join(dir, "a.sock");
  const client = new net.Socket();
  let server: net.Server | undefined;
  let closed = false;
  const origClose = net.Server.prototype.close;
  net.Server.prototype.close = function (this: net.Server, ...args: unknown[]) {
    if (this === server) closed = true;
    return origClose.apply(this, args as never);
  } as typeof net.Server.prototype.close;
  const unpatch = patchListen(sock, (s) => {
    server = s;
    // Accepted before chmod. close() alone would leave this socket up.
    s.emit("connection", client);
    chmodSync(dir, 0o000);
  });
  const before = currentUmask();
  try {
    new PaneApproval(sock).start();
    const destroyed = await until(() => client.destroyed);
    const restored = await until(() => currentUmask() === before);
    ok("U4: a failed chmod destroys sockets already accepted", destroyed && closed, `destroyed=${client.destroyed} closed=${closed}`);
    ok("U4: umask is restored when chmod fails", restored, currentUmask().toString(8));
  } finally {
    unpatch();
    net.Server.prototype.close = origClose;
    try { chmodSync(dir, 0o700); } catch { /* already restored */ }
    client.destroy();
    if (server?.listening) await new Promise((resolve) => server!.close(() => resolve(undefined)));
    rmSync(dir, { recursive: true, force: true });
    process.umask(before);
  }
}

{
  const dir = mkdtempSync(join(tmpdir(), "pane-listen-"));
  const sock = join(dir, "missing", "a.sock");
  const before = currentUmask();
  try {
    new PaneApproval(sock).start();
    const restored = await until(() => currentUmask() === before);
    ok("U4: umask is restored when listen fails", restored, currentUmask().toString(8));
  } finally {
    rmSync(dir, { recursive: true, force: true });
    process.umask(before);
  }
}

if (currentUmask() !== savedUmask) process.umask(savedUmask);

// Regression: startup creates the pinned cwd right after pane.start(). The
// umask must already be restored by then, or the cwd comes out 0600 and every
// spawn (op, the runner) fails with EACCES.
{
  const dir = mkdtempSync(join(tmpdir(), "pane-sync-"));
  const sock = join(dir, "a.sock");
  process.umask(0o022);
  const pane = new PaneApproval(sock);
  try {
    pane.start();
    ok("the umask is restored as soon as start() returns", currentUmask() === 0o022, currentUmask().toString(8));
    const cwd = join(dir, "empty-cwd");
    ensureEmptyCwd(cwd);
    ok("a pinned cwd created right after start() is 0755", (statSync(cwd).mode & 0o777) === 0o755, (statSync(cwd).mode & 0o777).toString(8));
  } finally {
    await sleep(50);
    rmSync(dir, { recursive: true, force: true });
    process.umask(savedUmask);
  }
}
{
  const dir = mkdtempSync(join(tmpdir(), "cwd-mask-"));
  const cwd = join(dir, "empty-cwd");
  const prev = process.umask(0o177);
  try {
    ensureEmptyCwd(cwd);
  } finally {
    process.umask(prev);
  }
  ok("ensureEmptyCwd gives 0755 even under umask 0177", (statSync(cwd).mode & 0o777) === 0o755, (statSync(cwd).mode & 0o777).toString(8));
  chmodSync(cwd, 0o700);
  const bad = verifyPinnedCwd(cwd);
  ok("verifyPinnedCwd names an unsearchable pinned cwd", "error" in bad && bad.error.includes("not searchable"), JSON.stringify(bad));
  rmSync(dir, { recursive: true, force: true });
}

const EXPECTED = 9;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
