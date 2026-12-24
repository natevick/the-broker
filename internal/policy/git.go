package policy

import "strings"

var gitValueGlobals = setOf("-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--super-prefix", "--exec-path", "--list-cmds", "--attr-source")

func setOf(items ...string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		out[item] = true
	}
	return out
}

type gitSub struct {
	name string
	args []string
}

func gitSubcommand(argv []string) *gitSub {
	if len(argv) == 0 || argv[0] != "git" {
		return nil
	}
	i := 1
	for i < len(argv) {
		token := argv[i]
		if token == "--" {
			i++
			break
		}
		if strings.HasPrefix(token, "-") {
			eq := strings.Index(token, "=")
			name := token
			if eq != -1 {
				name = token[:eq]
			}
			if eq == -1 && gitValueGlobals[name] {
				i += 2
			} else {
				i++
			}
			continue
		}
		return &gitSub{name: token, args: argv[i+1:]}
	}
	if i >= len(argv) || argv[i] == "" {
		return nil
	}
	return &gitSub{name: argv[i], args: argv[i+1:]}
}

func pushDestinationDenied(dst string) bool {
	if dst == "refs/tags" || strings.HasPrefix(dst, "refs/tags/") {
		return true
	}
	return dst == "main" || dst == "master" || strings.HasSuffix(dst, "/main") || strings.HasSuffix(dst, "/master")
}

func pushRefspecDenied(token string) bool {
	if strings.Contains(token, "*") {
		return true
	}
	if colon := strings.LastIndex(token, ":"); colon != -1 {
		return pushDestinationDenied(token[colon+1:])
	}
	if strings.HasPrefix(token, "refs/tags/") || token == "refs/tags" {
		return true
	}
	return strings.Contains(token, "/") && (strings.HasSuffix(token, "/main") || strings.HasSuffix(token, "/master"))
}

var (
	configWriteFlags = setOf("--add", "--unset", "--unset-all", "--replace-all", "--rename-section", "--remove-section", "--edit", "-e")
	configReadFlags  = setOf("--get", "--get-all", "--get-regexp", "--get-urlmatch", "--get-color", "--get-colorbool", "--list", "-l")
	configValueFlags = setOf("-f", "--file", "--default", "--comment", "--type", "--blob")
	configWriteWords = setOf("set", "unset")
	configReadWords  = setOf("get", "list")
)

func isGitConfigRead(argv []string) bool {
	sub := gitSubcommand(argv)
	if sub == nil || sub.name != "config" {
		return false
	}
	write, read := false, false
	positionals := 0
	for i := 0; i < len(sub.args); i++ {
		token := sub.args[i]
		if token == "--" {
			positionals += len(sub.args[i+1:])
			break
		}
		if strings.HasPrefix(token, "-") {
			eq := strings.Index(token, "=")
			name := token
			if eq != -1 {
				name = token[:eq]
			}
			if configWriteFlags[name] {
				write = true
			} else if configReadFlags[name] {
				read = true
			}
			if eq == -1 && configValueFlags[name] {
				i++
			}
			continue
		}
		if configWriteWords[token] {
			write = true
		} else if configReadWords[token] {
			read = true
		} else {
			positionals++
		}
	}
	if write {
		return false
	}
	if read {
		return true
	}
	return positionals <= 1
}

const extTransport = "ext::"

var (
	extURLCommands = setOf("clone", "fetch", "pull", "push", "ls-remote", "archive")
	extRemoteOps   = setOf("add", "set-url")
)

func gitExtBuiltinDeny(c Command) bool {
	sub := gitSubcommand(c.Args())
	if sub == nil {
		return false
	}
	found := false
	for _, token := range sub.args {
		if strings.Contains(token, extTransport) {
			found = true
			break
		}
	}
	if !found {
		return false
	}
	if extURLCommands[sub.name] {
		return true
	}
	if sub.name != "remote" && sub.name != "submodule" {
		return false
	}
	for _, token := range sub.args {
		if token == "--" {
			break
		}
		if strings.HasPrefix(token, "-") {
			continue
		}
		if extRemoteOps[token] {
			return true
		}
	}
	return false
}

var pushLongOptions = []string{
	"verbose", "quiet", "repo", "all", "branches", "mirror", "delete", "tags", "dry-run", "porcelain",
	"force", "force-with-lease", "force-if-includes", "recurse-submodules", "thin", "receive-pack", "exec",
	"set-upstream", "progress", "prune", "follow-tags", "signed", "atomic", "push-option", "ipv4", "ipv6",
	"verify", "no-verify",
}

var (
	pushLongNoNegation = setOf("ipv4", "ipv6", "verify", "no-verify")
	pushLongDeniedSet  = setOf("all", "branches", "mirror", "delete", "force", "force-with-lease", "force-if-includes", "prune")
	pushLongNames      = buildPushLongNames()
)

func buildPushLongNames() map[string]bool {
	names := setOf(pushLongOptions...)
	for _, name := range pushLongOptions {
		if !pushLongNoNegation[name] {
			names["no-"+name] = true
		}
	}
	return names
}

func pushLongDenied(token string) bool {
	if !strings.HasPrefix(token, "--") {
		return false
	}
	name := token[2:]
	if eq := strings.Index(name, "="); eq != -1 {
		name = name[:eq]
	}
	if pushLongNames[name] {
		return pushLongDeniedSet[name]
	}
	if name == "" {
		return false
	}
	matched := 0
	for opt := range pushLongNames {
		if strings.HasPrefix(opt, name) {
			if !pushLongDeniedSet[opt] {
				return false
			}
			matched++
		}
	}
	return matched > 0
}

func gitPushBuiltinDeny(c Command) bool {
	sub := gitSubcommand(c.Args())
	if sub == nil || sub.name != "push" {
		return false
	}
	for _, token := range sub.args {
		if pushShortDeny.Test(token) {
			return true
		}
		if pushLongDenied(token) {
			return true
		}
		if strings.HasPrefix(token, "-") {
			continue
		}
		if pushRefspecDenied(token) {
			return true
		}
	}
	return false
}

func builtinDeny(c Command) bool { return gitPushBuiltinDeny(c) || gitExtBuiltinDeny(c) }

func autoFixIDsAgree(clone, branch string) bool {
	for _, pair := range autoFixPairs {
		cm := pair[0].Exec(clone)
		if cm == nil || len(cm.Groups) < 2 || cm.Groups[1] == nil {
			continue
		}
		bm := pair[1].Exec(branch)
		if bm != nil && len(bm.Groups) >= 2 && bm.Groups[1] != nil && *bm.Groups[1] == *cm.Groups[1] {
			return true
		}
	}
	return false
}

func withoutAutoFixSafeDirectory(argv []string) ([]string, bool) {
	if len(argv) != 9 {
		return argv, false
	}
	clone, branch := argv[2], argv[8]
	shape := []string{"git", "-C", clone, "-c", "safe.directory=" + clone, "push", "-u", "origin", branch}
	for i, token := range shape {
		if token != argv[i] {
			return argv, false
		}
	}
	if !autoFixIDsAgree(clone, branch) {
		return argv, false
	}
	return []string{"git", "-C", clone, "push", "-u", "origin", branch}, true
}

func forRuleMatching(c Command) Command {
	if canonical, changed := withoutAutoFixSafeDirectory(c.Args()); changed {
		return Argv(canonical)
	}
	return c
}
