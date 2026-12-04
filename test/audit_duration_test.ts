import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { AuditLogger, commandAuditResult } from "../src/audit.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

const slow = commandAuditResult(
  { exitCode: 2, stdout: "a".repeat(1200), stderr: "b".repeat(1200) },
  1_000,
  2_500,
);
ok("duration is the elapsed time", slow.durationMs === 1_500 && slow.exitCode === 2, JSON.stringify(slow));
ok(
  "stdout and stderr are capped at 1000",
  slow.stdout?.length === 1000 && slow.stderr?.length === 1000 && slow.stdout.startsWith("a") && slow.stderr.startsWith("b"),
  `${slow.stdout?.length} ${slow.stderr?.length}`,
);
ok("a clock that goes backwards records 0", commandAuditResult({ exitCode: 0, stdout: "", stderr: "" }, 5_000, 1_000).durationMs === 0);
ok("a non-finite start records 0", commandAuditResult({ exitCode: 0, stdout: "", stderr: "" }, Number.NaN, 1_000).durationMs === 0);
const empty = commandAuditResult({ exitCode: 7, stdout: "", stderr: "" }, 0, 10);
ok("an empty capture is kept and the exit code stays", empty.exitCode === 7 && empty.stdout === "" && empty.stderr === "" && empty.durationMs === 10, JSON.stringify(empty));
const bare = commandAuditResult({ exitCode: 0 }, 0, 5);
ok("omitted streams stay omitted", bare.stdout === undefined && bare.stderr === undefined && bare.durationMs === 5, JSON.stringify(bare));

const dir = mkdtempSync(join(tmpdir(), "audit-dur-"));
const file = join(dir, "audit.jsonl");
const audit = new AuditLogger(file);
let seen = "";
audit.follow((line) => { seen = line; });
audit.log({
  timestamp: "t",
  requestId: 1,
  action: "ls",
  decision: "allow",
  decisionReason: "Allowed by policy rule",
  mode: "normal",
  result: commandAuditResult({ exitCode: 0, stdout: "ok", stderr: "" }, 0, 1_200),
});
const parsed = JSON.parse(seen) as { result?: { durationMs?: number; exitCode?: number; stdout?: string } };
ok(
  "a follower receives the duration on the encoded line",
  parsed.result?.durationMs === 1_200 && parsed.result.exitCode === 0 && parsed.result.stdout === "ok",
  seen,
);
ok("the file matches the streamed line", readFileSync(file, "utf-8").trim() === seen, readFileSync(file, "utf-8"));
rmSync(dir, { recursive: true, force: true });

const EXPECTED = 8;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
