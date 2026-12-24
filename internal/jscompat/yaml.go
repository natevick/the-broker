package jscompat

import (
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

var (
	yamlFloat     = regexp.MustCompile(`^(?:[-+]?[0-9]+(?:\.[0-9]*)?(?:[eE][-+]?[0-9]+)?|\.[0-9]+(?:[eE][-+]?[0-9]+)?|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`)
	yamlInfinity  = regexp.MustCompile(`^[-+]?\.(?:inf|Inf|INF)$`)
	yamlNaN       = regexp.MustCompile(`^\.(?:nan|NaN|NAN)$`)
	yamlDate      = regexp.MustCompile(`^([0-9]{4})-([0-9]{2})-([0-9]{2})$`)
	yamlTimestamp = regexp.MustCompile(`^([0-9]{4})-([0-9][0-9]?)-([0-9][0-9]?)(?:[Tt]|[ \t]+)([0-9][0-9]?):([0-9]{2}):([0-9]{2})(?:\.([0-9]*))?(?:[ \t]*(Z|([-+])([0-9][0-9]?)(?::([0-9]{2}))?))?$`)
)

var coreTags = map[string]bool{"!!str": true, "!!int": true, "!!float": true, "!!bool": true, "!!null": true, "!!map": true, "!!seq": true, "!!timestamp": true, "!!merge": true}

func YAMLLoad(text string) (any, error) {
	text = strings.TrimPrefix(text, "\ufeff")
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	dec := yaml.NewDecoder(strings.NewReader(text))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			if text == "" {
				return Undefined{}, nil
			}
			return nil, nil
		}
		return nil, err
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("jscompat: expected a single document in the stream")
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	return (&yamlConv{active: map[*yaml.Node]bool{}}).value(doc.Content[0], 1)
}

const yamlMaxDepth = 99

type yamlConv struct{ active map[*yaml.Node]bool }

func (c *yamlConv) value(n *yaml.Node, depth int) (any, error) {
	if depth > yamlMaxDepth {
		return nil, errors.New("jscompat: nesting exceeded maxDepth")
	}
	switch n.Kind {
	case yaml.AliasNode:
		if c.active[n.Alias] {
			return nil, errors.New("jscompat: circular alias")
		}
		return c.value(n.Alias, 1)
	case yaml.SequenceNode:
		if err := checkTag(n, "!!seq"); err != nil {
			return nil, err
		}
		c.active[n] = true
		defer delete(c.active, n)
		out := make([]any, 0, len(n.Content))
		for _, item := range n.Content {
			v, err := c.value(item, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case yaml.MappingNode:
		if err := checkTag(n, "!!map"); err != nil {
			return nil, err
		}
		c.active[n] = true
		defer delete(c.active, n)
		return c.mapping(n, depth)
	case yaml.ScalarNode:
		return yamlScalar(n)
	}
	return nil, fmt.Errorf("jscompat: unexpected yaml node kind %d", n.Kind)
}

func checkTag(n *yaml.Node, want string) error {
	if n.Style&yaml.TaggedStyle != 0 && n.Tag != want {
		return fmt.Errorf("jscompat: unknown tag %s", n.Tag)
	}
	return nil
}

func (c *yamlConv) mapping(n *yaml.Node, depth int) (any, error) {
	obj := NewObject()
	overridable := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		keyNode, valNode := n.Content[i], n.Content[i+1]
		if keyNode.Kind == yaml.ScalarNode && keyNode.Style&(yaml.TaggedStyle|yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) == 0 && keyNode.Value == "<<" {
			if err := c.merge(obj, valNode, overridable, depth+1); err != nil {
				return nil, err
			}
			continue
		}
		key, err := c.key(keyNode, depth+1)
		if err != nil {
			return nil, err
		}
		if _, dup := obj.Get(key); dup && !overridable[key] {
			return nil, fmt.Errorf("jscompat: duplicated mapping key %q", key)
		}
		delete(overridable, key)
		val, err := c.value(valNode, depth+1)
		if err != nil {
			return nil, err
		}
		obj.Set(key, val)
	}
	return obj, nil
}

func (c *yamlConv) merge(dst *Object, src *yaml.Node, overridable map[string]bool, depth int) error {
	for src.Kind == yaml.AliasNode {
		src = src.Alias
	}
	var sources []*yaml.Node
	switch src.Kind {
	case yaml.MappingNode:
		sources = []*yaml.Node{src}
	case yaml.SequenceNode:
		sources = src.Content
	default:
		return errors.New("jscompat: cannot merge mappings")
	}
	for _, s := range sources {
		v, err := c.value(s, depth+1)
		if err != nil {
			return err
		}
		obj, ok := v.(*Object)
		if !ok {
			return errors.New("jscompat: cannot merge mappings")
		}
		for _, k := range obj.order {
			if _, exists := dst.Get(k); !exists {
				val, _ := obj.Get(k)
				dst.Set(k, val)
				overridable[k] = true
			}
		}
	}
	return nil
}

func (c *yamlConv) key(n *yaml.Node, depth int) (string, error) {
	v, err := c.value(n, depth)
	if err != nil {
		return "", err
	}
	return stringify(v), nil
}

func stringify(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return FormatNumber(x)
	case Date:
		return time.UnixMilli(x.Millis).UTC().Format("Mon Jan 02 2006 15:04:05 GMT+0000 (Coordinated Universal Time)")
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			if e != nil {
				parts[i] = stringify(e)
			}
		}
		return strings.Join(parts, ",")
	}
	return "[object Object]"
}

func yamlScalar(n *yaml.Node) (any, error) {
	if n.Style&yaml.TaggedStyle != 0 {
		if !coreTags[n.Tag] {
			return nil, fmt.Errorf("jscompat: unknown tag %s", n.Tag)
		}
		return yamlTagged(n)
	}
	if n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return n.Value, nil
	}
	return resolvePlain(n.Value), nil
}

func yamlTagged(n *yaml.Node) (any, error) {
	switch n.Tag {
	case "!!str":
		return n.Value, nil
	case "!!null":
		if resolvePlain(n.Value) == nil {
			return nil, nil
		}
	case "!!bool":
		if v, ok := resolvePlain(n.Value).(bool); ok {
			return v, nil
		}
	case "!!int":
		if v, ok := parseInteger(n.Value); ok {
			return v, nil
		}
	case "!!float":
		if v, ok := resolvePlain(n.Value).(float64); ok {
			return v, nil
		}
	case "!!timestamp":
		if v, ok := parseTimestamp(n.Value); ok {
			return v, nil
		}
	}
	return nil, fmt.Errorf("jscompat: cannot resolve %q as %s", n.Value, n.Tag)
}

func resolvePlain(s string) any {
	switch s {
	case "", "~", "null", "Null", "NULL":
		return nil
	case "true", "True", "TRUE":
		return true
	case "false", "False", "FALSE":
		return false
	}
	if v, ok := parseInteger(s); ok {
		return v
	}
	if v, ok := parseFloat(s); ok {
		return v
	}
	if v, ok := parseTimestamp(s); ok {
		return v
	}
	return s
}

func parseInteger(s string) (float64, bool) {
	body := strings.TrimLeft(s, "+-")
	if len(s)-len(body) > 1 || body == "" {
		return 0, false
	}
	sign := 1.0
	if s[0] == '-' {
		sign = -1
	}
	base, digits := 10, body
	if len(body) > 2 && body[0] == '0' {
		switch body[1] {
		case 'b':
			base, digits = 2, body[2:]
		case 'o':
			base, digits = 8, body[2:]
		case 'x':
			base, digits = 16, body[2:]
		}
	}
	n, ok := new(big.Int).SetString(digits, base)
	if !ok || strings.ContainsAny(digits, "+-_") {
		return 0, false
	}
	f, _ := new(big.Float).SetInt(n).Float64()
	if math.IsInf(f, 0) {
		return 0, false
	}
	return sign * f, true
}

func parseFloat(s string) (float64, bool) {
	if !yamlFloat.MatchString(s) {
		return 0, false
	}
	switch {
	case yamlNaN.MatchString(s):
		return math.NaN(), true
	case yamlInfinity.MatchString(s):
		if s[0] == '-' {
			return math.Inf(-1), true
		}
		return math.Inf(1), true
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func parseTimestamp(s string) (Date, bool) {
	if m := yamlDate.FindStringSubmatch(s); m != nil {
		return dateFrom(m[1], m[2], m[3], "0", "0", "0", "", "", "", "", "")
	}
	m := yamlTimestamp.FindStringSubmatch(s)
	if m == nil {
		return Date{}, false
	}
	return dateFrom(m[1], m[2], m[3], m[4], m[5], m[6], m[7], m[8], m[9], m[10], m[11])
}

func dateFrom(y, mo, d, h, mi, sec, fraction, zone, sign, zh, zm string) (Date, bool) {
	atoi := func(v string) int {
		n, _ := strconv.Atoi(v)
		return n
	}
	ms := 0
	if fraction != "" {
		if len(fraction) > 3 {
			fraction = fraction[:3]
		}
		for len(fraction) < 3 {
			fraction += "0"
		}
		ms = atoi(fraction)
	}
	t := time.Date(atoi(y), time.Month(atoi(mo)), atoi(d), atoi(h), atoi(mi), atoi(sec), ms*int(time.Millisecond), time.UTC)
	millis := t.UnixMilli()
	if zone != "" && zone != "Z" {
		delta := int64(atoi(zh)*60+atoi(zm)) * 60000
		if sign == "-" {
			delta = -delta
		}
		millis -= delta
	}
	return Date{Millis: millis}, true
}
