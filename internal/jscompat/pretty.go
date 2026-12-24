package jscompat

import (
	"strings"
)

func MarshalIndent2(v any) (string, error) {
	compact, err := Marshal(v)
	if err != nil {
		return "", err
	}
	tree, err := Parse(compact)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	prettyWrite(&b, tree, 0)
	return b.String(), nil
}

func prettyWrite(b *strings.Builder, v any, depth int) {
	pad := func(n int) {
		for i := 0; i < n; i++ {
			b.WriteString("  ")
		}
	}
	switch x := v.(type) {
	case *Object:
		keys := x.Keys()
		if len(keys) == 0 {
			b.WriteString("{}")
			return
		}
		b.WriteString("{\n")
		for i, k := range keys {
			pad(depth + 1)
			writeString(b, k)
			b.WriteString(": ")
			val, _ := x.Get(k)
			prettyWrite(b, val, depth+1)
			if i < len(keys)-1 {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		pad(depth)
		b.WriteByte('}')
	case []any:
		if len(x) == 0 {
			b.WriteString("[]")
			return
		}
		b.WriteString("[\n")
		for i, e := range x {
			pad(depth + 1)
			prettyWrite(b, e, depth+1)
			if i < len(x)-1 {
				b.WriteByte(',')
			}
			b.WriteByte('\n')
		}
		pad(depth)
		b.WriteByte(']')
	default:
		text, _ := Marshal(v)
		b.WriteString(text)
	}
}
