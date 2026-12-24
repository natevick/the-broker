package policy

import (
	"strings"

	"broker/internal/jscompat"
)

var awsGetExact = []string{
	"get-secret-value", "get-authorization-token", "get-login-password", "get-password-data",
	"get-credential-report", "get-object", "get-session-token", "get-role-credentials", "get-token",
	"get-account-authorization-details", "get-function", "get-function-configuration",
	"get-cluster-credentials", "get-credentials", "get-federation-token", "get-instance-access",
	"get-instance-access-details",
}

var allowAlwaysLeaves = setOf("flyio version")

func isAllowAlwaysToken(token string) bool {
	return allowAlwaysToken.Test(token)
}

func allowAlwaysLiterals(argv []string) []string {
	out := []string{}
	for i := 1; i < len(argv); i++ {
		token := argv[i]
		if strings.HasPrefix(token, "-") || strings.HasPrefix(token, "op://") || !isAllowAlwaysToken(token) {
			break
		}
		out = append(out, token)
	}
	return out
}

func awsReadOp(service, op string) bool {
	if service == "ecr" && op == "batch-get-image" {
		return true
	}
	if !strings.HasPrefix(op, "describe-") && !strings.HasPrefix(op, "list-") && !strings.HasPrefix(op, "get-") {
		return false
	}
	if strings.HasPrefix(op, "get-parameter") {
		return false
	}
	for _, p := range awsGetExact {
		if strings.HasPrefix(op, p) {
			return false
		}
	}
	if strings.HasPrefix(op, "get-") && (service == "lightsail" || strings.HasPrefix(service, "cognito")) {
		return false
	}
	return true
}

func readPaths(argv0 string) ([][]string, bool) {
	for _, t := range allowAlwaysRead {
		if t.argv0 == argv0 {
			return t.paths, true
		}
	}
	return nil, false
}

func allowAlwaysEligible(argv0 string) bool {
	if argv0 == "aws" {
		return true
	}
	_, ok := readPaths(argv0)
	return ok
}

func AllowAlwaysReadCommands() [][]string {
	out := [][]string{}
	for _, t := range allowAlwaysRead {
		for _, path := range t.paths {
			out = append(out, append([]string{t.argv0}, path...))
		}
	}
	return out
}

func AllowAlwaysTokens(argv []string) []string {
	if len(argv) == 0 || argv[0] == "" {
		return nil
	}
	argv0 := argv[0]
	if _, bad := RuntimeArgv0Error(argv0); bad {
		return nil
	}
	literals := allowAlwaysLiterals(argv)
	if argv0 == "aws" {
		if len(literals) < 2 || literals[0] == "" || literals[1] == "" || !awsReadOp(literals[0], literals[1]) {
			return nil
		}
		return []string{argv0, literals[0], literals[1]}
	}
	paths, ok := readPaths(argv0)
	if !ok {
		return nil
	}
	var best []string
	for _, path := range paths {
		if len(path) > len(literals) {
			continue
		}
		match := true
		for i := range path {
			if path[i] != literals[i] {
				match = false
				break
			}
		}
		if match && (best == nil || len(path) > len(best)) {
			best = path
		}
	}
	if best == nil {
		return nil
	}
	if allowAlwaysLeaves[strings.Join(append([]string{argv0}, best...), " ")] && len(literals) > len(best) {
		return nil
	}
	return append([]string{argv0}, best...)
}

func refusedAllowAlwaysCommand(argv []string) string {
	argv0 := argv[0]
	if len(argv) < 2 {
		return argv0
	}
	next := argv[1]
	if strings.HasPrefix(next, "-") || strings.HasPrefix(next, "op://") || !isAllowAlwaysToken(next) {
		return argv0 + " " + jscompat.JSONStringify(next)
	}
	parts := []string{argv0}
	for _, token := range argv[1:] {
		if strings.HasPrefix(token, "-") || strings.HasPrefix(token, "op://") {
			break
		}
		if !isAllowAlwaysToken(token) {
			parts = append(parts, token)
			break
		}
		parts = append(parts, token)
	}
	return strings.Join(parts, " ")
}

func AllowAlwaysRefusal(argv []string) (string, bool) {
	if len(argv) == 0 || argv[0] == "" {
		return "Allow Always isn't available for this command; approve once or create a grant", true
	}
	argv0 := argv[0]
	if _, bad := RuntimeArgv0Error(argv0); bad || !allowAlwaysEligible(argv0) {
		return "Allow Always isn't available for " + argv0 + "; approve once or create a grant", true
	}
	if argv0 == "git" && len(argv) > 1 && argv[1] == "push" {
		return "Allow Always isn't available for git push; pushes need a tap or a grant", true
	}
	if AllowAlwaysTokens(argv) != nil {
		return "", false
	}
	return "Allow Always isn't available for " + refusedAllowAlwaysCommand(argv) + "; approve once or create a grant", true
}

func AllowAlwaysPattern(argv []string) (string, bool) {
	tokens := AllowAlwaysTokens(argv)
	if tokens == nil {
		return "", false
	}
	line := strings.Join(tokens, " ")
	if allowAlwaysLeaves[line] {
		return line, true
	}
	return line + " **", true
}

type Install struct {
	Installed bool
	Reason    string
}

type Commit struct {
	Installed bool
	Detail    string
}

func CommitAllowAlways(argv []string, install func(pattern string) Install) Commit {
	var pattern string
	var ok bool
	if len(argv) > 0 {
		pattern, ok = AllowAlwaysPattern(argv)
	}
	if !ok {
		detail, refused := AllowAlwaysRefusal(argv)
		if !refused {
			detail = "Allow Always isn't available for this command; approve once or create a grant"
		}
		return Commit{Installed: false, Detail: detail}
	}
	result := install(pattern)
	if result.Installed {
		return Commit{Installed: true, Detail: pattern}
	}
	return Commit{Installed: false, Detail: result.Reason}
}

func RuntimeArgv0Error(pattern string) (string, bool) {
	parsed := ParsePattern(pattern)
	if parsed.Failed() {
		return parsed.Error, true
	}
	if len(parsed.Tokens) == 0 {
		return "argv0 is empty", true
	}
	first := parsed.Tokens[0]
	if first.Quoted {
		return "argv0 must be a plain command name, not a quoted token", true
	}
	argv0 := first.Text
	if argv0 == "" {
		return "argv0 is empty", true
	}
	if strings.ContainsAny(argv0, "*?") {
		return "argv0 must be a literal command name, not a glob", true
	}
	if strings.Contains(argv0, "/") || argv0 == "." || argv0 == ".." {
		return "argv0 must be a literal command name, not a path", true
	}
	return "", false
}
