package jscompat

import (
	"sort"
	"strconv"
)

type Undefined struct{}

type Date struct{ Millis int64 }

type Object struct {
	order []string
	vals  map[string]any
}

func NewObject() *Object { return &Object{vals: map[string]any{}} }

func (o *Object) Set(key string, v any) {
	if _, ok := o.vals[key]; !ok {
		o.order = append(o.order, key)
	}
	o.vals[key] = v
}

func (o *Object) Get(key string) (any, bool) {
	v, ok := o.vals[key]
	return v, ok
}

func (o *Object) Len() int { return len(o.order) }

func arrayIndex(key string) (uint32, bool) {
	if key == "" || (len(key) > 1 && key[0] == '0') {
		return 0, false
	}
	n, err := strconv.ParseUint(key, 10, 32)
	if err != nil || n == 0xFFFFFFFF {
		return 0, false
	}
	return uint32(n), true
}

func orderKeys(keys []string, insertionOrder bool) []string {
	var indexed, named []string
	for _, k := range keys {
		if _, ok := arrayIndex(k); ok {
			indexed = append(indexed, k)
		} else {
			named = append(named, k)
		}
	}
	sort.Slice(indexed, func(i, j int) bool {
		a, _ := arrayIndex(indexed[i])
		b, _ := arrayIndex(indexed[j])
		return a < b
	})
	if !insertionOrder {
		sort.Strings(named)
	}
	return append(indexed, named...)
}

func (o *Object) Keys() []string { return orderKeys(o.order, true) }

func (o *Object) Delete(key string) {
	if _, ok := o.vals[key]; !ok {
		return
	}
	delete(o.vals, key)
	for i, k := range o.order {
		if k == key {
			o.order = append(o.order[:i:i], o.order[i+1:]...)
			break
		}
	}
}

func (o *Object) Clone() *Object {
	out := NewObject()
	for _, k := range o.order {
		out.Set(k, o.vals[k])
	}
	return out
}
