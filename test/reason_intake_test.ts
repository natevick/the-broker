// A non-string reason is refused at intake and never written to the audit log.
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { AuditLogger } from "../src/audit.ts";
import { execIntakeError, sudoRequestError } from "../src/sudo.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

const refused = "'reason' must be a string";
for (const reason of [123, null, true, { a: 1 }, ["because"]]) {
  const err = execIntakeError({ command: "echo", reason });
  ok(`intake refuses ${JSON.stringify(reason)}`, err === refused, err ?? "no error");
}
ok("intake allows a missing reason", execIntakeError({ command: "echo" }) === null);
ok("intake allows a string reason", execIntakeError({ command: "echo", reason: "because" }) === null);
ok(
  "sudo still refuses a non-string reason",
  sudoRequestError({ sudo: true, command: "id", reason: 123 }) === refused,
);

const dir = mkdtempSync(join(tmpdir(), "reason-audit-"));
const file = join(dir, "audit.jsonl");
const audit = new AuditLogger(file);
audit.log({
  timestamp: "t",
  requestId: 1,
  action: "echo",
  reason: 123 as unknown as string,
  decision: "deny",
  decisionReason: "nope",
  mode: "normal",
});
audit.log({
  timestamp: "t2",
  requestId: 2,
  action: "echo",
  reason: "because",
  decision: "deny",
  decisionReason: "nope",
  mode: "normal",
});
const lines = readFileSync(file, "utf8").trim().split("\n").map((l) => JSON.parse(l) as { reason?: unknown; requestId?: number });
ok("a numeric reason is omitted from the audit line", lines[0]?.reason === undefined && !JSON.stringify(lines[0]).includes("reason"), JSON.stringify(lines[0]));
ok("a string reason is still written", lines[1]?.reason === "because", JSON.stringify(lines[1]));
rmSync(dir, { recursive: true, force: true });

const EXPECTED = 10;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
