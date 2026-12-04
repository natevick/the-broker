import { existsSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { sudoGate, sudoRequestError, parseResolvedArgv, resolvedPolicyForms } from "../src/sudo.ts";
import { PolicyEngine } from "../src/policy.ts";
import { decisionFor, offersAllowAlways } from "../src/approval.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

const live = { autonomous: false, hasChannel: true };
for (const mode of ["normal", "bypass"]) {
  for (const policyAction of ["allow", "ask"] as const) {
    const g = sudoGate({ ...live, mode, policyAction });
    ok(`G1: ${mode} + policy ${policyAction} still asks a human`, g.next === "ask", JSON.stringify(g));
  }
}
const refused = (g: ReturnType<typeof sudoGate>) => g.next === "refuse" && g.status === 403;
ok("G2: lockdown refuses even a policy-allowed command", refused(sudoGate({ ...live, mode: "lockdown", policyAction: "allow" })));
ok("G3: autonomous sessions are refused, never queued", refused(sudoGate({ ...live, autonomous: true, mode: "normal", policyAction: "allow" })));
ok("G4: the policy deny tier still wins", refused(sudoGate({ ...live, mode: "bypass", policyAction: "deny" })));
ok("G5: no approval channel refuses", refused(sudoGate({ autonomous: false, hasChannel: false, mode: "normal", policyAction: "allow" })));

ok("R1: well-formed request passes", sudoRequestError({ sudo: true, command: "apt-get", args: ["install", "-y", "weston"] }) === null);
ok("R2: a newline in an arg is refused", sudoRequestError({ sudo: true, command: "id", args: ["x\nReason: routine"] }) !== null);
ok("R3: sudo combined with credentials is refused", sudoRequestError({ sudo: true, command: "id", credentials: ["K"] }) !== null);
ok("R4: sudo must be literally true", sudoRequestError({ sudo: "true", command: "id" }) !== null);
ok("R5: non-string args are refused", sudoRequestError({ sudo: true, command: "id", args: [1] }) !== null);
ok("R6: a newline in the reason is refused", sudoRequestError({ sudo: true, command: "id", reason: "ok\nAction: ROOT [\"/usr/bin/true\"]" }) !== null);
ok("R7: any cwd is refused, root always runs in /", sudoRequestError({ sudo: true, command: "id", cwd: "/" }) !== null);
ok("R8: a plain reason passes, em dash included", sudoRequestError({ sudo: true, command: "id", reason: "install weston for Bramley — GPU UI" }) === null);
ok("R9: a right-to-left override in an arg is refused", sudoRequestError({ sudo: true, command: "cp", args: ["/srv/agent/x", "/usr/local/bin/x‮"] }) !== null);
ok("R10: a homoglyph in the command is refused", sudoRequestError({ sudo: true, command: "аpt-get" }) !== null);
ok("R11: a zero-width space in the reason is refused", sudoRequestError({ sudo: true, command: "id", reason: "routine​" }) !== null);
ok("R12: an oversized root command is refused", sudoRequestError({ sudo: true, command: "echo", args: ["x".repeat(2001)] }) !== null);
const bare = resolvedPolicyForms(["/usr/bin/rm", "-rf", "/tmp/x"]);
ok("P3: the deny re-check also sees the bare program name", bare.some((form) => form[0] === "rm" && form[1] === "-rf" && form[2] === "/tmp/x"));
const spaced = resolvedPolicyForms(["/usr/bin/rm", "-rf", "/tmp/my file"]);
ok(
  "P4: an argument with a space stays one slot",
  spaced.length === 2 && spaced[0]!.length === 3 && spaced[0]![2] === "/tmp/my file" && spaced[1]![0] === "rm" && spaced[1]![2] === "/tmp/my file",
);
const livePolicy = join(dirname(fileURLToPath(import.meta.url)), "..", "policy.yaml");
const policy = new PolicyEngine(existsSync(livePolicy) ? livePolicy : join(dirname(livePolicy), "policy.example.yaml"));
ok(
  "P5: the bare form of a spaced path is still deny",
  policy.evaluate(spaced[1]!) === "deny" && resolvedPolicyForms(["/usr/bin/rm", "-rf", "/tmp/my file"]).some((form) => policy.evaluate(form) === "deny"),
);

ok("P1: wrapper output parses to argv", JSON.stringify(parseResolvedArgv('["/usr/bin/id","-u"]\n')) === '["/usr/bin/id","-u"]');
ok("P2: malformed wrapper output is rejected", parseResolvedArgv("[]") === null && parseResolvedArgv("nope") === null && parseResolvedArgv("[1]") === null);

ok("T1: root approvals offer no Allow Always", !offersAllowAlways({ root: true }));
ok("T2: ordinary approvals still offer Allow Always", offersAllowAlways({ root: false }));
ok("T3: Allow Always on a root request is a denial", decisionFor("always", true) === "denied");
ok("T4: Allow Always on an ordinary request is unchanged", decisionFor("always", false) === "allow_always");
ok("T5: approve and deny map the same for root", decisionFor("approve", true) === "approved" && decisionFor("deny", true) === "denied");
ok("T6: unknown decisions are ignored", decisionFor("maybe", true) === null);

const EXPECTED = 31;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
