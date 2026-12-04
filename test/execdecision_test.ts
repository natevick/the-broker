// Order of an exec decision. The inputs are what handleExec already computed;
// decideExec is the order itself, so an ask-tier AWS profile cannot be dropped
// after the grant step.
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { decideExec, execConsultsGrant, type ExecDecision, type ExecDecisionInput } from "../src/execdecision.ts";
import { PolicyEngine } from "../src/policy.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

function shown(d: ExecDecision): string {
  if (d.outcome === "deny") return `deny:${d.via}`;
  if (d.outcome === "run") return `run:${d.via}`;
  return d.outcome;
}

const open: ExecDecisionInput = {
  fileAction: "ask",
  awsAction: "allow",
  gate: "open",
  grantMatch: false,
  runtimeAction: "ask",
  autonomous: false,
  bypass: false,
  credentialsNeedApproval: false,
  hasApprovalChannel: true,
  autoRead: false,
};

const decide = (over: Partial<ExecDecisionInput>) => shown(decideExec({ ...open, ...over }));

ok("file deny beats lockdown, a grant, and Allow Always", decide({ fileAction: "deny", gate: "lockdown", grantMatch: true, runtimeAction: "allow" }) === "deny:file");
ok("an AWS profile deny beats an allow rule and a grant", decide({ fileAction: "allow", awsAction: "deny", grantMatch: true, runtimeAction: "allow" }) === "deny:aws");
ok("AWS deny wins the message when the command is also denied", decide({ fileAction: "deny", awsAction: "deny" }) === "deny:aws");
ok("lockdown beats a matching grant", decide({ gate: "lockdown", grantMatch: true, runtimeAction: "allow" }) === "lockdown");
ok("a boundary path beats a matching grant", decide({ gate: "boundary", grantMatch: true }) === "deny:boundary");
ok("a grant runs only when the tier is ask", decide({ grantMatch: true }) === "grant");
ok("a grant does not fire when the command and the profile are both allow", decide({ fileAction: "allow", runtimeAction: "allow", grantMatch: true }) === "run:allow");
ok("a grant fires when an allow command is paired with an ask-tier profile", decide({ fileAction: "allow", awsAction: "ask", runtimeAction: "allow", grantMatch: true }) === "grant");
ok("Allow Always upgrades ask when nothing else is stricter", decide({ runtimeAction: "allow" }) === "run:allow");
ok("Allow Always does not outrank an ask-tier profile", decide({ fileAction: "allow", awsAction: "ask", runtimeAction: "allow" }) === "ask");
ok("that same profile queues for an autonomous run", decide({ fileAction: "allow", awsAction: "ask", runtimeAction: "allow", autonomous: true }) === "queued");
ok("an ask with no approval channel is denied", decide({ hasApprovalChannel: false }) === "no-channel");
ok("an ask-tier command queues when the run is autonomous", decide({ autonomous: true }) === "queued");
ok("bypass runs an ask that does not need a credential approval", decide({ bypass: true }) === "run:bypass");
ok("bypass still asks when the credentials are what made it ask", decide({ bypass: true, credentialsNeedApproval: true }) === "ask");
ok("bypass queues that credential ask when the run is autonomous", decide({ bypass: true, credentialsNeedApproval: true, autonomous: true }) === "queued");
ok("a grant still covers a credential ask in bypass", decide({ bypass: true, credentialsNeedApproval: true, grantMatch: true }) === "grant");
ok("a runtime deny is deny", decide({ runtimeAction: "deny" }) === "deny:policy");

ok("an auto-read runs where the answer would be ask", decide({ autoRead: true }) === "run:auto-read");
ok("without an auto-read the same request asks", decide({ autoRead: false }) === "ask");
ok("an auto-read does not lift a file deny", decide({ fileAction: "deny", autoRead: true }) === "deny:file");
ok("an auto-read does not lift an AWS profile deny", decide({ awsAction: "deny", autoRead: true }) === "deny:aws");
ok("an auto-read does not lift a runtime deny", decide({ runtimeAction: "deny", autoRead: true }) === "deny:policy");
ok("an auto-read does not lift lockdown", decide({ gate: "lockdown", autoRead: true }) === "lockdown");
ok("an auto-read does not lift a boundary path", decide({ gate: "boundary", autoRead: true }) === "deny:boundary");
ok("a grant beats an auto-read", decide({ grantMatch: true, autoRead: true }) === "grant");
ok("a policy allow is reported as allow, not auto-read", decide({ fileAction: "allow", runtimeAction: "allow", autoRead: true }) === "run:allow");
ok("Allow Always is reported as allow, not auto-read", decide({ runtimeAction: "allow", autoRead: true }) === "run:allow");
ok("an auto-read does not lift an ask-tier AWS profile", decide({ fileAction: "allow", awsAction: "ask", runtimeAction: "allow", autoRead: true }) === "ask");
ok("an autonomous run still queues, auto-read or not", decide({ autonomous: true, autoRead: true }) === "queued");
ok("no approval channel still refuses, auto-read or not", decide({ hasApprovalChannel: false, autoRead: true }) === "no-channel");
ok("bypass stays bypass", decide({ bypass: true, autoRead: true }) === "run:bypass");
ok("a credential ask the policy raised on an allowed command stays an ask", decide({ bypass: true, credentialsNeedApproval: true, autoRead: true }) === "ask");

ok("a grant is not consulted on file deny", execConsultsGrant({ fileAction: "deny", awsAction: "allow", gate: "open", bypass: false, credentialsNeedApproval: false }) === false);
ok("a grant is consulted for an allow command on an ask-tier profile", execConsultsGrant({ fileAction: "allow", awsAction: "ask", gate: "open", bypass: false, credentialsNeedApproval: false }) === true);
ok("a grant is not consulted in lockdown or when both tiers are allow", execConsultsGrant({ fileAction: "ask", awsAction: "allow", gate: "lockdown", bypass: false, credentialsNeedApproval: false }) === false && execConsultsGrant({ fileAction: "allow", awsAction: "allow", gate: "open", bypass: false, credentialsNeedApproval: false }) === false);
ok("bypass skips the grant unless the credentials need approval", execConsultsGrant({ fileAction: "ask", awsAction: "allow", gate: "open", bypass: true, credentialsNeedApproval: false }) === false && execConsultsGrant({ fileAction: "ask", awsAction: "allow", gate: "open", bypass: true, credentialsNeedApproval: true }) === true);

const dir = mkdtempSync(join(tmpdir(), "exec-dec-"));
const policyPath = join(dir, "policy.yaml");
writeFileSync(policyPath, `default: ask
rules:
  - match: "aws s3 ls **"
    action: allow
    creds: [AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY, AWS_SESSION_TOKEN]
aws_profiles:
  oldcorp-prd-rw: ask
`);
const policy = new PolicyEngine(policyPath);
const argv = ["aws", "s3", "ls"];
const credReq = { credentials: ["AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"] };
const fileAction = policy.fileAction(argv, credReq);
const awsAction = policy.evaluateAwsProfile("oldcorp-prd-rw");
const runtimeAction = policy.evaluate(argv, credReq);
const lint = policy.lintErrors();
ok("reviewer policy lints and the allow rule grants the AWS creds", lint.length === 0 && fileAction === "allow" && awsAction === "ask" && runtimeAction === "allow", lint.join("; ") || `file ${fileAction} aws ${awsAction} runtime ${runtimeAction}`);
ok("allow rule with AWS creds + ask-tier profile asks", decide({ fileAction, awsAction, runtimeAction }) === "ask");
ok("the same request queues when autonomous", decide({ fileAction, awsAction, runtimeAction, autonomous: true }) === "queued");
ok("an unlisted profile is deny and does not run", policy.evaluateAwsProfile("corp-other") === "deny" && decide({ fileAction, awsAction: "deny", runtimeAction }) === "deny:aws");
rmSync(dir, { recursive: true, force: true });

const EXPECTED = 41;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
