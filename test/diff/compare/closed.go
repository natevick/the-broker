package main

import (
	"strings"

	"broker/internal/jscompat"
)

const (
	closedList     = "not-on-reviewed-list"
	closedServices = "flyio-services-subcommand"
	closedPolicy   = "open-allow-rule"
)

func resultValue(payload string) (any, bool) {
	parsed, err := jscompat.Parse(payload)
	if err != nil {
		return nil, false
	}
	o, ok := parsed.(*jscompat.Object)
	if !ok {
		return nil, false
	}
	return o.Get("value")
}

func textField(value any, key string) string {
	o, ok := value.(*jscompat.Object)
	if !ok {
		return ""
	}
	v, _ := o.Get(key)
	text, _ := v.(string)
	return text
}

func firstArgument(line string) []string {
	parsed, err := jscompat.Parse(line)
	if err != nil {
		return nil
	}
	o, _ := parsed.(*jscompat.Object)
	args, _ := o.Get("args")
	list, _ := args.([]any)
	if len(list) == 0 {
		return nil
	}
	argv, _ := list[0].([]any)
	words := []string{}
	for _, item := range argv {
		word, _ := item.(string)
		words = append(words, word)
	}
	return words
}

func ClosedByDesign(c testCase, ts, goOut string) string {
	before, ok1 := resultValue(ts)
	after, ok2 := resultValue(goOut)
	if !ok1 || !ok2 {
		return ""
	}
	if c.Fn == "readOnlyReason" && textField(before, "prefix") != "" && strings.Contains(textField(after, "refused"), " is not on the reviewed ") {
		return closedList
	}
	if c.Fn == "policyScript" && onlyTheOpenRuleDiffers(before, after) {
		return closedPolicy
	}
	argv := firstArgument(c.Line)
	if len(argv) < 2 || argv[0] != "flyio" || argv[1] != "services" {
		return ""
	}
	closed := false
	switch c.Fn {
	case "readOnlyReason":
		closed = textField(after, "refused") != "" || (textField(before, "prefix") == "flyio services" && textField(after, "prefix") == "flyio services list")
	case "allowAlwaysTokens", "allowAlwaysPattern":
		text, _ := after.(string)
		list, _ := after.([]any)
		closed = after == nil || text == "flyio services list **" || (len(list) == 3 && list[2] == "list")
	case "allowAlwaysRefusal":
		text, _ := after.(string)
		closed = text != ""
	case "commitAllowAlways":
		o, isObject := after.(*jscompat.Object)
		if isObject {
			installed, _ := o.Get("installed")
			closed = installed == false || textField(after, "detail") == "flyio services list **"
		}
	}
	if closed {
		return closedServices
	}
	return ""
}

func field(value any, key string) any {
	o, ok := value.(*jscompat.Object)
	if !ok {
		return nil
	}
	v, _ := o.Get(key)
	return v
}

func same(a, b any) bool {
	left, err1 := jscompat.Marshal(a)
	right, err2 := jscompat.Marshal(b)
	return err1 == nil && err2 == nil && string(left) == string(right)
}

func addsOnlyOpenRuleErrors(before, after any) bool {
	old, ok1 := before.([]any)
	now, ok2 := after.([]any)
	if !ok1 || !ok2 || len(now) <= len(old) {
		return false
	}
	next := 0
	for _, item := range now {
		if next < len(old) && same(old[next], item) {
			next++
			continue
		}
		text, _ := item.(string)
		if !strings.Contains(text, "): an allow rule ") {
			return false
		}
	}
	return next == len(old)
}

func failsLintOnTheOpenRule(before, after any) bool {
	return field(after, "ok") == false && addsOnlyOpenRuleErrors(field(before, "errors"), field(after, "errors"))
}

func stricterResult(before, after any) bool {
	switch {
	case same(before, after):
		return true
	case after == "deny":
		return before == "allow" || before == "ask"
	case after == false:
		return before == true
	case field(after, "lint") != nil:
		return failsLintOnTheOpenRule(field(before, "lint"), field(after, "lint"))
	}
	return addsOnlyOpenRuleErrors(before, after) || failsLintOnTheOpenRule(before, after)
}

func onlyTheOpenRuleDiffers(before, after any) bool {
	old, ok1 := field(before, "results").([]any)
	now, ok2 := field(after, "results").([]any)
	if !ok1 || !ok2 || len(old) != len(now) {
		return false
	}
	for i := range old {
		if !stricterResult(old[i], now[i]) {
			return false
		}
	}
	log, err := jscompat.Marshal(field(after, "log"))
	return err == nil && strings.Contains(string(log), "): an allow rule ")
}
