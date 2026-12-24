package policy

import "broker/internal/jscompat"

func mustCompile(source, flags string) *jscompat.Regexp {
	re, err := jscompat.Compile(source, flags)
	if err != nil {
		panic(err)
	}
	return re
}

var (
	unprintable      = mustCompile(`[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]`, "u")
	allowAlwaysToken = mustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`, "")
	optionName       = mustCompile(`^--[a-z0-9][a-z0-9-]*$`, "")
	pushShortDeny    = mustCompile(`^-[A-Za-z]*[df][A-Za-z]*$`, "")
	ciFixClone       = mustCompile(`^/srv/agent/ci-fix-([0-9]+)-[0-9a-f]{8}/repo$`, "")
	ciFixBranch      = mustCompile(`^agent/ci-fix-([0-9]+)$`, "")
	alarmFixClone    = mustCompile(`^/srv/agent/alarm-fix-alarm-([0-9a-f]{32})-[0-9a-f]{8}/repo$`, "")
	alarmFixBranch   = mustCompile(`^agent/alarm-fix-([0-9a-f]{32})$`, "")
	autoFixPairs     = [][2]*jscompat.Regexp{{ciFixClone, ciFixBranch}, {alarmFixClone, alarmFixBranch}}
)
