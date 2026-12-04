import { mkdtempSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import * as net from "node:net";
import { PaneApproval } from "../src/paneapproval.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

function exists(path: string): boolean {
  try { statSync(path); return true; } catch { return false; }
}

function readFrames(sock: net.Socket): { frames: Record<string, unknown>[] } {
  const frames: Record<string, unknown>[] = [];
  let buf = "";
  sock.setEncoding("utf-8");
  sock.on("data", (chunk: string) => {
    buf += chunk;
    for (let i = buf.indexOf("\n"); i >= 0; i = buf.indexOf("\n")) {
      frames.push(JSON.parse(buf.slice(0, i)) as Record<string, unknown>);
      buf = buf.slice(i + 1);
    }
  });
  return { frames };
}

async function waitFor(frames: Record<string, unknown>[], pred: (frame: Record<string, unknown>) => boolean): Promise<Record<string, unknown> | undefined> {
  for (let t = 0; t < 1500; t += 10) {
    const hit = frames.find(pred);
    if (hit) return hit;
    await sleep(10);
  }
  return frames.find(pred);
}

const dir = mkdtempSync(join(tmpdir(), "approval-frame-"));
const sockPath = join(dir, "a.sock");
const pane = new PaneApproval(sockPath);
pane.start();
for (let i = 0; i < 100 && !(exists(sockPath) && (statSync(sockPath).mode & 0o777) === 0o600); i++) await sleep(20);

const before = Date.now();
const withAws = pane.requestApproval({
  requestId: 41,
  action: "git push",
  argv: ["git", "push"],
  grantable: true,
  aws: { profile: "ops", accountId: "123", roleName: "ro" },
  session: { status: "verified", id: "abcd1234", herdrPane: "w1:p1", pid: 8, starttime: 50, bootId: "boot" },
}, 180_000);
const noAws = pane.requestApproval({
  requestId: 42,
  action: "ls",
  argv: ["ls"],
  grantable: true,
}, 60_000);
const noTimeout = pane.requestApproval({
  requestId: 43,
  action: "pwd",
  argv: ["pwd"],
});

const client = net.connect(sockPath);
const first = readFrames(client);
await new Promise((resolve) => client.once("connect", resolve));

const add = await waitFor(first.frames, (frame) => frame.type === "add" && frame.requestId === 41);
const aws = add?.aws as { profile?: string; accountId?: string; roleName?: string; stsMinted?: boolean } | undefined;
const session = add?.session as { id?: string; pid?: number; starttime?: number; bootId?: string } | undefined;
const expiresAt = add?.expiresAt;
const after = Date.now();
ok(
  "a pending add carries the countdown window",
  add?.timeoutMs === 180_000 && typeof expiresAt === "number" && expiresAt >= before + 180_000 && expiresAt <= after + 180_000,
  JSON.stringify(add),
);
ok(
  "aws identity is copied and STS is not minted yet",
  aws?.profile === "ops" && aws.accountId === "123" && aws.roleName === "ro" && aws.stsMinted === false,
  JSON.stringify(aws),
);
ok(
  "the frame keeps the session label and drops the pid",
  session?.id === "abcd1234" && session.pid === undefined && session.starttime === undefined && session.bootId === undefined && !JSON.stringify(add).includes("boot"),
  JSON.stringify(add),
);

const bare = await waitFor(first.frames, (frame) => frame.type === "add" && frame.requestId === 42);
ok(
  "a request with no aws omits the identity and still carries the window",
  bare?.timeoutMs === 60_000 && bare.aws === undefined && !("aws" in (bare ?? {})),
  JSON.stringify(bare),
);

const open = await waitFor(first.frames, (frame) => frame.type === "add" && frame.requestId === 43);
ok(
  "a request with no timeout omits timeoutMs",
  open?.type === "add" && !("timeoutMs" in (open ?? {})) && open?.expiresAt === undefined,
  JSON.stringify(open),
);

const second = net.connect(sockPath);
const replayed = readFrames(second);
await new Promise((resolve) => second.once("connect", resolve));
const again = await waitFor(replayed.frames, (frame) => frame.type === "add" && frame.requestId === 41);
const againAws = again?.aws as { stsMinted?: boolean } | undefined;
ok(
  "a pane that connects later sees the same window and an unminted STS",
  again?.timeoutMs === 180_000 && againAws?.stsMinted === false,
  JSON.stringify(again),
);
const againBare = await waitFor(replayed.frames, (frame) => frame.type === "add" && frame.requestId === 42);
ok(
  "replay of a request with no aws still has no identity",
  againBare?.timeoutMs === 60_000 && againBare.aws === undefined,
  JSON.stringify(againBare),
);
const againOpen = await waitFor(replayed.frames, (frame) => frame.type === "add" && frame.requestId === 43);
ok(
  "replay of an open-ended request still omits timeoutMs",
  againOpen !== undefined && !("timeoutMs" in againOpen),
  JSON.stringify(againOpen),
);

client.destroy();
second.destroy();
pane.cancel(41, "test");
pane.cancel(42, "test");
pane.cancel(43, "test");
await Promise.race([withAws.catch(() => undefined), sleep(50)]);
await Promise.race([noAws.catch(() => undefined), sleep(50)]);
await Promise.race([noTimeout.catch(() => undefined), sleep(50)]);
rmSync(dir, { recursive: true, force: true });

const EXPECTED = 8;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
