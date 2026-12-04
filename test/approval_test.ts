import { existsSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { annotateAllowAlways } from "../src/approval.ts";
import { PolicyEngine, commitAllowAlways } from "../src/policy.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

const policyPath = (() => {
  // The live policy when this copy has one; the public copy tests the example.
  const here = dirname(fileURLToPath(import.meta.url));
  const live = join(here, "..", "policy.yaml");
  return existsSync(live) ? live : join(here, "..", "policy.example.yaml");
})();

{
  const engine = new PolicyEngine(policyPath);
  const preview = (argv: readonly string[]) => commitAllowAlways(argv, (pattern) => engine.previewAllowRule(pattern));
  const status = annotateAllowAlways({ requestId: 1, action: "git status", argv: ["git", "status"] }, preview);
  ok(
    "A6: the pane preview names git status ** and installs nothing yet",
    status.allowAlwaysRule === "git status **" && !status.allowAlwaysNote && engine.dump().runtimeRules.length === 0,
    JSON.stringify(status),
  );
  const pr = annotateAllowAlways({ requestId: 2, action: "gh pr view 1", argv: ["gh", "pr", "view", "1"] }, preview);
  ok("A7: the pane preview names gh pr view **", pr.allowAlwaysRule === "gh pr view **" && !pr.allowAlwaysNote, pr.allowAlwaysRule);
  const bash = annotateAllowAlways({ requestId: 3, action: "bash /tmp/x.sh", argv: ["bash", "/tmp/x.sh"] }, preview);
  ok(
    "A8: the pane preview names the bash refusal",
    !bash.allowAlwaysRule && bash.allowAlwaysNote === "Allow Always isn't available for bash; approve once or create a grant",
    bash.allowAlwaysNote,
  );
  const root = annotateAllowAlways({ requestId: 4, action: "id", argv: ["id"], root: true }, preview);
  ok("A9: a root preview installs nothing", !root.allowAlwaysRule && root.allowAlwaysNote === "a root command is not allowlisted");
  const cred = annotateAllowAlways({ requestId: 5, action: "git status", argv: ["git", "status"], credentials: ["GH_TOKEN"] }, preview);
  const aws = annotateAllowAlways(
    { requestId: 6, action: "aws sts get-caller-identity", argv: ["aws", "sts", "get-caller-identity"], aws: { profile: "corp-prd-ro", accountId: "1", roleName: "ReadOnly" } },
    preview,
  );
  ok(
    "A10: a credentialed command and an aws command install nothing",
    !cred.allowAlwaysRule && !aws.allowAlwaysRule &&
      cred.allowAlwaysNote === "Allow Always isn't available for a credentialed command; approve once or create a grant" &&
      aws.allowAlwaysNote === cred.allowAlwaysNote,
  );
  const write = annotateAllowAlways({ requestId: 7, action: "write file: /tmp/x" }, preview);
  ok(
    "A11: a command with no argv installs nothing",
    !write.allowAlwaysRule && write.allowAlwaysNote === "Allow Always isn't available for this command; approve once or create a grant",
    write.allowAlwaysNote,
  );
  const kept = annotateAllowAlways(
    { requestId: 8, action: "git status", argv: ["git", "status"], allowAlwaysNote: "already set" },
    preview,
  );
  ok("A12: a note already on the request is left as the refusal", kept.allowAlwaysNote === "already set" && !kept.allowAlwaysRule);
}

const EXPECTED = 7;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
