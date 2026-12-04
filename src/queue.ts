// Approval queue for the autonomous posture. When the broker runs unattended
// (request carries `autonomous: true`), an `ask`-tier write is NOT prompted
// (no human at 3am) — it's appended here with enough context to replay
// it later, and the operator reviews the queue (broker-web) in the morning.
import * as fs from "node:fs";
import * as path from "node:path";

export const QUEUE_TTL_DEFAULT_MS = 24 * 60 * 60 * 1000;
export const QUEUE_MAX_PENDING = 25;

export interface QueueHooks {
  ttlMs: number;
  onExpired?: (entry: QueueEntry) => void;
}

export type QueueAdd = { status: "added" | "duplicate"; entry: QueueEntry } | { status: "full" };

export interface QueueEntry {
  id: number;
  command: string;
  args?: string[];
  profile?: string;
  credentials?: string[];
  cwd?: string;
  fullCommand: string;
  reason?: string;
  queuedAt: string;
  // Set when the queued item is a write-with-approval (not a command). replay
  // performs the file write instead of executing a command.
  writeFile?: { path: string; content: string };
  awsProfile?: string;
}

function duplicateKey(e: QueueEntry): string | undefined {
  if (e.writeFile) return undefined;
  return JSON.stringify([e.command, e.args ?? [], e.cwd ?? null, e.profile ?? null, e.awsProfile ?? null, [...(e.credentials ?? [])].sort()]);
}

export class Queue {
  private listeners: Array<() => void> = [];

  constructor(
    private file: string,
    private hooks: QueueHooks = { ttlMs: QUEUE_TTL_DEFAULT_MS },
    private clock: () => number = Date.now,
  ) {
    try { fs.mkdirSync(path.dirname(file), { recursive: true }); } catch {}
  }

  private readAll(): QueueEntry[] {
    try {
      return fs.readFileSync(this.file, "utf-8").split(/\r?\n/).filter(Boolean).map((l) => JSON.parse(l) as QueueEntry);
    } catch {
      return [];
    }
  }

  private writeAll(entries: QueueEntry[]): void {
    const tmp = `${this.file}.tmp.${process.pid}`;
    fs.writeFileSync(tmp, entries.map((e) => JSON.stringify(e)).join("\n") + (entries.length ? "\n" : ""), { mode: 0o600 });
    fs.renameSync(tmp, this.file);
  }

  onChange(fn: () => void): void {
    this.listeners.push(fn);
  }

  private changed(): void {
    for (const fn of this.listeners) {
      try { fn(); } catch (e) { console.error("[queue] change listener failed:", e); }
    }
  }

  prune(): QueueEntry[] {
    const all = this.readAll();
    const cutoff = this.clock() - this.hooks.ttlMs;
    const expired = all.filter((e) => !(Date.parse(e.queuedAt) > cutoff));
    if (expired.length === 0) return [];
    this.writeAll(all.filter((e) => !expired.includes(e)));
    for (const e of expired) {
      try { this.hooks.onExpired?.(e); } catch (err) { console.error("[queue] expiry hook failed:", err); }
    }
    this.changed();
    return expired;
  }

  add(entry: QueueEntry): QueueAdd {
    this.prune();
    const all = this.readAll();
    const key = duplicateKey(entry);
    const existing = key === undefined ? undefined : all.find((e) => duplicateKey(e) === key);
    if (existing) return { status: "duplicate", entry: existing };
    if (all.length >= QUEUE_MAX_PENDING) return { status: "full" };
    all.push(entry);
    this.writeAll(all);
    this.changed();
    return { status: "added", entry };
  }

  list(): QueueEntry[] {
    this.prune();
    return this.readAll();
  }

  get(id: number): QueueEntry | undefined {
    this.prune();
    return this.readAll().find((e) => e.id === id);
  }

  remove(id: number): boolean {
    const all = this.readAll();
    const filtered = all.filter((e) => e.id !== id);
    if (filtered.length === all.length) return false;
    this.writeAll(filtered);
    this.changed();
    return true;
  }
}
