package policy

import (
	"unicode/utf8"

	"broker/internal/jscompat"
)

type Action = string

const (
	Allow Action = "allow"
	Ask   Action = "ask"
	Deny  Action = "deny"
)

func isString(v any) bool {
	_, ok := v.(string)
	return ok
}

func asString(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func props(v any) (*jscompat.Object, bool) {
	switch x := v.(type) {
	case *jscompat.Object:
		return x, true
	case []any, jscompat.Date:
		return jscompat.NewObject(), true
	}
	return nil, false
}

func isObjectLike(v any) bool {
	_, ok := props(v)
	return ok
}

func prop(v any, key string) any {
	if o, ok := v.(*jscompat.Object); ok {
		if x, found := o.Get(key); found {
			return x
		}
	}
	return jscompat.Undefined{}
}

func has(v any, key string) bool {
	if o, ok := v.(*jscompat.Object); ok {
		_, found := o.Get(key)
		return found
	}
	return false
}

func isUndefined(v any) bool {
	_, ok := v.(jscompat.Undefined)
	return ok
}

func isAction(v any) bool {
	s, ok := v.(string)
	return ok && (s == Allow || s == Ask || s == Deny)
}

func jsonOf(v any) string { return jscompat.JSONStringify(v) }

func strOf(v any) string { return jscompat.ToString(v) }

func isSpaceAt(s string, i int) bool {
	r, _ := utf8.DecodeRuneInString(s[i:])
	return jscompat.IsSpace(r)
}
