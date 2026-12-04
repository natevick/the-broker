// Pure exec decision. handleExec gathers the inputs; this function is the order.
//
// file deny (command deny, or AWS profile deny) >
// lockdown / boundary >
// a grant, only when that combined tier is ask >
// runtime Allow Always >
// AWS profile tier again, strictest >
// queue / no channel >
// auto-read, only where the answer would otherwise be ask >
// ask / run.
//
// An ask-tier AWS profile still asks after an allow rule. A grant cannot widen
// a deny, and Allow Always cannot either.
import { grantMayWiden, strictest, type Action } from "./policy.js";

export type ExecGate = "open" | "lockdown" | "boundary";

export interface ExecDecisionInput {
  /** policy.fileAction. Runtime Allow Always is not in this value. */
  fileAction: Action;
  /** Profile tier. "allow" when the request names no AWS profile. */
  awsAction: Action;
  /** Lockdown is checked before a boundary path. Both are after file deny. */
  gate: ExecGate;
  /** A grant matched this argv and context. Autonomous skips are already applied. */
  grantMatch: boolean;
  /** policy.evaluate: file tier plus runtime Allow Always. AWS is not included. */
  runtimeAction: Action;
  autonomous: boolean;
  bypass: boolean;
  /** The command is ask only because credentials were requested. */
  credentialsNeedApproval: boolean;
  hasApprovalChannel: boolean;
  /** autoApproveReads is on and readOnlyReason accepted this request. */
  autoRead: boolean;
}

export type ExecDecision =
  | { outcome: "deny"; via: "file" | "aws" | "boundary" | "policy" }
  | { outcome: "lockdown" }
  | { outcome: "grant" }
  | { outcome: "queued" }
  | { outcome: "no-channel" }
  | { outcome: "ask" }
  | { outcome: "run"; via: "allow" | "bypass" | "auto-read" };

/** True when a matching grant would turn this request into a run. */
export function execConsultsGrant(input: Pick<ExecDecisionInput, "fileAction" | "awsAction" | "gate" | "bypass" | "credentialsNeedApproval">): boolean {
  if (input.gate !== "open") return false;
  // strictest is ask only when neither side is deny and at least one is ask.
  if (strictest(input.fileAction, input.awsAction) !== "ask") return false;
  return !input.bypass || input.credentialsNeedApproval;
}

export function decideExec(input: ExecDecisionInput): ExecDecision {
  const fileDecision = strictest(input.fileAction, input.awsAction);
  if (fileDecision === "deny") return { outcome: "deny", via: input.awsAction === "deny" ? "aws" : "file" };
  if (input.gate === "lockdown") return { outcome: "lockdown" };
  if (input.gate === "boundary") return { outcome: "deny", via: "boundary" };
  if (execConsultsGrant(input) && input.grantMatch) return { outcome: "grant" };

  // Allow Always can upgrade ask to allow. The AWS tier is applied again so an
  // ask-tier profile does not run just because the command rule is allow.
  const action = strictest(input.runtimeAction, input.awsAction);
  if (action === "deny") return { outcome: "deny", via: input.awsAction === "deny" ? "aws" : "policy" };
  if (grantMayWiden(action) && (!input.bypass || input.credentialsNeedApproval)) {
    if (input.autonomous) return { outcome: "queued" };
    if (!input.hasApprovalChannel) return { outcome: "no-channel" };
    if (input.autoRead && input.awsAction === "allow" && !input.credentialsNeedApproval) return { outcome: "run", via: "auto-read" };
    return { outcome: "ask" };
  }
  return { outcome: "run", via: action === "allow" ? "allow" : "bypass" };
}
