import { execFileSync } from "node:child_process";
import { existsSync, realpathSync } from "node:fs";
import { delimiter, dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { AWS_AUTO_READ_VERBS, awsAllowlistRefusal, readOnlyReason } from "../src/readclass.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

interface ModelOp {
  service: string;
  op?: string;
  missing?: boolean;
  streaming?: boolean;
  outfile?: boolean;
  custom?: boolean;
  sensitive?: string[];
}

function modelsRoot(): string {
  for (const dir of (process.env.PATH ?? "").split(delimiter)) {
    const bin = join(dir, "aws");
    if (!existsSync(bin)) continue;
    const root = join(dirname(realpathSync(bin)), "awscli");
    if (existsSync(join(root, "botocore", "data")) && existsSync(join(root, "data", "ac.index"))) return root;
  }
  throw new Error("aws-cli is not installed or its botocore models and command index were not found next to the aws binary; the allowlist ratchet cannot run");
}

const root = modelsRoot();
const helper = join(dirname(fileURLToPath(import.meta.url)), "helpers", "aws_models.py");
const services = [...AWS_AUTO_READ_VERBS.keys()];
const rows: ModelOp[] = execFileSync("python3", ["-I", helper, root, ...services], { encoding: "utf8", maxBuffer: 64 * 1024 * 1024 })
  .trim()
  .split("\n")
  .map((line) => JSON.parse(line));

console.log(`models: ${root}`);
ok("every allowlisted service has a model in the installed aws-cli", rows.filter((r) => r.missing).length === 0, rows.filter((r) => r.missing).map((r) => r.service).join(","));

const IDENTITY = "contact or identity data about the account's own people, accounts or hosts; not a credential";
const LABEL = "a free-text label the account owner wrote; not a credential";
const KEY_ID = "an identifier of a KMS key or access key; the secret half is never returned";
const REVIEWED_MEMBERS = new Map<string, string>([
  ["ecr downloadUrl", "a presigned URL for one layer blob: the same bytes the image pull reads, and no broader credential (image pulls are reads, the operator 2026-10-23)"],
  ["rds MasterUserPassword(sensitive)", "PendingModifiedValues.MasterUserPassword is documented as the pending change. The aws-cli example for create-db-instance (examples/rds/create-db-instance.rst, a create response, not a describe) shows it masked as \"****\". No describe example was found, and this is not proof describe masks it. The bare form is already allowed by policy.yaml's `aws * describe-* **`, so clearing the option variants adds no exposure"],
  ["rds MasterUserSecret", "SecretArn, SecretStatus and KmsKeyId: metadata about the managed secret, not its value"],
  ["guardduty AccessKeyDetails", "AccessKeyId, PrincipalId, UserName and UserType of the key a finding is about; no secret key"],
  ["guardduty AccessKey", "PrincipalId, UserName and UserType"],
  ["guardduty Email(sensitive)", IDENTITY],
  ["guardduty IpAddressV4(sensitive)", "the address a finding is about"],
  ["guardduty IpAddressV6(sensitive)", "the address a finding is about"],
  ["guardduty PrivateIpAddress(sensitive)", "the address a finding is about"],
  ["iam AccessKeyLastUsed", "a date, region and service"],
  ["iam AccessKeyMetadata", "access key id, status and creation date; IAM returns the secret key only at creation"],
  ["iam PasswordLastUsed", "a date"],
  ["iam Url", "the issuer URL of an OIDC provider, public by definition"],
  ["iam PrivateKeyList", "SAMLPrivateKey is KeyId and Timestamp only"],
  ["secretsmanager ExternalSecretRotationMetadata", "rotation settings; the value is only in get-secret-value"],
  ["secretsmanager SecretList", "the list of secret metadata entries; the value is only in get-secret-value"],
  ["secretsmanager SecretVersionsToStages", "version ids mapped to stage labels"],
  ["cloudfront AccessControlAllowCredentials", "a CORS boolean"],
  ["bedrock url", "the legal-terms link of a foundation-model offer; offerToken in the same output is an offer identifier"],
  ["bedrock description(sensitive)", LABEL],
  ["bedrock name(sensitive)", LABEL],
  ["ec2 SelfServicePortalUrl", "the public address of the client VPN self-service portal"],
  ["ecr url", "Recommendation.url, the link to CVE remediation advice"],
  ["ecs secretOptions", "LogConfiguration secretOptions are name and valueFrom, where valueFrom is the ARN of the secret, not its value"],
  ["wafv2 PasswordField", "the name of the request field that holds a customer's password, not a value"],
  ["pi Description(sensitive)", LABEL],
  ["pi RecommendationDescription(sensitive)", LABEL],
  ["ssm Description(sensitive)", LABEL],
  ["ssm OwnerInformation(sensitive)", LABEL],
  ["ssm IPAddress(sensitive)", IDENTITY],
  ["ssm IpAddress(sensitive)", IDENTITY],
  ["kms AccessKeyId(sensitive)", KEY_ID],
  ["s3api KeyId(sensitive)", KEY_ID],
  ["s3api KMSMasterKeyID(sensitive)", KEY_ID],
  ["organizations Email(sensitive)", IDENTITY],
  ["organizations MasterAccountEmail(sensitive)", IDENTITY],
  ["organizations ManagementAccountEmail(sensitive)", IDENTITY],
  ["organizations Name(sensitive)", IDENTITY],
  ["organizations AccountName(sensitive)", IDENTITY],
  ["organizations Id(sensitive)", "the id of a handshake party: an account id or an email address"],
  ["organizations Value(sensitive)", "the value of a handshake party: an account id or an email address"],
]);
const unreviewed = (r: ModelOp) => (r.sensitive ?? []).filter((hit) => !REVIEWED_MEMBERS.has(`${r.service} ${hit}`));
const isFlagged = (r: ModelOp) => r.streaming === true || r.outfile === true || r.custom === true || unreviewed(r).length > 0;

const request = { credentials: [], awsProfile: "ratchet", policyTrustsBare: true };
const cleared = (service: string, op: string) => "prefix" in readOnlyReason(["aws", service, op, "--region", "us-east-1"], request);

let totalCleared = 0;
let totalRefused = 0;
for (const service of services) {
  const ops = rows.filter((r) => r.service === service && r.op);
  const eligible = ops.filter((r) => AWS_AUTO_READ_VERBS.get(service)!.some((v) => r.op === v || r.op!.startsWith(`${v}-`)));
  const clearedOps = eligible.filter((r) => cleared(service, r.op!));
  const refusedOps = eligible.filter((r) => !cleared(service, r.op!));
  const leaks = ops.filter((r) => isFlagged(r) && cleared(service, r.op!));
  totalCleared += clearedOps.length;
  totalRefused += refusedOps.length;
  console.log(`${service}: ${clearedOps.length} cleared, ${refusedOps.length} refused\n  cleared: ${clearedOps.map((r) => r.op).join(" ")}\n  refused: ${refusedOps.map((r) => r.op).join(" ")}`);
  ok(
    `${service}: no cleared op streams a blob to an outfile or returns a credential-like member`,
    leaks.length === 0 && clearedOps.length > 0,
    leaks.map((r) => `${r.op}${r.streaming ? " [streaming]" : ""}${r.outfile ? " [outfile]" : ""}${r.custom ? " [not in the model]" : ""}${unreviewed(r).length ? ` [${unreviewed(r).join(",")}]` : ""}`).join(" "),
  );
}
const hitAndCleared = (key: string) => {
  const space = key.indexOf(" ");
  const service = key.slice(0, space);
  const member = key.slice(space + 1);
  return rows.some((r) => r.service === service && (r.sensitive ?? []).includes(member) && cleared(service, r.op!));
};
const stale = [...REVIEWED_MEMBERS.keys()].filter((key) => !hitAndCleared(key));
ok("every reviewed member is still hit by a cleared op, so none is stale", stale.length === 0, stale.join(", "));
console.log(`total: ${totalCleared} cleared, ${totalRefused} refused across ${services.length} services`);

const EXPECTED = 2 + services.length;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
