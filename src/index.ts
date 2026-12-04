// the-broker — host-native credential broker (Phase 3 MVP).
//
// The agent (agent) POSTs /exec over a unix socket it can connect to but whose
// owner's secrets it can't read. The broker (running as nate) evaluates policy,
// fetches credentials from 1Password per profile, runs the command AS nate with
// creds injected per-process, audits, and returns the result.
//
// NOT YET WIRED (later phases): approval channels (tmux popup + Discord — Phase
// 5; until then an "ask" decision is denied with a clear message), autonomous
// posture/queue (Phase 6), AWS STS, MCP OAuth.
import "./loadenv.js"; // MUST be first — populates process.env before op.ts's import-time profile scan
import { setDefaultResultOrder } from "node:dns";
import { RequestIds } from "./requestid.js";
import { performance } from "node:perf_hooks";
import { createServer, type IncomingMessage, type ServerResponse } from "node:http";
import * as fs from "node:fs";
import * as path from "node:path";
import * as crypto from "node:crypto";
import { decideExec, execConsultsGrant, type ExecGate } from "./execdecision.js";
import { autoReadFor } from "./readclass.js";
import { siteSummary } from "./site.js";
import { PolicyEngine, commitAllowAlways } from "./policy.js";
import {
  listProfiles as listAwsProfiles,
  resolveProfile as resolveAwsProfile,
  resolveSsoSession,
  listSsoSessions,
  ssoLogin,
  mintFor as mintAwsCreds,
  flushCache as flushAwsCache,
  AwsError,
  AWS_CREDENTIAL_NAMES,
  type ResolvedProfile as ResolvedAwsProfile,
} from "./aws.js";
import { resolveDest, checkWritePath, parseAllowRoots, renderDiff, commandTouchesBoundary } from "./writeguard.js";
import { HostExec, ensureEmptyCwd } from "./hostexec.js";
import { PaneApproval } from "./paneapproval.js";
import { repeatAsks } from "./repeatasks.js";
import { GrantStore, GRANT_WRITE_REFUSED, execSocketRefusal, grantScopePhrase, validCredList, type Grant } from "./grants.js";
import { AuditLogger, argvAudit, commandAuditResult } from "./audit.js";
import { ModeManager } from "./modes.js";
import { allowAlwaysRefusedMessage, annotateAllowAlways, type ApprovalRequest, type ApprovalResult, type QueueControl } from "./approval.js";
import { AlertStore, DeviceCodes, alertPeer, callerKey, type AlertControl } from "./alerts.js";
import { QUEUE_MAX_PENDING, QUEUE_TTL_DEFAULT_MS, Queue } from "./queue.js";
import { AskStore, ASK_TTL_DEFAULT_MS } from "./asks.js";
import { handleAsk, isAskRoute } from "./askhttp.js";
import { askFilerUnits, resolveFiler } from "./askfiler.js";
import { assignSessionAudit, loadExpectedUids, processAlive, readUptimeTicks, requestAudit as sessionAudit, sanitizeHerdrPane, SessionTracker, sessionPinAlive, unverifiedSession, type ResolvedSession, type SessionAudit } from "./session.js";
import { SUDO_WRAPPER, sudoRequestError, sudoGate, parseResolvedArgv, resolvedPolicyForms, execControlCharError, execIntakeError } from "./sudo.js";
import {
  readEnvironment,
  opStatus,
  OpError,
  listProfiles,
  getProfile,
  type Profile,
} from "./op.js";

// This host has ULA IPv6 addresses (router advertisements + tailscale) but NO
// default IPv6 route, so anything that picks an AAAA record cannot connect.
// Node's default result order is `verbatim`, which returns whatever the resolver
// listed first — so outbound calls to dual-stack hosts fail at RANDOM.
// Must run before any network use. Remove once the host has real IPv6 egress.
setDefaultResultOrder("ipv4first");

const SOCKET = process.env.BROKER_SOCKET || "/run/the-broker/exec.sock";
const POLICY_PATH = process.env.POLICY_PATH || path.join(process.cwd(), "policy.yaml");
const AUDIT_PATH = process.env.AUDIT_PATH || path.join(process.cwd(), "run", "audit.jsonl");
const QUEUE_PATH = process.env.QUEUE_PATH || path.join(process.cwd(), "run", "queue.jsonl");
const QUEUE_TTL_MS = Number(process.env.QUEUE_TTL_MS) > 0 ? Number(process.env.QUEUE_TTL_MS) : QUEUE_TTL_DEFAULT_MS;
const ASKS_PATH = process.env.ASKS_PATH || path.join(process.cwd(), "run", "asks.jsonl");
const ASK_TTL_MS = Number(process.env.ASK_TTL_MS) > 0 ? Number(process.env.ASK_TTL_MS) : ASK_TTL_DEFAULT_MS;
const GRANTS_PATH = process.env.GRANTS_PATH || path.join(path.dirname(POLICY_PATH), "grants.json");

const ALERTS_PATH = process.env.ALERTS_PATH || path.join(path.dirname(QUEUE_PATH), "alerts.jsonl");

// The broker's own directory is ALWAYS a write-deny root (its .env, policy.yaml,
// settings live here). Derive from POLICY_PATH's dirname, falling back to cwd.
const BROKER_DIR = path.dirname(POLICY_PATH) || process.cwd();
// Allowed write roots for the write-with-approval feature (colon-separated abs
// paths). Empty ⇒ all writes refused (fail closed). Deny roots always win.
const WRITE_ALLOW_ROOTS = parseAllowRoots(process.env.WRITE_ALLOW_ROOTS);

const policy = new PolicyEngine(POLICY_PATH);
const EMPTY_CWD = path.join(path.dirname(SOCKET), "empty-cwd");
const host = new HostExec(EMPTY_CWD);
const CALLER_CWD_REFUSED =
  "Refused: brokered commands no longer accept a cwd. Every command runs in the broker's empty pinned directory. Pass the target directory as an absolute-path argument instead, e.g. `fly deploy /abs/dir`, `terraform -chdir=/abs/dir plan`, `git -C /abs/dir status`, `rwx ... --output /abs/path`.";
const audit = new AuditLogger(AUDIT_PATH);
const modes = new ModeManager();
// Lockdown must invalidate credentials already minted, not just future ones.
modes.onEnterLockdown(() => {
  const n = flushAwsCache();
  if (n) console.log(`[aws] lockdown — dropped ${n} cached credential set(s)`);
});
const queue = new Queue(QUEUE_PATH, {
  ttlMs: QUEUE_TTL_MS,
  onExpired: (e) => {
    audit.log({
      timestamp: now(), requestId: e.id, action: e.fullCommand, reason: e.reason, profile: e.profile, awsProfile: e.awsProfile,
      ...(e.credentials?.length ? { credentials: e.credentials } : {}),
      decision: "queue-expired", decisionReason: `queued ${e.queuedAt}, not decided within ${QUEUE_TTL_MS}ms; never run`, mode: modes.current(),
    });
  },
});
const asks = new AskStore(ASKS_PATH, {
  ttlMs: ASK_TTL_MS,
  filerUnits: askFilerUnits(process.env.ASK_FILER_UNITS),
  refusal: () => (modes.current() === "lockdown" ? "Proxy is in lockdown mode" : undefined),
  onRefused: (filer, error) => {
    audit.log({ timestamp: now(), requestId: 0, action: "ask", decision: "ask-refused", decisionReason: `${error} filer=${filer.unit} pid=${filer.pid}`, mode: modes.current() });
  },
  onEvent: (kind, ask, detail) => {
    audit.log({ timestamp: now(), requestId: 0, action: `ask ${ask.id}`, decision: kind, decisionReason: detail, mode: modes.current() });
  },
});
const requestIds = new RequestIds();

const APPROVAL_TIMEOUT_MS = parseInt(process.env.APPROVAL_TIMEOUT_MS || "180000", 10);

// Terminal approval pane (0600 socket, broker-user only — the agent can't open
// it, so it can't self-approve). Optional: absent socket just means no pane.
const sessions = new SessionTracker({ expectedUids: loadExpectedUids() });

function grantAuditReason(g: Grant): string {
  const expires = g.expiresAt === null ? "never" : new Date(g.expiresAt).toISOString();
  const scope = !g.session || g.session === "*"
    ? "all sessions"
    : sessionPinAlive(g.session, processAlive) ? grantScopePhrase(g) : "session ended";
  return `${g.id} expires ${expires} uses ${g.uses} · ${scope}${g.note ? ` - ${g.note}` : ""}`;
}

const grants = new GrantStore(GRANTS_PATH, {
  awsAllowed: (name) => policy.evaluateAwsProfile(name) !== "deny",
  fileAction: (command) => policy.fileAction(command),
  awsIdentity: (name) => {
    const resolved = resolveAwsProfile(name);
    return resolved ? { accountId: resolved.accountId, roleName: resolved.roleName } : undefined;
  },
  sessionAlive: (pid, start) => processAlive(pid, start),
  onEvent: (op, g, requestId) => {
    audit.log({
      timestamp: now(), requestId: requestId ?? 0, action: `grant ${op}: ${g.match}`, profile: g.profile, awsProfile: g.awsProfile,
      credentials: g.creds, decision: `grant-${op}`, decisionReason: grantAuditReason(g),
      mode: modes.current(), grantId: g.id,
    });
    pane.broadcastGrants(op, g.id);
  },
});
const commitAlways = (argv: readonly string[]) => commitAllowAlways(argv, (pattern) => policy.addAllowRule(pattern));
const alertStore = new AlertStore(ALERTS_PATH);
const deviceCodes = new DeviceCodes();
const alertCtl: AlertControl = {
  list: () => ({ items: alertStore.list(), deviceCodes: deviceCodes.list() }),
  dismiss: (id) => alertStore.dismiss(id),
};
const queueCtl: QueueControl = { list: () => queue.list(), approve: (id) => replayQueued(id), deny: (id) => queue.remove(id), approving: (id) => replaying.has(id) };
const pane = new PaneApproval(process.env.APPROVE_SOCKET || path.join(path.dirname(SOCKET), "approve.sock"), grants, {
  audit,
  queue: queueCtl,
  alerts: alertCtl,
  asks,
  modes,
  auditMode: (status, reason) => {
    audit.log({
      timestamp: now(), requestId: 0, action: `mode ${status.mode}`, decision: "mode",
      decisionReason: reason, mode: status.mode,
    });
  },
  onAllowAlways: commitAlways,
  repeatAsks: (days) => repeatAsks(AUDIT_PATH, days, policy),
});
queue.onChange(() => pane.broadcastQueue());
alertStore.onChange(() => pane.broadcastAlerts());
deviceCodes.onChange(() => pane.broadcastAlerts());
asks.onChange(() => pane.broadcastAsks());
pane.start();

/**
 * Best-effort "which repo is this about?" label for an approval.
 * Scans the command AND cwd for a /srv/agent/<org>/<repo> path — brokered git
 * usually passes `git -C <path>` rather than relying on cwd, so cwd alone misses
 * it. Falls back to the last path-looking argument's basename, else undefined.
 */
function deriveContext(haystack: string): string | undefined {
  const shared = /\/srv\/agent\/([\w.-]+)\/([\w.-]+)/.exec(haystack);
  if (shared) return `${shared[1]}/${shared[2]}`;
  const home = /\/home\/\w+\/([\w.-]+)/.exec(haystack);
  return home ? home[1] : undefined;
}

function hasApprovalChannel(): boolean {
  return pane.connected;
}

/** Audit line for an approval that ran the command. Null when it did not. */
function approvalAuditReason(result: ApprovalResult): string | null {
  if (result.decision === "approved") return "Approved by the operator";
  if (result.decision === "allow_always") {
    return result.installed
      ? `Approved by the operator + allowlisted ${result.detail}`
      : allowAlwaysRefusedMessage(result.detail);
  }
  return null;
}

/** Tell the pane, before the keypress, which rule Allow Always will install,
 *  or why it will not. The preview does not add a rule. */
function withAllowAlwaysNote(req: ApprovalRequest): ApprovalRequest {
  return annotateAllowAlways(req, (argv) => commitAllowAlways(argv, (pattern) => policy.previewAllowRule(pattern)));
}

async function requestApproval(reqIn: ApprovalRequest, timeoutMs: number): Promise<ApprovalResult> {
  const req = withAllowAlwaysNote(reqIn);
  if (!pane.connected) return { decision: "denied" };
  const races: Promise<{ result: ApprovalResult; by: string }>[] = [
    pane.requestApproval(req, timeoutMs).then((result) => ({ result, by: "terminal" })),
    new Promise((res) => setTimeout(() => res({ result: { decision: "timeout" }, by: "timeout" }), timeoutMs)),
  ];
  const { result, by } = await Promise.race(races);
  pane.cancel(req.requestId, by);
  return result;
}

interface ExecRequest {
  command?: string;
  args?: string[];
  reason?: string;
  profile?: string;
  credentials?: string[];
  awsProfile?: string; // ~/.aws/config profile; gated by policy.aws_profiles on top of the command rule
  awsLogin?: string;
  cwd?: unknown;
  autonomous?: boolean; // set by unattended/cron sessions: ask-tier writes queue instead of prompting
  writeFile?: { path: string; content: string }; // write-with-approval (ordinary files only)
  policyWrite?: { content: string }; // guarded full-rewrite of policy.yaml (linter-gated + live approval)
  sudo?: unknown;
  /** Claimed CLAUDE_CODE_SESSION_ID. A display label, not an identity. */
  session?: unknown;
  /** Claimed HERDR pane id. A display label, not an identity. */
  herdrPane?: unknown;
}

// A candidate policy larger than this is refused outright (the real policy is
// ~20KB; this is an abuse guard, not a real limit).
const POLICY_MAX_BYTES = 1024 * 1024;

const now = () => new Date().toISOString();

grants.load();
setInterval(() => grants.prune(), 30_000).unref();
asks.load();
setInterval(() => asks.prune(), 30_000).unref();
setInterval(() => queue.prune(), Math.min(30_000, Math.max(1_000, QUEUE_TTL_MS))).unref();

async function getCredentials(profile: Profile, requested?: string[]): Promise<Record<string, string>> {
  const explicit = !!(requested && requested.length > 0);
  let env: Record<string, string>;
  try {
    env = await readEnvironment(profile);
  } catch (err) {
    if (explicit) throw err;
    console.error(`[op] implicit fetch failed for '${profile.name}':`, (err as Error)?.message ?? err);
    return {};
  }
  if (!explicit) return env;
  const out: Record<string, string> = {};
  const missing: string[] = [];
  for (const k of requested!) {
    if (k in env) out[k] = env[k]!;
    else missing.push(k);
  }
  if (missing.length) {
    throw new OpError(missing[0]!, `keys missing from profile '${profile.name}' Environment: ${missing.join(", ")}`);
  }
  return out;
}

function intakeAction(req: ExecRequest): string {
  const parts: string[] = [];
  if (typeof req.command === "string") parts.push(req.command);
  if (Array.isArray(req.args)) for (const arg of req.args) if (typeof arg === "string") parts.push(arg);
  return parts.join(" ");
}

async function handleExec(req: ExecRequest, sock: IncomingMessage["socket"] | undefined, arrived: number | undefined, auditSession: SessionAudit): Promise<{ status: number; body: unknown }> {
  const id = requestIds.next();
  const mode = modes.current();
  // Unverified until a grant lookup or an approval needs the kernel identity.
  // The claim is not copied onto this label.
  let session = unverifiedSession();
  const useFull = async (): Promise<ResolvedSession> => {
    session = arrived === undefined
      ? unverifiedSession(undefined, sanitizeHerdrPane(req.herdrPane))
      : await sessions.observe(sock, { session: req.session, herdrPane: req.herdrPane }, arrived);
    assignSessionAudit(auditSession, session.audit);
    return session;
  };

  const intake = execIntakeError(req);
  if (intake) {
    audit.log({
      timestamp: now(),
      requestId: id,
      action: intakeAction(req),
      reason: typeof req.reason === "string" ? req.reason : undefined,
      decision: "deny",
      decisionReason: intake,
      mode,
    });
    return { status: 400, body: { error: intake, requestId: id } };
  }

  if (req.credentials !== undefined && !validCredList(req.credentials)) {
    audit.log({
      timestamp: now(),
      requestId: id,
      action: typeof req.command === "string" ? req.command : "",
      reason: req.reason,
      decision: "deny",
      decisionReason: "invalid credential name",
      mode,
    });
    return { status: 400, body: { error: "credential names must match /^[A-Za-z_][A-Za-z0-9_]*$/", requestId: id } };
  }

  if (req.sudo !== undefined) {
    return handleSudo(req, id, mode, await useFull());
  }

  if (req.cwd !== undefined) {
    audit.log({ timestamp: now(), requestId: id, action: req.command ?? "", reason: req.reason, decision: "deny", decisionReason: "caller cwd refused", mode });
    return { status: 400, body: { error: CALLER_CWD_REFUSED, requestId: id } };
  }

  // Write-with-approval requests carry `writeFile` and no `command`. Branch here
  // BEFORE the "Missing 'command'" check so a write request isn't rejected for
  // lacking a command.
  if (req.writeFile) {
    return handleWrite(req, id, mode, await useFull());
  }

  // Guarded policy-write: a full rewrite of policy.yaml. Distinct path from
  // writeFile (which HARD-refuses policy.yaml as a boundary file). This is the
  // ONLY way the agent can change the rulebook, and only via linter gate + your
  // live approval — see handlePolicyWrite.
  if (req.policyWrite) {
    return handlePolicyWrite(req, id, mode, await useFull());
  }

  if (req.awsLogin) {
    return handleAwsLogin(req, id, mode, await useFull());
  }

  if (!req.command || typeof req.command !== "string") {
    return { status: 400, body: { error: "Missing 'command'", requestId: id } };
  }
  // Policy sees this argv. Allow/ask match it token-wise; deny globs the join.
  // Do not join and split again — an argument may itself contain spaces.
  const argv = [req.command, ...(req.args ?? [])];
  const fullCommand = argv.join(" ");
  // Deny globs match newlines, but an allow rule can still match a positional
  // that is only a newline (`git status **`), and bypass auto-runs ask.
  // Format characters (Cf, such as U+202E) are refused here too.
  const control = execControlCharError(argv);
  if (control) {
    audit.log({ timestamp: now(), requestId: id, action: fullCommand, reason: req.reason, decision: "deny", decisionReason: control, mode });
    return { status: 400, body: { error: control, requestId: id } };
  }
  const wantsCreds = !!(req.credentials && req.credentials.length > 0);

  // Profile is required only when credentials are requested (host-native tweak:
  // a non-credentialed command needs no 1Password profile).
  let profile: Profile | undefined;
  if (wantsCreds) {
    if (!req.profile) {
      return {
        status: 400,
        body: { error: `Missing 'profile' (required when credentials are requested). Available: ${listProfiles().join(", ") || "(none configured)"}`, requestId: id },
      };
    }
    profile = getProfile(req.profile);
    if (!profile) {
      return {
        status: 400,
        body: { error: `Unknown profile '${req.profile}'. Available: ${listProfiles().join(", ") || "(none)"}`, requestId: id },
      };
    }
  }

  // Resolve the AWS profile to a concrete account+role BEFORE any decision, so
  // policy, the approval prompt and the audit line all name the same identity.
  // Unresolvable ⇒ refused here; nothing downstream can mint from a bare string.
  let aws: ResolvedAwsProfile | undefined;
  if (req.awsProfile) {
    const resolved = resolveAwsProfile(req.awsProfile);
    if (!resolved) {
      const avail = listAwsProfiles().map((p) => p.name).join(", ") || "(none configured)";
      audit.log({ timestamp: now(), requestId: id, action: fullCommand, reason: req.reason, profile: profile?.name, decision: "deny", decisionReason: `Unknown AWS profile '${req.awsProfile}'`, mode, awsProfile: req.awsProfile });
      return { status: 400, body: { error: `Unknown AWS profile '${req.awsProfile}'. Available: ${avail}`, requestId: id } };
    }
    aws = resolved;
  }
  const requestAudit = { ...(aws ? { awsProfile: aws.name, awsAccountId: aws.accountId, awsRoleName: aws.roleName } : {}), ...(req.credentials?.length ? { credentials: req.credentials } : {}), ...argvAudit(argv) };

  // Decision order lives in decideExec: file deny, lockdown, boundary, a grant
  // only on ask, runtime Allow Always, then the AWS profile tier again
  // (strictest), then the queue. A file deny is final. An ask-tier profile
  // still asks after an allow rule. Unlisted AWS profiles are deny.
  const requestedCredentials = [...(req.credentials ?? []), ...(aws ? AWS_CREDENTIAL_NAMES : [])];
  const credReq = { credentials: requestedCredentials, profile: profile?.name };
  const fileCommand = policy.fileAction(argv, credReq);
  // The credential-free decision includes Allow Always. That rule is not a
  // credential grant: bypass may auto-run an ask, and must still stop when the
  // same command is allow only without these credentials.
  const credentialsNeedApproval = fileCommand === "ask" && requestedCredentials.length > 0 && policy.evaluate(argv) === "allow";
  const credentialsNote = credentialsNeedApproval ? "Policy allows this command, but not with these credentials/profile" : undefined;
  const awsAction = aws ? policy.evaluateAwsProfile(aws.name) : "allow";
  const bypass = mode === "bypass";
  // File deny returns before lockdown and before the boundary walk.
  const earlyDeny = fileCommand === "deny" || awsAction === "deny";
  let gate: ExecGate = "open";
  let boundaryHit: string | null = null;
  if (!earlyDeny && mode === "lockdown") gate = "lockdown";
  else if (!earlyDeny) {
    boundaryHit = commandTouchesBoundary([req.command!, ...(req.args ?? [])], EMPTY_CWD, BROKER_DIR);
    if (boundaryHit) gate = "boundary";
  }
  const consultGrant = execConsultsGrant({ fileAction: fileCommand, awsAction, gate, bypass, credentialsNeedApproval });
  if (consultGrant) await useFull();
  const grant = consultGrant ? grants.find(argv, {
    profile: profile?.name, awsProfile: aws?.name, awsAccountId: aws?.accountId, awsRoleName: aws?.roleName, creds: req.credentials ?? [],
  }, !!req.autonomous, session.match) : undefined;
  const readClass = autoReadFor(policy, argv, { credentials: req.credentials ?? [], profile: profile?.name, awsProfile: aws?.name });
  const decision = decideExec({
    fileAction: fileCommand,
    awsAction,
    gate,
    grantMatch: !!grant,
    runtimeAction: policy.evaluate(argv, credReq),
    autonomous: !!req.autonomous,
    bypass,
    credentialsNeedApproval,
    hasApprovalChannel: hasApprovalChannel(),
    autoRead: "prefix" in readClass,
  });

  if (decision.outcome === "deny" && (decision.via === "file" || decision.via === "aws")) {
    const why = decision.via === "aws" && aws ? `AWS profile '${aws.name}' is not permitted by policy` : "Denied by policy rule";
    const awsNote = decision.via === "aws" && aws ? ` (AWS profile '${aws.name}')` : "";
    audit.log({ timestamp: now(), requestId: id, action: fullCommand, reason: req.reason, profile: profile?.name, decision: "deny", decisionReason: why, mode, ...requestAudit });
    const denyMessage = decision.via === "file" ? policy.denyMessage(argv) : null;
    return { status: 403, body: { error: `Action denied by policy${awsNote}${denyMessage ? `: ${denyMessage}` : ""}`, requestId: id } };
  }

  if (decision.outcome === "lockdown") {
    audit.log({ timestamp: now(), requestId: id, action: fullCommand, reason: req.reason, profile: profile?.name, decision: "lockdown", decisionReason: "Proxy in lockdown mode", mode, ...requestAudit });
    return { status: 403, body: { error: "Proxy is in lockdown mode", requestId: id } };
  }

  if (decision.outcome === "deny" && decision.via === "boundary") {
    audit.log({ timestamp: now(), requestId: id, action: fullCommand, reason: req.reason, profile: profile?.name, decision: "deny", decisionReason: `boundary path referenced: ${boundaryHit}`, mode, ...requestAudit });
    return { status: 403, body: { error: `Refused: command references a boundary path (${boundaryHit}). Commands run as the broker user, so touching the broker's own dir or secret files (.env, .ssh, .config/op, .config/gh, …) is blocked to prevent credential exfiltration.`, requestId: id } };
  }

  // Grants only widen ask. Credential and AWS grants are skipped for an
  // autonomous request; those still queue below.
  if (decision.outcome === "grant") {
    return executeCommand(id, fullCommand, req, profile, mode, `Allowed by grant ${grant!.id}`, aws, grant!.id, true);
  }

  // Runtime Allow Always upgrades ask to allow and never overrides a file deny
  // (evaluate returns deny before it looks at runtime rules). The AWS tier was
  // folded in again inside decideExec.
  if (decision.outcome === "deny") {
    audit.log({ timestamp: now(), requestId: id, action: fullCommand, reason: req.reason, profile: profile?.name, decision: "deny", decisionReason: "Denied by policy rule", mode, ...requestAudit });
    return { status: 403, body: { error: "Action denied by policy", requestId: id } };
  }

  if (decision.outcome === "queued") {
    const added = queue.add({ id, command: req.command!, args: req.args, profile: profile?.name, awsProfile: aws?.name, credentials: req.credentials, cwd: EMPTY_CWD, fullCommand, reason: req.reason, queuedAt: now() });
    if (added.status === "full") {
      audit.log({ timestamp: now(), requestId: id, action: fullCommand, reason: req.reason, profile: profile?.name, decision: "deny", decisionReason: `approval queue full (${QUEUE_MAX_PENDING} pending)`, mode, ...requestAudit });
      return { status: 429, body: { error: `The approval queue is full (${QUEUE_MAX_PENDING} pending). NOT queued.`, requestId: id } };
    }
    if (added.status === "duplicate") {
      audit.log({ timestamp: now(), requestId: id, action: fullCommand, reason: req.reason, profile: profile?.name, decision: "queue-duplicate", decisionReason: `already queued as #${added.entry.id}`, mode, ...requestAudit });
      return { status: 202, body: { queued: true, duplicate: true, requestId: added.entry.id, message: `Already queued as #${added.entry.id}; not queued again.` } };
    }
    audit.log({ timestamp: now(), requestId: id, action: fullCommand, reason: req.reason, profile: profile?.name, decision: "queued", decisionReason: credentialsNote ?? "Autonomous posture — write queued for review", mode, ...requestAudit });
    return { status: 202, body: { queued: true, requestId: id, message: "Autonomous mode: this write was QUEUED for your review, not executed." } };
  }
  if (decision.outcome === "no-channel") {
    audit.log({ timestamp: now(), requestId: id, action: fullCommand, reason: req.reason, profile: profile?.name, decision: "deny", decisionReason: "ask: no approval channel configured", mode, ...requestAudit });
    return { status: 403, body: { error: "This action requires approval, but no approval channel is configured. NOT executed.", requestId: id } };
  }
  if (decision.outcome === "ask") {
    const result = await requestApproval(
      {
        requestId: id, action: fullCommand, argv, reason: req.reason, credentials: req.credentials, grantable: true,
        context: deriveContext(fullCommand), profile: profile?.name, cwd: EMPTY_CWD, details: credentialsNote,
        aws: aws ? { profile: aws.name, accountId: aws.accountId, roleName: aws.roleName } : undefined,
        session: session.label,
      },
      APPROVAL_TIMEOUT_MS,
    );
    const reason = approvalAuditReason(result);
    if (reason) {
      return executeCommand(id, fullCommand, req, profile, mode, reason, aws, pane.takeGrantId(id));
    }
    const answered = result.decision === "timeout" ? "timeout" : "denied";
    audit.log({ timestamp: now(), requestId: id, action: fullCommand, reason: req.reason, profile: profile?.name, decision: answered, decisionReason: result.decision === "timeout" ? "No response within timeout" : "Denied by the operator", mode, ...requestAudit });
    return {
      status: 403,
      body: {
        error: result.decision === "timeout"
          ? "Approval timed out — the operator did not approve. Do NOT retry; tell the operator it wasn't approved."
          : "Denied by the operator. Do NOT retry or work around it.",
        requestId: id,
      },
    };
  }

  const runReason =
    decision.via === "allow" ? "Allowed by policy rule"
    : decision.via === "auto-read" && "prefix" in readClass ? `auto-approved read: ${readClass.prefix}`
    : "Bypass mode active";
  return executeCommand(id, fullCommand, req, profile, mode, runReason, aws, undefined, false, decision.via === "auto-read");
}

async function executeCommand(
  id: number,
  fullCommand: string,
  req: ExecRequest,
  profile: Profile | undefined,
  mode: string,
  decisionReason: string,
  aws?: ResolvedAwsProfile,
  grantId?: string,
  countGrantUse = false,
  isolatedHome = false,
): Promise<{ status: number; body: unknown }> {
  const requestAudit = { ...(aws ? { awsProfile: aws.name, awsAccountId: aws.accountId, awsRoleName: aws.roleName } : {}), ...(req.credentials?.length ? { credentials: req.credentials } : {}), ...(grantId ? { grantId } : {}), ...argvAudit([req.command!, ...(req.args ?? [])]) };
  // `refs` are 1Password op:// references (NOT resolved secrets) — readEnvironment
  // returns references, and they're resolved inside the child by `op run` below.
  let refs: Record<string, string> = {};
  if (req.credentials?.length && profile) {
    try {
      refs = await getCredentials(profile, req.credentials);
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      audit.log({ timestamp: now(), requestId: id, action: fullCommand, reason: req.reason, profile: profile.name, decision: "deny", decisionReason: `Credential fetch failed: ${msg}`, mode, ...requestAudit });
      return { status: 502, body: { error: `Credential fetch from 1Password failed. Command NOT executed.`, detail: msg, requestId: id } };
    }
  }

  // Mint STS creds last, so a mint failure costs nothing already done. Fail
  // closed: if the mint fails the command does NOT run unauthenticated.
  let awsEnv: Record<string, string> | undefined;
  if (aws) {
    try {
      awsEnv = { ...(await mintAwsCreds(aws)) };
    } catch (err) {
      const msg = err instanceof AwsError ? err.message : err instanceof Error ? err.message : String(err);
      audit.log({ timestamp: now(), requestId: id, action: fullCommand, reason: req.reason, profile: profile?.name, decision: "deny", decisionReason: `AWS mint failed: ${msg}`, mode, ...requestAudit });
      return { status: 502, body: { error: `AWS credential mint failed for '${aws.name}'. Command NOT executed.`, detail: msg, requestId: id } };
    }
  }

  // Execute argv DIRECTLY (no shell). The policy decision already consumed this
  // same argv (allow/ask token-wise; deny on the join). fullCommand is the audit
  // line. Execution never re-parses it through a shell. When refs are present
  // the command runs under `op run --env-file` so references resolve to real
  // secrets inside the child process only.
  const argv = req.args?.length ? [req.command!, ...req.args] : [req.command!];
  const started = performance.now();
  const result = await host.exec(argv, { refs, opToken: profile?.token, env: awsEnv, isolatedHome });

  // Count only after the command ran. A credential or mint failure returned
  // above and must not increment. A failed counter write does not change the
  // result: use() keeps the count in memory and still emits the audit event.
  if (countGrantUse && grantId) grants.use(grantId, id);

  audit.log({
    timestamp: now(),
    requestId: id,
    action: fullCommand,
    reason: req.reason,
    profile: profile?.name,
    decision: "allow",
    decisionReason,
    mode,
    ...requestAudit,
    result: commandAuditResult(result, started),
  });

  return {
    status: result.exitCode === 0 ? 200 : 422,
    body: { requestId: id, exitCode: result.exitCode, stdout: result.stdout, stderr: result.stderr },
  };
}

async function handleSudo(req: ExecRequest, id: number, mode: string, session: ResolvedSession): Promise<{ status: number; body: unknown }> {
  const argv = typeof req.command === "string" ? [req.command, ...(Array.isArray(req.args) ? req.args : [])] : [];
  const fullCommand = argv.join(" ");
  const log = (decision: string, decisionReason: string, action = fullCommand, result?: { exitCode: number; stdout?: string; stderr?: string; durationMs?: number }) =>
    audit.log({ timestamp: now(), requestId: id, action, reason: req.reason, decision, decisionReason, mode, sudo: true, ...(result ? { result } : {}) });
  const refuse = (status: number, decision: string, error: string, detail?: string) => {
    log(decision, error);
    return { status, body: { error, requestId: id, ...(detail ? { detail } : {}) } };
  };

  const shapeError = sudoRequestError(req as Record<string, unknown>);
  if (shapeError) return refuse(400, "deny", shapeError);

  // Root is not grantable. evaluate() returns a file deny before any runtime
  // allow, so a grant and Allow Always both stay out of this path.
  const gate = sudoGate({ mode, autonomous: !!req.autonomous, policyAction: policy.evaluate(argv), hasChannel: hasApprovalChannel() });
  if (gate.next === "refuse") return refuse(gate.status, gate.decision, gate.error);

  if (!fs.existsSync(SUDO_WRAPPER)) return refuse(503, "deny", `Root access is not installed on this host (${SUDO_WRAPPER} missing).`);

  const check = await host.execRoot(SUDO_WRAPPER, ["--check"], argv);
  if (check.exitCode === 3) return refuse(403, "deny", check.stderr.trim() || "Refused by the root wrapper");
  const resolved = check.exitCode === 0 ? parseResolvedArgv(check.stdout) : null;
  if (!resolved) return refuse(502, "deny", `Root pre-check failed (exit ${check.exitCode}). NOT executed.`, check.stderr.trim());
  if (resolvedPolicyForms(resolved).some((form) => policy.evaluate(form) === "deny")) return refuse(403, "deny", "Action denied by policy");

  const action = `ROOT ${JSON.stringify(resolved)}`;
  const result = await requestApproval({ requestId: id, action, reason: req.reason, root: true, session: session.label }, APPROVAL_TIMEOUT_MS);
  if (result.decision !== "approved") {
    log(result.decision === "timeout" ? "timeout" : "denied", result.decision === "timeout" ? "No response within timeout" : "Denied by the operator", action);
    return {
      status: 403,
      body: {
        error: result.decision === "timeout"
          ? "Approval timed out — the operator did not approve. Do NOT retry; tell the operator it wasn't approved."
          : "Denied by the operator. Do NOT retry or work around it.",
        requestId: id,
      },
    };
  }

  const started = performance.now();
  const run = await host.execRoot(SUDO_WRAPPER, [], resolved);
  log("allow", "Approved by the operator", action, commandAuditResult(run, started));
  return {
    status: run.exitCode === 0 ? 200 : 422,
    body: { requestId: id, exitCode: run.exitCode, stdout: run.stdout, stderr: run.stderr },
  };
}

async function handleAwsLogin(
  req: ExecRequest,
  id: number,
  mode: string,
  peer: ResolvedSession,
): Promise<{ status: number; body: unknown }> {
  if (typeof req.awsLogin !== "string") {
    return { status: 400, body: { error: "awsLogin requires an sso-session name (string)", requestId: id } };
  }
  const name = req.awsLogin;
  const action = `aws-login ${name}`;
  const log = (decision: string, decisionReason: string, exitCode?: number, startedAt?: number) =>
    audit.log({
      timestamp: now(), requestId: id, action, reason: req.reason, decision,
      decisionReason: `${action} ${decisionReason}`, mode,
      ...(exitCode === undefined ? {} : {
        result: startedAt === undefined ? { exitCode } : commandAuditResult({ exitCode }, startedAt),
      }),
    });

  const session = resolveSsoSession(name);
  if (!session) {
    log("deny", "failed: unknown sso-session");
    const avail = listSsoSessions().join(", ") || "(none configured)";
    return { status: 400, body: { error: `Unknown sso-session '${name}'. Available: ${avail}`, requestId: id } };
  }
  if (mode === "lockdown") {
    log("lockdown", "failed: lockdown");
    return { status: 403, body: { error: "Proxy is in lockdown mode", requestId: id } };
  }
  if (!pane.alertSubscribers) {
    log("deny", "failed: no broker-web connected to show the device code");
    return { status: 503, body: { error: "broker-web is not connected, so the device code could not reach you. NOT started.", requestId: id } };
  }

  log("ask", "requested");
  if (mode !== "bypass") {
    const result = await requestApproval(
      { requestId: id, action: `Refresh AWS SSO session '${name}'?`, reason: req.reason, details: "Sends you a device-code link to complete in a browser.", session: peer.label },
      APPROVAL_TIMEOUT_MS,
    );
    if (result.decision !== "approved" && result.decision !== "allow_always") {
      const decision = result.decision === "timeout" ? "timeout" : "denied";
      log(decision, `failed: ${result.decision === "timeout" ? "no response within timeout" : "denied by the operator"}`);
      return {
        status: 403,
        body: {
          error: result.decision === "timeout"
            ? "Approval timed out — the operator did not approve. Do NOT retry; tell the operator the AWS SSO session was not refreshed."
            : "Denied by the operator. Do NOT retry or work around it.",
          requestId: id,
        },
      };
    }
  }
  log("allow", mode === "bypass" ? "approved: bypass mode" : "approved");

  const started = performance.now();
  const codeId = `dc${id}`;
  const outcome = await ssoLogin(session, async (dc) => {
    if (!pane.alertSubscribers) throw new Error("broker-web is not connected");
    deviceCodes.add(codeId, name, dc);
  });
  deviceCodes.remove(codeId);
  log("allow", outcome.refreshed ? "refreshed" : "failed", outcome.exitCode, started);
  return {
    status: outcome.refreshed ? 200 : 422,
    body: {
      requestId: id,
      refreshed: outcome.refreshed,
      expiresAt: outcome.expiresAt,
      exitCode: outcome.refreshed ? 0 : 1,
      stdout: `${outcome.message}\n`,
    },
  };
}

// Write-with-approval for ORDINARY (non-boundary) files. The broker writes the
// file AS its own user after an approval that shows a diff. Boundary
// files (the broker dir, /etc, .ssh, *.env, policy.yaml, …) are HARD-refused
// regardless of approval — see writeguard.ts.
async function handleWrite(
  req: ExecRequest,
  id: number,
  mode: string,
  session: ResolvedSession,
): Promise<{ status: number; body: unknown }> {
  const wf = req.writeFile!;
  if (typeof wf.path !== "string" || !wf.path || typeof wf.content !== "string") {
    return { status: 400, body: { error: "writeFile requires { path: string, content: string }", requestId: id } };
  }
  const action = `write ${wf.path}`;

  if (mode === "lockdown") {
    audit.log({ timestamp: now(), requestId: id, action, reason: req.reason, decision: "lockdown", decisionReason: "Proxy in lockdown mode", mode });
    return { status: 403, body: { error: "Proxy is in lockdown mode", requestId: id } };
  }

  // 1. Resolve the destination's realpath (rejects if dirname missing / unresolvable).
  let dest: { realPath: string; exists: boolean };
  try {
    dest = resolveDest(wf.path);
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    audit.log({ timestamp: now(), requestId: id, action, reason: req.reason, decision: "deny", decisionReason: `Path resolution failed: ${msg}`, mode });
    return { status: 400, body: { error: `Cannot resolve write path (does the parent directory exist?): ${msg}`, requestId: id } };
  }

  // 2. PATH POLICY — deny roots checked first, then allow roots (deny wins).
  const verdict = checkWritePath(dest.realPath, BROKER_DIR, WRITE_ALLOW_ROOTS);
  if (!verdict.ok) {
    audit.log({ timestamp: now(), requestId: id, action: `write ${dest.realPath}`, reason: req.reason, decision: "deny", decisionReason: verdict.error!, mode });
    return { status: verdict.status!, body: { error: verdict.error, requestId: id } };
  }

  // 3. Compute the diff (old content vs new). Missing file ⇒ "(new file)".
  let oldContent: string | null = null;
  if (dest.exists) {
    try { oldContent = fs.readFileSync(dest.realPath, "utf-8"); } catch { oldContent = null; }
  }
  const diff = renderDiff(oldContent, wf.content);
  const bytes = Buffer.byteLength(wf.content, "utf-8");
  const sha256 = crypto.createHash("sha256").update(wf.content, "utf-8").digest("hex");

  // 4. ALWAYS an `ask` operation (never auto-allow). Bypass mode may proceed
  // without a prompt; autonomous mode queues; otherwise require approval.
  if (mode === "bypass") {
    return commitWrite(id, wf.path, wf.content, action, req, mode, "Bypass mode active", bytes, sha256);
  }
  if (req.autonomous) {
    const added = queue.add({ id, command: "", profile: undefined, cwd: undefined, fullCommand: `write ${dest.realPath}`, reason: req.reason, queuedAt: now(), writeFile: { path: dest.realPath, content: wf.content } });
    if (added.status === "full") {
      audit.log({ timestamp: now(), requestId: id, action: `write ${dest.realPath}`, reason: req.reason, decision: "deny", decisionReason: `approval queue full (${QUEUE_MAX_PENDING} pending)`, mode, bytes, sha256 });
      return { status: 429, body: { error: `The approval queue is full (${QUEUE_MAX_PENDING} pending). NOT queued.`, requestId: id } };
    }
    audit.log({ timestamp: now(), requestId: id, action: `write ${dest.realPath}`, reason: req.reason, decision: "queued", decisionReason: "Autonomous posture — write queued for review", mode, bytes, sha256 });
    return { status: 202, body: { queued: true, requestId: id, message: "Autonomous mode: this write was QUEUED for your review, not executed." } };
  }
  if (!hasApprovalChannel()) {
    audit.log({ timestamp: now(), requestId: id, action: `write ${dest.realPath}`, reason: req.reason, decision: "deny", decisionReason: "ask: no approval channel configured", mode });
    return { status: 403, body: { error: "This write requires approval, but no approval channel is configured. NOT written.", requestId: id } };
  }

  const result = await requestApproval(
    {
      requestId: id,
      action: `\u{1F4DD} write file: ${dest.realPath}`,
      reason: req.reason,
      context: deriveContext(dest.realPath),
      details: `${bytes} bytes${dest.exists ? "" : " (new file)"}\n--- diff ---\n${diff}`,
      session: session.label,
    },
    APPROVAL_TIMEOUT_MS,
  );
  const writeReason = approvalAuditReason(result);
  if (writeReason) {
    // A file write has no argv, so Allow Always cannot install a rule. The
    // audit names that refusal instead of claiming an allowlist entry.
    return commitWrite(id, wf.path, wf.content, action, req, mode, writeReason, bytes, sha256);
  }
  const decision = result.decision === "timeout" ? "timeout" : "denied";
  audit.log({ timestamp: now(), requestId: id, action: `write ${dest.realPath}`, reason: req.reason, decision, decisionReason: result.decision === "timeout" ? "No response within timeout" : "Denied by the operator", mode, bytes, sha256 });
  return {
    status: 403,
    body: {
      error: result.decision === "timeout"
        ? "Approval timed out — the operator did not approve. Do NOT retry; tell the operator it wasn't approved."
        : "Denied by the operator. Do NOT retry or work around it.",
      requestId: id,
    },
  };
}

// Atomic write: write to a temp file in the SAME directory, preserve the existing
// file's mode (else 0644), then rename into place. Audits sha256 + byte count
// only — never the content. Returns the broker response.
function commitWrite(
  id: number,
  originalPath: string,
  content: string,
  action: string,
  req: ExecRequest,
  mode: string,
  decisionReason: string,
  bytes: number,
  sha256: string,
): { status: number; body: unknown } {
  // RE-RESOLVE + RE-CHECK at commit time. The initial resolveDest/checkWritePath
  // ran before the approval round-trip; re-validating here closes any TOCTOU window
  // (e.g. a symlink/parent-dir swap while we waited for approval). The write below
  // targets THIS freshly-resolved realPath.
  let dest: { realPath: string; exists: boolean };
  try {
    dest = resolveDest(originalPath);
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    audit.log({ timestamp: now(), requestId: id, action: `write ${originalPath}`, reason: req.reason, decision: "deny", decisionReason: `Path resolution failed at commit: ${msg}`, mode, bytes, sha256 });
    return { status: 400, body: { error: `Cannot resolve write path at commit: ${msg}`, requestId: id } };
  }
  const verdict = checkWritePath(dest.realPath, BROKER_DIR, WRITE_ALLOW_ROOTS);
  if (!verdict.ok) {
    audit.log({ timestamp: now(), requestId: id, action: `write ${dest.realPath}`, reason: req.reason, decision: "deny", decisionReason: `${verdict.error} (re-checked at commit)`, mode, bytes, sha256 });
    return { status: verdict.status!, body: { error: verdict.error, requestId: id } };
  }

  const dir = path.dirname(dest.realPath);
  let fileMode = 0o644;
  if (dest.exists) {
    try { fileMode = fs.statSync(dest.realPath).mode & 0o777; } catch {}
  }
  const tmp = path.join(dir, `.broker-write.${process.pid}.${id}.tmp`);
  try {
    fs.writeFileSync(tmp, content, { mode: fileMode });
    fs.renameSync(tmp, dest.realPath);
  } catch (err) {
    try { fs.unlinkSync(tmp); } catch {}
    const msg = err instanceof Error ? err.message : String(err);
    audit.log({ timestamp: now(), requestId: id, action: `write ${dest.realPath}`, reason: req.reason, decision: "deny", decisionReason: `Write failed: ${msg}`, mode, bytes, sha256 });
    return { status: 500, body: { error: `Write failed: ${msg}`, requestId: id } };
  }
  audit.log({ timestamp: now(), requestId: id, action: `write ${dest.realPath}`, reason: req.reason, decision: "allow", decisionReason, mode, bytes, sha256 });
  return { status: 200, body: { written: true, path: dest.realPath, bytes, requestId: id } };
}

// Guarded full-rewrite of policy.yaml — the ONLY path by which the agent can
// change its own rulebook. Three gates, in order:
//   1. LINTER/CANARY (hard) — the candidate is parsed + run through the same
//      default-tier check and canary battery a file reload uses. A
//      candidate that sets default:allow or would allow-list any bypass canary
//      (shell/sudo/container/boundary-write/blanket-net) is REFUSED here, before
//      any approval is even offered. Approval cannot override this.
//   2. LIVE APPROVAL — diff approval, always. Autonomous posture does
//      NOT queue a policy change (too sensitive to defer); it refuses.
//   3. POST-WRITE RE-LINT + ROLLBACK — after writing, the engine re-reads; if it
//      somehow fails to adopt, we restore the .prev backup so a bad policy never
//      stays live.
async function handlePolicyWrite(
  req: ExecRequest,
  id: number,
  mode: string,
  session: ResolvedSession,
): Promise<{ status: number; body: unknown }> {
  const pw = req.policyWrite!;
  if (typeof pw.content !== "string" || !pw.content.trim()) {
    return { status: 400, body: { error: "policyWrite requires { content: <non-empty string> }", requestId: id } };
  }
  const bytes = Buffer.byteLength(pw.content, "utf-8");
  if (bytes > POLICY_MAX_BYTES) {
    return { status: 400, body: { error: `Candidate policy too large (${bytes} > ${POLICY_MAX_BYTES} bytes). NOT written.`, requestId: id } };
  }
  const action = "policy-write";

  if (mode === "lockdown") {
    audit.log({ timestamp: now(), requestId: id, action, reason: req.reason, decision: "lockdown", decisionReason: "Proxy in lockdown mode", mode });
    return { status: 403, body: { error: "Proxy is in lockdown mode", requestId: id } };
  }

  // GATE 1 — linter/canary battery on the CANDIDATE. Refuse before approval.
  const lint = policy.lintCandidate(pw.content);
  if (!lint.ok) {
    audit.log({ timestamp: now(), requestId: id, action, reason: req.reason, decision: "deny", decisionReason: `candidate failed linter: ${lint.errors.join("; ").slice(0, 500)}`, mode });
    return {
      status: 403,
      body: { error: "Candidate policy REFUSED by the linter/canary battery — NOT written. Fix the flagged rules and resubmit.", errors: lint.errors, requestId: id },
    };
  }

  // Diff against the current on-disk policy (broker can read its own file).
  let oldContent: string | null = null;
  try { oldContent = fs.readFileSync(POLICY_PATH, "utf-8"); } catch { oldContent = null; }
  if (oldContent === pw.content) {
    return { status: 200, body: { policyWritten: false, unchanged: true, message: "Candidate is byte-identical to the live policy — nothing to do.", requestId: id } };
  }
  const diff = renderDiff(oldContent, pw.content);
  const sha256 = crypto.createHash("sha256").update(pw.content, "utf-8").digest("hex");

  // GATE 2 — live approval. Autonomous posture refuses (never queue a rulebook change).
  if (req.autonomous) {
    audit.log({ timestamp: now(), requestId: id, action, reason: req.reason, decision: "deny", decisionReason: "autonomous posture — policy changes require live approval", mode, bytes, sha256 });
    return { status: 403, body: { error: "Policy changes require live approval and are NOT queued in autonomous mode. NOT written.", requestId: id } };
  }
  if (mode === "bypass") {
    return commitPolicyWrite(id, pw.content, req, mode, "Bypass mode active", bytes, sha256);
  }
  if (!hasApprovalChannel()) {
    audit.log({ timestamp: now(), requestId: id, action, reason: req.reason, decision: "deny", decisionReason: "ask: no approval channel configured", mode, bytes, sha256 });
    return { status: 403, body: { error: "Policy write requires approval, but no approval channel is configured. NOT written.", requestId: id } };
  }

  const result = await requestApproval(
    {
      requestId: id,
      action: "\u{1F6E1}\u{FE0F} POLICY CHANGE — policy.yaml",
      reason: req.reason,
      context: "the-broker",
      details: `${bytes} bytes · lint OK\n--- diff ---\n${diff}`,
      session: session.label,
    },
    APPROVAL_TIMEOUT_MS,
  );
  const policyReason = approvalAuditReason(result);
  if (policyReason) {
    // A policy write has no argv, so Allow Always cannot install a rule.
    return commitPolicyWrite(id, pw.content, req, mode, policyReason, bytes, sha256);
  }
  const decision = result.decision === "timeout" ? "timeout" : "denied";
  audit.log({ timestamp: now(), requestId: id, action, reason: req.reason, decision, decisionReason: result.decision === "timeout" ? "No response within timeout" : "Denied by the operator", mode, bytes, sha256 });
  return {
    status: 403,
    body: {
      error: result.decision === "timeout"
        ? "Policy approval timed out — the operator did not approve. Do NOT retry; tell the operator it wasn't approved."
        : "Policy change denied by the operator. Do NOT retry or work around it.",
      requestId: id,
    },
  };
}

// Commit an APPROVED policy rewrite: back up the current file to `.prev`, write
// the candidate atomically (temp-in-same-dir → rename), then force a re-lint. If
// the written file fails to adopt (shouldn't — we linted the candidate), restore
// the backup so a bad policy never stays live. Audits sha256 + bytes only.
function commitPolicyWrite(
  id: number,
  content: string,
  req: ExecRequest,
  mode: string,
  decisionReason: string,
  bytes: number,
  sha256: string,
): { status: number; body: unknown } {
  const dir = path.dirname(POLICY_PATH);
  const backup = POLICY_PATH + ".prev";
  let fileMode = 0o600;
  try { if (fs.existsSync(POLICY_PATH)) fileMode = fs.statSync(POLICY_PATH).mode & 0o777; } catch {}
  try {
    if (fs.existsSync(POLICY_PATH)) fs.copyFileSync(POLICY_PATH, backup);
  } catch (err) {
    console.error("[policy] backup failed (proceeding):", (err as Error)?.message ?? err);
  }
  const tmp = path.join(dir, `.policy-write.${process.pid}.${id}.tmp`);
  try {
    fs.writeFileSync(tmp, content, { mode: fileMode });
    fs.renameSync(tmp, POLICY_PATH);
  } catch (err) {
    try { fs.unlinkSync(tmp); } catch {}
    const msg = err instanceof Error ? err.message : String(err);
    audit.log({ timestamp: now(), requestId: id, action: "policy-write", reason: req.reason, decision: "deny", decisionReason: `write failed: ${msg}`, mode, bytes, sha256 });
    return { status: 500, body: { error: `Policy write failed: ${msg}`, requestId: id } };
  }
  // POST-WRITE RE-LINT + ROLLBACK.
  const reload = policy.reloadNow();
  if (!reload.ok) {
    try { if (fs.existsSync(backup)) fs.copyFileSync(backup, POLICY_PATH); } catch {}
    policy.reloadNow();
    audit.log({ timestamp: now(), requestId: id, action: "policy-write", reason: req.reason, decision: "deny", decisionReason: `post-write lint failed, rolled back: ${reload.errors.join("; ").slice(0, 300)}`, mode, bytes, sha256 });
    return { status: 500, body: { error: "Written policy failed post-write lint — ROLLED BACK to previous. No change applied.", errors: reload.errors, requestId: id } };
  }
  audit.log({ timestamp: now(), requestId: id, action: "policy-write", reason: req.reason, decision: "allow", decisionReason, mode, bytes, sha256 });
  return { status: 200, body: { policyWritten: true, path: POLICY_PATH, bytes, sha256, backup, requestId: id } };
}

const replaying = new Set<number>();
async function replayQueued(qid: number): Promise<{ status: number; body: unknown }> {
  if (replaying.has(qid)) return { status: 409, body: { error: "queued item is already being replayed", id: qid } };
  replaying.add(qid);
  try {
    return await replayQueuedOnce(qid);
  } finally {
    replaying.delete(qid);
  }
}

async function replayQueuedOnce(qid: number): Promise<{ status: number; body: unknown }> {
  if (modes.current() === "lockdown") return { status: 403, body: { error: "Proxy is in lockdown mode", id: qid } };
  const e = queue.get(qid);
  if (!e) return { status: 404, body: { error: "queued item not found", id: qid } };

  // Queued write-with-approval: re-run the write through handleWrite (in bypass
  // posture so it commits without re-prompting — the operator's /queue approval IS the
  // approval). Path policy is re-evaluated, so a now-boundary path still refuses.
  if (e.writeFile) {
    const wreq: ExecRequest = { writeFile: e.writeFile, reason: `[queued #${e.id}] ${e.reason ?? ""}` };
    const res = await handleWrite(wreq, e.id, "bypass", unverifiedSession());
    queue.remove(qid);
    return res;
  }

  if (e.cwd !== EMPTY_CWD) {
    return { status: 409, body: { error: `Refused: queued #${e.id} was recorded to run in ${e.cwd ?? "an unrecorded cwd"}, but commands now run only in ${EMPTY_CWD}. Discard it and re-run the command.`, id: qid } };
  }
  const req: ExecRequest = {
    command: e.command,
    args: e.args,
    profile: e.profile,
    credentials: e.credentials,
    reason: `[queued #${e.id}] ${e.reason ?? ""}`,
  };
  const profile = e.profile ? getProfile(e.profile) : undefined;
  const aws = e.awsProfile ? resolveAwsProfile(e.awsProfile) ?? undefined : undefined;
  if (e.awsProfile && (!aws || policy.evaluateAwsProfile(aws.name) === "deny")) {
    return { status: 409, body: { error: `Refused: queued #${e.id} names AWS profile ${e.awsProfile}, which is no longer usable. Discard it and re-run the command.`, id: qid } };
  }
  const res = await executeCommand(e.id, e.fullCommand, req, profile, modes.current(), `Queued #${e.id}, approved by the operator`, aws);
  queue.remove(qid);
  return res;
}

function readBody(req: IncomingMessage): Promise<string> {
  return new Promise((resolve, reject) => {
    const chunks: Buffer[] = [];
    req.on("data", (c: Buffer) => chunks.push(c));
    req.on("end", () => resolve(Buffer.concat(chunks).toString("utf-8")));
    req.on("error", reject);
  });
}

function sendJson(res: ServerResponse, status: number, body: unknown): void {
  res.writeHead(status, { "Content-Type": "application/json" });
  res.end(JSON.stringify(body));
}

const server = createServer(async (req, res) => {
  try {
    if (req.method === "POST" && req.url === "/exec") {
      // Snap ticks before the body. A process started while the body is read
      // has a later starttime and must not become this request's peer.
      // Peer credentials wait until a grant or an approval needs them.
      const arrived = readUptimeTicks();
      const body = JSON.parse(await readBody(req)) as ExecRequest;
      const refused = execSocketRefusal(body);
      if (refused) {
        sendJson(res, 403, { error: refused });
        return;
      }
      const auditSession: SessionAudit = { status: "unverified" };
      const result = await sessionAudit.run(auditSession, () => handleExec(body, req.socket, arrived, auditSession));
      sendJson(res, result.status, result.body);
      return;
    }
    if (isAskRoute(req.method, req.url)) {
      const result = await handleAsk(asks, req.url!, () => resolveFiler(req.socket), () => readBody(req));
      sendJson(res, result.status, result.body);
      return;
    }
    if (req.method === "GET" && req.url === "/status") {
      sendJson(res, 200, { ...modes.status(), requestCount: requestIds.issued, op: opStatus(), policyLint: policy.lintStatus(), idMismatches: sessions.idMismatches });
      return;
    }
    // Read-only dump of the enforced policy. The agent can't read the on-disk
    // policy.yaml (boundary file), so this is how it diffs its draft against what
    // the broker actually enforces. No secrets — policy globs aren't sensitive.
    if (req.method === "GET" && req.url === "/policy") {
      sendJson(res, 200, { ...policy.dump(), grants: grants.list() });
      return;
    }
    if (/^\/grants(?:[/?]|$)/.test(req.url ?? "")) {
      if (req.method === "GET" && req.url === "/grants") sendJson(res, 200, { grants: grants.list() });
      else sendJson(res, 403, { error: GRANT_WRITE_REFUSED });
      return;
    }
    // Which AWS profiles exist and what each resolves to, with the policy tier
    // alongside. Names/accounts/roles only — this endpoint never mints, and
    // there is deliberately no route anywhere that returns credentials.
    if (req.method === "GET" && req.url === "/aws/profiles") {
      const profiles = listAwsProfiles().map((p) => ({
        name: p.name,
        accountId: p.accountId,
        roleName: p.roleName,
        region: p.region,
        policy: policy.evaluateAwsProfile(p.name),
      }));
      sendJson(res, 200, { profiles });
      return;
    }
    if (req.method === "POST" && req.url === "/notify") {
      const arrived = readUptimeTicks();
      const body = JSON.parse(await readBody(req)) as { text?: string };
      if (!body.text || typeof body.text !== "string") {
        sendJson(res, 400, { error: "notify requires { text: string }" });
        return;
      }
      const label = (await sessions.observe(req.socket, {}, arrived)).label;
      const added = alertStore.add({ text: body.text, peer: alertPeer(label) }, callerKey(label));
      const requestId = requestIds.next();
      const who = label.id ?? "unverified";
      if (!added.ok) {
        audit.log({ timestamp: now(), requestId, action: "notify", decision: "deny", decisionReason: `notify rate limit (${who})`, mode: modes.current() });
        sendJson(res, 429, { error: "too many notifications; slow down" });
        return;
      }
      audit.log({ timestamp: now(), requestId, action: "notify", decision: "allow", decisionReason: `alert ${added.entry.id} stored (${body.text.length} chars) from ${who}`, mode: modes.current() });
      sendJson(res, 200, { stored: true, delivered: pane.alertSubscribers > 0, id: added.entry.id, chars: body.text.length });
      return;
    }
    sendJson(res, 404, { error: "Not found" });
  } catch (err) {
    sendJson(res, 500, { error: err instanceof Error ? err.message : String(err) });
  }
});

try { fs.mkdirSync(path.dirname(SOCKET), { recursive: true }); } catch {}
try { fs.unlinkSync(SOCKET); } catch {}
const resolvedPinnedCwd = (() => {
  try { return path.join(fs.realpathSync(path.dirname(SOCKET)), "empty-cwd"); } catch { return null; }
})();
if (!resolvedPinnedCwd) {
  console.error(`[cwd] FATAL: cannot resolve the socket directory ${path.dirname(SOCKET)}, so the pinned cwd ${EMPTY_CWD} cannot be checked against the broker's guarded tree.`);
  process.exit(1);
}
if (commandTouchesBoundary([], EMPTY_CWD, BROKER_DIR) || commandTouchesBoundary([], resolvedPinnedCwd, BROKER_DIR)) {
  console.error(`[cwd] FATAL: the pinned cwd ${EMPTY_CWD} (resolves to ${resolvedPinnedCwd}, derived from BROKER_SOCKET's directory) is inside the broker's guarded tree (${BROKER_DIR}, the directory of POLICY_PATH), so the boundary guard would refuse every command. Set BROKER_SOCKET to a directory outside it, e.g. BROKER_SOCKET=/run/the-broker/exec.sock.`);
  process.exit(1);
}
try { ensureEmptyCwd(EMPTY_CWD); } catch (e) { console.error(`[cwd] cannot create pinned cwd ${EMPTY_CWD}:`, e); }

server.listen(SOCKET, () => {
  // 0660: owner (nate) + group can connect. In production agent shares the
  // socket's group so it can send /exec, but cannot read your process memory
  // or the credential cache. File perms ARE the transport auth.
  try { fs.chmodSync(SOCKET, 0o660); } catch (e) { console.error("[socket] chmod failed:", e); }
  console.log(`the-broker listening on ${SOCKET} (mode 0660)`);
  console.log(`mode=${modes.current()}  profiles=${listProfiles().join(", ") || "(none configured)"}`);
  console.log(siteSummary());
});
