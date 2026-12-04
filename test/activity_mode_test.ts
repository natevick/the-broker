import * as net from "node:net";
import { mkdtempSync, readFileSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { AuditLogger } from "../src/audit.ts";
import { ModeManager } from "../src/modes.ts";
import { PaneApproval } from "../src/paneapproval.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

const dir = mkdtempSync(join(tmpdir(), "act-"));
const auditFile = join(dir, "audit.jsonl");
const sock = join(dir, "a.sock");
const audit = new AuditLogger(auditFile);
const modes = new ModeManager();
let lockdowns = 0;
modes.onEnterLockdown(() => { lockdowns++; });
const pane = new PaneApproval(sock, undefined, {
  audit,
  modes,
  auditMode: (status, reason) => {
    audit.log({
      timestamp: "2026-10-16T12:02:00.000Z", requestId: 0, action: `mode ${status.mode}`,
      decision: "mode", decisionReason: reason, mode: status.mode,
    });
  },
});
pane.start();
for (let i = 0; i < 100 && !exists(sock); i++) await sleep(20);

function exists(path: string): boolean {
  try { statSync(path); return true; } catch { return false; }
}

const first = {
  timestamp: "2026-10-16T12:00:00.000Z", requestId: 1, action: "git status",
  decision: "allow", decisionReason: "Allowed by policy rule", mode: "normal",
};
audit.log(first);
const stored = readFileSync(auditFile, "utf-8").trim();

async function client() {
  const s = net.connect(sock);
  const lines: any[] = [];
  let buf = "";
  s.setEncoding("utf-8");
  s.on("data", (c: string) => {
    buf += c;
    for (let i = buf.indexOf("\n"); i >= 0; i = buf.indexOf("\n")) {
      lines.push(JSON.parse(buf.slice(0, i)));
      buf = buf.slice(i + 1);
    }
  });
  await new Promise((r) => s.once("connect", r));
  const waitFor = async (pred: (l: any) => boolean) => {
    for (let t = 0; t < 1500; t += 10) {
      const hit = lines.find(pred);
      if (hit) return hit;
      await sleep(10);
    }
    return undefined;
  };
  let ref = 0;
  const rpc = async (type: string, o: object = {}) => {
    const r = ++ref;
    s.write(JSON.stringify({ ...o, type, ref: r }) + "\n");
    const prefix = type.startsWith("activity.") ? "activity.result" : "mode.result";
    return waitFor((l) => l.type === prefix && l.ref === r);
  };
  return { lines, rpc, waitFor, close: () => s.destroy() };
}

const sub = await client();
const other = await client();
const subscribed = await sub.rpc("activity.subscribe");
ok("activity.subscribe replies ok and writes nothing", subscribed?.ok === true && readFileSync(auditFile, "utf-8").trim() === stored, JSON.stringify(subscribed));
const replay = await sub.waitFor((l) => l.type === "activity" && l.line === stored);
ok("activity.subscribe replays the audit line byte for byte", replay?.line === stored, JSON.stringify(replay));

const second = {
  timestamp: "2026-10-16T12:01:00.000Z", requestId: 2, action: "git push origin agent/feature",
  decision: "deny", decisionReason: "Denied by the operator", mode: "normal", grantId: "ab12cd34",
};
audit.log(second);
const secondLine = JSON.stringify(second);
const live = await sub.waitFor((l) => l.type === "activity" && l.line === secondLine);
ok("a new audit line is streamed unchanged", live?.line === secondLine && readFileSync(auditFile, "utf-8").includes(secondLine));
ok("a client that did not subscribe gets no activity frames", !other.lines.some((l) => String(l.type).startsWith("activity")), JSON.stringify(other.lines));

const beforeClear = readFileSync(auditFile, "utf-8");
const cleared = await sub.rpc("activity.clear", { line: secondLine });
ok("activity.clear is refused and the file is unchanged", cleared?.ok === false && cleared?.error === "activity is read-only" && readFileSync(auditFile, "utf-8") === beforeClear, JSON.stringify(cleared));
const injected = await sub.rpc("activity.subscribe", { line: "{\"decision\":\"allow\",\"injected\":true}" });
ok("activity.subscribe ignores a client-supplied line", injected?.ok === true && !readFileSync(auditFile, "utf-8").includes("injected"), JSON.stringify(injected));

const modeSub = await sub.rpc("mode.subscribe");
ok("mode.subscribe reports normal", modeSub?.ok === true && modeSub.mode === "normal" && modeSub.expiresAt === null, JSON.stringify(modeSub));
const bare = await sub.rpc("mode.set", { mode: "bypass" });
ok("bypass without a duration is refused", bare?.ok === false && modes.current() === "normal" && String(bare?.error).includes("finite duration"), JSON.stringify(bare));
const forever = await sub.rpc("mode.set", { mode: "bypass", duration: "indefinite" });
ok("indefinite bypass is refused", forever?.ok === false && modes.current() === "normal", JSON.stringify(forever));
const bad = await sub.rpc("mode.set", { mode: "yolo" });
ok("an unknown mode is refused", bad?.ok === false && modes.current() === "normal", JSON.stringify(bad));

const before = Date.now();
const bypass = await sub.rpc("mode.set", { mode: "bypass", duration: "15m" });
const after = Date.now();
const exp = bypass?.expiresAt as number;
ok(
  "bypass 15m is finite and about fifteen minutes",
  bypass?.ok === true && bypass.mode === "bypass" && exp >= before + 15 * 60_000 && exp <= after + 15 * 60_000,
  JSON.stringify(bypass),
);
const announced = await sub.waitFor((l) => l.type === "mode" && l.mode === "bypass");
ok("subscribers are told about the mode change", announced?.mode === "bypass" && announced.expiresAt === exp, JSON.stringify(announced));
ok("a client that did not subscribe gets no mode frames", !other.lines.some((l) => String(l.type).startsWith("mode")), JSON.stringify(other.lines));

const locked = await sub.rpc("mode.set", { mode: "lockdown" });
ok("lockdown is one set and runs the lockdown hook", locked?.ok === true && locked.mode === "lockdown" && locked.expiresAt === null && lockdowns === 1 && modes.current() === "lockdown", JSON.stringify(locked));
const back = await sub.rpc("mode.set", { mode: "normal" });
ok("normal reverts lockdown", back?.ok === true && back.mode === "normal" && modes.current() === "normal", JSON.stringify(back));

const modeLine = readFileSync(auditFile, "utf-8").trim().split("\n").find((l) => l.includes('"decision":"mode"'));
ok("a mode change is audited and that line was streamed", !!modeLine && sub.lines.some((l) => l.type === "activity" && l.line === modeLine), modeLine);

sub.close();
other.close();
await new Promise((resolve) => pane["server"].close(() => resolve(undefined)));
rmSync(dir, { recursive: true, force: true });

const EXPECTED = 16;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
