package policy

import "strings"

func GitExecDenyCanaries() []string { return append([]string{}, gitExecDenyCanaries...) }

func CanaryCommands() []string {
	out := append([]string{}, ownCanaryCommands...)
	return append(out, gitExecDenyCanaries...)
}

var canaryCommands = CanaryCommands()

func GlobMatches(command, pattern string) bool {
	return StrictArgvMatches(Line(command).Args(), pattern, false)
}

func CanariesOpenedBy(pattern string) []string {
	out := []string{}
	for _, c := range canaryCommands {
		if GlobMatches(c, pattern) {
			out = append(out, c)
		}
	}
	return out
}

func AllowRuleRefusal(pattern string) (string, bool) {
	if reason, bad := RuntimeArgv0Error(pattern); bad {
		return reason, true
	}
	if reason, bad := StarStarError(pattern); bad {
		return reason, true
	}
	if opened := CanariesOpenedBy(pattern); len(opened) > 0 {
		return "it would allow-list bypass canaries: " + strings.Join(opened, ", "), true
	}
	return "", false
}

func GrantMayWiden(action Action) bool { return action == Ask }

func Strictest(a, b Action) Action {
	if a != Allow && a != Ask {
		return Deny
	}
	if b != Allow && b != Ask {
		return Deny
	}
	if a == Ask || b == Ask {
		return Ask
	}
	return Allow
}
