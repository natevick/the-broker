package main

import (
	"strings"
)

type flagKind int

const (
	flagBool flagKind = iota
	flagValue
	flagRepeat
)

type parsedArgs struct {
	Positional []string
	values     map[string][]string
	set        map[string]bool
}

func (p *parsedArgs) Has(name string) bool { return p.set[name] }

func (p *parsedArgs) Value(name string) string {
	if v := p.values[name]; len(v) > 0 {
		return v[len(v)-1]
	}
	return ""
}

func (p *parsedArgs) Values(name string) []string { return p.values[name] }

func parseArgs(args []string, spec map[string]flagKind, positional int) (*parsedArgs, error) {
	p := &parsedArgs{values: map[string][]string{}, set: map[string]bool{}}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			p.Positional = append(p.Positional, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "--") {
			p.Positional = append(p.Positional, arg)
			continue
		}
		name, inline, hasInline := strings.Cut(arg[2:], "=")
		kind, ok := spec[name]
		if !ok {
			return nil, usagef("unknown option --%s", cleanText(name))
		}
		p.set[name] = true
		if kind == flagBool {
			if hasInline {
				return nil, usagef("option --%s takes no value", name)
			}
			continue
		}
		if !hasInline {
			if i+1 >= len(args) {
				return nil, usagef("option --%s needs a value", name)
			}
			i++
			inline = args[i]
		}
		p.values[name] = append(p.values[name], inline)
		if kind == flagValue && len(p.values[name]) > 1 {
			return nil, usagef("option --%s given more than once", name)
		}
	}
	if len(p.Positional) != positional {
		return nil, usagef("expected %d argument(s), got %d", positional, len(p.Positional))
	}
	return p, nil
}
