import "./site_env.ts";
import { allowAlwaysReadCommands } from "../src/policy.ts";
import { AWS_AUTO_READ_VERBS, READ_TOOLS, readOnlyReason, type ReadRequest } from "../src/readclass.ts";

let n = 0;
let failed = 0;
function ok(name: string, cond: boolean, detail = ""): void {
  n++;
  if (!cond) failed++;
  console.log(`${cond ? "PASS" : "FAIL"}  [${n}] ${name}${detail ? "  — " + detail : ""}`);
}

const shown = (argv: string[], req?: ReadRequest) => JSON.stringify(readOnlyReason(argv, req));
const prefixOf = (argv: string[], req?: ReadRequest) => {
  const r = readOnlyReason(argv, req);
  return "prefix" in r ? r.prefix : null;
};
const refused = (argv: string[], req?: ReadRequest) => "refused" in readOnlyReason(argv, req);
const words = (line: string) => line.split(" ");

const REFUSED_TOOLS = new Set(["op", "rwx", "gog", "himalaya", "spark", "composio"]);
const FLY_NOT_AUTO_READ = new Set(["flyio logs", "flyio dig", "flyio ping", "flyio services", "flyio certs check"]);
const FLY_UNPINNED_PATHS = new Set(["flyio version", "flyio apps list", "flyio orgs list", "flyio auth whoami", "flyio incidents list"]);
const readProbe = (prefix: string[]) => (prefix[0] === "flyio" && !FLY_UNPINNED_PATHS.has(prefix.join(" ")) ? [...prefix, "-a", "app-prod"] : prefix);

for (const prefix of allowAlwaysReadCommands()) {
  const line = prefix.join(" ");
  if (REFUSED_TOOLS.has(prefix[0]!)) {
    ok(`P: ${line} is a read prefix whose tool is never auto-approved`, refused(prefix), shown(prefix));
  } else if (FLY_NOT_AUTO_READ.has(line)) {
    ok(`P: ${line} is a read prefix that needs a child subcommand, needs --no-tail or is excluded, so it is refused`, refused(readProbe(prefix)), shown(readProbe(prefix)));
  } else {
    ok(`P: ${line} is auto-approved with no credentials`, prefixOf(readProbe(prefix)) === line, shown(readProbe(prefix)));
  }
}

const tools = new Set(allowAlwaysReadCommands().map((p) => p[0]!));
tools.add("aws");
for (const tool of tools) ok(`T: ${tool} has an explicit decision`, READ_TOOLS.has(tool));
ok("T: no decision exists for a tool Allow Always does not know", [...READ_TOOLS.keys()].every((t) => tools.has(t)));
ok("T: the refused tools are exactly the ones marked refuse", [...READ_TOOLS].filter(([, r]) => r.refuse).map(([t]) => t).sort().join() === [...REFUSED_TOOLS].sort().join());

const TRUSTED: Record<string, { argv: string; prefix?: string; creds: string[]; profile: string }> = {
  gh: { argv: "gh pr list", creds: ["GH_TOKEN"], profile: "workco" },
  crunchy: { argv: "crunchy info", creds: ["CB_API_KEY"], profile: "workco" },
  badger: { argv: "badger faults list", creds: ["HONEYBADGER_AUTH_TOKEN"], profile: "workco" },
  flyio: { argv: "flyio status -a app-prod", prefix: "flyio status", creds: ["FLY_TOKEN"], profile: "workco" },
  "tailscale-api": { argv: "tailscale-api GET acl", prefix: "tailscale-api GET", creds: ["TS_OAUTH_CLIENT_ID", "TS_OAUTH_SECRET"], profile: "personal" },
  "composio-api": { argv: "composio-api GET /tools", prefix: "composio-api GET", creds: ["COMPOSIO_API_KEY"], profile: "personal" },
};
const requestFor = (tool: string, over: Partial<ReadRequest> = {}): ReadRequest => ({
  credentials: TRUSTED[tool]!.creds,
  profile: TRUSTED[tool]!.profile,
  policyTrustsBare: true,
  ...over,
});
ok("C: every tool with a credential allowlist has a trusted fixture", [...READ_TOOLS].filter(([, r]) => r.creds?.length).every(([t]) => t in TRUSTED) && Object.keys(TRUSTED).every((t) => READ_TOOLS.get(t)?.creds?.length));

for (const [tool, t] of Object.entries(TRUSTED)) {
  const argv = words(t.argv);
  ok(`C: ${t.argv} with exactly its own credentials and profile is auto-approved`, prefixOf(argv, requestFor(tool)) === (t.prefix ?? t.argv), shown(argv, requestFor(tool)));
  ok(`C: ${t.argv} is refused when the policy does not trust the bare command with these credentials`, refused(argv, requestFor(tool, { policyTrustsBare: false })) && refused(argv, requestFor(tool, { policyTrustsBare: undefined })));
  ok(`C: ${t.argv} is refused with one extra credential`, refused(argv, requestFor(tool, { credentials: [...t.creds, "STRIPE_SECRET_KEY"] })));
  ok(`C: ${t.argv} is refused with another tool's credential`, refused(argv, requestFor(tool, { credentials: ["SOME_TOKEN"] })));
  ok(`C: ${t.argv} is refused with an AWS profile`, refused(argv, requestFor(tool, { awsProfile: "corp-prd-ro" })));
  ok(`C: ${t.argv} is refused with the AWS credentials`, refused(argv, requestFor(tool, { credentials: [...t.creds, "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"] })));
  const profiles = READ_TOOLS.get(tool)!.profiles;
  if (profiles) {
    ok(`C: ${t.argv} is refused under a profile the policy does not grant`, refused(argv, requestFor(tool, { profile: "elsewhere" })) && refused(argv, requestFor(tool, { profile: undefined })));
    ok(`C: ${t.argv} is accepted under every profile its allowlist names`, profiles.every((profile) => prefixOf(argv, requestFor(tool, { profile })) === (t.prefix ?? t.argv)));
  }
  ok(`C: ${t.argv} is accepted with no credentials at all`, prefixOf(argv) === (t.prefix ?? t.argv));
}
ok("C: composio-api accepts any profile, as its policy rule has none", prefixOf(words("composio-api GET /tools"), requestFor("composio-api", { profile: "anything" })) === "composio-api GET");
ok("C: gh pr view 1 with GH_TOKEN plus an extra credential is refused, not widened by an option", refused(words("gh pr view 1 -c"), requestFor("gh", { credentials: ["GH_TOKEN", "STRIPE_SECRET_KEY"] })));
ok("C: gh pr checks with --watch and an extra credential is refused", refused(words("gh pr checks 1 --watch --interval 1"), requestFor("gh", { credentials: ["GH_TOKEN", "STRIPE_SECRET_KEY"], awsProfile: "hooli-prd-ro" })));
ok("C: crunchy list --format json with a Fly token is refused", refused(words("crunchy list --format json"), requestFor("crunchy", { credentials: ["CB_API_KEY", "FLY_TOKEN"] })));
ok("C: every table prefix of a credentialed tool accepts only its own credentials", allowAlwaysReadCommands().every((p) => {
  const tool = p[0]!;
  if (!(tool in TRUSTED) || FLY_NOT_AUTO_READ.has(p.join(" "))) return true;
  return !refused(readProbe(p), requestFor(tool)) && refused(readProbe(p), requestFor(tool, { credentials: [...TRUSTED[tool]!.creds, "OTHER"] }));
}));

const noCredentialTools: [string, string][] = [
  ["git", "git status"],
  ["git", "git ls-remote origin"],
  ["git", "git fetch origin"],
  ["git", "git diff HEAD"],
  ["tailscale", "tailscale status"],
  ["mise", "mise ls"],
  ["aws", "aws ec2 describe-instances"],
];
for (const [tool, line] of noCredentialTools) {
  ok(`C: ${line} refuses any credential, even trusted ones`, refused(words(line), { credentials: ["GH_TOKEN"], profile: "workco", policyTrustsBare: true }) && READ_TOOLS.get(tool)!.creds === undefined);
}
for (const line of ["rwx runs list", "composio search", "gog calendar events", "himalaya folder list", "spark accounts"]) {
  ok(`C: ${line} is refused with or without credentials`, refused(words(line)) && refused(words(line), { credentials: ["FLY_TOKEN"], profile: "workco", policyTrustsBare: true }));
}
ok("C: an empty credential list is credential-free", prefixOf(words("git status"), { credentials: [] }) === "git status");
ok("C: an AWS profile alone refuses git", refused(words("git status"), { awsProfile: "corp-prd-ro" }));
ok("C: AWS credentials without an AWS profile refuse an aws read", refused(words("aws ec2 describe-instances"), { credentials: ["AWS_ACCESS_KEY_ID"], policyTrustsBare: true }));
ok("C: credential-free aws read is accepted", prefixOf(words("aws ec2 describe-instances")) === "aws ec2 describe-instances");

const secretReads: string[] = [
  "op read op://v/i/f",
  "op item get x",
  "op item list",
  "op vault list",
  "op whoami",
  "op signin",
  "aws secretsmanager get-secret-value --secret-id x",
  "aws secretsmanager batch-get-secret-value --secret-id-list x",
  "aws ssm get-parameter --name x --with-decryption",
  "aws ssm get-parameter --name x",
  "aws ssm get-parameters --names x",
  "aws ssm get-parameters-by-path --path /",
  "aws kms decrypt --ciphertext-blob x",
  "aws sts get-session-token",
  "aws sts assume-role --role-arn x --role-session-name y",
  "aws sts assume-role-with-web-identity --role-arn x",
  "aws sts get-federation-token --name x",
  "aws ecr get-login-password",
  "aws ecr get-authorization-token",
  "aws codeartifact get-authorization-token --domain d",
  "aws sso get-role-credentials",
  "aws eks get-token --cluster-name x",
  "aws rds generate-db-auth-token --hostname h",
  "aws sts get-web-identity-token",
  "aws sts get-delegated-access-token",
  "aws apigateway get-api-keys",
  "aws apigateway get-api-key --api-key x",
  "aws appsync list-api-keys",
  "aws glue get-connection --name x",
  "aws glue get-connections",
  "aws lambda list-functions",
  "aws ecs describe-task-definition --task-definition x",
  "aws cognito-idp describe-user-pool-client",
  "aws storagegateway describe-chap-credentials",
  "aws gamelift get-compute-access",
  "aws gamelift get-compute-auth-token",
  "aws ivs get-stream-key",
  "aws bedrock-agentcore get-resource-api-key",
  "aws bedrock-agentcore get-resource-oauth2-token",
  "aws bedrock-agentcore get-workload-access-token",
  "aws quicksight get-dashboard-embed-url",
  "aws quicksight get-session-embed-url",
  "aws amplify get-app --app-id x",
  "aws amplify list-apps",
  "aws amplify list-branches --app-id x",
  "aws amplify get-branch --app-id x --branch-name main",
  "aws ssm list-command-invocations --details",
  "aws lambda list-versions-by-function --function-name f",
  "aws apprunner describe-service --service-arn x",
  "aws ecs describe-tasks --cluster c --tasks t",
  "aws sagemaker describe-training-job --training-job-name j",
  "aws ec2 describe-instance-attribute --attribute userData",
  "aws ec2 get-launch-template-data",
  "aws ec2 get-console-output",
  "aws ssm get-command-invocation",
  "aws elasticbeanstalk describe-configuration-settings",
  "aws batch describe-job-definitions",
  "aws kinesis-video-signaling get-ice-server-config",
  "aws datazone get-environment-credentials",
  "aws lakeformation get-temporary-glue-table-credentials",
  "aws lakeformation get-temporary-glue-partition-credentials",
  "aws s3control get-data-access",
  "aws emr get-cluster-session-credentials",
  "aws glacier get-job-output",
  "aws ebs get-snapshot-block",
  "aws kinesis-video-media get-media",
  "aws sso get-role-credentials",
  "flyio ssh issue",
  "flyio ssh console",
  "flyio config env",
  "flyio tokens create",
  "flyio auth token",
  "crunchy config env",
  "git config env",
];
for (const line of secretReads) ok(`S: ${line} is refused`, refused(words(line)), shown(words(line)));
ok("S: a secret-revealing aws op is refused with the AWS context too", refused(words("aws secretsmanager get-secret-value"), { credentials: ["AWS_ACCESS_KEY_ID"], awsProfile: "corp-prd-ro" }));
ok("S: the secret refusal names the reason", shown(words("aws secretsmanager get-secret-value")).includes("returns a secret or mints credentials"));
ok("S: aws sts get-caller-identity stays a read", prefixOf(words("aws sts get-caller-identity")) === "aws sts get-caller-identity");

const writeish: string[] = [
  "git diff --output=/tmp/x",
  "git diff --output /tmp/x",
  "git log --output=/tmp/x",
  "git show --out=/tmp/x",
  "git diff --outp /tmp/x",
  "git diff --ext-diff",
  "git log -p --ext-diff",
  "git show --textconv HEAD",
  "git blame --textconv f",
  "git diff --exec-path=/tmp",
  "git ls-remote --upload-pack=/tmp/x origin",
  "git fetch --upload-pack /tmp/x origin",
  "git fetch --receive-pack=x origin",
  "git ls-remote --exec=/tmp/x origin",
  "git log -c",
  "git log -pc",
  "git log --config-env=x=y",
  "git status --config=x=y",
  "git diff --no-index /a /b",
  "git blame --contents /etc/passwd f",
  "git fetch --set-upstream origin",
  "git log --git-dir=/x",
  "git diff --work-tree=/x",
  "git fetch origin refs/heads/*:refs/heads/*",
  "git fetch https://example.com/r.git",
  "git branch newname",
  "git branch -d old",
  "git branch -D old",
  "git branch -m a b",
  "git branch -c a b",
  "git branch --delete old",
  "git branch --force x y",
  "git branch --set-upstream-to=origin/x",
  "git branch --list --delete x",
  "rwx logs --output /tmp/x",
  "rwx logs --output=/tmp/x run",
  "rwx logs -o /tmp/x",
  "rwx logs --open",
  "gh pr view 1 --web",
  "gh pr view 1 -w",
  "gh pr list --repo host.example.com/o/r",
  "gh pr list -R host.example.com/o/r",
  "gh pr view https://example.com/o/r/pull/1",
  "gh repo view --hostname example.com",
  "flyio logs --output /tmp/x",
  "tailscale-api GET acl --data x",
  "tailscale-api GET acl --if-match x",
  "mise ls -C /srv/agent/x",
  "mise ls --cd /srv/agent/x",
  "aws ec2 describe-instances --endpoint-url https://example.com",
  "aws ec2 describe-instances --profile x",
  "aws ec2 describe-instances --debug",
  "aws ec2 describe-instances --ca-bundle /tmp/x",
  "aws ec2 describe-instances --cli-input-json file:///tmp/x",
  "aws ec2 describe-instances --filters file:///etc/passwd",
  "flyio logs -n -c /srv/agent/x/fly.toml",
  "flyio logs --config /srv/agent/x/fly.toml",
  "flyio logs --conf /srv/agent/x/fly.toml",
  "flyio logs -nc x",
  "gh repo view evil.example/o/r",
  "gh pr view evil.example/o/r/pull/1",
  "gh pr view 1 --repo=a/b/c",
  "gh pr view 1 --rep evil.example/o/r",
  "gh pr view 1 -Revil.example/o/r",
  "gh pr view 1 --browser",
  "tailscale status --web",
  "tailscale status --listen 0.0.0.0:8384",
  "tailscale status --web --listen 0.0.0.0:8384",
  "tailscale status --browser",
  "tailscale status -web",
  "tailscale status -web=true",
  "tailscale status -listen=0.0.0.0:8384",
  "tailscale status -web -listen=127.0.0.1:18384 -browser=false",
  "tailscale-api GET acl --data-binary x",
  "tailscale-api GET acl -d x",
  "composio-api GET /tools -d {}",
  "composio-api GET /tools --data {}",
  "composio-api GET /tools --data-raw {}",
  "badger faults list --endpoint https://evil.example",
  "badger faults list --endpoint=https://evil.example",
  "badger faults list --api-key x",
  "badger faults list --config /tmp/x",
  "crunchy logs x --output-dir /tmp/x",
  "crunchy logs x --outfile y",
  "crunchy logs x --out y",
  "rwx logs x --output-dir /tmp/x",
];
for (const line of writeish) ok(`W: ${line} is refused`, refused(words(line)), shown(words(line)));
for (const line of ["git log -- --output=x", "git diff -- -c"]) {
  ok(`W: ${line} treats what follows -- as a path`, prefixOf(words(line)) !== null, shown(words(line)));
}

ok("W: composio-api POST search keeps -d, which the search body needs", prefixOf(["composio-api", "POST", "/tools/execute/COMPOSIO_SEARCH_TOOLS", "-d", "{}"]) === "composio-api POST /tools/execute/COMPOSIO_SEARCH_TOOLS");

const reads: [string, string][] = [
  ["git status --short", "git status"],
  ["git log --oneline -n 5 --stat", "git log"],
  ["git diff --cached --no-ext-diff --cc", "git diff"],
  ["git show HEAD:README.md", "git show"],
  ["git fetch origin", "git fetch"],
  ["git fetch --prune origin", "git fetch"],
  ["git branch", "git branch"],
  ["git branch -a", "git branch"],
  ["git branch --list feat*", "git branch"],
  ["git branch --contains abc123", "git branch"],
  ["gh pr list --repo o/r --json number", "gh pr list"],
  ["gh pr view 12 --repo o/r", "gh pr view"],
  ["crunchy logs clusterid --tail", "crunchy logs"],
  ["gh run view 5 --log --repo o/r", "gh run view"],
  ["aws ec2 describe-instances --region us-east-1 --query x", "aws ec2 describe-instances"],
  ["aws ec2 describe-instances --output json", "aws ec2 describe-instances"],
];
for (const [line, prefix] of reads) ok(`R: ${line} is auto-approved`, prefixOf(words(line)) === prefix, shown(words(line)));

const awsReads = ["aws ec2 describe-instances", "aws s3api list-buckets", "aws iam list-roles", "aws sts get-caller-identity", "aws rds describe-db-subnet-groups"];
const awsWrites = [
  "aws ec2 terminate-instances",
  "aws s3 rm s3://b/k",
  "aws s3 ls",
  "aws s3api delete-bucket",
  "aws iam create-user",
  "aws lambda get-function",
  "aws lambda invoke",
  "aws cognito-idp get-user",
  "aws configure list",
  "aws ec2",
  "aws",
  "aws --region us-east-1 ec2 describe-instances",
];
for (const line of awsReads) ok(`A: ${line} is a read`, prefixOf(words(line)) === line, shown(words(line)));
for (const line of awsWrites) ok(`A: ${line} is not auto-approved`, refused(words(line)), shown(words(line)));

const AWS_CREDS = ["AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"];
const awsRun = (over: Partial<ReadRequest> = {}): ReadRequest => ({ credentials: [], awsProfile: "oldcorp-prd-ro", policyTrustsBare: true, ...over });
const awsReadOn = (line: string, over: Partial<ReadRequest> = {}) => prefixOf(words(line), awsRun(over));
const awsRefused = (line: string, over: Partial<ReadRequest> = {}) => refused(words(line), awsRun(over));

const guardDuty: [string, string][] = [
  ["aws guardduty list-detectors --region us-east-1", "aws guardduty list-detectors"],
  ["aws guardduty list-filters --detector-id X", "aws guardduty list-filters"],
  ["aws guardduty get-findings --detector-id X --finding-ids F", "aws guardduty get-findings"],
  ["aws guardduty get-filter --detector-id X --filter-name N", "aws guardduty get-filter"],
  ["aws guardduty get-administrator-account --detector-id X", "aws guardduty get-administrator-account"],
];
for (const [line, prefix] of guardDuty) {
  ok(`G: ${line} is auto-approved with an AWS profile`, awsReadOn(line) === prefix, shown(words(line), awsRun()));
  ok(`G: ${line} is refused when the policy does not trust the bare read with these credentials`, awsRefused(line, { policyTrustsBare: false }) && awsRefused(line, { policyTrustsBare: undefined }));
  ok(`G: ${line} is refused with one extra credential`, awsRefused(line, { credentials: [...AWS_CREDS, "GH_TOKEN"] }));
  ok(`G: ${line} is refused as root`, awsRefused(line, { root: true }));
}
ok("G: a bare read with an AWS profile and no option is accepted", awsReadOn("aws guardduty list-detectors") === "aws guardduty list-detectors");
ok("G: a service with its own credentials and no AWS profile is still refused", refused(words("aws guardduty list-detectors --region us-east-1"), { credentials: AWS_CREDS, policyTrustsBare: true }));
ok("G: a non-aws tool with an AWS profile is still refused", refused(words("gh pr list"), awsRun({ credentials: [...AWS_CREDS, "GH_TOKEN"] })) && refused(words("tailscale status"), awsRun()));

const awsOptions = [
  "--region us-east-1",
  "--output json",
  "--output=text",
  "--output yaml-stream",
  "--query Findings[0].Id",
  "--max-items 10",
  "--page-size 5",
  "--starting-token abc",
  "--no-paginate",
  "--no-cli-pager",
  "--filters Name=instance-state-name,Values=running",
  "--cli-read-timeout 30",
  "--no-sign-request",
];
for (const option of awsOptions) {
  ok(`G: an aws read with ${option} is accepted`, awsReadOn(`aws ec2 describe-instances ${option}`) === "aws ec2 describe-instances");
}
ok("G: --output is a format only for aws; other tools still refuse --out*", refused(words("git diff --output /tmp/x")) && refused(words("crunchy logs x --output-dir /tmp/x")));

const awsRefusedOptions = [
  "--endpoint-url https://evil.example",
  "--endpoint-url=https://evil.example",
  "--endpoint https://evil.example",
  "--debug",
  "--profile other",
  "--prof other",
  "--cli-input-json file://x",
  "--cli-input-json {}",
  "--cli-input-yaml file://x",
  "--generate-cli-skeleton",
  "--ca-bundle /tmp/x",
  "--no-verify-ssl",
  "--filters file:///etc/passwd",
  "--filters fileb:///etc/passwd",
  "--detector-id file://x",
];
for (const option of awsRefusedOptions) ok(`G: aws guardduty list-filters ${option} is refused with an AWS profile`, awsRefused(`aws guardduty list-filters ${option}`));
ok("G: an option after -- is a path, as for every tool", awsReadOn("aws guardduty list-filters -- --debug") === "aws guardduty list-filters");

const awsSecretsWithOptions = [
  "aws secretsmanager get-secret-value --secret-id x --region us-east-1",
  "aws secretsmanager batch-get-secret-value --secret-id-list x --region us-east-1",
  "aws ssm get-parameter --name x --region us-east-1",
  "aws ssm get-parameters --names x --region us-east-1",
  "aws ssm get-parameters-by-path --path / --region us-east-1",
  "aws ssm get-parameter-history --name x --region us-east-1",
  "aws kms decrypt --ciphertext-blob x --region us-east-1",
  "aws sts assume-role --role-arn x --role-session-name y --region us-east-1",
  "aws sts get-session-token --region us-east-1",
  "aws sts get-federation-token --name x --region us-east-1",
  "aws ecr get-login-password --region us-east-1",
  "aws ecr get-authorization-token --region us-east-1",
  "aws ecr-public get-login-password --region us-east-1",
  "aws codeartifact get-authorization-token --domain d --region us-east-1",
  "aws ec2 get-password-data --instance-id i --region us-east-1",
  "aws iam get-credential-report --region us-east-1",
  "aws iam get-account-authorization-details --region us-east-1",
  "aws s3api get-object --bucket b --key k --region us-east-1 out.bin",
  "aws s3api get-object-attributes --bucket b --key k --object-attributes ETag",
  "aws s3 cp s3://b/k - --region us-east-1",
  "aws s3 sync s3://b /tmp/x --region us-east-1",
  "aws s3 mv s3://b/k s3://c/k --region us-east-1",
  "aws s3api put-object --bucket b --key k --region us-east-1",
  "aws eks get-token --cluster-name c --region us-east-1",
  "aws sso get-role-credentials --role-name r --account-id a --access-token t",
  "aws lightsail get-instances --region us-east-1",
  "aws lightsail get-instance-access-details --instance-name i",
  "aws cognito-identity get-credentials-for-identity --identity-id i --region us-east-1",
  "aws cognito-identity get-id --identity-pool-id p --region us-east-1",
  "aws lambda get-function --function-name f --region us-east-1",
  "aws lambda get-function-configuration --function-name f --region us-east-1",
  "aws lambda get-function-url-config --function-name f --region us-east-1",
  "aws redshift get-cluster-credentials --db-user u --cluster-identifier c --region us-east-1",
  "aws redshift get-cluster-credentials-with-iam --cluster-identifier c --region us-east-1",
  "aws redshift-serverless get-credentials --workgroup-name w --region us-east-1",
  "aws gamelift get-instance-access --fleet-id f --instance-id i --region us-east-1",
  "aws gamelift get-compute-access --fleet-id f --compute-name c --region us-east-1",
  "aws apigateway get-export --rest-api-id r --stage-name s --export-type oas30 out.json",
  "aws apigateway get-sdk --rest-api-id r --stage-name s --sdk-type ruby out.zip",
  "aws appsync get-introspection-schema --api-id a --format JSON out.json",
  "aws codeartifact get-package-version-asset --domain d --repository r --format npm --package p --package-version v --asset a out.bin",
  "aws mediastore-data get-object --path p out.bin",
  "aws kinesis-video-archived-media get-clip --stream-name s --clip-fragment-selector x out.mp4",
  "aws kinesis-video-archived-media get-media-for-fragment-list --stream-name s --fragments x out.bin",
  "aws ecs describe-task-definition --task-definition x --region us-east-1",
  "aws ec2 describe-instance-attribute --instance-id i --attribute userData --region us-east-1",
];
for (const line of awsSecretsWithOptions) ok(`G: ${line} is refused with an AWS profile`, awsRefused(line), shown(words(line), awsRun()));

const awsWritesWithProfile = [
  "aws guardduty create-filter --detector-id X --name n --finding-criteria {} --action ARCHIVE",
  "aws guardduty delete-detector --detector-id X",
  "aws ec2 run-instances --image-id i --region us-east-1",
  "aws ec2 terminate-instances --instance-ids i",
  "aws s3 ls s3://b --region us-east-1",
  "aws s3 rm s3://b/k --region us-east-1",
  "aws lambda invoke --function-name f out.json",
  "aws iam create-user --user-name u",
  "aws configure set region us-east-1",
  "aws --region us-east-1 guardduty list-detectors",
  "aws guardduty --region us-east-1 list-detectors",
  "aws guardduty",
];
for (const line of awsWritesWithProfile) ok(`G: ${line} is not auto-approved with an AWS profile`, awsRefused(line), shown(words(line), awsRun()));

const ALL_VERBS = ["get", "list", "describe"];
const syntheticOp = (verb: string) => (verb.includes("-") ? verb : `${verb}-things`);
const notAccepted: string[] = [];
const notRefused: string[] = [];
for (const [service, verbs] of AWS_AUTO_READ_VERBS) {
  for (const verb of verbs) if (awsReadOn(`aws ${service} ${syntheticOp(verb)}`) === null) notAccepted.push(`${service} ${verb}`);
  for (const verb of ALL_VERBS.filter((v) => !verbs.some((allowed) => allowed === v || allowed.startsWith(`${v}-`)))) {
    if (!awsRefused(`aws ${service} ${syntheticOp(verb)} --region us-east-1`)) notRefused.push(`${service} ${verb}`);
  }
}
ok("L: every allowlisted service and verb is auto-approved with an AWS profile", notAccepted.length === 0 && AWS_AUTO_READ_VERBS.size >= 30, notAccepted.join(", "));
ok("L: a get, list or describe verb a service does not list is refused with an AWS profile", notRefused.length === 0, notRefused.join(", "));
for (const line of ["aws codebuild list-projects", "aws kinesis list-streams", "aws redshift describe-clusters", "aws cognito-idp list-users", "aws athena get-query-execution", "aws glue get-databases"]) {
  ok(`L: ${line} is not on the allowlist, so it is refused with an AWS profile`, awsRefused(line) && String(shown(words(line), awsRun())).includes("not an auto-read"), shown(words(line), awsRun()));
}
ok("L: the allowlist also applies with no AWS profile, so an outfile read with an API key cannot auto-read", refused(words("aws geo-maps get-tile --tileset T --z 1 --x 1 --y 1 --key K /srv/agent/x")) && refused(words("aws codebuild list-projects")) && refused(words("aws iot-data get-thing-shadow --thing-name t /srv/agent/x")));
ok("L: a listed service still reads with no AWS profile", prefixOf(words("aws guardduty list-detectors --region us-east-1")) === "aws guardduty list-detectors");
ok("L: sts allows get-caller-identity and no other get", awsReadOn("aws sts get-caller-identity") === "aws sts get-caller-identity" && awsRefused("aws sts get-access-key-info --access-key-id x"));
for (const line of ["aws iam get-login-profile --user-name u", "aws cloudformation list-exports", "aws ssm describe-sessions --state Active", "aws kms get-parameters-for-import --key-id k"]) {
  ok(`L: ${line} is refused by the credential-like op name check`, awsRefused(line), shown(words(line), awsRun()));
}
for (const line of ["aws secretsmanager list-secrets --region us-east-1", "aws secretsmanager describe-secret --secret-id s", "aws secretsmanager list-secret-version-ids --secret-id s"]) {
  ok(`L: ${line} is metadata and is auto-approved`, awsReadOn(line) !== null, shown(words(line), awsRun()));
}
ok("L: secretsmanager get-secret-value stays refused", awsRefused("aws secretsmanager get-secret-value --secret-id s"));

const outfileReads = [
  "aws iot-data get-thing-shadow --thing-name t /abs/path",
  "aws appconfig get-configuration --application a --environment e --configuration c --client-id i /abs/path",
  "aws appconfigdata get-latest-configuration --configuration-token t /abs/path",
  "aws lakeformation get-work-unit-results --query-id q --work-unit-id 1 --work-unit-token t /abs/path",
  "aws location get-map-tile --map-name m --x 1 --y 1 --z 1 /abs/path",
  "aws geo-maps get-tile --tileset t --z 1 --x 1 --y 1 /abs/path",
  "aws omics get-read-set --sequence-store-id s --id i --part-number 1 /abs/path",
  "aws medical-imaging get-image-frame --datastore-id d --image-set-id i --image-frame-information imageFrameId=f /abs/path",
  "aws codeguruprofiler get-profile --profiling-group-name p /abs/path",
];
const mintingReads = [
  "aws lakeformation get-temporary-data-location-credentials --region us-east-1",
  "aws ssm get-access-token --access-request-id r --region us-east-1",
  "aws finspace-data get-programmatic-access-credentials --environment-id e --region us-east-1",
  "aws emr-containers get-managed-endpoint-session-credentials --endpoint-identifier e --region us-east-1",
  "aws codepipeline get-job-details --job-id j --region us-east-1",
  "aws athena get-session-endpoint --session-id s --region us-east-1",
  "aws redshift get-identity-center-auth-token --cluster-ids c --region us-east-1",
  "aws redshift-serverless get-identity-center-auth-token --workgroup-names w --region us-east-1",
  "aws license-manager get-access-token --token t --region us-east-1",
  "aws pca-connector-scep get-challenge-password --connector-arn a --region us-east-1",
  "aws cognito-idp list-user-pool-client-secrets --user-pool-id p --client-id c --region us-east-1",
  "aws ivs-realtime get-ingest-configuration --arn a --region us-east-1",
  "aws datazone get-iam-portal-login-url --domain-identifier d --region us-east-1",
  "aws emr get-persistent-app-ui-presigned-url --persistent-app-ui-id p --region us-east-1",
  "aws emr get-on-cluster-app-ui-presigned-url --cluster-id c --region us-east-1",
  "aws emr-serverless get-dashboard-for-job-run --application-id a --job-run-id j --region us-east-1",
];
for (const line of outfileReads) ok(`L: ${line} is refused with an AWS profile`, awsRefused(line), shown(words(line), awsRun()));
for (const line of mintingReads) ok(`L: ${line} is refused with an AWS profile`, awsRefused(line), shown(words(line), awsRun()));

const secretBearing = [
  "aws ec2 describe-vpn-connections --region us-east-1",
  "aws ec2 describe-bundle-tasks --region us-east-1",
  "aws ec2 describe-conversion-tasks --region us-east-1",
  "aws ec2 describe-launch-template-versions --launch-template-id l",
  "aws ec2 describe-spot-fleet-requests --region us-east-1",
  "aws ec2 describe-spot-instance-requests --region us-east-1",
  "aws iam list-virtual-mfa-devices --region us-east-1",
  "aws cloudfront list-distributions --region us-east-1",
  "aws cloudfront list-distributions-by-web-acl-id --web-acl-id w",
  "aws cloudfront get-distribution --id d",
  "aws cloudfront get-distribution-config --id d",
  "aws elbv2 describe-listeners --load-balancer-arn a",
  "aws elbv2 describe-rules --listener-arn a",
  "aws ssm list-commands --region us-east-1",
  "aws ssm describe-association --association-id a",
  "aws ssm describe-maintenance-window-tasks --window-id w",
  "aws rds describe-option-groups --region us-east-1",
  "aws rds describe-db-proxy-target-groups --db-proxy-name p",
  "aws bedrock get-guardrail --guardrail-identifier g",
  "aws bedrock get-evaluation-job --job-identifier j",
  "aws sns list-phone-numbers-opted-out --region us-east-1",
];
for (const line of secretBearing) ok(`L: ${line} is refused with and without an AWS profile`, awsRefused(line) && refused(words(line)), shown(words(line), awsRun()));
ok("L: the neighbours of those ops still auto-read", ["aws ec2 describe-instances", "aws elbv2 describe-load-balancers", "aws cloudfront list-invalidations --distribution-id d", "aws rds describe-db-instances", "aws rds describe-db-clusters", "aws wafv2 list-web-acls --scope REGIONAL", "aws ecs describe-services --cluster c --services s"].every((line) => awsReadOn(line) !== null));

const roleKeys = { credentials: ["AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"], profile: "workco" };
ok("L: 1Password AWS keys beside an AWS profile are refused", awsRefused("aws guardduty list-detectors --region us-east-1", roleKeys) && awsRefused("aws guardduty list-detectors", { credentials: ["AWS_ACCESS_KEY_ID"] }));
ok("L: any other --cred beside an AWS profile is refused too", awsRefused("aws guardduty list-detectors", { credentials: ["GH_TOKEN"] }));
ok("L: aws with only its own 1Password keys and no AWS profile is refused with a message that says why", String(shown(words("aws guardduty list-detectors"), { ...roleKeys, policyTrustsBare: true })).includes("only through an AWS profile"));
ok("L: --cli-auto-prompt is refused, abbreviated too, and --no-cli-auto-prompt is not", awsRefused("aws guardduty list-detectors --cli-auto-prompt") && awsRefused("aws guardduty list-detectors --cli-auto") && awsReadOn("aws guardduty list-detectors --no-cli-auto-prompt") === "aws guardduty list-detectors");

const notPrefix = [
  "flyio m",
  "flyio machine",
  "flyio machine exec",
  "flyio machine run",
  "flyio deploy",
  "flyio apps",
  "flyio secrets set",
  "gh pr",
  "gh pr create",
  "gh pr merge 1",
  "gh api repos/o/r",
  "gh issue",
  "git",
  "git push",
  "git tag v1",
  "git remote add x y",
  "git -C /srv/agent/x status",
  "git -c core.fsmonitor=/tmp/x status",
  "git statusx",
  "git stat",
  "rwx runs",
  "rwx runs start",
  "crunchy psql",
  "crunchy team",
  "nr-api corp-prd GRAPHQL-WRITE",
  "composio-api POST /tools/execute/GMAIL_SEND_EMAIL",
  "composio-api DELETE /x",
  "tailscale-api POST acl",
  "mise run x",
  "mise exec x",
  "tailscale ssh x",
];
for (const line of notPrefix) ok(`N: ${line} is not an auto-approved read`, refused(words(line)), shown(words(line)));

for (const argv0 of ["/usr/bin/git", "./git", "../git", "git/", "/tmp/gh", "g*t", "gi?"]) {
  ok(`B: argv0 ${argv0} is refused`, refused([argv0, "status"]), shown([argv0, "status"]));
}
ok("B: a quoted argv0 is refused", refused(['"git"', "status"]));
ok("B: an argv0 with a space is refused", refused(["git status"]));
for (const tool of ["docker", "kubectl", "npm", "bash", "sh", "python3", "cat", "ls", "curl", "ssh", "sudo", "rm", "echo", "psql", "kamal"]) {
  ok(`U: unknown tool ${tool} is refused`, refused([tool, "ps"]), shown([tool, "ps"]));
}
ok("B: an empty argv is refused", refused([]));
ok("B: an empty argv0 is refused", refused([""]));
ok("B: a root request is refused even for a read", refused(words("git status"), { root: true }) && refused(words("gh pr list"), { root: true }));
ok("B: a refusal explains itself", shown(words("git status"), { root: true }).includes("root"));

const FLY = { credentials: ["FLY_TOKEN"], profile: "workco", policyTrustsBare: true };
const fly = (line: string, over: Partial<ReadRequest> = {}) => prefixOf(words(line), { ...FLY, ...over });
const flyRefused = (line: string, over: Partial<ReadRequest> = {}) => refused(words(line), { ...FLY, ...over });
const flyWhy = (line: string) => shown(words(line), FLY);

const FLY_READS: [string, string][] = [
  ["flyio status -a app-prod", "flyio status"],
  ["flyio status -a app-prod --json", "flyio status"],
  ["flyio logs --app app-prod --no-tail", "flyio logs"],
  ["flyio logs -a app-prod --no-tail", "flyio logs"],
  ["flyio logs -a app-staging -n -j", "flyio logs"],
  ["flyio logs -a app-prod -n -m abc -r iad", "flyio logs"],
  ["flyio machines list --app app-prod --json", "flyio machines list"],
  ["flyio machine list -a app-prod -q", "flyio machine list"],
  ["flyio machines status m1 -a app-prod -d", "flyio machines status"],
  ["flyio machine status m1 --app app-staging --display-config", "flyio machine status"],
  ["flyio releases --app app-prod --json", "flyio releases"],
  ["flyio apps list -j", "flyio apps list"],
  ["flyio apps releases -a app-prod --image", "flyio apps releases"],
  ["flyio secrets list -a app-prod -j", "flyio secrets list"],
  ["flyio certs list -a app-prod", "flyio certs list"],
  ["flyio config show -a app-prod --yaml", "flyio config show"],
  ["flyio config validate -a app-prod --strict", "flyio config validate"],
  ["flyio services list -a app-prod", "flyio services"],
  ["flyio incidents list", "flyio incidents list"],
  ["flyio incidents list -j", "flyio incidents list"],
  ["flyio version", "flyio version"],
  ["flyio version -j", "flyio version"],
  ["flyio volumes list -a app-prod --all", "flyio volumes list"],
  ["flyio volumes show vol_1 -a app-prod -j", "flyio volumes show"],
  ["flyio volumes snapshots list vol_1 -a app-prod", "flyio volumes snapshots list"],
  ["flyio machine leases view m1 -a app-prod -j", "flyio machine leases view"],
  ["flyio ips list -a app-prod", "flyio ips list"],
  ["flyio ips private -a app-prod", "flyio ips private"],
  ["flyio checks list -a app-prod --check-name c", "flyio checks list"],
  ["flyio image show -a app-prod", "flyio image show"],
  ["flyio auth whoami -j", "flyio auth whoami"],
  ["flyio orgs list -j", "flyio orgs list"],
  ["flyio scale show -a app-prod", "flyio scale show"],
];
for (const [line, prefix] of FLY_READS) ok(`F: ${line} is auto-approved with FLY_TOKEN on workco`, fly(line) === prefix, flyWhy(line));
ok("F: flyio is accepted with no credentials too", prefixOf(words("flyio status -a app-prod")) === "flyio status");

const FLY_REFUSED: [string, string][] = [
  ["flyio logs -a app-prod", "streams forever"],
  ["flyio logs -a app-prod -j", "streams forever"],
  ["flyio logs -a app-prod --no-tail=false", "can turn the tail back on"],
  ["flyio logs -a app-prod --no-tail=true", "can turn the tail back on"],
  ["flyio logs -a app-prod --no-tail=true --no-tail=false", "can turn the tail back on"],
  ["flyio logs -a app-prod --no-tail=true --no-tail=0", "can turn the tail back on"],
  ["flyio logs -a app-prod --no-tail --no-tail=false", "can turn the tail back on"],
  ["flyio logs -a app-prod -m -n", "-m needs a value"],
  ["flyio logs -a app-prod --region -n", "--region needs a value"],
  ["flyio logs -a app-prod --machine --no-tail", "--machine needs a value"],
  ["flyio logs -a app-prod -r --no-tail", "-r needs a value"],
  ["flyio logs -a app-prod -n -m", "-m needs a value"],
  ["flyio logs -a --no-tail", "-a needs a value"],
  ["flyio checks list -a app-prod --check-name -j", "--check-name needs a value"],
  ["flyio status -a app-prod --watch", "--watch"],
  ["flyio status", "needs -a"],
  ["flyio logs --no-tail", "needs -a"],
  ["flyio machine status m1 -d", "needs -a"],
  ["flyio machines status m1 --display-config", "needs -a"],
  ["flyio machine leases view m1 -j", "needs -a"],
  ["flyio volumes show vol_1 -j", "needs -a"],
  ["flyio volumes snapshots list vol_1 --json", "needs -a"],
  ["flyio secrets list --json", "needs -a"],
  ["flyio config show", "needs -a"],
  ["flyio version upgrade", "not an allowlisted read prefix"],
  ["flyio version update", "not an allowlisted read prefix"],
  ["flyio version -j upgrade", "takes no argument"],
  ["flyio version upgrade -j", "not an allowlisted read prefix"],
  ["flyio dig", "not an allowlisted read prefix"],
  ["flyio ping", "not an allowlisted read prefix"],
  ["flyio dig -a app-prod x", "not an allowlisted read prefix"],
  ["flyio deploy", "not an allowlisted read prefix"],
  ["flyio restart -a app-prod", "not an allowlisted read prefix"],
  ["flyio secrets set A=b -a app-prod", "not an allowlisted read prefix"],
  ["flyio machine exec m1 ls -a app-prod", "not an allowlisted read prefix"],
  ["flyio ssh console -a app-prod", "ssh"],
  ["flyio tokens create", "tokens"],
  ["flyio auth token", "auth token"],
  ["flyio auth authenticated", "not an allowlisted read prefix"],
  ["flyio config env -a app-prod", "config env"],
  ["flyio certs check example.com -a app-prod", "not an allowlisted read prefix"],
  ["flyio machine leases clear m1 -a app-prod", "not an allowlisted read prefix"],
  ["flyio machines leases clear m1", "not an allowlisted read prefix"],
  ["flyio machine leases -a app-prod", "not an allowlisted read prefix"],
  ["flyio volumes snapshots create vol_1 -a app-prod", "not an allowlisted read prefix"],
  ["flyio services create", "not an auto-read subcommand"],
  ["flyio services", "not an auto-read subcommand"],
  ["flyio incidents", "not an allowlisted read prefix"],
  ["flyio incidents hosts", "not an allowlisted read prefix"],
  ["flyio logs -a app-prod --no-tail -c x", "-c"],
  ["flyio logs -a app-prod --no-tail --config x", "--config"],
  ["flyio logs -a app-prod --no-tail --config=x", "--config=x"],
  ["flyio logs -a app-prod --no-tail --conf=x", "--conf=x"],
  ["flyio logs -a app-prod --no-tail --c x", "--c"],
  ["flyio logs -a app-prod --no-tail -t x", "-t"],
  ["flyio logs -a app-prod --no-tail --access-token x", "--access-token"],
  ["flyio logs -a app-prod --no-tail --access-token=x", "--access-token=x"],
  ["flyio logs -a app-prod --no-tail --acc x", "--acc"],
  ["flyio logs -a app-prod --no-tail --debug", "--debug"],
  ["flyio logs -a app-prod --no-tail --deb", "--deb"],
  ["flyio logs -a app-prod --no-tail --verbose", "--verbose"],
  ["flyio config show -a app-prod --local", "--local"],
  ["flyio config show -a app-prod --toml --out /tmp/x", "--out"],
  ["flyio apps list -o other", "-o"],
  ["flyio apps list --org other", "--org"],
  ["flyio apps list --org=other", "--org=other"],
  ["flyio incidents list --org other", "--org"],
  ["flyio logs -a app-prod --no-tail -- -c x", "--"],
  ["flyio logs -a app-prod --no-tail --filter file:///etc/passwd", "reads a local file"],
  ["flyio logs --no-tail -a other", "other"],
  ["flyio logs --no-tail --app other", "other"],
  ["flyio logs --no-tail --app=other", "other"],
  ["flyio logs --no-tail -a app-prod -a other", "other"],
  ["flyio logs --no-tail -a app-staging2", "app-staging2"],
  ["flyio logs --no-tail --app=", "is not app-prod"],
  ["flyio logs --no-tail -a", "-a needs a value"],
  ["flyio logs -na other", "-na"],
  ["flyio logs -aother --no-tail", "-aother"],
  ["flyio logs --no-tail -a=other", "-a=other"],
  ["flyio logs --no-tail -ja other", "-ja"],
  ["flyio logs -nct x", "-nct"],
];
for (const [line, why] of FLY_REFUSED) ok(`F: ${line} is refused (${why})`, flyRefused(line) && flyWhy(line).includes(why), flyWhy(line));
ok("F: flyio logs --no-tail --config=x is refused by its option, not only by the bare-form check", flyWhy("flyio logs -a app-prod --no-tail --config=x").includes("writes, executes or redirects"));
ok("F: the wrapper's tier-1 dig and ping stay out because they start the flyctl agent and a WireGuard tunnel", ["flyio dig", "flyio ping"].every((line) => flyRefused(line)));
ok("F: flyio refuses another profile", flyRefused("flyio status -a app-prod", { profile: "personal" }) && flyRefused("flyio status -a app-prod", { profile: undefined }));
ok("F: flyio refuses an extra credential", flyRefused("flyio status -a app-prod", { credentials: ["FLY_TOKEN", "GH_TOKEN"] }) && flyRefused("flyio status -a app-prod", { credentials: ["GH_TOKEN"] }));
ok("F: flyio refuses when the policy does not trust the bare read", flyRefused("flyio status -a app-prod", { policyTrustsBare: false }));
ok("F: flyio refuses an AWS profile", flyRefused("flyio status -a app-prod", { awsProfile: "corp-prd-ro" }));
ok("F: flyio refuses a root request", flyRefused("flyio status -a app-prod", { root: true }));

ok("O: badger -o text is auto-approved, as faults get uses it", prefixOf(words("badger faults get --project-id 1 --id 2 -o text"), requestFor("badger")) === "badger faults get");
ok("O: badger -o json is auto-approved", prefixOf(words("badger faults notices --project-id 1 --id 2 -o json"), requestFor("badger")) === "badger faults notices");
ok("O: badger --output json, --output=json, -o table and --output=table are auto-approved", ["--output json", "--output=json", "-o table", "--output=table"].every((o) => prefixOf(words(`badger faults list --project-id 1 ${o}`), requestFor("badger")) === "badger faults list"));
for (const o of ["-o /tmp/x", "-o yaml", "-o JSON", "-o", "--output=yaml", "--output=/tmp/x", "--output /tmp/x", "--output=", "--out=json", "--outfile json", "-ojson", "-o=json", "-o json -o /tmp/x", "-o /tmp/x -o json", "--output json --output=yaml"]) {
  ok(`O: badger ${o} is refused`, refused(words(`badger faults notices --project-id 1 --id 2 ${o}`), requestFor("badger")), shown(words(`badger faults notices --project-id 1 --id 2 ${o}`), requestFor("badger")));
}
ok("O: badger keeps refusing --endpoint, --api-key and --config beside -o json", ["--endpoint=https://x", "--api-key x", "--config /tmp/x"].every((o) => refused(words(`badger faults list -o json ${o}`), requestFor("badger"))));
ok("O: -o json is not a format for any other tool", ["crunchy logs x -o json", "gh pr list -o json", "git diff -o json", "flyio apps list -o json"].every((line) => refused(words(line), line.startsWith("flyio") ? FLY : undefined)));
ok("O: only badger carries an output format list", [...READ_TOOLS].filter(([, r]) => r.outputFormats).map(([t]) => t).join() === "badger");

const EXPECTED = 823;
console.log(`\n${n} assertions executed (expected ${EXPECTED}), ${failed} failed`);
if (n !== EXPECTED) {
  console.log("HARNESS DEFECT: assertion count mismatch — this run did not do what it claims");
  process.exit(2);
}
process.exit(failed ? 1 : 0);
