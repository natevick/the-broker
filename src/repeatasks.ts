import * as fs from "node:fs";
import * as path from "node:path";
import * as readline from "node:readline";
import { grantRefusal } from "./grants.js";
import { allowAlwaysTokens, commandArgv, type PolicyEngine } from "./policy.js";
import { autoReadFor } from "./readclass.js";

export const REPEAT_DEFAULT_DAYS = 7;
export const REPEAT_MAX_DAYS = 30;
export const REPEAT_MAX_GROUPS = 50;
const MAX_SHAPES = 2000;
const MAX_COMMANDS_PER_SHAPE = 2000;
const EXAMPLES = 5;
const DAY_MS = 86_400_000;
const MAX_TOKEN_BYTES = 2000;
const MAX_ARGV_BYTES = 8000;
const MAX_ACTION_CHARS = 64_000;
const MAX_EXAMPLE_CHARS = 500;
const MAX_COMMAND_CHARS = 2000;
const MAX_LABEL_CHARS = 128;
const MAX_CREDS = 32;
export const TRUNCATED_REFUSAL = "command too long to grant exactly";

type RepeatPolicy = Pick<PolicyEngine, "autoApproveReads" | "askFromDefault" | "fileAction" | "evaluateAwsProfile">;

export interface RepeatSession {
  id?: string;
  status: string;
  herdrPane?: string;
  claims?: string;
}

export interface RepeatGroup {
  shape: string;
  tool: string;
  count: number;
  approved: number;
  denied: number;
  timedOut: number;
  firstAt: string;
  lastAt: string;
  distinctCommands: number;
  examples: { command: string; count: number }[];
  argv: string[];
  argvCount: number;
  truncated: boolean;
  latestCommand: string;
  creds: string[];
  profile?: string;
  awsProfile?: string;
  session?: RepeatSession;
  autoNow: boolean;
  autoRefusal?: string;
  grantable: boolean;
  grantRefusal?: string;
}

export interface RepeatAsks {
  days: number;
  total: number;
  groups: RepeatGroup[];
}

type Kind = "approved" | "denied" | "timedOut";

interface Decided {
  at: number;
  stamp: string;
  kind: Kind;
  argv: string[];
  truncated: boolean;
  command: string;
  creds: string[];
  profile?: string;
  awsProfile?: string;
  awsAccountId?: string;
  awsRoleName?: string;
  session?: RepeatSession;
}

interface Acc {
  shape: string;
  count: number;
  approved: number;
  denied: number;
  timedOut: number;
  first: number;
  firstStamp: string;
  commands: Map<string, { count: number; latest: Decided }>;
  latest: Decided;
}

const APPROVED_REASON = /^(Approved by the operator|APPROVED once — Allow Always refused)/;

export function repeatDays(value: unknown): number {
  const n = typeof value === "number" ? Math.floor(value) : NaN;
  return Number.isFinite(n) ? Math.min(REPEAT_MAX_DAYS, Math.max(1, n)) : REPEAT_DEFAULT_DAYS;
}

export function shapeOf(argv: readonly string[]): string {
  const table = allowAlwaysTokens(argv);
  const tokens = table ?? [argv[0]!, ...argv.slice(1).filter((token) => !token.startsWith("-")).slice(0, 2)];
  return tokens.join(" ").slice(0, 200);
}

function kindOf(e: Record<string, unknown>): Kind | null {
  if (e.sudo === true || e.bytes !== undefined || e.sha256 !== undefined) return null;
  const reason = e.decisionReason;
  if (typeof reason !== "string") return null;
  if (e.decision === "allow" && APPROVED_REASON.test(reason)) return "approved";
  if (e.decision === "denied" && reason === "Denied by the operator") return "denied";
  if (e.decision === "timeout" && reason === "No response within timeout") return "timedOut";
  return null;
}

const strings = (value: unknown): string[] | null =>
  Array.isArray(value) && value.every((item) => typeof item === "string") ? (value as string[]) : null;

const text = (value: unknown): string | undefined => (typeof value === "string" && value !== "" ? value.slice(0, MAX_LABEL_CHARS) : undefined);

export function clampArgv(raw: readonly string[]): { argv: string[]; truncated: boolean } {
  const argv: string[] = [];
  let bytes = 0;
  let truncated = false;
  for (const token of raw) {
    let piece = token;
    if (Buffer.byteLength(piece) > MAX_TOKEN_BYTES) {
      piece = Buffer.from(piece).subarray(0, MAX_TOKEN_BYTES).toString();
      truncated = true;
    }
    const size = Buffer.byteLength(piece) + 1;
    if (bytes + size > MAX_ARGV_BYTES) {
      truncated = true;
      break;
    }
    bytes += size;
    argv.push(piece);
  }
  return { argv, truncated };
}

const clampText = (value: string, max: number) => (value.length > max ? `${value.slice(0, max - 1)}…` : value);

function sessionOf(value: unknown): RepeatSession | undefined {
  if (!value || typeof value !== "object") return undefined;
  const raw = value as Record<string, unknown>;
  const status = text(raw.status);
  if (!status) return undefined;
  return { status, ...(text(raw.id) ? { id: text(raw.id) } : {}), ...(text(raw.herdrPane) ? { herdrPane: text(raw.herdrPane) } : {}), ...(text(raw.claims) ? { claims: text(raw.claims) } : {}) };
}

export function decidedAsk(line: string, since: number): Decided | null {
  let e: Record<string, unknown>;
  try { e = JSON.parse(line) as Record<string, unknown>; } catch { return null; }
  if (!e || typeof e !== "object") return null;
  const kind = kindOf(e);
  const stamp = text(e.timestamp);
  const action = typeof e.action === "string" && e.action !== "" ? e.action : undefined;
  if (!kind || !stamp || !action) return null;
  const at = Date.parse(stamp);
  if (!Number.isFinite(at) || at < since) return null;
  const oversized = action.length > MAX_ACTION_CHARS;
  const { argv, truncated: cut } = clampArgv(strings(e.argv) ?? commandArgv(oversized ? action.slice(0, MAX_ACTION_CHARS) : action));
  if (argv.length === 0 || !argv[0]) return null;
  const truncated = cut || oversized;
  return {
    at,
    stamp: new Date(at).toISOString(),
    kind,
    argv,
    truncated,
    command: `${argv.join(" ")}${truncated ? " …" : ""}`,
    creds: (strings(e.credentials) ?? []).slice(0, MAX_CREDS).map((name) => name.slice(0, MAX_LABEL_CHARS)),
    profile: text(e.profile),
    awsProfile: text(e.awsProfile),
    awsAccountId: text(e.awsAccountId),
    awsRoleName: text(e.awsRoleName),
    session: sessionOf(e.session),
  };
}

function add(groups: Map<string, Acc>, d: Decided): boolean {
  const shape = shapeOf(d.argv);
  let acc = groups.get(shape);
  if (!acc) {
    if (groups.size >= MAX_SHAPES) return false;
    acc = { shape, count: 0, approved: 0, denied: 0, timedOut: 0, first: d.at, firstStamp: d.stamp, commands: new Map(), latest: d };
    groups.set(shape, acc);
  }
  acc.count++;
  acc[d.kind]++;
  if (d.at < acc.first) {
    acc.first = d.at;
    acc.firstStamp = d.stamp;
  }
  if (d.at >= acc.latest.at) acc.latest = d;
  const seen = acc.commands.get(d.command);
  if (seen !== undefined) {
    seen.count++;
    if (d.at >= seen.latest.at) seen.latest = d;
  } else if (acc.commands.size < MAX_COMMANDS_PER_SHAPE) acc.commands.set(d.command, { count: 1, latest: d });
  return true;
}

function mostAsked(acc: Acc): { count: number; latest: Decided } {
  let best: { count: number; latest: Decided } | undefined;
  for (const entry of acc.commands.values()) {
    if (!best || entry.count > best.count || (entry.count === best.count && entry.latest.at > best.latest.at)) best = entry;
  }
  return best ?? { count: 1, latest: acc.latest };
}

function present(acc: Acc, policy: RepeatPolicy): RepeatGroup {
  const chosen = mostAsked(acc);
  const d = chosen.latest;
  const read = autoReadFor(policy, d.argv, { credentials: d.creds, profile: d.profile, awsProfile: d.awsProfile });
  const refusal = d.truncated ? TRUNCATED_REFUSAL : grantRefusal(
    d.argv,
    { creds: d.creds, profile: d.profile, awsProfile: d.awsProfile, awsAccountId: d.awsAccountId, awsRoleName: d.awsRoleName },
    { fileAction: (command) => policy.fileAction(command), awsAllowed: (name) => policy.evaluateAwsProfile(name) !== "deny" },
  );
  const autoNow = "prefix" in read;
  const examples = [...acc.commands].sort((a, b) => b[1].count - a[1].count).slice(0, EXAMPLES).map(([command, entry]) => ({ command: clampText(command, MAX_EXAMPLE_CHARS), count: entry.count }));
  return {
    shape: acc.shape,
    tool: path.basename(d.argv[0]!),
    count: acc.count,
    approved: acc.approved,
    denied: acc.denied,
    timedOut: acc.timedOut,
    firstAt: acc.firstStamp,
    lastAt: acc.latest.stamp,
    distinctCommands: acc.commands.size,
    examples,
    argv: d.argv,
    argvCount: chosen.count,
    truncated: d.truncated,
    latestCommand: clampText(acc.latest.command, MAX_COMMAND_CHARS),
    creds: d.creds,
    ...(d.profile ? { profile: d.profile } : {}),
    ...(d.awsProfile ? { awsProfile: d.awsProfile } : {}),
    ...(d.session ? { session: d.session } : {}),
    autoNow,
    ...("refused" in read ? { autoRefusal: read.refused } : {}),
    grantable: refusal === null,
    ...(refusal ? { grantRefusal: refusal } : {}),
  };
}

export async function repeatAsks(auditPath: string, daysIn: unknown, policy: RepeatPolicy, now: () => number = Date.now): Promise<RepeatAsks> {
  const days = repeatDays(daysIn);
  const since = now() - days * DAY_MS;
  const groups = new Map<string, Acc>();
  let total = 0;
  let file: fs.promises.FileHandle;
  try {
    file = await fs.promises.open(auditPath, "r");
  } catch (err) {
    if ((err as NodeJS.ErrnoException).code === "ENOENT") return { days, total, groups: [] };
    throw err;
  }
  const lines = readline.createInterface({ input: file.createReadStream({ encoding: "utf-8" }), crlfDelay: Infinity });
  try {
    for await (const line of lines) {
      if (!line.includes("by the operator") && !line.includes("No response within timeout") && !line.includes("APPROVED once")) continue;
      const decided = decidedAsk(line, since);
      if (decided && add(groups, decided)) total++;
    }
  } finally {
    lines.close();
    await file.close().catch(() => undefined);
  }
  const ranked = [...groups.values()].sort((a, b) => b.count - a.count || b.latest.at - a.latest.at).slice(0, REPEAT_MAX_GROUPS);
  return { days, total, groups: ranked.map((acc) => present(acc, policy)) };
}
