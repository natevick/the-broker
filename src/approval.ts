import type { QueueEntry } from "./queue.js";
import type { SessionLabel } from "./session.js";

export interface ApprovalRequest {
  requestId: number;
  action: string;
  reason?: string;
  details?: string;
  credentials?: string[];
  /** Where the work is happening, e.g. "globex/admin" — with several
   *  agents pushing to different repos at once, `git push …` is ambiguous
   *  without it. Derived from the command/cwd; see deriveContext(). */
  context?: string;
  /** Credential scope the command runs under (personal/work/…). */
  profile?: string;
  cwd?: string;
  /** Real argv for an exec. Allow Always reads argv[0] and argv[1] from this
   *  so a space in a later argument cannot shift the subcommand. */
  argv?: readonly string[];
  /** AWS identity being injected. Shown resolved — the profile alias alone can
   *  say "-ro" while the role behind it is a write role. */
  aws?: { profile: string; accountId: string; roleName: string };
  root?: boolean;
  /** Only handleExec's ask path sets this. Grant-from-pending is refused otherwise. */
  grantable?: boolean;
  /** Set when Allow Always will not install a rule. The pane shows it before
   *  the operator presses `a`. Absent when the press will install. */
  allowAlwaysNote?: string;
  /** The rule Allow Always will install, shown before the operator presses `a`.
   *  Absent when nothing will be installed. */
  allowAlwaysRule?: string;
  /** Kernel session label. pid and starttime stay in-process for grant create. */
  session?: SessionLabel;
}

/** Button decision, before anyone tries to install a rule. */
export type Decision = "approved" | "denied" | "allow_always" | "timeout";

/** What the operator's answer did. `installed` is false when Allow Always
 *  approved this one command and wrote no rule. */
export type ApprovalResult =
  | { decision: "approved" | "denied" | "timeout" }
  | { decision: "allow_always"; installed: boolean; detail: string };

export type AllowAlwaysCommit = (argv: readonly string[]) => { installed: boolean; detail: string };

export function allowAlwaysRefusedMessage(detail: string): string {
  return `APPROVED once — Allow Always refused: ${detail}`;
}

export function offersAllowAlways(req: { root?: boolean; credentials?: string[]; aws?: unknown }): boolean {
  return !req.root && !req.credentials?.length && !req.aws;
}

/** Attach the Allow Always preview to a request. `preview` must not install.
 *  A rule and a refusal are different fields: the pane prints a refusal
 *  whenever the note is set, so a successful pattern cannot live there. */
export function annotateAllowAlways(
  req: ApprovalRequest,
  preview: (argv: readonly string[]) => { installed: boolean; detail: string },
): ApprovalRequest {
  if (req.allowAlwaysNote || req.allowAlwaysRule) return req;
  if (req.root) return { ...req, allowAlwaysNote: "a root command is not allowlisted" };
  if (req.credentials?.length || req.aws) {
    return {
      ...req,
      allowAlwaysNote: "Allow Always isn't available for a credentialed command; approve once or create a grant",
    };
  }
  if (!req.argv?.length) {
    return { ...req, allowAlwaysNote: "Allow Always isn't available for this command; approve once or create a grant" };
  }
  const result = preview(req.argv);
  if (result.installed) return { ...req, allowAlwaysRule: result.detail };
  return { ...req, allowAlwaysNote: result.detail };
}

export function decisionFor(decision: string | undefined, root: boolean): Decision | null {
  switch (decision) {
    case "approve": return "approved";
    case "deny": return "denied";
    case "always": return root ? "denied" : "allow_always";
    default: return null;
  }
}

// Control surface for the autonomous-deferred write queue (implemented in index.ts).
export interface QueueControl {
  list(): QueueEntry[];
  approve(id: number): Promise<{ status: number; body: unknown }>; // replay + run the queued command
  deny(id: number): boolean; // discard it
  approving(id: number): boolean;
}
