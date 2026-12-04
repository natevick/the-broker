import { spawn } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import * as net from "node:net";
import { AuditLogger } from "../src/audit.ts";
import { GrantStore } from "../src/grants.ts";
import { PaneApproval } from "../src/paneapproval.ts";
import { assignSessionAudit, readBootId, requestAudit, unverifiedSession, type SessionAudit } from "../src/session.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

const BOOT = readBootId() ?? "";
const dir = mkdtempSync(join(tmpdir(), "sess-wire-"));
const auditFile = join(dir, "audit.jsonl");
const audit = new AuditLogger(auditFile);
const base = { timestamp: "t", action: "id", decisionReason: "ok", mode: "normal" };
requestAudit.run({ status: "verified", id: "abcd1234", herdrPane: "w1:p1" }, () => {
  audit.log({ ...base, requestId: 1, decision: "allow" });
  audit.log({ ...base, requestId: 2, decision: "grant-use" });
  audit.log({ ...base, requestId: 3, decision: "mode" });
  audit.log({ ...base, requestId: 4, decision: "allow", session: { status: "unverified" } });
});
const lines = readFileSync(auditFile, "utf-8").trim().split("\n").map((line) => JSON.parse(line) as { session?: { id?: string; status?: string; herdrPane?: string; pid?: number } });
ok("an exec audit line carries the session label and not the pid", lines[0]?.session?.status === "verified" && lines[0]?.session?.id === "abcd1234" && lines[0]?.session?.herdrPane === "w1:p1" && lines[0]?.session?.pid === undefined, JSON.stringify(lines[0]));
ok("a grant line inside the same request is not tagged as that session", lines[1]?.session === undefined, JSON.stringify(lines[1]));
ok("a mode line is not tagged as that session", lines[2]?.session === undefined, JSON.stringify(lines[2]));
ok("an explicit session on the entry wins", lines[3]?.session?.status === "unverified" && lines[3]?.session?.id === undefined, JSON.stringify(lines[3]));

const holder: SessionAudit = { status: "unverified" };
requestAudit.run(holder, () => {
  audit.log({ ...base, requestId: 5, decision: "deny" });
  assignSessionAudit(holder, unverifiedSession("abcd1234-dead-beef", "w9:p9").audit);
  audit.log({ ...base, requestId: 6, decision: "deny" });
  assignSessionAudit(holder, { status: "mismatch", id: "e284de28", claims: "abcd1234" });
  audit.log({ ...base, requestId: 7, decision: "allow" });
});
const later = readFileSync(auditFile, "utf-8").trim().split("\n").map((line) => JSON.parse(line) as { requestId?: number; session?: { id?: string; status?: string; herdrPane?: string; claims?: string } });
const early = later.find((line) => line.requestId === 5);
const cheap = later.find((line) => line.requestId === 6);
const full = later.find((line) => line.requestId === 7);
ok("an early audit line stays unverified", early?.session?.status === "unverified" && early?.session?.id === undefined && early?.session?.claims === undefined, JSON.stringify(early));
ok("a cheap label does not adopt the claimed id", cheap?.session?.status === "unverified" && cheap?.session?.id === undefined && cheap?.session?.claims === undefined && cheap?.session?.herdrPane === "w9:p9", JSON.stringify(cheap));
ok("a later line sees the resolved label", full?.session?.status === "mismatch" && full?.session?.id === "e284de28" && full?.session?.claims === "abcd1234", JSON.stringify(full));

const sock = join(dir, "a.sock");
const grants = new GrantStore(join(dir, "grants.json"), {
  onEvent() {},
  awsAllowed: () => true,
  fileAction: () => "ask" as const,
  sessionAlive: () => true,
});
const pane = new PaneApproval(sock, grants);
pane.start();
for (let i = 0; i < 100 && !(exists(sock) && (statSync(sock).mode & 0o777) === 0o600); i++) await sleep(20);

function exists(path: string): boolean {
  try { statSync(path); return true; } catch { return false; }
}

const pending = pane.requestApproval({
  requestId: 7,
  action: "git status",
  argv: ["git", "status"],
  grantable: true,
  session: { status: "verified", id: "abcd1234", herdrPane: "w1:p1", pid: 8, starttime: 50, bootId: BOOT },
}, 60_000);
const unverified = pane.requestApproval({
  requestId: 9,
  action: "echo hi",
  argv: ["echo", "hi"],
  grantable: true,
  session: { status: "unverified", id: "abcd1234" },
}, 60_000);

const client = net.connect(sock);
const frames: Record<string, unknown>[] = [];
let buf = "";
client.setEncoding("utf-8");
client.on("data", (chunk: string) => {
  buf += chunk;
  for (let i = buf.indexOf("\n"); i >= 0; i = buf.indexOf("\n")) {
    frames.push(JSON.parse(buf.slice(0, i)) as Record<string, unknown>);
    buf = buf.slice(i + 1);
  }
});
await new Promise((resolve) => client.once("connect", resolve));
const waitFor = async (pred: (frame: Record<string, unknown>) => boolean) => {
  for (let t = 0; t < 1500; t += 10) {
    const hit = frames.find(pred);
    if (hit) return hit;
    await sleep(10);
  }
  return undefined;
};
let ref = 0;
const rpc = async (body: object) => {
  const r = ++ref;
  client.write(JSON.stringify({ ...body, ref: r }) + "\n");
  return waitFor((frame) => frame.type === "grant.result" && frame.ref === r);
};

const add = await waitFor((frame) => frame.type === "add" && frame.requestId === 7);
const wireSession = add?.session as { id?: string; status?: string; herdrPane?: string; pid?: number; starttime?: number; bootId?: string } | undefined;
ok(
  "the approval frame carries the label and not the pid",
  wireSession?.id === "abcd1234" && wireSession.status === "verified" && wireSession.herdrPane === "w1:p1" && wireSession.pid === undefined && wireSession.starttime === undefined && wireSession.bootId === undefined,
  JSON.stringify(add),
);
const made = await rpc({ type: "grant.create", requestId: 7 });
const madeGrant = (made?.grant ?? {}) as { session?: { pid?: number; starttime?: number; bootId?: string; label?: string } };
ok(
  "create-from-pending over the pane pins the requesting session by default",
  !!BOOT && made?.ok === true && madeGrant.session?.pid === 8 && madeGrant.session?.starttime === 50 && madeGrant.session?.bootId === BOOT && madeGrant.session?.label === "abcd1234",
  JSON.stringify(made),
);
const refused = await rpc({ type: "grant.create", requestId: 9 });
ok("an unverified pending request is not pinned by default", refused?.ok === false && refused?.error === "requesting session is unverified; choose all sessions explicitly", JSON.stringify(refused));
const all = await rpc({ type: "grant.create", requestId: 9, scope: "all" });
const allGrant = (all?.grant ?? {}) as { session?: string };
ok("the pane can still choose all sessions explicitly", all?.ok === true && allGrant.session === "*", JSON.stringify(all));
client.destroy();
pane.cancel(7, "test");
pane.cancel(9, "test");
await Promise.race([pending.catch(() => undefined), sleep(50)]);
await Promise.race([unverified.catch(() => undefined), sleep(50)]);

const script = readFileSync(new URL("../client/broker-run", import.meta.url), "utf-8");
const notifyAt = script.indexOf("http://localhost/notify");
const enrichAt = script.indexOf("CLAUDE_CODE_SESSION_ID");
const execAt = script.indexOf("http://localhost/exec");
ok("broker-run labels the exec payload and not notify", notifyAt !== -1 && enrichAt > notifyAt && execAt > enrichAt, `notify ${notifyAt} enrich ${enrichAt} exec ${execAt}`);

const PY = [
  "import json, os, sys",
  "body = json.loads(sys.stdin.read())",
  "sid = os.environ.get('SESSION_ID') or ''",
  "pane = os.environ.get('HERDR_PANE') or ''",
  "if sid:",
  "    body['session'] = sid",
  "if pane:",
  "    body['herdrPane'] = pane",
  "print(json.dumps(body))",
].join("\n");
ok("broker-run contains that enricher", script.includes(PY.replaceAll("'", '"')));

function enrich(payload: string, env: Record<string, string>): Promise<string> {
  return new Promise((resolve, reject) => {
    const child = spawn("python3", ["-c", PY], { env: { ...process.env, ...env } });
    let out = "";
    let err = "";
    child.stdout.on("data", (chunk: Buffer) => { out += chunk.toString("utf8"); });
    child.stderr.on("data", (chunk: Buffer) => { err += chunk.toString("utf8"); });
    child.on("error", reject);
    child.on("close", (code) => code === 0 ? resolve(out) : reject(new Error(err || out)));
    child.stdin.end(payload);
  });
}
const labeled = JSON.parse(await enrich('{"command":"id","args":["-u"]}', { SESSION_ID: "abcd1234-dead", HERDR_PANE: "w9:p1" })) as { command?: string; session?: string; herdrPane?: string };
ok("the enricher adds the two labels and leaves the command", labeled.command === "id" && labeled.session === "abcd1234-dead" && labeled.herdrPane === "w9:p1", JSON.stringify(labeled));
const quoted = JSON.parse(await enrich('{"command":"id"}', { SESSION_ID: 'ab"cd', HERDR_PANE: "" })) as { session?: string; herdrPane?: string };
ok("a quote in the session id stays inside JSON", quoted.session === 'ab"cd' && quoted.herdrPane === undefined, JSON.stringify(quoted));
const bare = JSON.parse(await enrich('{"command":"id"}', { SESSION_ID: "", HERDR_PANE: "" })) as { session?: string; herdrPane?: string };
ok("empty labels are left off", bare.session === undefined && bare.herdrPane === undefined, JSON.stringify(bare));

rmSync(dir, { recursive: true, force: true });
const EXPECTED = 16;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
