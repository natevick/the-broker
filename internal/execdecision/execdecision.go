package execdecision

import "broker/internal/policy"

type Gate = string

const (
	GateOpen     Gate = "open"
	GateLockdown Gate = "lockdown"
	GateBoundary Gate = "boundary"
)

type Input struct {
	FileAction              policy.Action
	AwsAction               policy.Action
	Gate                    Gate
	GrantMatch              bool
	RuntimeAction           policy.Action
	Autonomous              bool
	Bypass                  bool
	CredentialsNeedApproval bool
	HasApprovalChannel      bool
	AutoRead                bool
}

type Outcome = string

const (
	OutcomeDeny      Outcome = "deny"
	OutcomeLockdown  Outcome = "lockdown"
	OutcomeGrant     Outcome = "grant"
	OutcomeQueued    Outcome = "queued"
	OutcomeNoChannel Outcome = "no-channel"
	OutcomeAsk       Outcome = "ask"
	OutcomeRun       Outcome = "run"
)

type Decision struct {
	Outcome Outcome
	Via     string
}

func ConsultsGrant(input Input) bool {
	if input.Gate != GateOpen {
		return false
	}
	if policy.Strictest(input.FileAction, input.AwsAction) != policy.Ask {
		return false
	}
	return !input.Bypass || input.CredentialsNeedApproval
}

func viaAws(input Input, otherwise string) string {
	if input.AwsAction == policy.Deny {
		return "aws"
	}
	return otherwise
}

func Decide(input Input) Decision {
	if policy.Strictest(input.FileAction, input.AwsAction) == policy.Deny {
		return Decision{OutcomeDeny, viaAws(input, "file")}
	}
	if input.Gate == GateLockdown {
		return Decision{Outcome: OutcomeLockdown}
	}
	if input.Gate == GateBoundary {
		return Decision{OutcomeDeny, "boundary"}
	}
	if ConsultsGrant(input) && input.GrantMatch {
		return Decision{Outcome: OutcomeGrant}
	}
	action := policy.Strictest(input.RuntimeAction, input.AwsAction)
	if action == policy.Deny {
		return Decision{OutcomeDeny, viaAws(input, "policy")}
	}
	if policy.GrantMayWiden(action) && (!input.Bypass || input.CredentialsNeedApproval) {
		if input.Autonomous {
			return Decision{Outcome: OutcomeQueued}
		}
		if !input.HasApprovalChannel {
			return Decision{Outcome: OutcomeNoChannel}
		}
		if input.AutoRead && input.AwsAction == policy.Allow && !input.CredentialsNeedApproval {
			return Decision{OutcomeRun, "auto-read"}
		}
		return Decision{Outcome: OutcomeAsk}
	}
	if action == policy.Allow {
		return Decision{OutcomeRun, "allow"}
	}
	return Decision{OutcomeRun, "bypass"}
}
