package jscompat

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"
)

const hexDigits = "0123456789abcdef"

func Marshal(v any) (string, error) {
	var b strings.Builder
	if err := encode(&b, reflect.ValueOf(v)); err != nil {
		return "", err
	}
	return b.String(), nil
}

func writeString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			switch c {
			case '"':
				b.WriteString(`\"`)
			case '\\':
				b.WriteString(`\\`)
			case '\b':
				b.WriteString(`\b`)
			case '\f':
				b.WriteString(`\f`)
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			default:
				if c < 0x20 {
					writeEscape(b, uint16(c))
				} else {
					b.WriteByte(c)
				}
			}
			i++
			continue
		}
		r, w := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && w == 1 {
			if u, ok := lone(s, i); ok {
				writeEscape(b, u)
				i += 3
			} else {
				b.WriteString(replacement)
				i++
			}
			continue
		}
		b.WriteString(s[i : i+w])
		i += w
	}
	b.WriteByte('"')
}

func writeEscape(b *strings.Builder, u uint16) {
	b.WriteString(`\u`)
	for shift := 12; shift >= 0; shift -= 4 {
		b.WriteByte(hexDigits[u>>uint(shift)&0xF])
	}
}

func writeNumber(b *strings.Builder, f float64) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		b.WriteString("null")
		return
	}
	b.WriteString(FormatNumber(f))
}

type field struct {
	name  string
	value reflect.Value
}

func structFields(v reflect.Value) []field {
	var out []field
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		if !sf.IsExported() {
			continue
		}
		name, opts, _ := strings.Cut(sf.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			name = sf.Name
		}
		fv := v.Field(i)
		if opts == "omitempty" && fv.IsZero() {
			continue
		}
		out = append(out, field{name, fv})
	}
	return out
}

func writeFields(b *strings.Builder, names []string, get func(string) (reflect.Value, error)) error {
	b.WriteByte('{')
	first := true
	for _, name := range names {
		fv, err := get(name)
		if err != nil {
			return err
		}
		if fv.IsValid() && fv.Kind() == reflect.Interface && !fv.IsNil() {
			fv = fv.Elem()
		}
		if fv.IsValid() && fv.Type() == reflect.TypeOf(Undefined{}) {
			continue
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		writeString(b, name)
		b.WriteByte(':')
		if err := encode(b, fv); err != nil {
			return err
		}
	}
	b.WriteByte('}')
	return nil
}

func encode(b *strings.Builder, v reflect.Value) error {
	if !v.IsValid() {
		b.WriteString("null")
		return nil
	}
	switch v.Type() {
	case reflect.TypeOf(Undefined{}):
		b.WriteString("null")
		return nil
	case reflect.TypeOf(Date{}):
		b.WriteString(`"` + time.UnixMilli(v.Interface().(Date).Millis).UTC().Format("2006-01-02T15:04:05.000Z") + `"`)
		return nil
	case reflect.TypeOf(&Object{}):
		o := v.Interface().(*Object)
		return writeFields(b, o.Keys(), func(k string) (reflect.Value, error) { return reflect.ValueOf(o.vals[k]), nil })
	}
	switch v.Kind() {
	case reflect.Interface, reflect.Pointer:
		if v.IsNil() {
			b.WriteString("null")
			return nil
		}
		return encode(b, v.Elem())
	case reflect.Bool:
		if v.Bool() {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case reflect.String:
		writeString(b, v.String())
	case reflect.Float32, reflect.Float64:
		writeNumber(b, v.Float())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		writeNumber(b, float64(v.Int()))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		writeNumber(b, float64(v.Uint()))
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			b.WriteString("null")
			return nil
		}
		b.WriteByte('[')
		for i := 0; i < v.Len(); i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := encode(b, v.Index(i)); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String {
			return fmt.Errorf("jscompat: map key type %s", v.Type().Key())
		}
		if v.IsNil() {
			b.WriteString("null")
			return nil
		}
		keys := make([]string, 0, v.Len())
		for _, k := range v.MapKeys() {
			keys = append(keys, k.String())
		}
		return writeFields(b, orderKeys(keys, false), func(k string) (reflect.Value, error) {
			return v.MapIndex(reflect.ValueOf(k).Convert(v.Type().Key())), nil
		})
	case reflect.Struct:
		b.WriteByte('{')
		for i, f := range structFields(v) {
			if i > 0 {
				b.WriteByte(',')
			}
			writeString(b, f.name)
			b.WriteByte(':')
			if err := encode(b, f.value); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("jscompat: cannot encode %s", v.Type())
	}
	return nil
}
