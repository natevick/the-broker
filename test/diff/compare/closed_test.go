package main

import (
	"strings"
	"testing"
)

const (
	policyBefore = `{"value":{"results":[{"ok":true,"errors":[]},"allow","ask"],"log":[]}}`
	policyAfter  = `{"value":{"results":[{"ok":false,"errors":["[policy] INVALID: rule[0] (x): an allow rule for aws must name"]},"deny","deny"],"log":["[policy] INVALID: rule[0] (x): an allow rule for aws must name"]}}`
)

func TestClosedByDesignAcceptsOnlyAStricterAnswer(t *testing.T) {
	read := `{"id":"a","fn":"readOnlyReason","args":[["gh","pr","list","--jq","env"],{}]}`
	services := func(fn, words string) string {
		return `{"id":"a","fn":"` + fn + `","args":[["flyio","services"` + words + `]]}`
	}
	cleared, unlisted := `{"value":{"prefix":"gh pr list"}}`, `{"value":{"refused":"option --jq is not on the reviewed list for gh pr list"}}`
	for name, tc := range map[string]struct{ fn, line, ts, goOut, want string }{
		"an unlisted option":                  {"readOnlyReason", read, cleared, unlisted, closedList},
		"the other way round":                 {"readOnlyReason", read, unlisted, cleared, ""},
		"another refusal":                     {"readOnlyReason", read, cleared, `{"value":{"refused":"empty argv"}}`, ""},
		"both refuse, with another reason":    {"readOnlyReason", read, `{"value":{"refused":"empty argv"}}`, unlisted, ""},
		"another prefix":                      {"readOnlyReason", read, cleared, `{"value":{"prefix":"gh pr"}}`, ""},
		"another function":                    {"autoReadScript", read, cleared, unlisted, ""},
		"a thrown error":                      {"readOnlyReason", read, cleared, `{"error":"x is not on the reviewed list"}`, ""},
		"services without list, no tokens":    {"allowAlwaysTokens", services("allowAlwaysTokens", ""), `{"value":["flyio","services"]}`, `{"value":null}`, closedServices},
		"services list, longer tokens":        {"allowAlwaysTokens", services("allowAlwaysTokens", `,"list"`), `{"value":["flyio","services"]}`, `{"value":["flyio","services","list"]}`, closedServices},
		"services with a broader pattern":     {"allowAlwaysPattern", services("allowAlwaysPattern", ""), `{"value":null}`, `{"value":"flyio services **"}`, ""},
		"services list with its pattern":      {"allowAlwaysPattern", services("allowAlwaysPattern", `,"list"`), `{"value":"flyio services **"}`, `{"value":"flyio services list **"}`, closedServices},
		"services cleared where it was not":   {"readOnlyReason", services("readOnlyReason", `,"list"`), `{"value":{"refused":"x"}}`, `{"value":{"prefix":"flyio services list"}}`, ""},
		"services installed under a wildcard": {"commitAllowAlways", services("commitAllowAlways", ""), `{"value":{"installed":false}}`, `{"value":{"installed":true,"detail":"flyio services **"}}`, ""},
		"tokens of another tool":              {"allowAlwaysTokens", `{"id":"a","fn":"allowAlwaysTokens","args":[["flyio","status"]]}`, `{"value":["flyio","status"]}`, `{"value":null}`, ""},
		"a policy with an open rule":          {"policyScript", "", policyBefore, policyAfter, closedPolicy},
		"the other way round, policy":         {"policyScript", "", policyAfter, policyBefore, ""},
		"an open rule and a looser answer":    {"policyScript", "", policyBefore, strings.Replace(policyAfter, `"deny"],"log"`, `"allow"],"log"`, 1), ""},
		"an open rule and another error":      {"policyScript", "", policyBefore, strings.Replace(policyAfter, `"errors":[`, `"errors":["another error",`, 1), ""},
		"a deny without the open rule":        {"policyScript", "", policyBefore, `{"value":{"results":[{"ok":true,"errors":[]},"deny","ask"],"log":[]}}`, ""},
		"a deny where there was no action":    {"policyScript", "", strings.Replace(policyBefore, `"ask"]`, `null]`, 1), policyAfter, ""},
		"a policy that lost an answer":        {"policyScript", "", policyBefore, strings.Replace(policyAfter, `,"deny"],"log"`, `],"log"`, 1), ""},
	} {
		if got := ClosedByDesign(testCase{ID: "a", Fn: tc.fn, Line: tc.line}, tc.ts, tc.goOut); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}
