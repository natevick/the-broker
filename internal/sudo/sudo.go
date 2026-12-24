package sudo

import (
	"strings"

	"broker/internal/jscompat"
	"broker/internal/policy"
)

const maxRootCommandChars = 2000

var notCombinableWithSudo = []string{"profile", "credentials", "awsProfile", "awsLogin", "writeFile", "policyWrite", "cwd"}

func mustCompile(source, flags string) *jscompat.Regexp {
	re, err := jscompat.Compile(source, flags)
	if err != nil {
		panic(err)
	}
	return re
}

var (
	notPrintableASCII       = mustCompile(`[^\x20-\x7e]`, "")
	invisibleOrLineBreaking = mustCompile(`[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]`, "u")
)

func HasControlChars(s string) bool { return invisibleOrLineBreaking.Test(s) }

func ExecControlCharError(argv []string) (string, bool) {
	for _, s := range argv {
		if invisibleOrLineBreaking.Test(s) {
			return "control characters are not allowed in a command argument", true
		}
	}
	return "", false
}

func stringArgs(v any) []string {
	list, ok := v.([]any)
	if !ok {
		return nil
	}
	out := []string{}
	for _, item := range list {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func ExecIntakeError(req *jscompat.Object) (string, bool) {
	argv := []string{}
	command, hasCommand := req.Get("command")
	commandText, commandIsString := command.(string)
	if hasCommand && commandIsString {
		argv = append(argv, commandText)
	}
	if args, ok := req.Get("args"); ok {
		argv = append(argv, stringArgs(args)...)
	}
	if reason, bad := ExecControlCharError(argv); bad {
		return reason, true
	}
	if commandIsString && (strings.Contains(commandText, "=") || strings.HasPrefix(commandText, "-")) {
		return "command must not contain '=' or start with '-'", true
	}
	reason, hasReason := req.Get("reason")
	reasonText, reasonIsString := reason.(string)
	if hasReason && !reasonIsString {
		return "'reason' must be a string", true
	}
	if reasonIsString && invisibleOrLineBreaking.Test(reasonText) {
		return "control characters are not allowed in the reason", true
	}
	if cwd, ok := req.Get("cwd"); ok {
		if text, isString := cwd.(string); isString && invisibleOrLineBreaking.Test(text) {
			return "control characters are not allowed in the cwd", true
		}
	}
	return "", false
}

func RequestError(req *jscompat.Object) (string, bool) {
	if sudo, _ := req.Get("sudo"); sudo != true {
		return "'sudo' must be true", true
	}
	mixed := []string{}
	for _, key := range notCombinableWithSudo {
		if _, present := req.Get(key); present {
			mixed = append(mixed, key)
		}
	}
	if len(mixed) > 0 {
		return "--sudo cannot be combined with " + strings.Join(mixed, ", "), true
	}
	command, _ := req.Get("command")
	commandText, ok := command.(string)
	if !ok || commandText == "" {
		return "Missing 'command'", true
	}
	argv := []string{commandText}
	if rawArgs, present := req.Get("args"); present && rawArgs != nil {
		list, isList := rawArgs.([]any)
		if !isList {
			return "'args' must be an array of strings", true
		}
		for _, item := range list {
			s, isString := item.(string)
			if !isString {
				return "'args' must be an array of strings", true
			}
			argv = append(argv, s)
		}
	}
	if reason, bad := ExecControlCharError(argv); bad {
		return reason, true
	}
	for _, s := range argv {
		if notPrintableASCII.Test(s) {
			return "a root command must be printable ASCII", true
		}
	}
	if jscompat.Len(strings.Join(argv, " ")) > maxRootCommandChars {
		return "a root command is limited to 2000 characters", true
	}
	if reason, present := req.Get("reason"); present {
		text, isString := reason.(string)
		if !isString {
			return "'reason' must be a string", true
		}
		if invisibleOrLineBreaking.Test(text) {
			return "control or invisible characters are not allowed in the reason of a root request", true
		}
	}
	return "", false
}

type GateInput struct {
	Mode         string
	Autonomous   bool
	PolicyAction policy.Action
	HasChannel   bool
}

type GateResult struct {
	Next     string
	Status   int
	Error    string
	Decision string
}

func Gate(i GateInput) GateResult {
	refuse := func(error, decision string) GateResult {
		return GateResult{Next: "refuse", Status: 403, Error: error, Decision: decision}
	}
	if i.Mode == "lockdown" {
		return refuse("Proxy is in lockdown mode", "lockdown")
	}
	if i.Autonomous {
		return refuse("Root requests need a live approval; they are never queued.", "deny")
	}
	if i.PolicyAction == policy.Deny {
		return refuse("Action denied by policy", "deny")
	}
	if !i.HasChannel {
		return refuse("Root requests need approval, but no approval channel is connected. NOT executed.", "deny")
	}
	return GateResult{Next: "ask"}
}

func ResolvedPolicyForms(resolved []string) [][]string {
	if len(resolved) == 0 {
		return [][]string{}
	}
	path := resolved[0]
	base := path[strings.LastIndexByte(path, '/')+1:]
	full := append([]string{}, resolved...)
	return [][]string{full, append([]string{base}, resolved[1:]...)}
}

func ParseResolvedArgv(stdout string) []string {
	v, err := jscompat.Parse(jscompat.Trim(stdout))
	if err != nil {
		return nil
	}
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return nil
	}
	out := make([]string, len(list))
	for i, item := range list {
		s, ok := item.(string)
		if !ok {
			return nil
		}
		out[i] = s
	}
	return out
}
