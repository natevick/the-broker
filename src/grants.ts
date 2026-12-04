import * as fs from "node:fs";
import * as crypto from "node:crypto";
import { canon } from "./op.js";
import { canariesOpenedBy, commandArgv, parsePattern, starStarError, strictArgvMatches, type Action, type CommandInput } from "./policy.js";
import { BOOT_ID_RE, sessionPinAlive, type SessionMatch } from "./session.js";

export interface GrantContext {
  profile?: string;
  awsProfile?: string;
  /** Concrete AWS identity. Required when awsProfile is set; a profile name alone can be re-pointed. */
  awsAccountId?: string;
  awsRoleName?: string;
  creds: string[];
}

/** One claude process: pid, starttime, and the boot id those were read on. */
export interface GrantSessionPin {
  pid: number;
  starttime: number;
  /**
   * `/proc/sys/kernel/random/boot_id` when the pin was taken. Absent only on
   * grants written before boot ids. Those stay listed and never match.
   */
  bootId?: string;
  /** Root's short id, or `pid <n>`. Display only. */
  label?: string;
  /** The claim did not match the pin that already owned this id. Display only. */
  mismatch?: boolean;
  /** Recomputed when a grant is listed. Never written. */
  ended?: boolean;
}

/** `"*"` matches every caller, including unverified and cron. A pin matches one process. */
export type GrantSession = "*" | GrantSessionPin;

export interface Grant extends GrantContext {
  id: string;
  match: string;
  expiresAt: number | null;
  note: string;
  createdAt: number;
  uses: number;
  /**
   * Absent only on grants stored before session scope. Those stay global.
   * New grants always set `"*"` or a pin.
   */
  session?: GrantSession;
}

/** What the approval socket copies off the pending request. The client does not send this. */
export interface GrantRequestSession {
  status: "verified" | "unverified" | "mismatch";
  identity?: { pid: number; starttime: number; bootId?: string };
  shortId?: string;
}

export type GrantOp = "create" | "edit" | "extend" | "revoke" | "expire" | "use";
export type GrantReply = { ok: true; grant?: Grant; grants?: Grant[] } | { ok: false; error: string };
/** `persisted: false` means the grant is gone from memory but the last write failed. */
export type RevokeResult = { grant: Grant; persisted: boolean };

export interface GrantHooks {
  onEvent(op: GrantOp, grant: Grant, requestId?: number): void;
  awsAllowed(profile: string): boolean;
  /** Account and role a profile will mint. Direct AWS grants refuse when this is missing. */
  awsIdentity?(profile: string): { accountId: string; roleName: string } | undefined;
  /** File-tier action. Deny refuses the pattern at create and edit. */
  fileAction(command: CommandInput): Action;
  /**
   * The pinned process is still that pid and start time. Absent, or a throw,
   * means a session grant does not match and is shown as ended. The boot id
   * is checked separately: a different boot is ended even when this returns true.
   */
  sessionAlive?(pid: number, starttime: number): boolean;
}

/** Revoked ids kept so a rewritten file cannot resurrect them. Older ids are
 *  dropped past this bound. An id still present in the grants array, or
 *  revoked in memory but not yet written, stays even past the bound. */
export const TOMBSTONE_CAP = 256;

const MINUTE = 60_000;
const PRESETS: Record<string, number> = { "15m": 15 * MINUTE, "1h": 60 * MINUTE, "8h": 480 * MINUTE };
const DURATION_HELP = "duration must be 15m, 1h, 8h, until-midnight, indefinite, or a positive integer of milliseconds";

export function expiryFor(duration: unknown, now: number): number | null | undefined {
  if (duration === "indefinite") return null;
  if (duration === "until-midnight") return new Date(now).setHours(24, 0, 0, 0);
  if (typeof duration === "string" && Object.hasOwn(PRESETS, duration)) return now + PRESETS[duration]!;
  if (typeof duration === "number" && duration > 0 && Number.isSafeInteger(duration) && Number.isSafeInteger(now + duration)) return now + duration;
  return undefined;
}

/** Env-var names only. Newlines and other joiners must not alias two lists to one key. */
export const CRED_NAME_RE = /^[A-Za-z_][A-Za-z0-9_]*$/;

export function validCredList(creds: unknown): creds is string[] {
  return Array.isArray(creds) && creds.every((c) => typeof c === "string" && CRED_NAME_RE.test(c));
}

const credKey = (creds: string[]) => JSON.stringify([...new Set(creds)].sort());

export const sameContext = (a: GrantContext, b: GrantContext) =>
  a.profile === b.profile && a.awsProfile === b.awsProfile &&
  a.awsAccountId === b.awsAccountId && a.awsRoleName === b.awsRoleName &&
  credKey(a.creds) === credKey(b.creds);

/** Autonomous runs have no human at the prompt. A grant that injects credentials
 *  or an AWS role must not fire there; a credential-free grant still may. */
export function grantSkippedForAutonomous(g: GrantContext, autonomous: boolean): boolean {
  return autonomous && (g.creds.length > 0 || g.awsProfile !== undefined);
}

/** An exec-socket body that is trying to write a grant. `type` covers
 *  `{"type":"grant.create"}`, which has no key starting with "grant". */
export function isGrantWrite(body: unknown): boolean {
  if (!body || typeof body !== "object" || Array.isArray(body)) return false;
  const rec = body as Record<string, unknown>;
  return (typeof rec.type === "string" && rec.type.startsWith("grant"))
    || Object.keys(rec).some((k) => k.startsWith("grant"));
}

export const GRANT_WRITE_REFUSED = "Grants can only be created, edited, extended or revoked by a human on the approval socket.";
export const APPROVAL_TYPE_REFUSED = "Mode and activity operations are only accepted on the approval socket.";

/** What POST /exec must refuse before it is treated as a command.
 *  Grant writes keep their own error. `mode.*` and `activity.*` are approval-socket
 *  operations even when the body also carries a command. */
export function execSocketBlock(body: unknown): "grant" | "approval" | null {
  if (isGrantWrite(body)) return "grant";
  if (!body || typeof body !== "object" || Array.isArray(body)) return null;
  const type = (body as { type?: unknown }).type;
  if (typeof type !== "string") return null;
  if (type.startsWith("mode.") || type.startsWith("activity.")) return "approval";
  return null;
}

export function execSocketRefusal(body: unknown): string | null {
  switch (execSocketBlock(body)) {
    case "grant": return GRANT_WRITE_REFUSED;
    case "approval": return APPROVAL_TYPE_REFUSED;
    default: return null;
  }
}

const fail = (error: string): GrantReply => ({ ok: false, error });

/**
 * A pending argv is stored by joining tokens with spaces and reading that
 * string back as a pattern. `*` would become a wildcard, a space would split
 * into extra tokens, and an empty token would disappear. Refuse those and
 * make the operator type the pattern. Do not escape them on the way in.
 */
const PENDING_PATTERN_ERROR =
  "pending argv is not a pattern (a token contains `*`, `\"`, whitespace, or is empty). Type the pattern explicitly.";

function pendingArgvNeedsExplicitPattern(argv: readonly string[]): boolean {
  return argv.some((token) => token.length === 0 || /\s/.test(token) || token.includes("*") || token.includes('"'));
}

const UNWRITABLE_TOKEN = /[\u0000-\u001f\u007f-\u009f\u2028\u2029\p{Cf}]/u;

export function exactGrantPattern(argv: readonly string[]): string | null {
  if (argv.length === 0) return null;
  const parts: string[] = [];
  for (const [i, token] of argv.entries()) {
    if (UNWRITABLE_TOKEN.test(token)) return null;
    const quoted = token === "" || /[*"\\\s]/.test(token);
    if (i === 0 && quoted) return null;
    parts.push(quoted ? `"${token.replaceAll("\\", "\\\\").replaceAll('"', '\\"')}"` : token);
  }
  return parts.join(" ");
}

export function grantRefusal(
  argv: readonly string[],
  ctx: GrantContext,
  hooks: Pick<GrantHooks, "fileAction" | "awsAllowed">,
): string | null {
  const match = exactGrantPattern(argv);
  if (match === null) return "this exact command cannot be written as a grant pattern";
  const error = textError(match, "") ?? fileDenyError(match, hooks.fileAction) ?? contextError(ctx);
  if (error) return error;
  if (ctx.awsProfile && !hooks.awsAllowed(ctx.awsProfile)) return `AWS profile '${ctx.awsProfile}' is not permitted by policy`;
  return strictArgvMatches(argv, match) ? null : "the exact pattern does not match its own command";
}

/** Concrete commands a pattern can be reduced to. `*` becomes a literal `x`.
 *  `**` is checked as one literal token and as no tokens. A file deny on any
 *  of those commands refuses the grant. */
function grantProbeArgvs(match: string): string[][] {
  const parsed = parsePattern(match);
  const tokens = "tokens" in parsed ? parsed.tokens : [];
  const restAt = (t: { text: string; quoted: boolean }) => !t.quoted && t.text === "**";
  const build = (starStar: "one" | "none"): string[] => {
    const out: string[] = [];
    for (const token of tokens) {
      if (restAt(token)) {
        if (starStar === "one") out.push("x");
        continue;
      }
      out.push(!token.quoted && token.text.includes("*") ? token.text.replaceAll("*", "x") : token.text);
    }
    return out;
  };
  const forms = [build("one")];
  if (tokens.some(restAt)) forms.push(build("none"));
  return forms;
}

function fileDenyError(match: string, fileAction: (command: CommandInput) => Action): string | null {
  for (const argv of grantProbeArgvs(match)) {
    if (fileAction(argv) === "deny") {
      const shown = argv.length ? argv.join(" ") : "(empty)";
      return `pattern is denied by policy (${shown}). A grant cannot widen a file deny`;
    }
  }
  return null;
}

function textError(match: unknown, note: unknown): string | null {
  if (typeof match !== "string" || !match.trim() || match.length > 500 || /[\r\n]/.test(match)) {
    return "match must be a single-line, non-empty string of at most 500 chars";
  }
  // Same language as an allow rule. `**` only as the last token; the canary
  // probe uses the strict argv matcher because a grant turns ask into allow.
  const star = starStarError(match);
  if (star) return star;
  const opened = canariesOpenedBy(match);
  if (opened.length) return `pattern would allow-list bypass canaries: ${opened.join(", ")}`;
  return typeof note === "string" && note.length <= 200 ? null : "note must be a string of at most 200 chars";
}

function contextError(ctx: GrantContext): string | null {
  const names = [ctx.profile, ctx.awsProfile].filter((v) => v !== undefined);
  if (names.some((v) => typeof v !== "string" || !v)) return "profile and awsProfile must be non-empty strings";
  if (!validCredList(ctx.creds)) return "creds must be a list of names matching /^[A-Za-z_][A-Za-z0-9_]*$/";
  if (Boolean(ctx.profile) !== (ctx.creds.length > 0)) return "profile and creds must be given together";
  if (ctx.awsProfile) {
    if (typeof ctx.awsAccountId !== "string" || !ctx.awsAccountId || typeof ctx.awsRoleName !== "string" || !ctx.awsRoleName) {
      return "AWS grant must record the account id and role name";
    }
  } else if (ctx.awsAccountId !== undefined || ctx.awsRoleName !== undefined) {
    return "account and role require an AWS profile";
  }
  return null;
}

/** Short id, or the broker's `pid <n>` label when the root has no session id. */
const GRANT_SESSION_LABEL_RE = /^(?:pid [1-9][0-9]{0,10}|[A-Za-z0-9][A-Za-z0-9._:-]{0,63})$/;
const CLIENT_SCOPE_KEYS = ["session", "pid", "starttime", "sessionPid", "sessionStart"] as const;

/** Display text for a grant's session. `ended` is set by list(), not by disk. */
export function grantScopePhrase(g: { session?: GrantSession }): string {
  if (!g.session || g.session === "*") return "all sessions";
  if (g.session.ended) return "session ended";
  const label = g.session.label ? ` ${g.session.label}` : "";
  const mismatch = g.session.mismatch ? " ID mismatch" : "";
  return `session${label}${mismatch}`;
}

function sessionShape(session: unknown): boolean {
  if (session === undefined || session === "*") return true;
  if (!session || typeof session !== "object" || Array.isArray(session)) return false;
  const s = session as Record<string, unknown>;
  for (const key of Object.keys(s)) {
    if (key !== "pid" && key !== "starttime" && key !== "bootId" && key !== "label" && key !== "mismatch" && key !== "ended") return false;
  }
  if (typeof s.pid !== "number" || !Number.isSafeInteger(s.pid) || s.pid <= 1) return false;
  if (typeof s.starttime !== "number" || !Number.isSafeInteger(s.starttime) || s.starttime < 0) return false;
  if (s.bootId !== undefined && (typeof s.bootId !== "string" || !BOOT_ID_RE.test(s.bootId.toLowerCase()))) return false;
  if (s.label !== undefined && (typeof s.label !== "string" || !GRANT_SESSION_LABEL_RE.test(s.label))) return false;
  if (s.mismatch !== undefined && typeof s.mismatch !== "boolean") return false;
  if (s.ended !== undefined && typeof s.ended !== "boolean") return false;
  return true;
}

/** Drop a persisted `ended`. Liveness is recomputed from the process, not the file. */
function withoutEnded(g: Grant): Grant {
  if (!g.session || g.session === "*") return g;
  const pin: GrantSessionPin = { pid: g.session.pid, starttime: g.session.starttime };
  if (typeof g.session.bootId === "string") pin.bootId = g.session.bootId.toLowerCase();
  if (g.session.label) pin.label = g.session.label;
  if (g.session.mismatch) pin.mismatch = true;
  return { ...g, session: pin };
}

function clientSentIdentity(m: Record<string, unknown>): boolean {
  return CLIENT_SCOPE_KEYS.some((key) => m[key] !== undefined);
}

function pinIdentity(identity: { pid: number; starttime: number; bootId?: string } | undefined): identity is { pid: number; starttime: number; bootId: string } {
  return !!identity
    && typeof identity.pid === "number" && Number.isSafeInteger(identity.pid) && identity.pid > 1
    && typeof identity.starttime === "number" && Number.isSafeInteger(identity.starttime) && identity.starttime >= 0
    && typeof identity.bootId === "string" && BOOT_ID_RE.test(identity.bootId.toLowerCase());
}

type GrantSource = GrantContext & { action: string; argv?: readonly string[]; session?: GrantRequestSession };

/**
 * The client may say "this request" or "all sessions". It may not name a pid.
 * Omitted scope plus a verified pending request pins that request. Omitted
 * scope with no request stays global, which is what a direct create and the
 * older callers do.
 */
function resolveCreateSession(m: Record<string, unknown>, from?: GrantSource): { ok: true; session: GrantSession } | { ok: false; error: string } {
  if (clientSentIdentity(m)) return { ok: false, error: "session scope cannot be set by the client" };
  const scope = m.scope;
  if (scope !== undefined && scope !== "request" && scope !== "all" && scope !== "*") {
    return { ok: false, error: 'scope must be "request", "all", or "*"' };
  }
  if (scope === "all" || scope === "*") return { ok: true, session: "*" };
  const wantsRequest = scope === "request" || (scope === undefined && from?.session !== undefined);
  if (!wantsRequest) return { ok: true, session: "*" };
  if (!from?.session) return { ok: false, error: "no session selected" };
  const src = from.session;
  if ((src.status !== "verified" && src.status !== "mismatch") || !pinIdentity(src.identity)) {
    return { ok: false, error: "requesting session is unverified; choose all sessions explicitly" };
  }
  const pin: GrantSessionPin = { pid: src.identity.pid, starttime: src.identity.starttime, bootId: src.identity.bootId.toLowerCase() };
  if (src.shortId && GRANT_SESSION_LABEL_RE.test(src.shortId)) pin.label = src.shortId;
  if (src.status === "mismatch") pin.mismatch = true;
  return { ok: true, session: pin };
}

const sound = (g: any): g is Grant =>
  !!g && typeof g.id === "string" && typeof g.match === "string" && !canariesOpenedBy(g.match).length &&
  validCredList(g.creds) &&
  (g.expiresAt === null || typeof g.expiresAt === "number") &&
  typeof g.uses === "number" && typeof g.createdAt === "number" && typeof g.note === "string" &&
  [g.profile, g.awsProfile].every((v) => v === undefined || typeof v === "string") &&
  textError(g.match, g.note) === null &&
  contextError({ profile: g.profile, awsProfile: g.awsProfile, awsAccountId: g.awsAccountId, awsRoleName: g.awsRoleName, creds: g.creds }) === null &&
  sessionShape(g.session);

export class GrantStore {
  private grants: Grant[] = [];
  /** Ids removed by revoke. Written beside `grants` so a later load cannot resurrect them. */
  private tombstones = new Set<string>();
  /** Revokes whose write has not landed. Trim must not forget these. */
  private unpersisted = new Set<string>();
  /** Memory is ahead of disk. The next prune or mutation retries the write. */
  private dirty = false;

  constructor(private file: string, private hooks: GrantHooks, private clock: () => number = Date.now) {}

  load(): void {
    let st: fs.Stats;
    try {
      st = fs.statSync(this.file);
    } catch (e) {
      if ((e as NodeJS.ErrnoException).code !== "ENOENT") console.error("[grants] cannot read grants file:", e);
      return;
    }
    // A world-readable or foreign-owned grants file is not a source of rules.
    const uid = process.getuid?.();
    if ((st.mode & 0o777) !== 0o600 || (uid !== undefined && st.uid !== uid)) {
      console.error(`[grants] refusing ${this.file}: must be mode 0600 and owned by uid ${uid ?? "?"} (mode ${(st.mode & 0o777).toString(8)}, owner ${st.uid})`);
      return;
    }
    let raw: string;
    try {
      raw = fs.readFileSync(this.file, "utf-8");
    } catch (e) {
      console.error("[grants] cannot read grants file:", e);
      return;
    }
    try {
      const parsed = JSON.parse(raw) as { grants?: unknown; revoked?: unknown };
      if (!Array.isArray(parsed.grants)) throw new Error("grants file has no grants array");
      const loaded = parsed.grants as unknown[];
      const revoked = Array.isArray(parsed.revoked) ? parsed.revoked.filter((id): id is string => typeof id === "string") : [];
      this.tombstones = new Set(revoked);
      const soundGrants = loaded.filter(sound).map(withoutEnded);
      // Protect ids before dropping them from memory. Forgetting a tombstone
      // whose grant is still in this file would load that grant.
      this.trimTombstones(soundGrants.map((g) => g.id));
      this.grants = soundGrants.filter((g) => !this.tombstones.has(g.id));
      if (this.grants.length < loaded.length) console.error(`[grants] dropped ${loaded.length - this.grants.length} malformed, canary-opening, or revoked grant(s) on load`);
    } catch (e) {
      console.error("[grants] grants file is corrupt, quarantining it and starting empty:", e);
      fs.renameSync(this.file, `${this.file}.corrupt`);
    }
    this.prune();
  }

  list(): Grant[] {
    this.prune();
    return this.grants.filter((g) => !this.tombstones.has(g.id)).map((g) => this.present(g));
  }

  find(command: CommandInput, ctx: GrantContext, autonomous = false, request?: SessionMatch): Grant | undefined {
    this.prune();
    const argv = commandArgv(command);
    return this.grants.find((g) => !this.tombstones.has(g.id) && !grantSkippedForAutonomous(g, autonomous) && strictArgvMatches(argv, g.match) && sameContext(g, ctx) && this.sessionMatches(g, request));
  }

  /**
   * Count a run that already happened. Memory and the audit event update even
   * when the write fails; a counter must never refuse the execution.
   */
  use(idOrGrant: string | Grant, requestId: number): void {
    const id = typeof idOrGrant === "string" ? idOrGrant : idOrGrant.id;
    const g = this.grants.find((x) => x.id === id && !this.tombstones.has(x.id));
    if (!g) return;
    const next = { ...g, uses: g.uses + 1 };
    this.grants = this.grants.map((x) => (x.id === g.id ? next : x));
    this.persist();
    this.hooks.onEvent("use", next, requestId);
  }

  /**
   * Remove the grant from memory before the write. A failed save is not "unknown
   * id": find() stays empty, and the caller reports that disk was not updated.
   * The id is tombstoned so the next successful write (including a prune retry)
   * keeps a restart from bringing an indefinite grant back.
   */
  revoke(id: string): RevokeResult | undefined {
    const g = this.grants.find((x) => x.id === id && !this.tombstones.has(x.id));
    if (!g) return undefined;
    this.tombstones.add(g.id);
    this.unpersisted.add(g.id);
    this.grants = this.grants.filter((x) => x.id !== g.id);
    this.trimTombstones();
    const persisted = this.persist();
    this.hooks.onEvent("revoke", g);
    return { grant: g, persisted };
  }

  prune(): void {
    const now = this.clock();
    const expired = this.grants.filter((g) => g.expiresAt !== null && g.expiresAt <= now);
    if (expired.length) {
      const drop = new Set(expired);
      this.grants = this.grants.filter((g) => !drop.has(g));
      this.dirty = true;
      for (const g of expired) this.hooks.onEvent("expire", g);
    }
    // Also retries a revoke/expiry whose write failed. Until that retry lands,
    // a process restart reloads the previous file.
    if (this.dirty) this.persist();
  }

  apply(op: string, m: Record<string, unknown>, from?: GrantSource, requestId?: number): GrantReply {
    this.prune();
    if (op === "list") return { ok: true, grants: this.list() };
    if (op === "create") return this.create(m, from, requestId);
    if (op === "revoke") {
      const result = this.revoke(typeof m.id === "string" ? m.id : "");
      if (!result) return fail("no such grant");
      if (!result.persisted) return fail("revoked in memory; NOT persisted");
      return { ok: true, grant: result.grant };
    }
    const g = this.grants.find((x) => x.id === m.id);
    if (!g) return fail("no such grant");
    if (op === "extend") {
      if (m.scope !== undefined || clientSentIdentity(m)) return fail("session scope cannot be changed");
      const expiresAt = expiryFor(m.duration, this.clock());
      return expiresAt === undefined ? fail(`extend needs an explicit duration: ${DURATION_HELP}`) : this.replace(g, { ...g, expiresAt }, "extend");
    }
    if (op === "edit") {
      if (m.scope !== undefined || clientSentIdentity(m)) return fail("session scope cannot be changed");
      const edited = { ...g, match: m.match ?? g.match, note: m.note ?? g.note } as Grant;
      const error = textError(edited.match, edited.note) ?? fileDenyError(edited.match, this.hooks.fileAction);
      return error ? fail(error) : this.replace(g, edited, "edit");
    }
    return fail(`unknown grant operation '${op}'`);
  }

  private create(m: Record<string, unknown>, from: GrantSource | undefined, requestId?: number): GrantReply {
    if (m.root !== undefined || m.sudo !== undefined) return fail("root requests are not grantable");
    const scope = resolveCreateSession(m, from);
    if (!scope.ok) return fail(scope.error);
    const rawProfile = (from ? from.profile : m.profile) as unknown;
    // Exec compares getProfile()'s canonical name. Store that, or "Personal" never matches.
    // Account and role come from the resolver (direct create) or the pending request
    // the human saw. A client-supplied account id is never trusted.
    const ctx: GrantContext = {
      profile: typeof rawProfile === "string" ? canon(rawProfile) : (rawProfile as string | undefined),
      awsProfile: (from ? from.awsProfile : m.awsProfile) as string | undefined,
      creds: from ? from.creds : (m.creds ?? []) as string[],
    };
    const note = m.note ?? "";
    // The real argv when this grant approves a pending request. A missing
    // match stores those tokens joined by spaces, and only when every token
    // is a literal: no `*`, no whitespace, not empty. `?` stays `?` because
    // a token with no `*` is already an exact match. A UI that pre-fills
    // `match` with that same join is the same trap when a token contains `*`.
    const pendingArgv = from ? (from.argv ? [...from.argv] : commandArgv(from.action)) : undefined;
    const joinedPending = pendingArgv?.join(" ");
    if (pendingArgv && m.match === undefined && pendingArgvNeedsExplicitPattern(pendingArgv)) return fail(PENDING_PATTERN_ERROR);
    // Compare tokens, not bytes: extra or different whitespace is the same pre-fill.
    const parsedMatch = typeof m.match === "string" ? parsePattern(m.match) : undefined;
    const matchTokens =
      parsedMatch && "tokens" in parsedMatch && parsedMatch.tokens.every((t) => !t.quoted)
        ? parsedMatch.tokens.map((t) => t.text)
        : undefined;
    const prefilled = !!pendingArgv && !!matchTokens && matchTokens.length === pendingArgv.length
      && matchTokens.every((token, i) => token === pendingArgv[i]);
    if (prefilled && pendingArgv!.some((token) => token.includes("*"))) {
      return fail(PENDING_PATTERN_ERROR);
    }
    const requestedMatch = m.match === undefined && pendingArgv ? joinedPending : m.match;
    const matchError = textError(requestedMatch, note);
    if (matchError) return fail(matchError);
    const match = requestedMatch as string;
    if (pendingArgv && !strictArgvMatches(pendingArgv, match)) return fail("pattern does not match the pending request it was made from");
    const denied = fileDenyError(match, this.hooks.fileAction);
    if (denied) return fail(denied);
    if (typeof ctx.awsProfile === "string" && ctx.awsProfile) {
      if (!this.hooks.awsAllowed(ctx.awsProfile)) return fail(`AWS profile '${ctx.awsProfile}' is not permitted by policy`);
      if (from) {
        ctx.awsAccountId = from.awsAccountId;
        ctx.awsRoleName = from.awsRoleName;
      } else {
        const idn = this.hooks.awsIdentity?.(ctx.awsProfile);
        if (!idn?.accountId || !idn.roleName) return fail(`AWS profile '${ctx.awsProfile}' has no resolvable account and role`);
        ctx.awsAccountId = idn.accountId;
        ctx.awsRoleName = idn.roleName;
      }
    }
    const error = contextError(ctx);
    if (error) return fail(error);
    const now = this.clock();
    const expiresAt = expiryFor(m.duration ?? "15m", now);
    if (expiresAt === undefined) return fail(DURATION_HELP);
    let id: string;
    do id = crypto.randomBytes(4).toString("hex"); while (this.grants.some((g) => g.id === id) || this.tombstones.has(id));
    // The pending request this grant approves is the first use. Later uses are
    // counted only after that command actually runs (see executeCommand).
    const grant: Grant = { id, match, creds: [...new Set(ctx.creds)].sort(), expiresAt, note: note as string, createdAt: now, uses: from ? 1 : 0, session: scope.session };
    if (ctx.profile) grant.profile = ctx.profile;
    if (ctx.awsProfile) grant.awsProfile = ctx.awsProfile;
    if (ctx.awsAccountId) grant.awsAccountId = ctx.awsAccountId;
    if (ctx.awsRoleName) grant.awsRoleName = ctx.awsRoleName;
    const prev = this.grants;
    const wasDirty = this.dirty;
    this.grants = [...this.grants, grant];
    if (!this.persist()) {
      this.grants = prev;
      this.dirty = wasDirty;
      return fail("could not persist grants.json; nothing changed");
    }
    this.hooks.onEvent("create", grant, requestId);
    return { ok: true, grant };
  }

  private replace(g: Grant, next: Grant | null, op: GrantOp, requestId?: number): GrantReply {
    const grants = this.grants.flatMap((x) => (x !== g ? [x] : next ? [next] : []));
    const prev = this.grants;
    const wasDirty = this.dirty;
    this.grants = grants;
    if (!this.persist()) {
      this.grants = prev;
      this.dirty = wasDirty;
      return fail("could not persist grants.json; nothing changed");
    }
    this.hooks.onEvent(op, next ?? g, requestId);
    return { ok: true, grant: next ?? g };
  }

  /**
   * A session pin matches only that process on the same boot, and only while
   * it is still alive. `*` and a legacy absent scope match any caller. A pin
   * with no boot id, or a boot id from another boot, does not match.
   */
  private sessionMatches(g: Grant, request: SessionMatch | undefined): boolean {
    const scope = g.session;
    if (scope === undefined || scope === "*") return true;
    const id = request?.identity;
    if (!id || id.pid !== scope.pid || id.starttime !== scope.starttime) return false;
    if (!scope.bootId || !id.bootId || scope.bootId.toLowerCase() !== id.bootId.toLowerCase()) return false;
    return this.sessionLive(scope);
  }

  private sessionLive(scope: GrantSessionPin): boolean {
    const hook = this.hooks.sessionAlive;
    if (!hook) return false;
    return sessionPinAlive(scope, hook);
  }

  /** Copy a pinned grant so `ended` is not written back on the next save. */
  private present(g: Grant): Grant {
    if (!g.session || g.session === "*") return g;
    return { ...g, session: { ...g.session, ended: !this.sessionLive(g.session) } };
  }

  /** Write current memory. On failure memory is left as the caller set it and `dirty` stays set. */
  private persist(): boolean {
    const tmp = `${this.file}.${process.pid}.tmp`;
    try {
      fs.rmSync(tmp, { force: true });
      fs.writeFileSync(
        tmp,
        JSON.stringify({ version: 1, grants: this.grants, revoked: [...this.tombstones] }, null, 2),
        { mode: 0o600, flag: "wx" },
      );
      fs.renameSync(tmp, this.file);
      this.dirty = false;
      this.unpersisted.clear();
      return true;
    } catch (e) {
      console.error("[grants] persist failed:", e);
      this.dirty = true;
      return false;
    }
  }

  /** Drop the oldest tombstones past the cap. `resident` ids are grants in the
   *  file being loaded; they are not in `this.grants` yet. */
  private trimTombstones(resident: readonly string[] = []): void {
    const protect = new Set<string>(resident);
    for (const g of this.grants) protect.add(g.id);
    for (const id of this.unpersisted) protect.add(id);
    const ordered = [...this.tombstones];
    const pinned = ordered.filter((id) => protect.has(id));
    const room = Math.max(0, TOMBSTONE_CAP - pinned.length);
    const keep = new Set<string>([...pinned, ...ordered.filter((id) => !protect.has(id)).slice(-room)]);
    if (keep.size === ordered.length) return;
    this.tombstones = new Set(ordered.filter((id) => keep.has(id)));
    this.dirty = true;
  }
}
