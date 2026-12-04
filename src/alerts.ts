import * as crypto from "node:crypto";
import * as fs from "node:fs";
import * as path from "node:path";
import type { SessionLabel, SessionStatus } from "./session.js";
import type { DeviceCode } from "./aws.js";

export const ALERTS_KEEP = 500;
export const ALERT_TEXT_MAX = 4000;
export const CALLER_LIMIT = 20;
export const GLOBAL_LIMIT = 60;
export const LIMIT_WINDOW_MS = 10 * 60_000;
export const DEVICE_CODE_TTL_MS = 10 * 60_000;

export interface AlertPeer {
  id?: string;
  status: SessionStatus;
  herdrPane?: string;
}

export interface AlertEntry {
  id: string;
  at: string;
  text: string;
  peer: AlertPeer;
  read: boolean;
}

export interface DeviceCodeEntry {
  id: string;
  session: string;
  verificationUrl: string;
  userCode: string;
  at: string;
  expiresAt: string;
}

export interface AlertsSnapshot {
  items: AlertEntry[];
  deviceCodes: DeviceCodeEntry[];
}

export interface AlertControl {
  list(): AlertsSnapshot;
  dismiss(id: string): boolean;
}

export type AddResult = { ok: true; entry: AlertEntry } | { ok: false };

export function alertPeer(label: SessionLabel): AlertPeer {
  return { ...(label.id ? { id: label.id } : {}), status: label.status, ...(label.herdrPane ? { herdrPane: label.herdrPane } : {}) };
}

export function callerKey(label: SessionLabel): string {
  return label.id ?? "unverified";
}

function capText(text: string): string {
  return text.length > ALERT_TEXT_MAX ? `${text.slice(0, ALERT_TEXT_MAX - 1)}…` : text;
}

export class AlertStore {
  private items: AlertEntry[];
  private listeners: Array<() => void> = [];
  private callerHits = new Map<string, number[]>();
  private globalHits: number[] = [];

  constructor(private file: string, private clock: () => number = Date.now) {
    try { fs.mkdirSync(path.dirname(file), { recursive: true }); } catch {}
    this.items = this.load();
  }

  private load(): AlertEntry[] {
    try {
      const rows = fs.readFileSync(this.file, "utf-8").split(/\r?\n/).filter(Boolean);
      const items: AlertEntry[] = [];
      for (const row of rows) {
        try { items.push(JSON.parse(row) as AlertEntry); } catch {}
      }
      return items.slice(-ALERTS_KEEP);
    } catch {
      return [];
    }
  }

  private persist(): void {
    const tmp = `${this.file}.tmp.${process.pid}`;
    fs.writeFileSync(tmp, this.items.map((e) => JSON.stringify(e)).join("\n") + (this.items.length ? "\n" : ""), { mode: 0o600 });
    fs.renameSync(tmp, this.file);
  }

  onChange(fn: () => void): void {
    this.listeners.push(fn);
  }

  private changed(): void {
    for (const fn of this.listeners) {
      try { fn(); } catch (e) { console.error("[alerts] change listener failed:", e); }
    }
  }

  private withinLimit(key: string, now: number): boolean {
    const since = now - LIMIT_WINDOW_MS;
    this.globalHits = this.globalHits.filter((t) => t > since);
    for (const [k, hits] of this.callerHits) {
      const live = hits.filter((t) => t > since);
      if (live.length === 0) this.callerHits.delete(k);
      else this.callerHits.set(k, live);
    }
    const own = this.callerHits.get(key) ?? [];
    if (own.length >= CALLER_LIMIT || this.globalHits.length >= GLOBAL_LIMIT) return false;
    this.callerHits.set(key, [...own, now]);
    this.globalHits.push(now);
    return true;
  }

  add(input: { text: string; peer: AlertPeer }, key: string): AddResult {
    const now = this.clock();
    if (!this.withinLimit(key, now)) return { ok: false };
    let id: string;
    do id = crypto.randomBytes(5).toString("hex"); while (this.items.some((e) => e.id === id));
    const entry: AlertEntry = { id, at: new Date(now).toISOString(), text: capText(input.text), peer: input.peer, read: false };
    this.items.push(entry);
    if (this.items.length > ALERTS_KEEP) this.items = this.items.slice(-ALERTS_KEEP);
    this.persist();
    this.changed();
    return { ok: true, entry };
  }

  list(): AlertEntry[] {
    return this.items.map((e) => ({ ...e }));
  }

  dismiss(id: string): boolean {
    const entry = this.items.find((e) => e.id === id);
    if (!entry) return false;
    if (!entry.read) {
      entry.read = true;
      this.persist();
      this.changed();
    }
    return true;
  }
}

export class DeviceCodes {
  private entries = new Map<string, { entry: DeviceCodeEntry; timer: NodeJS.Timeout }>();
  private listeners: Array<() => void> = [];

  constructor(private clock: () => number = Date.now, private ttlMs = DEVICE_CODE_TTL_MS) {}

  onChange(fn: () => void): void {
    this.listeners.push(fn);
  }

  private changed(): void {
    for (const fn of this.listeners) {
      try { fn(); } catch (e) { console.error("[alerts] device code listener failed:", e); }
    }
  }

  add(id: string, session: string, dc: DeviceCode): void {
    this.remove(id);
    const now = this.clock();
    const entry: DeviceCodeEntry = {
      id, session, verificationUrl: dc.verificationUrl, userCode: dc.userCode,
      at: new Date(now).toISOString(), expiresAt: new Date(now + this.ttlMs).toISOString(),
    };
    const timer = setTimeout(() => this.remove(id), this.ttlMs);
    timer.unref();
    this.entries.set(id, { entry, timer });
    this.changed();
  }

  remove(id: string): void {
    const held = this.entries.get(id);
    if (!held) return;
    clearTimeout(held.timer);
    this.entries.delete(id);
    this.changed();
  }

  list(): DeviceCodeEntry[] {
    return [...this.entries.values()].map((h) => ({ ...h.entry }));
  }
}
