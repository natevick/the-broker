package main

import (
	"errors"
	"math"
	"strings"

	"broker/internal/jscompat"
	"broker/internal/session"
)

type fn func(args []any) (any, error)

var errArgs = errors.New("bad arguments")

func str(args []any, i int) (string, error) {
	if i < len(args) {
		if s, ok := args[i].(string); ok {
			return s, nil
		}
	}
	return "", errArgs
}

func num(args []any, i int) (float64, error) {
	if i < len(args) {
		if n, ok := args[i].(float64); ok {
			return n, nil
		}
	}
	return 0, errArgs
}

func regexArgs(args []any) (*jscompat.Regexp, string, error) {
	source, err := str(args, 0)
	if err != nil {
		return nil, "", err
	}
	flags, err := str(args, 1)
	if err != nil {
		return nil, "", err
	}
	input, err := str(args, 2)
	if err != nil {
		return nil, "", err
	}
	re, err := jscompat.Compile(source, flags)
	return re, input, err
}

func units(s string) []any {
	out := []any{}
	for _, u := range jscompat.Units(s) {
		out = append(out, float64(u))
	}
	return out
}

func object(pairs ...any) *jscompat.Object {
	o := jscompat.NewObject()
	for i := 0; i < len(pairs); i += 2 {
		o.Set(pairs[i].(string), pairs[i+1])
	}
	return o
}

func hexString(b []byte) string {
	const digits = "0123456789abcdef"
	var sb strings.Builder
	for _, c := range b {
		sb.WriteByte(digits[c>>4])
		sb.WriteByte(digits[c&0xF])
	}
	return sb.String()
}

var registry = map[string]fn{
	"shortSessionId": func(args []any) (any, error) {
		id := ""
		if len(args) > 0 && args[0] != nil {
			s, err := str(args, 0)
			if err != nil {
				return nil, err
			}
			id = s
		}
		short, ok := session.ShortSessionID(id)
		if !ok {
			return jscompat.Undefined{}, nil
		}
		return short, nil
	},

	"strLen": func(args []any) (any, error) {
		s, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		return object("utf16", jscompat.Len(s), "codePoints", jscompat.CodePointLen(s), "bytes", len(jscompat.ToUTF8(s))), nil
	},
	"strUnits": func(args []any) (any, error) {
		s, err := str(args, 0)
		return units(s), err
	},
	"strSlice": func(args []any) (any, error) {
		s, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		start, err := num(args, 1)
		if err != nil {
			return nil, err
		}
		end := math.Inf(1)
		if len(args) > 2 {
			if end, err = num(args, 2); err != nil {
				return nil, err
			}
		}
		return jscompat.Slice(s, int(start), int(math.Min(end, math.MaxInt32))), nil
	},
	"utf8Hex": func(args []any) (any, error) {
		s, err := str(args, 0)
		return hexString(jscompat.ToUTF8(s)), err
	},
	"utf8Decode": func(args []any) (any, error) {
		if len(args) > 0 {
			if b, ok := args[0].([]byte); ok {
				return jscompat.DecodeUTF8(b), nil
			}
		}
		return nil, errArgs
	},
	"hasLoneSurrogate": func(args []any) (any, error) {
		s, err := str(args, 0)
		return jscompat.HasLoneSurrogate(s), err
	},

	"regexTest": func(args []any) (any, error) {
		re, input, err := regexArgs(args)
		if err != nil {
			return nil, err
		}
		return re.Test(input), nil
	},
	"regexExec": func(args []any) (any, error) {
		re, input, err := regexArgs(args)
		if err != nil {
			return nil, err
		}
		m := re.Exec(input)
		if m == nil {
			return nil, nil
		}
		groups := []any{}
		for _, g := range m.Groups {
			if g == nil {
				groups = append(groups, nil)
			} else {
				groups = append(groups, *g)
			}
		}
		return object("index", m.Index, "groups", groups), nil
	},
	"regexSplit": func(args []any) (any, error) {
		re, input, err := regexArgs(args)
		if err != nil {
			return nil, err
		}
		out := []any{}
		for _, part := range re.Split(input) {
			if part == nil {
				out = append(out, nil)
			} else {
				out = append(out, *part)
			}
		}
		return out, nil
	},
	"regexReplace": func(args []any) (any, error) {
		re, input, err := regexArgs(args)
		if err != nil {
			return nil, err
		}
		rep, err := str(args, 3)
		if err != nil {
			return nil, err
		}
		return re.ReplaceLiteral(input, rep), nil
	},
	"spaceClass": func(args []any) (any, error) {
		s, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		re, err := jscompat.Compile(`\s`, "")
		if err != nil {
			return nil, err
		}
		out := []any{}
		for _, r := range s {
			out = append(out, re.Test(string(r)))
		}
		return out, nil
	},

	"jsonRoundTrip": func(args []any) (any, error) {
		text, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		v, err := jscompat.Parse(text)
		if err != nil {
			return nil, err
		}
		return jscompat.Marshal(v)
	},
	"jsonEncode": func(args []any) (any, error) {
		if len(args) == 0 {
			return jscompat.Undefined{}, nil
		}
		return jscompat.Marshal(args[0])
	},
	"numberToString": func(args []any) (any, error) {
		n, err := num(args, 0)
		return jscompat.FormatNumber(n), err
	},
	"sum": func(args []any) (any, error) {
		a, err := num(args, 0)
		if err != nil {
			return nil, err
		}
		b, err := num(args, 1)
		return a + b, err
	},

	"yamlLoad": func(args []any) (any, error) {
		text, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		v, err := jscompat.YAMLLoad(text)
		if err != nil {
			return nil, err
		}
		if _, undefined := v.(jscompat.Undefined); undefined {
			return v, nil
		}
		return jscompat.Marshal(v)
	},
}
