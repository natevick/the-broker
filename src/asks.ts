import { randomBytes, randomInt } from "node:crypto";
import * as fs from "node:fs";
import * as path from "node:path";

export const ASK_ID_ALPHABET = "23456789ABCDEFGHJKMNPQRSTUVWXYZ";
export const ASK_ID_RE = /^[23456789ABCDEFGHJKMNPQRSTUVWXYZ]{4}$/;
export const ASK_SUBJECT_RE = /^(hb-fault|hb-alarm|nr):[0-9a-f]{16}$/;
export const ASK_SOURCES = ["hb-fault", "hb-alarm", "nr"] as const;
export const ASK_TTL_DEFAULT_MS = 24 * 60 * 60 * 1000;
export const ASK_LEASE_MS = 5 * 60 * 1000;
export const ASK_RETAIN_MS = 7 * 24 * 60 * 60 * 1000;
export const ASK_OPEN_CAP = 25;
export const ASK_CLOSED_CAP = 100;
const TITLE_MAX = 120;
const BODY_MAX = 2000;
const ERROR_MAX = 200;
const LINK_MAX = 512;
const PANE_MAX = 100;
const LINK_HOSTS = new Set(["app.honeybadger.io", "one.newrelic.com"]);
const UNSAFE_CHARS = /[\p{Cc}\p{Cf}\p{Cs}\p{Co}\p{Cn}\u2028\u2029\u034f\u115f\u1160\u17b4\u17b5\u180b-\u180f\u2800\u3164\uffa0\ufe00-\ufe0f\u{e0100}-\u{e01ef}]/u;
const UNSAFE_CHARS_G = new RegExp(UNSAFE_CHARS.source, "gu");

export type AskSource = (typeof ASK_SOURCES)[number];
export type AskState = "pending" | "approving" | "approved" | "denied" | "expired" | "superseded";
export type AskEventKind = "ask-filed" | "ask-superseded" | "ask-approve" | "ask-start-failed" | "ask-deny" | "ask-expired" | "ask-lease-lapsed";

export interface Ask {
  id: string;
  subject: string;
  source: AskSource;
  title: string;
  body: string;
  link?: string;
  filedAt: number;
  expiresAt: number;
  state: AskState;
  leaseUntil?: number;
  lastError?: string;
  decidedAt?: number;
  pane?: string;
  supersededBy?: string;
  filer?: AskFiler;
}

export interface AskFiler {
  unit: string;
  pid: number;
}

export type AskFileResult =
  | { ok: true; id: string; superseded?: string }
  | { ok: false; status: 400 | 403 | 409 | 429; error: string };

type AskFailure = { ok: false; error: string };
export type AskStep = { ok: true; id: string } | AskFailure;
export type AskApproveStep = { ok: true; id: string; lease: string } | AskFailure;

export interface AskControl {
  list(): Ask[];
  approve(id: string): AskApproveStep;
  settle(id: string, outcome: { pane?: unknown; error?: unknown; lease?: unknown }): AskStep;
  deny(id: string): AskStep;
}

export interface AskHooks {
  ttlMs: number;
  filerUnits: readonly string[];
  onEvent(kind: AskEventKind, ask: Ask, detail: string): void;
  onRefused?(filer: AskFiler, error: string): void;
  refusal?(): string | undefined;
}

const isOpen = (a: Ask) => a.state === "pending" || a.state === "approving";

function cleanLine(text: string, max: number): string {
  return text.replace(UNSAFE_CHARS_G, " ").replace(/\s+/g, " ").trim().slice(0, max);
}

function allowedLink(raw: unknown): string | undefined {
  if (typeof raw !== "string") return undefined;
  let url: URL;
  try { url = new URL(raw); } catch { return undefined; }
  if (url.protocol !== "https:" || !LINK_HOSTS.has(url.hostname)) return undefined;
  if (url.username || url.password || url.port) return undefined;
  return url.href.length <= LINK_MAX ? url.href : undefined;
}

export class AskStore {
  private asks: Ask[] = [];
  private leases = new Map<string, string>();
  private listeners: Array<() => void> = [];

  constructor(private file: string, private hooks: AskHooks, private clock: () => number = Date.now) {
    try { fs.mkdirSync(path.dirname(file), { recursive: true }); } catch {}
  }

  load(): void {
    let lines: string[] = [];
    try { lines = fs.readFileSync(this.file, "utf-8").split(/\r?\n/).filter(Boolean); } catch {}
    const loaded: Ask[] = [];
    for (const line of lines) {
      try { loaded.push(JSON.parse(line) as Ask); } catch { console.error("[asks] skipped an unreadable line in", this.file); }
    }
    this.asks = loaded;
    this.leases.clear();
    const lapsed = this.asks.filter((a) => a.state === "approving");
    if (lapsed.length) {
      try {
        this.commit(this.asks.map((a) => (a.state === "approving" ? this.backToPending(a) : a)));
        for (const a of lapsed) this.hooks.onEvent("ask-lease-lapsed", { ...a, state: "pending" }, "broker restarted");
      } catch (e) {
        console.error("[asks] could not persist restart recovery:", e instanceof Error ? e.message : e);
      }
    }
    this.prune();
  }

  onChange(fn: () => void): void {
    this.listeners.push(fn);
  }

  submit(input: unknown, filer: AskFiler): AskFileResult {
    this.prune();
    if (!this.hooks.filerUnits.includes(filer.unit)) {
      const error = "this caller may not file asks";
      this.hooks.onRefused?.(filer, error);
      return { ok: false, status: 403, error };
    }
    const parsed = this.validate(input);
    if (typeof parsed === "string") return { ok: false, status: 400, error: parsed };
    const open = this.asks.filter((a) => isOpen(a) && a.subject === parsed.subject);
    if (open.some((a) => a.filer?.unit !== filer.unit)) {
      return { ok: false, status: 409, error: "that subject is already open from another filer" };
    }
    if (open.some((a) => a.state === "approving")) {
      return { ok: false, status: 409, error: "that subject is being approved; file again once it is decided" };
    }
    const now = this.clock();
    const events: Array<[AskEventKind, Ask, string]> = [];
    const id = this.mintId();
    const kept = this.asks.map((a) => {
      if (!open.includes(a)) return a;
      const replaced: Ask = { ...a, state: "superseded", decidedAt: now, supersededBy: id };
      events.push(["ask-superseded", replaced, `replaced by ${id}`]);
      return replaced;
    });
    if (kept.filter(isOpen).length >= ASK_OPEN_CAP) {
      return { ok: false, status: 429, error: `${ASK_OPEN_CAP} asks are already open` };
    }
    const ask: Ask = { id, ...parsed, filedAt: now, expiresAt: now + this.hooks.ttlMs, state: "pending", filer };
    events.push(["ask-filed", ask, `subject=${ask.subject} source=${ask.source} titleLen=${ask.title.length} bodyLen=${ask.body.length} filer=${filer.unit} pid=${filer.pid}`]);
    this.commit([...kept, ask]);
    for (const [kind, a, detail] of events) this.hooks.onEvent(kind, a, detail);
    this.changed();
    return { ok: true, id, ...(open.length ? { superseded: open[0]!.id } : {}) };
  }

  get(id: string): Ask | undefined {
    this.prune();
    return this.asks.find((a) => a.id === id);
  }

  list(): Ask[] {
    this.prune();
    return this.asks.filter(isOpen);
  }

  approve(id: string): AskApproveStep {
    this.prune();
    const refusal = this.hooks.refusal?.();
    if (refusal) return { ok: false, error: refusal };
    const ask = this.asks.find((a) => a.id === id);
    if (!ask) return { ok: false, error: "ask not found" };
    if (ask.state !== "pending") return { ok: false, error: `ask is ${ask.state}, not pending` };
    if (ask.expiresAt <= this.clock()) return { ok: false, error: "ask has expired" };
    const lease = randomBytes(16).toString("hex");
    this.replace(id, { state: "approving", leaseUntil: this.clock() + ASK_LEASE_MS, lastError: undefined });
    this.leases.set(id, lease);
    return { ok: true, id, lease };
  }

  settle(id: string, outcome: { pane?: unknown; error?: unknown; lease?: unknown }): AskStep {
    this.prune();
    const ask = this.asks.find((a) => a.id === id);
    if (!ask) return { ok: false, error: "ask not found" };
    if (ask.state !== "approving") return { ok: false, error: `ask is ${ask.state}, not approving` };
    if (typeof outcome.lease !== "string" || outcome.lease !== this.leases.get(id)) {
      return { ok: false, error: "that lease is not the one holding this ask" };
    }
    const hasPane = outcome.pane !== undefined;
    const hasError = outcome.error !== undefined;
    if (hasPane === hasError) return { ok: false, error: "settle needs exactly one of pane or error" };
    if (hasPane) {
      const pane = outcome.pane;
      const refusal = this.hooks.refusal?.();
      if (refusal) return { ok: false, error: refusal };
      if (typeof pane !== "string" || !pane || pane.length > PANE_MAX || UNSAFE_CHARS.test(pane)) {
        return { ok: false, error: "pane must be a short single-line string" };
      }
      const approved = this.replace(id, { state: "approved", decidedAt: this.clock(), leaseUntil: undefined, pane });
      this.leases.delete(id);
      this.hooks.onEvent("ask-approve", approved, `pane=${pane}`);
      return { ok: true, id };
    }
    const lastError = cleanLine(typeof outcome.error === "string" ? outcome.error : "", ERROR_MAX) || "approve failed";
    const failed = this.replace(id, { state: "pending", leaseUntil: undefined, lastError });
    this.leases.delete(id);
    this.hooks.onEvent("ask-start-failed", failed, lastError);
    return { ok: true, id };
  }

  deny(id: string): AskStep {
    this.prune();
    const ask = this.asks.find((a) => a.id === id);
    if (!ask) return { ok: false, error: "ask not found" };
    if (ask.state !== "pending") return { ok: false, error: `ask is ${ask.state}, not pending` };
    const denied = this.replace(id, { state: "denied", decidedAt: this.clock() });
    this.hooks.onEvent("ask-deny", denied, "denied by the operator");
    return { ok: true, id };
  }

  prune(): void {
    const now = this.clock();
    const events: Array<[AskEventKind, Ask, string]> = [];
    const next: Ask[] = [];
    for (const a of this.asks) {
      if (a.state === "pending" && a.expiresAt <= now) {
        const expired: Ask = { ...a, state: "expired", decidedAt: now };
        events.push(["ask-expired", expired, `unanswered past ${new Date(a.expiresAt).toISOString()}`]);
        next.push(expired);
      } else if (a.state === "approving" && a.leaseUntil !== undefined && a.leaseUntil <= now) {
        this.leases.delete(a.id);
        if (a.expiresAt <= now) {
          const expired: Ask = { ...this.backToPending(a), state: "expired", decidedAt: now };
          events.push(["ask-expired", expired, `lease lapsed past ${new Date(a.expiresAt).toISOString()}`]);
          next.push(expired);
        } else {
          const lapsed = this.backToPending(a);
          events.push(["ask-lease-lapsed", lapsed, "approve was never settled"]);
          next.push(lapsed);
        }
      } else if (a.decidedAt !== undefined && a.decidedAt + ASK_RETAIN_MS <= now) {
        continue;
      } else {
        next.push(a);
      }
    }
    if (next.length === this.asks.length && !events.length) return;
    try {
      this.commit(next);
    } catch (e) {
      console.error("[asks] prune could not persist:", e instanceof Error ? e.message : e);
      return;
    }
    for (const [kind, a, detail] of events) this.hooks.onEvent(kind, a, detail);
    this.changed();
  }

  private backToPending(a: Ask): Ask {
    const { leaseUntil: _lease, ...rest } = a;
    return { ...rest, state: "pending" };
  }

  private replace(id: string, patch: Partial<Ask>): Ask {
    let updated!: Ask;
    this.commit(this.asks.map((a) => {
      if (a.id !== id) return a;
      updated = Object.fromEntries(Object.entries({ ...a, ...patch }).filter(([, v]) => v !== undefined)) as unknown as Ask;
      return updated;
    }));
    this.changed();
    return updated;
  }

  private validate(input: unknown): Pick<Ask, "subject" | "source" | "title" | "body" | "link"> | string {
    if (typeof input !== "object" || input === null || Array.isArray(input)) return "ask must be a JSON object";
    const { subject, source, title, body, link } = input as Record<string, unknown>;
    if (typeof subject !== "string" || !ASK_SUBJECT_RE.test(subject)) return "subject must look like hb-fault:<16 hex>";
    if (!ASK_SOURCES.includes(source as AskSource)) return `source must be one of ${ASK_SOURCES.join(", ")}`;
    if (!subject.startsWith(`${source}:`)) return "subject must start with its source";
    if (typeof title !== "string" || !title.trim() || title.length > TITLE_MAX || UNSAFE_CHARS.test(title)) {
      return `title must be one line of 1 to ${TITLE_MAX} characters with no control characters`;
    }
    if (typeof body !== "string" || body.length > BODY_MAX || UNSAFE_CHARS.test(body.replace(/\n/g, ""))) {
      return `body must be at most ${BODY_MAX} characters, and may hold newlines but no other control characters`;
    }
    const kept = allowedLink(link);
    return { subject, source: source as AskSource, title, body, ...(kept ? { link: kept } : {}) };
  }

  private mintId(): string {
    for (;;) {
      let id = "";
      for (let i = 0; i < 4; i++) id += ASK_ID_ALPHABET[randomInt(ASK_ID_ALPHABET.length)];
      if (!this.asks.some((a) => a.id === id)) return id;
    }
  }

  private bounded(all: Ask[]): Ask[] {
    const closed = all.filter((a) => !isOpen(a));
    if (closed.length <= ASK_CLOSED_CAP) return all;
    const oldest = new Set([...closed].sort((x, y) => (x.decidedAt ?? 0) - (y.decidedAt ?? 0)).slice(0, closed.length - ASK_CLOSED_CAP));
    return all.filter((a) => !oldest.has(a));
  }

  private commit(all: Ask[]): void {
    const next = this.bounded(all);
    const tmp = `${this.file}.tmp.${process.pid}`;
    fs.writeFileSync(tmp, next.map((a) => JSON.stringify(a)).join("\n") + (next.length ? "\n" : ""), { mode: 0o600 });
    fs.renameSync(tmp, this.file);
    this.asks = next;
  }

  private changed(): void {
    for (const fn of this.listeners) {
      try { fn(); } catch (e) { console.error("[asks] change listener failed:", e); }
    }
  }
}
