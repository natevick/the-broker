// Terminal approval channel — a unix socket that the `broker-approve` TUI
// connects to from the operator's cmux Dock pane (over Tailscale SSH as operator).
//
// SECURITY: the socket is 0600 owned by the broker user (operator). Socket perms
// ARE the auth — the agent (agent) cannot open it, so it cannot approve its own
// requests. That out-of-band guarantee is why approvals may render in a
// terminal at all. Do NOT relax the mode,
// and do NOT move this onto a channel the agent holds credentials for (e.g. the
// cmux socket, whose password agent has).
import * as net from "node:net";
import * as fs from "node:fs";
import type { AlertControl } from "./alerts.js";
import { ASK_ID_RE, type AskControl } from "./asks.js";
import type { AuditLogger } from "./audit.js";
import { expiryFor, type GrantOp, type GrantRequestSession, type GrantStore } from "./grants.js";
import type { ModeManager } from "./modes.js";
import { commandArgv } from "./policy.js";
import type { RepeatAsks } from "./repeatasks.js";
import { sessionForWire } from "./session.js";
import { decisionFor, offersAllowAlways, type AllowAlwaysCommit, type ApprovalRequest, type ApprovalResult, type QueueControl } from "./approval.js";

/** How many audit lines a new activity subscriber is shown before the live tail. */
const ACTIVITY_TAIL = 200;

export interface PaneServices {
  audit?: AuditLogger;
  modes?: ModeManager;
  /** Called after a mode change has already landed. Must not undo it. */
  auditMode?(status: { mode: string; expiresAt: number | null }, reason: string): void;
  /** Installs an Allow Always rule from the pending argv. Absent means nothing is installed. */
  onAllowAlways?: AllowAlwaysCommit;
  repeatAsks?(days: unknown): Promise<RepeatAsks>;
  queue?: QueueControl;
  alerts?: AlertControl;
  asks?: AskControl;
}

const BYPASS_DURATION = "bypass needs a finite duration: 15m, 1h, 8h, until-midnight, or a positive integer of milliseconds";

/** Bypass has to end. `indefinite` and a missing duration are refused. */
function bypassMs(duration: unknown, now: number): number | undefined {
  if (duration === "indefinite" || duration === undefined) return undefined;
  const expiresAt = expiryFor(duration, now);
  if (expiresAt === undefined || expiresAt === null) return undefined;
  const ms = expiresAt - now;
  if (ms <= 0 || !Number.isSafeInteger(ms)) return undefined;
  return ms;
}

/** The add frame. The pid stays on the in-memory request so a grant can pin it.
 *  stsMinted is false: STS is minted only after the human approves. timeoutMs
 *  is the window the countdown drains across, not a second expiry. */
function approvalFrame(req: ApprovalRequest, expiresAt?: number, timeoutMs?: number): Record<string, unknown> {
  const { session: _session, ...rest } = req;
  const session = sessionForWire(req.session);
  const frame: Record<string, unknown> = { type: "add", ...rest, ...(session ? { session } : {}), expiresAt };
  if (req.aws) frame.aws = { ...req.aws, stsMinted: false };
  if (timeoutMs !== undefined) frame.timeoutMs = timeoutMs;
  return frame;
}

/** Identity for create-from-pending. Missing means the older global default. */
function grantSessionFrom(req: ApprovalRequest): GrantRequestSession | undefined {
  const label = req.session;
  if (!label) return undefined;
  const status = label.status === "verified" || label.status === "mismatch" ? label.status : "unverified";
  const identity = typeof label.pid === "number" && Number.isSafeInteger(label.pid) && label.pid > 1
    && typeof label.starttime === "number" && Number.isSafeInteger(label.starttime) && label.starttime >= 0
    ? { pid: label.pid, starttime: label.starttime, ...(typeof label.bootId === "string" ? { bootId: label.bootId } : {}) }
    : undefined;
  return { status, identity, shortId: label.id };
}

interface Pending {
  req: ApprovalRequest;
  resolve: (r: ApprovalResult) => void;
  settled: boolean;
  expiresAt?: number;
  timeoutMs?: number;
}

export class PaneApproval {
  private server: net.Server;
  private clients = new Set<net.Socket>();
  private pending = new Map<number, Pending>();
  private grantClients = new Set<net.Socket>();
  private activityClients = new Set<net.Socket>();
  private modeClients = new Set<net.Socket>();
  private queueClients = new Set<net.Socket>();
  private alertClients = new Set<net.Socket>();
  private askClients = new Set<net.Socket>();
  private grantFor = new Map<number, string>();
  /** Set when chmod 0600 fails. Clients already in `clients` are destroyed;
   *  a connection that arrives after that must not be kept either. */
  private chmodFailed = false;

  constructor(private socketPath: string, private grants?: GrantStore, private services?: PaneServices) {
    this.server = net.createServer((sock) => this.onClient(sock));
    // Read-only fan-out. Nothing in this listener writes the audit file.
    services?.audit?.follow((line) => {
      for (const c of this.activityClients) this.send(c, { type: "activity", line });
    });
  }

  start(): void {
    try { fs.unlinkSync(this.socketPath); } catch {}
    this.server.on("error", (e) => console.error("[pane] server error:", e));
    // 0177 makes the socket 0600 at bind. chmod is still the boundary; without
    // this mask the socket follows the process umask (often 0755) until chmod
    // runs, and agent can connect in that gap. A unix-socket bind happens inside
    // listen() itself, so the umask is restored as soon as listen() returns:
    // waiting for the async callback left startup creating owner-only files
    // (the pinned cwd came out 0600 and every spawn failed with EACCES).
    const prevUmask = process.umask(0o177);
    let umaskRestored = false;
    const restoreUmask = () => {
      if (umaskRestored) return;
      umaskRestored = true;
      process.umask(prevUmask);
    };
    this.server.once("error", restoreUmask);
    try {
      this.server.listen(this.socketPath, () => {
        try {
          fs.chmodSync(this.socketPath, 0o600); // the boundary — broker user only
          console.log(`[pane] approval socket ${this.socketPath} (0600)`);
        } catch (e) {
          // Fail loud AND closed: an unrestricted socket would let agent self-approve.
          // close() stops new accepts but leaves sockets already in `clients`.
          console.error("[pane] FATAL: chmod 0600 failed, closing socket:", e);
          this.chmodFailed = true;
          for (const sock of this.clients) {
            try { sock.destroy(); } catch { /* already gone */ }
          }
          this.server.close();
        } finally {
          restoreUmask();
        }
      });
    } finally {
      restoreUmask();
    }
  }

  /** True when at least one approval pane is attached. */
  get connected(): boolean {
    return this.clients.size > 0;
  }

  private onClient(sock: net.Socket): void {
    if (this.chmodFailed) {
      sock.destroy();
      return;
    }
    this.clients.add(sock);
    sock.setEncoding("utf-8");
    // Replay outstanding requests so a pane opened mid-flight still sees them.
    for (const p of this.pending.values()) this.send(sock, approvalFrame(p.req, p.expiresAt, p.timeoutMs));

    let buf = "";
    sock.on("data", (chunk: string) => {
      buf += chunk;
      let nl: number;
      while ((nl = buf.indexOf("\n")) >= 0) {
        const line = buf.slice(0, nl).trim();
        buf = buf.slice(nl + 1);
        if (line) this.onLine(sock, line);
      }
    });
    const drop = () => {
      this.clients.delete(sock);
      this.grantClients.delete(sock);
      this.activityClients.delete(sock);
      this.modeClients.delete(sock);
      this.queueClients.delete(sock);
      this.alertClients.delete(sock);
      this.askClients.delete(sock);
    };
    sock.on("close", drop);
    sock.on("error", drop);
  }

  private onLine(sock: net.Socket, line: string): void {
    let msg: { id?: number; decision?: string; type?: unknown };
    try { msg = JSON.parse(line); } catch { return; }
    try {
      if (typeof msg.type === "string" && msg.type.startsWith("grant.")) {
        this.onGrant(sock, msg as Record<string, unknown> & { type: string });
        return;
      }
      if (typeof msg.type === "string" && msg.type.startsWith("activity.")) {
        this.onActivity(sock, msg as Record<string, unknown> & { type: string });
        return;
      }
      if (typeof msg.type === "string" && msg.type.startsWith("queue.")) {
        void this.onQueue(sock, msg as Record<string, unknown> & { type: string });
        return;
      }
      if (typeof msg.type === "string" && msg.type.startsWith("alerts.")) {
        this.onAlerts(sock, msg as Record<string, unknown> & { type: string });
        return;
      }
      if (typeof msg.type === "string" && msg.type.startsWith("asks.")) {
        this.onAsks(sock, msg as Record<string, unknown> & { type: string });
        return;
      }
      if (msg.type === "repeat-asks") {
        void this.onRepeatAsks(sock, msg as Record<string, unknown>);
        return;
      }
      if (typeof msg.type === "string" && msg.type.startsWith("mode.")) {
        this.onMode(sock, msg as Record<string, unknown> & { type: string });
        return;
      }
      const p = msg.id != null ? this.pending.get(msg.id) : undefined;
      if (!p || p.settled) return;
      const decision = decisionFor(msg.decision, !!p.req.root);
      if (!decision) return;
      if (decision !== "allow_always") {
        this.settle(msg.id!, { decision });
        return;
      }
      // Credentialed and AWS requests still run once. They do not install a
      // rule: Allow Always must not widen a credential scope. Root never
      // reaches here; decisionFor already turned that into a denial.
      if (!offersAllowAlways(p.req)) {
        this.settle(msg.id!, {
          decision: "allow_always",
          installed: false,
          detail: p.req.allowAlwaysNote ?? "Allow Always isn't available for this command; approve once or create a grant",
        });
        return;
      }
      const outcome = p.req.argv?.length
        ? (this.services?.onAllowAlways?.(p.req.argv) ?? {
            installed: false,
            detail: "Allow Always isn't available for this command; approve once or create a grant",
          })
        : {
            installed: false,
            detail: p.req.allowAlwaysNote ?? "Allow Always isn't available for this command; approve once or create a grant",
          };
      this.settle(msg.id!, { decision: "allow_always", installed: outcome.installed, detail: outcome.detail });
    } catch (e) {
      this.send(sock, { ok: false, error: e instanceof Error ? e.message : String(e) });
    }
  }

  /**
   * Read-only audit tail. Subscribers receive the same JSONL lines the file
   * got. Any other `activity.*` op is refused and writes nothing.
   */
  private onActivity(sock: net.Socket, msg: Record<string, unknown> & { type: string }): void {
    const op = msg.type.slice("activity.".length);
    const reply = (r: object) => this.send(sock, { type: "activity.result", op, ref: msg.ref, ...r });
    if (op !== "subscribe") return reply({ ok: false, error: "activity is read-only" });
    if (!this.services?.audit) return reply({ ok: false, error: "activity is not enabled" });
    this.activityClients.add(sock);
    reply({ ok: true });
    for (const line of this.services.audit.tail(ACTIVITY_TAIL)) this.send(sock, { type: "activity", line });
  }

  private async onQueue(sock: net.Socket, msg: Record<string, unknown> & { type: string }): Promise<void> {
    const op = msg.type.slice("queue.".length);
    const reply = (r: object) => this.send(sock, { type: "queue.result", op, ref: msg.ref, ...r });
    const queue = this.services?.queue;
    if (!queue) return reply({ ok: false, error: "the queue is not enabled" });
    try {
      if (op === "list") return reply({ ok: true, items: queue.list() });
      if (op === "subscribe") {
        this.queueClients.add(sock);
        return reply({ ok: true, items: queue.list() });
      }
      const id = msg.id;
      if (op !== "approve" && op !== "deny") return reply({ ok: false, error: "unknown queue operation" });
      if (typeof id !== "number" || !Number.isSafeInteger(id)) return reply({ ok: false, error: "id must be a queued item id" });
      if (op === "deny") {
        if (queue.approving(id)) return reply({ ok: false, id, error: "queued item is being approved" });
        return reply(queue.deny(id) ? { ok: true, id } : { ok: false, id, error: "queued item not found" });
      }
      const res = await queue.approve(id);
      const body = (res.body ?? {}) as { error?: unknown; exitCode?: unknown };
      if (res.status >= 400) {
        return reply({ ok: false, id, status: res.status, error: typeof body.error === "string" ? body.error : `status ${res.status}` });
      }
      reply({ ok: true, id, status: res.status, ...(typeof body.exitCode === "number" ? { exitCode: body.exitCode } : {}) });
    } catch (e) {
      reply({ ok: false, error: e instanceof Error ? e.message : String(e) });
    }
  }

  broadcastQueue(): void {
    if (this.queueClients.size === 0) return;
    const items = this.services?.queue?.list() ?? [];
    for (const c of this.queueClients) this.send(c, { type: "queue", items });
  }

  private onAlerts(sock: net.Socket, msg: Record<string, unknown> & { type: string }): void {
    const op = msg.type.slice("alerts.".length);
    const reply = (r: object) => this.send(sock, { type: "alerts.result", op, ref: msg.ref, ...r });
    const alerts = this.services?.alerts;
    if (!alerts) return reply({ ok: false, error: "alerts are not enabled" });
    try {
      if (op === "list") return reply({ ok: true, ...alerts.list() });
      if (op === "subscribe") {
        this.alertClients.add(sock);
        return reply({ ok: true, ...alerts.list() });
      }
      if (op !== "dismiss") return reply({ ok: false, error: "unknown alerts operation" });
      const id = msg.id;
      if (typeof id !== "string") return reply({ ok: false, error: "id must be an alert id" });
      reply(alerts.dismiss(id) ? { ok: true, id } : { ok: false, id, error: "alert not found" });
    } catch (e) {
      reply({ ok: false, error: e instanceof Error ? e.message : String(e) });
    }
  }

  private onAsks(sock: net.Socket, msg: Record<string, unknown> & { type: string }): void {
    const op = msg.type.slice("asks.".length);
    const reply = (r: object) => this.send(sock, { type: "asks.result", op, ref: msg.ref, ...r });
    const asks = this.services?.asks;
    if (!asks) return reply({ ok: false, error: "asks are not enabled" });
    try {
      if (op === "list") return reply({ ok: true, items: asks.list() });
      if (op === "subscribe") {
        this.askClients.add(sock);
        return reply({ ok: true, items: asks.list() });
      }
      const id = msg.id;
      if (typeof id !== "string" || !ASK_ID_RE.test(id)) return reply({ ok: false, error: "id must be an ask id" });
      if (op === "approve") return reply(asks.approve(id));
      if (op === "deny") return reply(asks.deny(id));
      if (op === "settle") return reply(asks.settle(id, { pane: msg.pane, error: msg.error, lease: msg.lease }));
      reply({ ok: false, error: "unknown asks operation" });
    } catch (e) {
      reply({ ok: false, error: e instanceof Error ? e.message : String(e) });
    }
  }

  get alertSubscribers(): number {
    return this.alertClients.size;
  }

  broadcastAlerts(): void {
    if (this.alertClients.size === 0) return;
    const snapshot = this.services?.alerts?.list() ?? { items: [], deviceCodes: [] };
    for (const c of this.alertClients) this.send(c, { type: "alerts", ...snapshot });
  }

  broadcastAsks(): void {
    if (this.askClients.size === 0) return;
    const items = this.services?.asks?.list() ?? [];
    for (const c of this.askClients) this.send(c, { type: "asks", items });
  }

  private async onRepeatAsks(sock: net.Socket, msg: Record<string, unknown>): Promise<void> {
    const reply = (r: object) => this.send(sock, { type: "repeat-asks.result", ref: msg.ref, ...r });
    const repeat = this.services?.repeatAsks;
    if (!repeat) return reply({ ok: false, error: "repeat asks are not enabled" });
    try {
      reply({ ok: true, ...(await repeat(msg.days)) });
    } catch (e) {
      reply({ ok: false, error: e instanceof Error ? e.message : String(e) });
    }
  }

  /** Mode changes stay on this 0600 socket, same as approvals. Bypass must be finite. */
  private onMode(sock: net.Socket, msg: Record<string, unknown> & { type: string }): void {
    const op = msg.type.slice("mode.".length);
    const reply = (r: object) => this.send(sock, { type: "mode.result", op, ref: msg.ref, ...r });
    const modes = this.services?.modes;
    if (!modes) return reply({ ok: false, error: "mode control is not enabled" });
    if (op === "subscribe") {
      this.modeClients.add(sock);
      const status = modes.status();
      return reply({ ok: true, mode: status.mode, expiresAt: status.expiresAt });
    }
    if (op === "get") {
      const status = modes.status();
      return reply({ ok: true, mode: status.mode, expiresAt: status.expiresAt });
    }
    if (op !== "set") return reply({ ok: false, error: "unknown mode operation" });
    const want = msg.mode;
    let reason: string;
    if (want === "normal") {
      modes.revert();
      reason = "normal";
    } else if (want === "lockdown") {
      modes.lockdown();
      reason = "lockdown";
    } else if (want === "bypass") {
      const ms = bypassMs(msg.duration, Date.now());
      if (ms === undefined) return reply({ ok: false, error: BYPASS_DURATION });
      modes.bypass(ms);
      reason = `bypass for ${typeof msg.duration === "string" || typeof msg.duration === "number" ? String(msg.duration) : "duration"}`;
    } else {
      return reply({ ok: false, error: "mode must be normal, bypass, or lockdown" });
    }
    const status = modes.status();
    try { this.services?.auditMode?.(status, reason); } catch (err) {
      console.error("[pane] mode audit failed:", err instanceof Error ? err.message : err);
    }
    for (const c of this.modeClients) this.send(c, { type: "mode", mode: status.mode, expiresAt: status.expiresAt });
    reply({ ok: true, mode: status.mode, expiresAt: status.expiresAt });
  }

  private onGrant(sock: net.Socket, msg: Record<string, unknown> & { type: string }): void {
    const op = msg.type.slice("grant.".length);
    const reply = (r: object) => this.send(sock, { type: "grant.result", op, ref: msg.ref, ...r });
    try {
      if (!this.grants) return reply({ ok: false, error: "grants are not enabled" });
      if (op === "subscribe") {
        this.grantClients.add(sock);
        return reply({ ok: true, grants: this.grants.list() });
      }
      const fromRequest = op === "create" && msg.requestId !== undefined;
      const pending = fromRequest ? this.pending.get(msg.requestId as number) : undefined;
      if (fromRequest && (!pending || pending.settled || !pending.req.grantable)) {
        return reply({ ok: false, error: "that request is not pending, or cannot be granted" });
      }
      const session = pending ? grantSessionFrom(pending.req) : undefined;
      const from = pending && {
        action: pending.req.action,
        argv: pending.req.argv ?? commandArgv(pending.req.action),
        profile: pending.req.profile,
        awsProfile: pending.req.aws?.profile, awsAccountId: pending.req.aws?.accountId, awsRoleName: pending.req.aws?.roleName,
        creds: pending.req.credentials ?? [],
        ...(session ? { session } : {}),
      };
      const result = this.grants.apply(op, msg, from, pending?.req.requestId);
      reply(result);
      if (result.ok && pending) {
        this.grantFor.set(pending.req.requestId, result.grant!.id);
        this.settle(pending.req.requestId, { decision: "approved" });
      }
    } catch (e) {
      reply({ ok: false, error: e instanceof Error ? e.message : String(e) });
    }
  }

  broadcastGrants(op: GrantOp, id: string): void {
    const grants = this.grants?.list();
    for (const c of this.grantClients) this.send(c, { type: "grants", op, id, grants });
  }

  takeGrantId(requestId: number): string | undefined {
    const id = this.grantFor.get(requestId);
    this.grantFor.delete(requestId);
    return id;
  }

  private settle(id: number, result: ApprovalResult): void {
    const p = this.pending.get(id);
    if (!p || p.settled) return;
    p.settled = true;
    this.pending.delete(id);
    this.broadcast({ type: "remove", id, by: "pane" });
    p.resolve(result);
  }

  /**
   * Offer a request to the attached pane(s). Resolves when someone decides here.
   * Never resolves on its own — the caller races it against the timeout
   * and calls cancel() when another channel wins.
   */
  requestApproval(req: ApprovalRequest, timeoutMs?: number): Promise<ApprovalResult> {
    return new Promise((resolve) => {
      const expiresAt = timeoutMs ? Date.now() + timeoutMs : undefined;
      const windowMs = timeoutMs && timeoutMs > 0 ? timeoutMs : undefined;
      this.pending.set(req.requestId, { req, resolve, settled: false, expiresAt, timeoutMs: windowMs });
      // expiresAt lets the pane render a live countdown — a request that dies
      // silently at 180s is worse than one you can watch expire.
      // pid and starttime stay on the in-memory request and off this frame.
      this.broadcast(approvalFrame(req, expiresAt, windowMs));
    });
  }

  /** Another channel answered (or it timed out) — retract it from the pane. */
  cancel(id: number, by: string): void {
    const p = this.pending.get(id);
    if (!p) return;
    p.settled = true;
    this.pending.delete(id);
    this.broadcast({ type: "remove", id, by });
  }

  private broadcast(obj: unknown): void {
    for (const c of this.clients) this.send(c, obj);
  }

  private send(sock: net.Socket, obj: unknown): void {
    try { sock.write(JSON.stringify(obj) + "\n"); } catch { /* client vanished */ }
  }
}
