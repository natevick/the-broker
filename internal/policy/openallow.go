package policy

import (
	"slices"
	"strings"
)

func OpenAllowError(match string) (string, bool) {
	parsed := ParsePattern(match)
	if parsed.Failed() || len(parsed.Tokens) == 0 {
		return "", false
	}
	program := parsed.Tokens[0].Text[strings.LastIndex(parsed.Tokens[0].Text, "/")+1:]
	rest := parsed.Tokens[1:]
	if isOpenToken(parsed.Tokens[0]) && strings.Contains(program, "*") {
		tools := []string{"aws"}
		for _, tool := range allowAlwaysRead {
			tools = append(tools, tool.argv0)
		}
		for _, tool := range tools {
			if GlobToken(program, tool) {
				return "an allow rule must name its program, not match " + tool + " with a wildcard", true
			}
		}
		return "", false
	}
	if !slices.ContainsFunc(rest, isOpenToken) {
		return "", false
	}
	if program == "aws" {
		if len(rest) < 2 || !isCommandWord(rest[0]) || !isCommandWord(rest[1]) {
			return "an allow rule for aws must name one service and one command, because aws adds commands with every release", true
		}
		return "", false
	}
	paths, known := readPaths(program)
	if known && leavesSubcommandOpen(rest, paths) {
		return "an allow rule for " + program + " must name the subcommand, not match it with a wildcard", true
	}
	return "", false
}

func isOpenToken(token PatternToken) bool {
	return !token.Quoted && strings.Contains(token.Text, "*")
}

func isCommandWord(token PatternToken) bool {
	return !isOpenToken(token) && !strings.HasPrefix(token.Text, "-")
}

func leavesSubcommandOpen(rest []PatternToken, paths [][]string) bool {
	words := []string{}
	afterOption := false
	for _, token := range rest {
		if len(words) == 0 && !isOpenToken(token) && strings.HasPrefix(token.Text, "-") {
			afterOption = true
			continue
		}
		if afterOption {
			afterOption = false
			startsPath := slices.ContainsFunc(paths, func(path []string) bool { return len(path) > 0 && path[0] == token.Text })
			if token.Text != "**" && !startsPath {
				continue
			}
		}
		if isOpenToken(token) {
			return slices.ContainsFunc(paths, func(path []string) bool {
				return len(path) > len(words) && slices.Equal(path[:len(words)], words)
			})
		}
		words = append(words, token.Text)
	}
	return false
}
