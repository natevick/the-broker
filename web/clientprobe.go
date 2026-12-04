package main

import (
	"math"
	"regexp"
)

const (
	clientElapsedMax    = 600000
	clientAllowCountMax = 16
)

var (
	activeTagRE   = regexp.MustCompile(`^[A-Z]{1,16}$`)
	visibilityOK  = map[string]bool{"visible": true, "hidden": true}
	fallbackNames = map[string]bool{"continue": true}
)

type clientProbe struct {
	ElapsedMs       any `json:"elapsedMs"`
	HasFocus        any `json:"hasFocus"`
	Visibility      any `json:"visibility"`
	ActiveTag       any `json:"activeTag"`
	UserActivation  any `json:"userActivation"`
	Fallback        any `json:"fallback"`
	OptionsAgeMs    any `json:"optionsAgeMs"`
	AllowCount      any `json:"allowCount"`
	AllowTransports any `json:"allowTransports"`
}

func probeInt(max float64) func(any) any {
	return func(v any) any {
		n, ok := v.(float64)
		if !ok || n != math.Trunc(n) || n < 0 || n > max {
			return "?"
		}
		return int(n)
	}
}

func probeBool(v any) any {
	if b, ok := v.(bool); ok {
		return b
	}
	return "?"
}

func probeWord(v any, ok func(string) bool) any {
	if s, isString := v.(string); isString && ok(s) {
		return s
	}
	return "?"
}

func (p clientProbe) logFields() []any {
	var out []any
	add := func(name string, raw any, clean func(any) any) {
		if raw != nil {
			out = append(out, name, clean(raw))
		}
	}
	add("elapsedMs", p.ElapsedMs, probeInt(clientElapsedMax))
	add("hasFocus", p.HasFocus, probeBool)
	add("visibility", p.Visibility, func(v any) any { return probeWord(v, func(s string) bool { return visibilityOK[s] }) })
	add("activeTag", p.ActiveTag, func(v any) any { return probeWord(v, activeTagRE.MatchString) })
	add("userActivation", p.UserActivation, probeBool)
	add("optionsAgeMs", p.OptionsAgeMs, probeInt(clientElapsedMax))
	add("allowCount", p.AllowCount, probeInt(clientAllowCountMax))
	add("allowTransports", p.AllowTransports, probeBool)
	add("fallback", p.Fallback, func(v any) any { return probeWord(v, func(s string) bool { return fallbackNames[s] }) })
	return out
}
