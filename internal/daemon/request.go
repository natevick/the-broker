package daemon

import (
	"fmt"
	"math"
	"strings"
	"time"

	"broker/internal/audit"
	"broker/internal/jscompat"
)

type reply struct {
	status int
	body   any
}

type request struct{ o *jscompat.Object }

func newRequest(body any) request {
	if o, ok := body.(*jscompat.Object); ok {
		return request{o: o}
	}
	return request{o: jscompat.NewObject()}
}

func (r request) get(key string) (any, bool) { return r.o.Get(key) }

func (r request) has(key string) bool {
	_, ok := r.o.Get(key)
	return ok
}

func (r request) value(key string) any {
	if v, ok := r.o.Get(key); ok {
		return v
	}
	return audit.Unset
}

func (r request) text(key string) (string, bool) {
	v, _ := r.o.Get(key)
	s, ok := v.(string)
	return s, ok
}

func (r request) truthy(key string) bool {
	v, _ := r.o.Get(key)
	return truthy(v)
}

func (r request) reason() any {
	if s, ok := r.text("reason"); ok {
		return s
	}
	return audit.Unset
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil, jscompat.Undefined:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0 && !math.IsNaN(x)
	}
	return true
}

func joinText(v any) string {
	if v == nil {
		return ""
	}
	return jscompat.ToString(v)
}

func errReply(status int, message string, id int64) reply {
	return reply{status, object("error", message, "requestId", id)}
}

func detailReply(status int, message, detail string, id int64) reply {
	return reply{status, object("error", message, "requestId", id, "detail", detail)}
}

func stringList(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		s, _ := item.(string)
		out = append(out, s)
	}
	return out
}

func spreadArgs(v any, present bool) ([]string, error) {
	if !present || v == nil {
		return []string{}, nil
	}
	switch x := v.(type) {
	case string:
		out := []string{}
		for _, r := range x {
			out = append(out, string(r))
		}
		return out, nil
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("argv tokens must be strings")
			}
			out = append(out, s)
		}
		return out, nil
	}
	return nil, fmt.Errorf("args is not iterable")
}

var processStart = time.Now()

func performanceNow() float64 {
	return float64(time.Since(processStart).Nanoseconds()) / 1e6
}

func commandResult(res execResult, started float64) *jscompat.Object {
	stdout, stderr := res.Stdout, res.Stderr
	return audit.CommandResult(float64(res.ExitCode), &stdout, &stderr, started, performanceNow())
}

func joinArgv(argv []string) string { return strings.Join(argv, " ") }
