package main

import (
	"bufio"
	"context"
	"fmt"
	"os"

	"broker/internal/audit"
	"broker/internal/jscompat"
)

func revive(v any) any {
	switch x := v.(type) {
	case []any:
		for i := range x {
			x[i] = revive(x[i])
		}
		return x
	case *jscompat.Object:
		if raw, ok := x.Get("$u16"); ok {
			units := raw.([]any)
			out := make([]uint16, len(units))
			for i, u := range units {
				out[i] = uint16(u.(float64))
			}
			return jscompat.FromUnits(out)
		}
		out := jscompat.NewObject()
		for _, k := range x.Keys() {
			val, _ := x.Get(k)
			out.Set(k, revive(val))
		}
		return out
	}
	return v
}

type event struct{ o *jscompat.Object }

func (e event) val(key string) any {
	if v, ok := e.o.Get(key); ok {
		return v
	}
	return audit.Unset
}

func (e event) str(key string) string {
	s, _ := e.o.Get(key)
	text, _ := s.(string)
	return text
}

func (e event) num(key string) float64 {
	v, _ := e.o.Get(key)
	f, _ := v.(float64)
	return f
}

func (e event) has(key string) bool {
	v, ok := e.o.Get(key)
	return ok && v != nil
}

func (e event) strs(key string) []string {
	v, _ := e.o.Get(key)
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, item := range list {
		out = append(out, item.(string))
	}
	return out
}

func (e event) optStr(key string) *string {
	v, ok := e.o.Get(key)
	if !ok {
		return nil
	}
	s := v.(string)
	return &s
}

func (e event) id() int64 { return int64(e.num("id")) }

func requestAudit(e event, entry *audit.Entry, withGrant bool) {
	if e.has("aws") {
		aws := e.o
		v, _ := aws.Get("aws")
		o := v.(*jscompat.Object)
		a, _ := o.Get("name")
		b, _ := o.Get("accountId")
		c, _ := o.Get("roleName")
		entry.Set("awsProfile", a).Set("awsAccountId", b).Set("awsRoleName", c)
	}
	if creds := e.strs("credentials"); len(creds) > 0 {
		entry.Set("credentials", creds)
	}
	if withGrant && e.str("grantId") != "" {
		entry.Set("grantId", e.str("grantId"))
	}
	if e.has("argv") {
		entry.Spread(audit.ArgvAudit(e.strs("argv")))
	}
}

func resultOf(e event) *jscompat.Object {
	v, _ := e.o.Get("result")
	o := v.(*jscompat.Object)
	exit, _ := o.Get("exitCode")
	return audit.CommandResult(exit, strPtr(o, "stdout"), strPtr(o, "stderr"), floatOf(o, "startedAt"), floatOf(o, "nowMs"))
}

func strPtr(o *jscompat.Object, key string) *string {
	v, ok := o.Get(key)
	if !ok {
		return nil
	}
	s := v.(string)
	return &s
}

func floatOf(o *jscompat.Object, key string) float64 {
	v, _ := o.Get(key)
	f, _ := v.(float64)
	return f
}

func build(e event) (*audit.Entry, error) {
	ts, id := e.str("ts"), e.id()
	switch family := e.str("family"); family {
	case "exec":
		entry := audit.Head(ts, id, e.str("action"), e.val("reason"), e.val("profile"), e.str("decision"), e.str("decisionReason"), e.str("mode"))
		requestAudit(e, entry, true)
		if e.has("result") {
			entry.Set("result", resultOf(e))
		}
		return entry, nil
	case "intake":
		return audit.NewEntry().Set("timestamp", ts).Set("requestId", id).Set("action", e.str("action")).Set("reason", e.val("reason")).
			Set("decision", e.str("decision")).Set("decisionReason", e.str("decisionReason")).Set("mode", e.str("mode")), nil
	case "aws-unknown":
		entry := audit.Head(ts, id, e.str("action"), e.val("reason"), e.val("profile"), e.str("decision"), e.str("decisionReason"), e.str("mode"))
		return entry.Set("awsProfile", e.str("awsProfile")), nil
	case "queue-expired":
		return audit.QueueExpired(ts, id, e.str("action"), e.val("reason"), e.val("profile"), e.val("awsProfile"), e.strs("credentials"), e.str("decision"), e.str("decisionReason"), e.str("mode")), nil
	case "grant":
		return audit.GrantEvent(ts, id, e.str("action"), e.val("profile"), e.val("awsProfile"), e.strs("credentials"), e.str("decision"), e.str("decisionReason"), e.str("mode"), e.str("grantId")), nil
	case "plain":
		return audit.Plain(ts, id, e.str("action"), e.str("decision"), e.str("decisionReason"), e.str("mode")), nil
	case "sudo":
		entry := audit.NewEntry().Set("timestamp", ts).Set("requestId", id).Set("action", e.str("action")).Set("reason", e.val("reason")).
			Set("decision", e.str("decision")).Set("decisionReason", e.str("decisionReason")).Set("mode", e.str("mode")).Set("sudo", true)
		if e.has("result") {
			v, _ := e.o.Get("result")
			entry.Set("result", v)
		}
		return entry, nil
	case "write":
		return audit.NewEntry().Set("timestamp", ts).Set("requestId", id).Set("action", e.str("action")).Set("reason", e.val("reason")).
			Set("decision", e.str("decision")).Set("decisionReason", e.str("decisionReason")).Set("mode", e.str("mode")).
			Set("bytes", e.num("bytes")).Set("sha256", e.str("sha256")), nil
	case "aws-login":
		entry := audit.NewEntry().Set("timestamp", ts).Set("requestId", id).Set("action", e.str("action")).Set("reason", e.val("reason")).
			Set("decision", e.str("decision")).Set("decisionReason", e.str("decisionReason")).Set("mode", e.str("mode"))
		if e.has("exitCode") {
			if e.has("startedAt") {
				result := audit.CommandResult(e.num("exitCode"), nil, nil, e.num("startedAt"), e.num("nowMs"))
				entry.Set("result", result)
			} else {
				result := jscompat.NewObject()
				result.Set("exitCode", e.num("exitCode"))
				entry.Set("result", result)
			}
		}
		return entry, nil
	}
	return nil, fmt.Errorf("unknown family %q", e.str("family"))
}

func sessionOf(e event) *audit.Session {
	v, ok := e.o.Get("session")
	if !ok || v == nil {
		return nil
	}
	o := v.(*jscompat.Object)
	s := &audit.Session{}
	s.Status, _ = func() (string, bool) { x, _ := o.Get("status"); t, k := x.(string); return t, k }()
	s.ID = event{o}.optStr("id")
	s.Claims = event{o}.optStr("claims")
	s.HerdrPane = event{o}.optStr("herdrPane")
	return s
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: auditid EVENTS.jsonl AUDIT.log")
		os.Exit(2)
	}
	in, err := os.Open(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	defer in.Close()
	logger := audit.NewLogger(os.Args[2], os.Stderr)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 1<<20), 1<<26)
	for scanner.Scan() {
		parsed, err := jscompat.Parse(scanner.Text())
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		e := event{revive(parsed).(*jscompat.Object)}
		entry, err := build(e)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		logger.Log(audit.WithSession(context.Background(), sessionOf(e)), entry)
	}
}
