import { AWS_CREDENTIAL_NAMES } from "./aws.js";
import { isolationMode, runnerIsolation } from "./isolation.js";
import { SITE } from "./site.js";
import { allowAlwaysPattern, allowAlwaysTokens, allowRuleRefusal, runtimeArgv0Error, type PolicyEngine } from "./policy.js";

export interface ReadRequest {
  /** The request's own --cred names. The AWS keys an awsProfile injects are implied, not listed. */
  credentials?: readonly string[];
  profile?: string;
  awsProfile?: string;
  root?: boolean;
  policyTrustsBare?: boolean;
}

export type ReadClass = { prefix: string } | { refused: string };

interface ToolRule {
  why: string;
  refuse?: boolean;
  creds?: readonly string[];
  profiles?: readonly string[];
  long?: readonly string[];
  start?: readonly string[];
  short?: string;
  outputIsFormat?: boolean;
  outputFormats?: readonly string[];
  /** Go's `flag` package: `-name` and `-name=v` are long options, not short clusters. */
  singleDashLong?: boolean;
}

interface OptionSet {
  long: readonly string[];
  start: readonly string[];
  short: string;
  singleDashLong?: boolean;
}

const COMMON_OPTIONS: OptionSet = { long: [], start: ["out"], short: "o" };

const AWS_REFUSED_LONG = [
  "endpoint-url",
  "profile",
  "debug",
  "ca-bundle",
  "no-verify-ssl",
  "cli-input-json",
  "cli-input-yaml",
  "generate-cli-skeleton",
  "cli-auto-prompt",
];

export const AWS_AUTO_READ_VERBS: ReadonlyMap<string, readonly string[]> = new Map([
  ["s3api", ["list", "get"]],
  ["ssm", ["describe", "list"]],
  ["bedrock", ["list", "get"]],
  ["cloudwatch", ["list", "get", "describe"]],
  ["rds", ["describe", "list"]],
  ["eks", ["list", "describe"]],
  ["ec2", ["describe"]],
  ["sts", ["get-caller-identity"]],
  ["iam", ["list", "get"]],
  ["guardduty", ["list", "get", "describe"]],
  ["ecr", ["describe", "list", "batch-get-image", "get-download-url-for-layer"]],
  ["cloudfront", ["list", "get", "describe"]],
  ["secretsmanager", ["list", "describe"]],
  ["pi", ["describe", "list", "get"]],
  ["ce", ["get", "list", "describe"]],
  ["logs", ["describe", "list", "get"]],
  ["acm", ["describe", "list", "get"]],
  ["elbv2", ["describe"]],
  ["elb", ["describe"]],
  ["ecs", ["list", "describe"]],
  ["autoscaling", ["describe"]],
  ["elasticache", ["describe", "list"]],
  ["route53", ["list", "get"]],
  ["sqs", ["list", "get"]],
  ["sns", ["list", "get"]],
  ["cloudformation", ["describe", "list", "get"]],
  ["kms", ["list", "describe", "get"]],
  ["lambda", ["list"]],
  ["dynamodb", ["describe", "list"]],
  ["organizations", ["describe", "list"]],
  ["cloudtrail", ["describe", "list", "get"]],
  ["wafv2", ["list", "get", "describe"]],
]);

const AWS_REVIEWED_NAMES = ["secretsmanager list-secrets", "secretsmanager describe-secret", "secretsmanager list-secret-version-ids", "ecr get-download-url-for-layer"];

const AWS_SENSITIVE_OP_NAME = /credential|token|password|secret|presign|login|-url|session|challenge|auth|ingest|job-details|export/;

// The work profile and Fly apps come from config/site.json (src/site.ts).
const WORK: readonly string[] = SITE.workProfile ? [SITE.workProfile] : [];

export const READ_TOOLS: ReadonlyMap<string, ToolRule> = new Map<string, ToolRule>([
  ["git", {
    why: "repo config the agent controls (core.fsmonitor, diff.external, textconv, credential helpers) would run planted code with the injected token",
    long: [
      "ext-diff", "textconv", "exec-path", "exec", "upload-pack", "receive-pack", "config", "config-env",
      "git-dir", "work-tree", "namespace", "super-prefix", "no-index", "contents", "template", "set-upstream",
    ],
    short: "c",
  }],
  ["gh", {
    why: "root-owned /usr/bin/gh; built-in commands cannot be aliased or shadowed; runs with an empty HOME and GH_CONFIG_DIR",
    creds: ["GH_TOKEN"],
    profiles: ["personal", ...WORK, "oss"],
    long: ["web", "hostname", "browser"],
    short: "w",
  }],
  ["crunchy", {
    why: "root-owned wrapper over a root-owned cb; runs with an empty HOME",
    creds: ["CB_API_KEY"],
    profiles: WORK,
  }],
  ["badger", {
    why: "root-owned wrapper over a root-owned hb; --endpoint, --api-key and --config would redirect or replace the token",
    creds: ["HONEYBADGER_AUTH_TOKEN"],
    profiles: WORK,
    long: ["endpoint", "api-key", "config"],
    outputFormats: ["json", "table", "text"],
  }],
  ["tailscale-api", {
    why: "root-owned wrapper pinned to api.tailscale.com; a GET takes no body",
    creds: ["TS_OAUTH_CLIENT_ID", "TS_OAUTH_SECRET"],
    profiles: ["personal"],
    long: ["if-match", "content-type"],
    start: ["data"],
    short: "d",
  }],
  ["composio-api", {
    why: "root-owned wrapper pinned to backend.composio.dev",
    creds: ["COMPOSIO_API_KEY"],
  }],
  ["tailscale", {
    why: "uses no injected credential",
    long: ["web", "listen", "browser"],
    singleDashLong: true,
  }],
  ["mise", {
    why: "runs code from project config (tasks, hooks, env templates)",
    long: ["cd", "env"],
    short: "CE",
  }],
  ["aws", {
    why: "with an AWS profile the run always gets the isolated runner (AWS_CONFIG_FILE and AWS_SHARED_CREDENTIALS_FILE are /dev/null, HOME is an empty dir); only allowlisted services and verbs are read",
    long: AWS_REFUSED_LONG,
    outputIsFormat: true,
  }],
  ["flyio", {
    why: "root-owned wrapper over a root-owned flyctl; credentialed runs get FLY_CONFIG_DIR=<runner home>/.fly, so the read-only HOME does not matter; an explicit subcommand list, and every app-scoped read has to name an app from the site config with -a/--app",
    creds: ["FLY_TOKEN"],
    profiles: WORK,
    long: ["config", "access-token", "debug", "verbose", "watch", "local", "org"],
    short: "ct",
  }],
  ["rwx", { refuse: true, why: "/usr/local/bin/rwx is owned by agent (0775): running it is code execution the agent chose, as the runner" }],
  ["gog", { refuse: true, why: "/usr/local/bin/gog is owned by agent and needs account config in HOME" }],
  ["himalaya", { refuse: true, why: "/usr/local/bin/himalaya is owned by agent and needs account config in HOME" }],
  ["spark", { refuse: true, why: "binary, ownership and config needs are not established" }],
  ["composio", { refuse: true, why: "third-party CLI that keeps its key and schema cache in HOME" }],
  ["op", { refuse: true, why: "every op subcommand can print a secret" }],
]);

interface NeverPath {
  path: readonly string[];
  why: string;
}

const REVEALS_SECRET = "prints a secret";

const NEVER_PATHS: readonly NeverPath[] = [
  { path: ["op"], why: REVEALS_SECRET },
  { path: ["flyio", "ssh"], why: "mints credentials or opens a shell" },
  { path: ["flyio", "tokens"], why: "mints credentials" },
  { path: ["flyio", "auth", "token"], why: REVEALS_SECRET },
];

const AWS_SECRET_OPS = [
  "get-secret-value",
  "batch-get-secret-value",
  "get-parameter",
  "decrypt",
  "get-session-token",
  "assume-role",
  "get-federation-token",
  "get-login-password",
  "get-authorization-token",
  "get-credentials",
  "get-role-credentials",
  "get-token",
  "get-credential-report",
  "get-account-authorization-details",
  "get-cluster-credentials",
  "get-instance-access",
  "get-password-data",
  "get-web-identity-token",
  "get-delegated-access-token",
  "get-api-key",
  "list-api-keys",
  "get-connection",
  "list-functions",
  "describe-task-definition",
  "describe-user-pool-client",
  "describe-chap-credentials",
  "get-compute-access",
  "get-compute-auth-token",
  "get-stream-key",
  "get-resource-api-key",
  "get-resource-oauth2-token",
  "get-workload-access-token",
  "describe-instance-attribute",
  "get-launch-template-data",
  "get-console-output",
  "get-command-invocation",
  "describe-configuration-settings",
  "describe-job-definitions",
  "get-ice-server-config",
  "get-environment-credentials",
  "get-temporary-glue-",
  "get-data-access",
  "get-cluster-session-credentials",
  "get-job-output",
  "get-snapshot-block",
  "get-media",
  "generate-db-auth-token",
  "s3api get-object",
  "lambda get-function",
  "lightsail get-",
  "cognito-identity get-",
  "rds describe-db-recommendations",
  "rds describe-db-proxy-target-groups",
  "rds describe-option-groups",
  "bedrock get-automated-reasoning-policy",
  "bedrock list-automated-reasoning-policy-test",
  "bedrock get-evaluation-job",
  "bedrock get-guardrail",
  "bedrock get-custom-model",
  "bedrock get-model-customization-job",
  "bedrock get-model-invocation-job",
  "bedrock list-model-invocation-jobs",
  "cloudfront list-distributions",
  "cloudfront get-distribution",
  "ec2 describe-vpn-connections",
  "ec2 describe-bundle-tasks",
  "ec2 describe-conversion-tasks",
  "ec2 describe-launch-template-versions",
  "ec2 describe-spot-fleet-requests",
  "ec2 describe-spot-instance-requests",
  "elbv2 describe-listeners",
  "elbv2 describe-rules",
  "iam list-virtual-mfa-devices",
  "ssm describe-association",
  "ssm describe-maintenance-window-execution-task-invocations",
  "ssm describe-maintenance-window-tasks",
  "ssm list-association-versions",
  "ssm list-commands",
  "sns list-origination-numbers",
  "sns list-sms-sandbox-phone-numbers",
  "sns list-phone-numbers-opted-out",
  "rds describe-tenant-databases",
  "eks describe-eks-anywhere-subscription",
  "eks list-eks-anywhere-subscriptions",
  "ec2 describe-import-image-tasks",
  "ec2 describe-import-snapshot-tasks",
  "ec2 describe-instance-sql-ha",
  "ec2 describe-verified-access-trust-providers",
  "ecs describe-daemon-task-definition",
  "ecs describe-express-gateway-service",
  "ecs describe-service-revisions",
  "amplify get-app",
  "amplify list-apps",
  "amplify list-branches",
  "amplify get-branch",
  "ssm list-command-invocations",
  "lambda list-versions-by-function",
  "apprunner describe-service",
  "ecs describe-tasks",
  "sagemaker describe-training-job",
];
const AWS_SECRET_OP_PATTERN = /^get-.*-embed-url$/;

const AWS_OUTFILE_OPS = [
  "apigateway get-export",
  "apigateway get-sdk",
  "appsync get-introspection-schema",
  "codeartifact get-package-version-asset",
  "mediastore-data get-object",
  "kinesis-video-archived-media get-clip",
  "kinesis-video-archived-media get-media-for-fragment-list",
];

const FLY_READ_PATHS: readonly (readonly string[])[] = [
  ["status"],
  ["logs"],
  ["releases"],
  ["services", "list"],
  ["incidents", "list"],
  ["version"],
  ["apps", "list"],
  ["apps", "releases"],
  ["machine", "list"],
  ["machine", "status"],
  ["machine", "leases", "view"],
  ["machines", "list"],
  ["machines", "status"],
  ["machines", "leases", "view"],
  ["secrets", "list"],
  ["config", "show"],
  ["config", "validate"],
  ["volumes", "list"],
  ["volumes", "show"],
  ["volumes", "snapshots", "list"],
  ["certs", "list"],
  ["ips", "list"],
  ["ips", "private"],
  ["checks", "list"],
  ["image", "show"],
  ["auth", "whoami"],
  ["orgs", "list"],
  ["scale", "show"],
];

const FLY_APPS = SITE.flyApps;
const FLY_NO_TAIL = ["-n", "--no-tail"];
const FLY_LEAVES = ["version"];
const FLY_UNPINNED = ["version", "apps list", "orgs list", "auth whoami", "incidents list"];
const FLY_VALUE_FLAGS = ["-a", "--app", "-m", "--machine", "-r", "--region", "--org", "--check-name", "--rate"];

const AWS_EMPTY_DIR = "/isolated";
const AWS_ISOLATION_ENV = [`HOME=${AWS_EMPTY_DIR}`, "AWS_CONFIG_FILE=/dev/null", "AWS_SHARED_CREDENTIALS_FILE=/dev/null"];


const GIT_BRANCH_LIST_FLAGS = ["--list", "-l", "--contains", "--no-contains", "--merged", "--no-merged", "--points-at"];
const GIT_BRANCH_WRITE_LONG = [
  "delete", "move", "copy", "force", "set-upstream-to", "unset-upstream", "edit-description", "track", "no-track", "create-reflog",
];
const GIT_BRANCH_WRITE_SHORT = "dDmMcCfut";

function literalsOf(argv: readonly string[]): string[] {
  const out: string[] = [];
  for (const token of argv.slice(1)) {
    if (token.startsWith("-")) break;
    out.push(token);
  }
  return out;
}

function startsWithPath(literals: readonly string[], path: readonly string[]): boolean {
  return path.slice(1).every((token, i) => literals[i] === token);
}

function hasConfigEnv(literals: readonly string[]): boolean {
  return literals.some((token, i) => token === "config" && literals[i + 1] === "env");
}

function optionRefused(token: string, options: OptionSet): boolean {
  if (token.startsWith("--") || (options.singleDashLong && token.length > 1 && token.startsWith("-"))) {
    const name = token.replace(/^--?/, "").split("=")[0]!;
    return options.long.some((danger) => danger.startsWith(name)) || options.start.some((start) => name.startsWith(start));
  }
  return token.length > 1 && token.startsWith("-") && [...token.slice(1)].some((c) => options.short.includes(c));
}

function withoutFormatOutput(argv: readonly string[], formats: readonly string[]): string[] {
  const out: string[] = [];
  for (let i = 0; i < argv.length; i++) {
    const token = argv[i]!;
    if (token === "--") return [...out, ...argv.slice(i)];
    const value = token === "-o" || token === "--output" ? argv[i + 1] : token.startsWith("--output=") ? token.slice("--output=".length) : undefined;
    if (value === undefined || !formats.includes(value)) out.push(token);
    else if (token === "-o" || token === "--output") i++;
  }
  return out;
}

function firstRefusedOption(argv: readonly string[], options: OptionSet): string | null {
  for (const token of argv.slice(1)) {
    if (token === "--") return null;
    if (optionRefused(token, options)) return token;
  }
  return null;
}

function ruleOptions(rule: ToolRule): OptionSet {
  const common = rule.outputIsFormat ? { start: [], short: "" } : COMMON_OPTIONS;
  return {
    long: rule.long ?? [],
    start: [...common.start, ...(rule.start ?? [])],
    short: common.short + (rule.short ?? ""),
    singleDashLong: rule.singleDashLong,
  };
}

export function optionFreeArgv(argv: readonly string[]): string[] {
  const out: string[] = [];
  let positional = false;
  for (const token of argv) {
    if (!positional && token === "--") positional = true;
    else if (positional || !token.startsWith("-")) out.push(token);
  }
  return out;
}

function appPinnedArgv(argv: readonly string[]): string[] {
  const out: string[] = [];
  for (let i = 0; i < argv.length; i++) {
    const token = argv[i]!;
    if (token === "-a" || token === "--app") {
      out.push("-a", argv[++i] ?? "");
    } else if (token.startsWith("--app=")) {
      out.push("-a", token.slice("--app=".length));
    } else if (!token.startsWith("-")) {
      out.push(token);
    }
  }
  return out;
}

function gitBranchRefusal(argv: readonly string[], prefixLength: number): string | null {
  const rest = argv.slice(prefixLength);
  for (const token of rest) {
    if (token === "--") break;
    if (optionRefused(token, { long: GIT_BRANCH_WRITE_LONG, start: [], short: GIT_BRANCH_WRITE_SHORT })) return `git branch option ${token} changes refs`;
  }
  const listing = rest.some((token) => GIT_BRANCH_LIST_FLAGS.some((flag) => token === flag || token.startsWith(`${flag}=`)));
  if (!listing && rest.some((token) => !token.startsWith("-"))) return "git branch <name> creates a ref";
  return null;
}

function gitFetchRefusal(argv: readonly string[], prefixLength: number): string | null {
  const refspec = argv.slice(prefixLength).find((token) => !token.startsWith("-") && token.includes(":"));
  return refspec ? `git fetch ${refspec} is a refspec or URL, not a plain remote name` : null;
}

function ghRepoRefusal(argv: readonly string[]): string | null {
  if (argv.some((token) => token.includes("://"))) return "gh argument names a URL and its host";
  const hostQualified = argv.some((token, i) => {
    const value =
      token === "-R" || token === "--repo" ? argv[i + 1]
      : token.startsWith("--repo=") ? token.slice("--repo=".length)
      : token.startsWith("-R") ? token.slice(2)
      : undefined;
    return value !== undefined && value.split("/").length !== 2;
  });
  if (hostQualified) return "gh --repo is not OWNER/REPO";
  const hostPath = argv.slice(1).find((token) => !token.startsWith("-") && token.split("/").length > 2);
  return hostPath ? `gh argument ${hostPath} may name another host` : null;
}

function awsOpListed(list: readonly string[], literals: readonly string[]): boolean {
  const [service, op] = literals;
  if (service === undefined || op === undefined) return false;
  return list.some((listed) => (listed.includes(" ") ? `${service} ${op}`.startsWith(listed) : op.startsWith(listed)));
}

function awsSecretOp(literals: readonly string[]): boolean {
  const op = literals[1];
  return (op !== undefined && AWS_SECRET_OP_PATTERN.test(op)) || awsOpListed(AWS_SECRET_OPS, literals);
}

export function awsAllowlistRefusal(service: string, op: string): string | null {
  const verbs = AWS_AUTO_READ_VERBS.get(service);
  if (!verbs) return `aws ${service} is not an auto-read service`;
  if (!verbs.some((verb) => op === verb || op.startsWith(`${verb}-`))) return `aws ${service} ${op} is not an auto-read verb for ${service}`;
  if (AWS_SENSITIVE_OP_NAME.test(op) && !AWS_REVIEWED_NAMES.includes(`${service} ${op}`)) return `aws ${service} ${op} has a credential-like name`;
  return null;
}

function awsProfileRefusal(req: ReadRequest): string | null {
  const own = req.credentials ?? [];
  if (own.length) return `aws with an AWS profile takes no other credentials, not ${own.join(", ")}`;
  const { env } = runnerIsolation("aws", AWS_EMPTY_DIR, isolationMode(own.length, AWS_CREDENTIAL_NAMES.length, false), "/");
  if (!AWS_ISOLATION_ENV.every((entry) => env.includes(entry))) return "an AWS profile run is not isolated from AWS config files";
  if (req.policyTrustsBare !== true) return "policy does not allow aws with these credentials without options";
  return null;
}

function credentialsRefusal(argv0: string, rule: ToolRule, req: ReadRequest): string | null {
  if (req.awsProfile) return argv0 === "aws" ? awsProfileRefusal(req) : "an AWS profile is never auto-approved for a non-aws read";
  const requested = req.credentials ?? [];
  if (requested.length === 0) return null;
  if (argv0 === "aws") return "aws takes credentials only through an AWS profile";
  const allowed = rule.creds ?? [];
  if (allowed.length === 0) return `${argv0} with credentials: ${rule.why}`;
  const extra = requested.filter((name) => !allowed.includes(name));
  if (extra.length) return `${argv0} may only carry ${allowed.join(", ")}, not ${extra.join(", ")}`;
  if (rule.profiles && !(req.profile !== undefined && rule.profiles.includes(req.profile))) {
    return rule.profiles.length ? `${argv0} credentials are only trusted for profiles ${rule.profiles.join(", ")}` : `${argv0} credentials are trusted for no profile: config/site.json sets no work profile`;
  }
  if (req.policyTrustsBare !== true) return `policy does not allow ${argv0} with these credentials without options`;
  return null;
}

function flyRefusal(argv: readonly string[], literals: readonly string[]): string | null {
  const path = FLY_READ_PATHS.find((p) => p.every((word, i) => literals[i] === word));
  if (!path) return `${["flyio", ...literals].join(" ")} is not an auto-read subcommand`;
  if (FLY_LEAVES.includes(path.join(" ")) && argv.slice(1 + path.length).some((token) => !token.startsWith("-"))) return `flyio ${path.join(" ")} takes no argument; a word after it is a subcommand such as upgrade`;
  const options = argv.slice(1);
  if (options.includes("--")) return "flyio -- hides what follows from option checks";
  const cluster = options.find((token) => /^-[^-]./.test(token));
  if (cluster) return `flyio option ${cluster} is a short-option cluster or attached value; the wrapper's app pin does not read it`;
  const apps: string[] = [];
  for (let i = 0; i < options.length; i++) {
    const token = options[i]!;
    if (token.startsWith("--no-tail=")) return `flyio ${token} can turn the tail back on`;
    if (token.startsWith("--app=")) apps.push(token.slice("--app=".length));
    if (!FLY_VALUE_FLAGS.includes(token)) continue;
    const value = options[i + 1];
    if (value === undefined || value.startsWith("-")) return `flyio ${token} needs a value that does not start with -, which flyctl would read as its own option`;
    if (token === "-a" || token === "--app") apps.push(value);
  }
  const stray = apps.find((app) => !FLY_APPS.includes(app));
  if (stray !== undefined) return FLY_APPS.length ? `flyio app ${stray} is not ${FLY_APPS.join(" or ")}` : `flyio app ${stray} is not allowed: config/site.json lists no Fly apps`;
  if (apps.length === 0 && !FLY_UNPINNED.includes(path.join(" "))) return `flyio ${path.join(" ")} needs -a ${FLY_APPS.join(" or -a ") || "<an app from config/site.json>"}; without it flyctl resolves the app from an id`;
  if (path[0] === "logs" && !options.some((token) => FLY_NO_TAIL.includes(token))) return "flyio logs without --no-tail streams forever";
  return null;
}

function toolRefusal(argv: readonly string[], tokens: readonly string[], literals: readonly string[]): string | null {
  const argv0 = argv[0]!;
  if (argv0 === "flyio") return flyRefusal(argv, literals);
  if (argv0 === "git") {
    if (tokens[1] === "branch") return gitBranchRefusal(argv, tokens.length);
    if (tokens[1] === "fetch") return gitFetchRefusal(argv, tokens.length);
  }
  if (argv0 === "gh") return ghRepoRefusal(argv);
  if (argv0 === "composio-api" && tokens[1] === "GET") {
    const body = firstRefusedOption(argv, { long: [], start: ["data"], short: "d" });
    return body ? `option ${body} sends a body with a GET` : null;
  }
  return null;
}

export function readOnlyReason(argv: readonly string[], req: ReadRequest = {}): ReadClass {
  const refuse = (refused: string): ReadClass => ({ refused });
  if (req.root) return refuse("a root request is never auto-approved");
  if (argv.length === 0 || !argv[0]) return refuse("empty argv");
  const argv0 = argv[0];
  const pathError = runtimeArgv0Error(argv0);
  if (pathError) return refuse(pathError);

  const literals = literalsOf(argv);
  const never = NEVER_PATHS.find((n) => n.path[0] === argv0 && startsWithPath(literals, n.path));
  if (never) return refuse(`${never.path.join(" ")} ${never.why}`);
  if (hasConfigEnv(literals)) return refuse("config env prints environment values");
  if (argv0 === "aws" && awsSecretOp(literals)) return refuse(`aws ${literals.join(" ")} returns a secret or mints credentials`);
  if (argv0 === "aws" && awsOpListed(AWS_OUTFILE_OPS, literals)) return refuse(`aws ${literals.join(" ")} writes a local file`);
  if (argv.some((token) => token.includes("file://") || token.includes("fileb://"))) {
    return refuse("an argument reads a local file");
  }

  const tokens = allowAlwaysTokens(argv);
  if (!tokens) return refuse(`${[argv0, ...literals].join(" ")} is not an allowlisted read prefix`);
  const rule = READ_TOOLS.get(argv0);
  if (!rule) return refuse(`${argv0} has no auto-approve decision`);
  const awsListed = argv0 === "aws" ? awsAllowlistRefusal(tokens[1]!, tokens[2]!) : null;
  if (awsListed) return refuse(awsListed);
  const allowRule = allowAlwaysPattern(argv);
  const ruleRefusal = allowRule ? allowRuleRefusal(allowRule) : "no Allow Always rule";
  if (ruleRefusal) return refuse(`Allow Always would refuse this: ${ruleRefusal}`);

  if (rule.refuse) return refuse(`${argv0} is never auto-approved: ${rule.why}`);
  const credentialRefusal = credentialsRefusal(argv0, rule, req);
  if (credentialRefusal) return refuse(credentialRefusal);
  const checked = rule.outputFormats ? withoutFormatOutput(argv, rule.outputFormats) : argv;
  const option = firstRefusedOption(checked, ruleOptions(rule));
  if (option) return refuse(`option ${option} writes, executes or redirects`);
  const extra = toolRefusal(argv, tokens, literals);
  if (extra) return refuse(extra);
  return { prefix: tokens.join(" ") };
}

type AutoReadPolicy = Pick<PolicyEngine, "autoApproveReads" | "askFromDefault" | "fileAction" | "evaluateAwsProfile">;

export function autoReadFor(policy: AutoReadPolicy, argv: readonly string[], req: ReadRequest = {}): ReadClass {
  if (!policy.autoApproveReads()) return { refused: "autoApproveReads is off" };
  if (!policy.askFromDefault(argv)) return { refused: "an explicit policy rule decided this, not default: ask" };
  if (req.awsProfile && policy.evaluateAwsProfile(req.awsProfile) !== "allow") return { refused: `AWS profile ${req.awsProfile} is not allow-tier` };
  const requested = [...(req.credentials ?? []), ...(req.awsProfile ? AWS_CREDENTIAL_NAMES : [])];
  const bareForms = [optionFreeArgv(argv), ...(argv[0] === "flyio" ? [appPinnedArgv(argv)] : [])];
  const policyTrustsBare =
    requested.length === 0 || bareForms.some((bare) => policy.fileAction(bare, { credentials: requested, profile: req.profile }) === "allow");
  return readOnlyReason(argv, { ...req, policyTrustsBare });
}
