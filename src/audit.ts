// Append-only JSONL audit log. Every decision (allow/deny/ask-timeout/lockdown)
// and every execution result is recorded here.
import * as fs from "node:fs";
import * as path from "node:path";
import { performance } from "node:perf_hooks";
import { requestAudit } from "./session.js";

export interface AuditEntry {
  timestamp: string;
  requestId: number;
  action: string;
  reason?: string;
  profile?: string;
  credentials?: string[];
  decision: string;
  decisionReason: string;
  mode: string;
  result?: { exitCode: number; stdout?: string; stderr?: string; durationMs?: number };
  // Write-with-approval audits: content sha256 + byte count ONLY (never content).
  bytes?: number;
  sha256?: string;
  // AWS: recorded on EVERY decision, not just failures — otherwise the log can't
  // answer "which accounts did the agent touch". Resolved identity, not the alias.
  awsProfile?: string;
  awsAccountId?: string;
  awsRoleName?: string;
  sudo?: boolean;
  grantId?: string;
  argv?: string[];
  /** Root's session label. No pid: the identity stays inside the broker. */
  session?: { id?: string; status: string; herdrPane?: string; claims?: string };
}

export function argvAudit(argv: readonly string[]): { argv?: string[] } {
  return argv.some((token) => token === "" || /\s/.test(token)) ? { argv: [...argv] } : {};
}

/** Result block for a command that actually ran. Duration is clamped at 0. */
export function commandAuditResult(
  result: { exitCode: number; stdout?: string; stderr?: string },
  startedAt: number,
  nowMs = performance.now(),
): { exitCode: number; stdout?: string; stderr?: string; durationMs: number } {
  const raw = nowMs - startedAt;
  const durationMs = Number.isFinite(raw) ? Math.max(0, Math.trunc(raw)) : 0;
  const out: { exitCode: number; stdout?: string; stderr?: string; durationMs: number } = {
    exitCode: result.exitCode,
    durationMs,
  };
  if (result.stdout !== undefined) out.stdout = result.stdout.slice(0, 1000);
  if (result.stderr !== undefined) out.stderr = result.stderr.slice(0, 1000);
  return out;
}

// C0 is already `\u00XX` from JSON.stringify. DEL, C1, line separators, and
// Cf are not, so a `cat` of the file or a subscriber that prints the line
// would execute them. Replace the raw code point with a JSON `\uXXXX` escape
// and send that text. A later parse restores the character; the TUI still
// has to clean what it displays.
export function encodeAuditLine(entry: AuditEntry): string {
  return JSON.stringify(entry).replace(/[\u007f-\u009f\u2028\u2029\p{Cf}]/gu, (ch) => {
    const cp = ch.codePointAt(0)!;
    if (cp <= 0xffff) return "\\u" + cp.toString(16).padStart(4, "0");
    const v = cp - 0x10000;
    const hi = 0xd800 + (v >> 10);
    const lo = 0xdc00 + (v & 0x3ff);
    return "\\u" + hi.toString(16).padStart(4, "0") + "\\u" + lo.toString(16).padStart(4, "0");
  });
}

function stringReason(entry: AuditEntry): AuditEntry {
  if (typeof (entry as { reason?: unknown }).reason === "string" || (entry as { reason?: unknown }).reason === undefined) {
    return entry;
  }
  const copy: AuditEntry = { ...entry };
  delete copy.reason;
  return copy;
}

export class AuditLogger {
  private followers = new Set<(line: string) => void>();

  constructor(private file: string) {
    try { fs.mkdirSync(path.dirname(file), { recursive: true }); } catch {}
  }

  /** Live lines, exactly as appended. A failed write is not delivered. */
  follow(fn: (line: string) => void): () => void {
    this.followers.add(fn);
    return () => { this.followers.delete(fn); };
  }

  /**
   * Last complete lines in the file. Reads at most 256KB from the end so a
   * subscribe cannot pull the whole history into the approval socket.
   */
  tail(maxLines: number): string[] {
    if (maxLines <= 0) return [];
    let fd: number;
    try { fd = fs.openSync(this.file, "r"); } catch { return []; }
    try {
      const size = fs.fstatSync(fd).size;
      const len = Math.min(size, 256 * 1024);
      const start = size - len;
      const buf = Buffer.alloc(len);
      fs.readSync(fd, buf, 0, len, start);
      let text = buf.toString("utf-8");
      if (start > 0) {
        const nl = text.indexOf("\n");
        text = nl >= 0 ? text.slice(nl + 1) : "";
      }
      const lines = text.split("\n").filter((l) => l.length > 0);
      return lines.slice(-maxLines);
    } finally {
      fs.closeSync(fd);
    }
  }

  log(entry: AuditEntry): void {
    // reason is an agent-supplied string. Anything else is dropped so a
    // number or object cannot land in the file the TUI prints.
    const recorded = stringReason(entry);
    // The exec handler stashes the peer's label for the request. Grant and
    // mode lines happen inside that same turn and are not that request.
    const ambient = requestAudit.getStore();
    const tagged = ambient && recorded.session === undefined && !recorded.decision.startsWith("grant-") && recorded.decision !== "mode"
      ? { ...recorded, session: { ...ambient } }
      : recorded;
    const line = encodeAuditLine(tagged);
    try {
      fs.appendFileSync(this.file, line + "\n");
    } catch (err) {
      console.error("[audit] write failed:", (err as Error)?.message ?? err);
      return;
    }
    for (const fn of this.followers) {
      try { fn(line); } catch (err) {
        console.error("[audit] listener failed:", (err as Error)?.message ?? err);
      }
    }
  }
}
