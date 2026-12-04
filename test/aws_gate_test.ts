// Gate tests for brokered AWS access. Run: bun run test/aws_gate_test.ts
// Every assertion name IS its pass condition; P*/R*/M* are the properties,
// FP* are the guards that catch a run which passed by doing nothing.
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import * as crypto from "node:crypto";

const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "broker-aws-test-"));
const awsHome = path.join(tmp, "aws");
const cacheDir = path.join(awsHome, "sso", "cache");
fs.mkdirSync(cacheDir, { recursive: true });
const callLog = path.join(tmp, "aws-calls.log");
const fakeAws = path.join(tmp, "aws-bin");

// The log path is baked in, not passed by env: aws.ts execFile's with
// env={PATH,HOME}, so an env var would be stripped and the call counter would
// read 0 forever — a guard that cannot fail is not a guard.
fs.writeFileSync(
  fakeAws,
  `#!/bin/sh
echo "$@" >> "${callLog}"
role=""; acct=""
while [ $# -gt 0 ]; do
  case "$1" in
    --role-name) role="$2"; shift 2;;
    --account-id) acct="$2"; shift 2;;
    *) shift;;
  esac
done
exp=$(( ( $(date +%s) + 3600 ) * 1000 ))
printf '{"roleCredentials":{"accessKeyId":"AKIA-%s-%s","secretAccessKey":"S","sessionToken":"T","expiration":%s}}\\n' "$role" "$acct" "$exp"
`,
  { mode: 0o755 },
);

const READONLY_BLOCK = `[profile corp-prd-ro]
sso_session = ops
sso_account_id = 111111111111
sso_role_name = CorpEngineeringReadOnly
region = us-east-1`;

const CONFIG = `[sso-session ops]
sso_start_url = https://example.awsapps.com/start
sso_region = us-east-1

${READONLY_BLOCK}

[profile corp-prd-rw]
sso_session = ops
sso_account_id = 111111111111
sso_role_name = CorpEngineeringAccess
region = us-east-1
`;
const configPath = path.join(awsHome, "config");
fs.writeFileSync(configPath, CONFIG);

fs.writeFileSync(
  path.join(cacheDir, crypto.createHash("sha1").update("ops").digest("hex") + ".json"),
  JSON.stringify({
    accessToken: "sso-token",
    expiresAt: new Date(Date.now() + 3_600_000).toISOString(),
    region: "us-east-1",
    startUrl: "https://example.awsapps.com/start",
    sessionName: "ops",
  }),
  { mode: 0o600 },
);

process.env.AWS_HOME = awsHome;
process.env.AWS_CONFIG_FILE = configPath;
process.env.AWS_SSO_CACHE_DIR = cacheDir;
process.env.AWS_BIN = fakeAws;

const { PolicyEngine, strictest } = await import("../src/policy.js");
const aws = await import("../src/aws.js");

let n = 0;
let failed = 0;
const ok = (name: string, cond: boolean, detail = "") => {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
};
const calls = () =>
  fs.existsSync(callLog) ? fs.readFileSync(callLog, "utf8").trim().split("\n").filter(Boolean).length : 0;

let policySeq = 0;
function writePolicy(body: string): string {
  const p = path.join(tmp, `policy-${policySeq++}.yaml`);
  fs.writeFileSync(p, body);
  return p;
}

const GOOD_POLICY = `default: ask
rules:
  - match: "aws sts get-caller-identity*"
    action: allow
  - match: "aws s3 cp*"
    action: ask
  - match: "aws s3 rm*"
    action: deny
aws_profiles:
  corp-prd-ro: allow
  corp-prd-rw: ask
`;

{
  const engine = new PolicyEngine(writePolicy(GOOD_POLICY));
  ok("FP3: the good policy loads clean (a rejected policy would deny everything)", engine.lintErrors().length === 0, engine.lintErrors().join("; "));

  const eff = (cmd: string, profile?: string) =>
    strictest(engine.evaluate(cmd), profile ? engine.evaluateAwsProfile(profile) : "allow");

  ok("P1: an unlisted profile denies", engine.evaluateAwsProfile("oldcorp-prd-rw") === "deny");
  ok("P2: allow profile + allow command -> allow", eff("aws sts get-caller-identity", "corp-prd-ro") === "allow");
  ok("P3: ask profile + allow command -> ask", eff("aws sts get-caller-identity", "corp-prd-rw") === "ask");
  ok("P4: allow profile + ask command -> ask", eff("aws s3 cp a b", "corp-prd-ro") === "ask");
  ok("P5: allow profile + deny command -> deny", eff("aws s3 rm s3://x", "corp-prd-ro") === "deny");

  engine.addAllowRule("aws sts*");
  ok("P6a: allow-always took effect on the command", engine.evaluate("aws sts get-caller-identity") === "allow");
  ok("P6b: allow-always does NOT widen the write profile", eff("aws sts get-caller-identity", "corp-prd-rw") === "ask");
  ok("P6c: allow-always does NOT reach an unlisted profile", eff("aws sts get-caller-identity", "nope") === "deny");
}

{
  const engine = new PolicyEngine(writePolicy(GOOD_POLICY.replace("corp-prd-ro: allow", '"corp-*": allow')));
  const errs = engine.lintErrors();
  ok("P7a: a wildcard profile key is rejected", errs.some((e) => e.includes("wildcard")), errs.join("; ").slice(0, 90));
  ok("P7b: the rejected policy fails closed", engine.evaluateAwsProfile("corp-prd-ro") === "deny");
}
{
  const engine = new PolicyEngine(writePolicy(GOOD_POLICY.replace("corp-prd-rw: ask", "corp-prd-rw: sometimes")));
  const errs = engine.lintErrors();
  ok("P8: an invalid action value is rejected", errs.some((e) => e.includes("allow|ask|deny")), errs.join("; ").slice(0, 90));
}

const ro = aws.resolveProfile("corp-prd-ro");
ok("R1: resolves to the configured account + role", ro?.accountId === "111111111111" && ro?.roleName === "CorpEngineeringReadOnly", `${ro?.accountId} ${ro?.roleName}`);
for (const miss of ["corp-prd", "corp/prd-ro", "corp prd ro", "CORP-PRD-RO", "../../etc/passwd", ""]) {
  ok(`R2: near-miss ${JSON.stringify(miss)} resolves to null, never a neighbour`, aws.resolveProfile(miss) === null);
}

const c1 = await aws.mintFor(ro!);
ok("M1: minted with the resolved role", c1.AWS_ACCESS_KEY_ID === "AKIA-CorpEngineeringReadOnly-111111111111", c1.AWS_ACCESS_KEY_ID);
ok("FP1: the CLI-call counter is live", calls() === 1, `calls=${calls()}`);

const beforeSecond = calls();
const c2 = await aws.mintFor(ro!);
ok("M2: a second mint is served from memory", c2.AWS_ACCESS_KEY_ID === c1.AWS_ACCESS_KEY_ID && calls() === beforeSecond, `calls ${beforeSecond}->${calls()}`);

fs.writeFileSync(configPath, CONFIG.replace(READONLY_BLOCK, READONLY_BLOCK.replace("CorpEngineeringReadOnly", "CorpEngineeringAccess")));
const repointed = aws.resolveProfile("corp-prd-ro");
ok("M3a: a config change is picked up", repointed?.roleName === "CorpEngineeringAccess", repointed?.roleName);
const c3 = await aws.mintFor(repointed!);
ok("M3b: re-pointing the alias re-mints, never serves the old role's creds", c3.AWS_ACCESS_KEY_ID === "AKIA-CorpEngineeringAccess-111111111111" && calls() === beforeSecond + 1, `${c3.AWS_ACCESS_KEY_ID} calls=${calls()}`);

const beforeFlush = calls();
ok("M4a: flushCache reports what it dropped", aws.flushCache() > 0);
await aws.mintFor(repointed!);
ok("M4b: a post-flush mint hits the CLI again (what lockdown relies on)", calls() === beforeFlush + 1, `calls ${beforeFlush}->${calls()}`);

const EXPECTED = 26;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
fs.rmSync(tmp, { recursive: true, force: true });
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
