import type { Action } from "./policy.js";

export const SUDO_WRAPPER = process.env.BROKER_SUDO_WRAPPER || "/usr/local/sbin/broker-sudo-exec";

const NOT_COMBINABLE_WITH_SUDO = ["profile", "credentials", "awsProfile", "awsLogin", "writeFile", "policyWrite", "cwd"] as const;

const NOT_PRINTABLE_ASCII = /[^\x20-\x7e]/;
const INVISIBLE_OR_LINE_BREAKING = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/u;

// Exec intake (execIntakeError) refuses this class in command, args, reason,
// and cwd. Cc is C0, DEL, and C1 (U+0080–U+009F, including U+0085 NEXT LINE
// and U+009B CSI). Cf (bidi and the other format characters, including
// U+202E), Zl, and Zp stay refused. A letter such as café is not in this
// class. A root command still has to be printable ASCII on top of this check.
export const EXEC_CONTROL_CHARS = INVISIBLE_OR_LINE_BREAKING;

export function execControlCharError(argv: readonly string[]): string | null {
  if (argv.some((s) => EXEC_CONTROL_CHARS.test(s))) {
    return "control characters are not allowed in a command argument";
  }
  return null;
}

/** Intake check for command, args, reason, and cwd. A hit refuses the request
 *  before it can be queued, run, or written raw into the audit log.
 *  Every exec path (command, sudo, write, policy, aws login) calls this
 *  first. A present reason has to be a string. */
export function execIntakeError(req: { command?: unknown; args?: unknown; reason?: unknown; cwd?: unknown }): string | null {
  const argv: string[] = [];
  if (typeof req.command === "string") argv.push(req.command);
  if (Array.isArray(req.args)) {
    for (const arg of req.args) if (typeof arg === "string") argv.push(arg);
  }
  const argErr = execControlCharError(argv);
  if (argErr) return argErr;
  if (typeof req.command === "string" && (req.command.includes("=") || req.command.startsWith("-"))) {
    return "command must not contain '=' or start with '-'";
  }
  if (req.reason !== undefined && typeof req.reason !== "string") {
    return "'reason' must be a string";
  }
  if (typeof req.reason === "string" && EXEC_CONTROL_CHARS.test(req.reason)) {
    return "control characters are not allowed in the reason";
  }
  if (typeof req.cwd === "string" && EXEC_CONTROL_CHARS.test(req.cwd)) {
    return "control characters are not allowed in the cwd";
  }
  return null;
}
const MAX_ROOT_COMMAND_CHARS = 2000;

export interface SudoRequest {
  sudo?: unknown;
  command?: unknown;
  args?: unknown;
  [key: string]: unknown;
}

export function sudoRequestError(req: SudoRequest): string | null {
  if (req.sudo !== true) return "'sudo' must be true";
  const mixed = NOT_COMBINABLE_WITH_SUDO.filter((k) => req[k] !== undefined);
  if (mixed.length) return `--sudo cannot be combined with ${mixed.join(", ")}`;
  if (typeof req.command !== "string" || !req.command) return "Missing 'command'";
  const args = req.args ?? [];
  if (!Array.isArray(args) || args.some((a) => typeof a !== "string")) return "'args' must be an array of strings";
  const argv = [req.command, ...(args as string[])];
  const control = execControlCharError(argv);
  if (control) return control;
  if (argv.some((s) => NOT_PRINTABLE_ASCII.test(s))) return "a root command must be printable ASCII";
  if (argv.join(" ").length > MAX_ROOT_COMMAND_CHARS) return `a root command is limited to ${MAX_ROOT_COMMAND_CHARS} characters`;
  if (req.reason !== undefined) {
    if (typeof req.reason !== "string") return "'reason' must be a string";
    if (INVISIBLE_OR_LINE_BREAKING.test(req.reason)) return "control or invisible characters are not allowed in the reason of a root request";
  }
  return null;
}

export type SudoGate =
  | { next: "ask" }
  | { next: "refuse"; status: number; error: string; decision: string };

export function sudoGate(i: { mode: string; autonomous: boolean; policyAction: Action; hasChannel: boolean }): SudoGate {
  if (i.mode === "lockdown") return { next: "refuse", status: 403, error: "Proxy is in lockdown mode", decision: "lockdown" };
  if (i.autonomous) {
    return { next: "refuse", status: 403, error: "Root requests need a live approval; they are never queued.", decision: "deny" };
  }
  if (i.policyAction === "deny") return { next: "refuse", status: 403, error: "Action denied by policy", decision: "deny" };
  if (!i.hasChannel) {
    return { next: "refuse", status: 403, error: "Root requests need approval, but no approval channel is connected. NOT executed.", decision: "deny" };
  }
  return { next: "ask" };
}

/** Full argv and the same argv with the basename in slot 0. Slots stay intact,
 *  including an argument that contains a space. */
export function resolvedPolicyForms(resolved: readonly string[]): string[][] {
  if (resolved.length === 0) return [];
  const [path, ...rest] = resolved;
  const base = path.slice(path.lastIndexOf("/") + 1);
  return [[...resolved], [base, ...rest]];
}

export function parseResolvedArgv(stdout: string): string[] | null {
  try {
    const v: unknown = JSON.parse(stdout.trim());
    if (Array.isArray(v) && v.length > 0 && v.every((a) => typeof a === "string")) return v as string[];
  } catch {
    return null;
  }
  return null;
}
