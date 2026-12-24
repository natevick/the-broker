package main

import (
	"errors"
	"os"
	"path/filepath"

	"broker/internal/alerts"
	"broker/internal/asks"
	"broker/internal/grants"
	"broker/internal/jscompat"
	"broker/internal/policy"
	"broker/internal/queue"
)

func stepsArg(args []any, i int) ([][]any, error) {
	if i >= len(args) {
		return nil, errArgs
	}
	list, ok := args[i].([]any)
	if !ok {
		return nil, errArgs
	}
	out := make([][]any, len(list))
	for j, raw := range list {
		step, ok := raw.([]any)
		if !ok || len(step) == 0 {
			return nil, errArgs
		}
		out[j] = step
	}
	return out, nil
}

func stepArg(step []any, i int) any {
	if i < len(step) {
		return step[i]
	}
	return nil
}

func requestIDOf(v any) *int64 {
	f, ok := v.(float64)
	if !ok {
		return nil
	}
	id := int64(f)
	return &id
}

func grantScriptFn(args []any) (any, error) {
	setup, err := objectArg(args, 0)
	if err != nil {
		return nil, err
	}
	steps, err := stepsArg(args, 1)
	if err != nil {
		return nil, err
	}
	return withDir(func(dir string) (any, error) {
		file := filepath.Join(dir, "grants.json")
		content, _ := setup.Get("file")
		if err := seedFile(file, content, modeOf(setup, "mode", 0o600)); err != nil {
			return nil, err
		}
		policySteps, _ := setup.Get("policy")
		engine, err := policyEngineFor(dir, policySteps)
		if err != nil {
			return nil, err
		}
		clock, _ := setup.Get("clock")
		now := asInt64(clock)
		aliveRaw, _ := setup.Get("alive")
		alive, _ := aliveRaw.([]any)
		bootRaw, _ := setup.Get("bootId")
		boot, _ := bootRaw.(string)
		identitiesRaw, _ := setup.Get("awsIdentity")
		identities, _ := identitiesRaw.(*jscompat.Object)
		ids := newTokens("$g")
		events := []any{}
		hooks := grants.Hooks{
			AwsAllowed: func(name string) bool { return engine.EvaluateAwsProfile(name) != policy.Deny },
			FileAction: func(argv []string) policy.Action {
				return engine.FileAction(policy.Argv(argv), policy.CredentialRequest{})
			},
			AwsIdentity: func(name string) (string, string, bool) {
				v, ok := fieldOf(identities, name)
				pair, _ := v.([]any)
				if !ok || len(pair) != 2 {
					return "", "", false
				}
				account, _ := pair[0].(string)
				role, _ := pair[1].(string)
				return account, role, true
			},
			SessionAlive: func(pid, start int64) bool {
				for _, raw := range alive {
					pair, _ := raw.([]any)
					if len(pair) == 2 && asInt64(pair[0]) == pid && asInt64(pair[1]) == start {
						return true
					}
				}
				return false
			},
			OnEvent: func(op string, g *jscompat.Object, requestID *int64) {
				id, _ := g.Get("id")
				var req any
				if requestID != nil {
					req = float64(*requestID)
				}
				events = append(events, []any{op, id, req})
			},
		}
		newStore := func() *grants.Store {
			s := grants.New(file, hooks)
			s.Clock = func() int64 { return now }
			s.Log = &discard{}
			s.BootID = func() string { return boot }
			return s
		}
		store := newStore()
		results := []any{}
		for _, step := range steps {
			op, _ := step[0].(string)
			a, b, c, d := stepArg(step, 1), stepArg(step, 2), stepArg(step, 3), stepArg(step, 4)
			switch op {
			case "load":
				store.Load()
				results = append(results, nil)
			case "tick":
				now += asInt64(a)
				results = append(results, nil)
			case "alive":
				alive, _ = a.([]any)
				results = append(results, nil)
			case "reopen":
				store = newStore()
				results = append(results, nil)
			case "apply":
				m, _ := a.(*jscompat.Object)
				if m == nil {
					m = jscompat.NewObject()
				}
				m = m.Clone()
				if id, has := m.Get("id"); has {
					m.Set("id", ids.actual(id))
				}
				opName, _ := b.(string)
				reply := store.Apply(opName, m, sourceOf(c), requestIDOf(d))
				if reply.OK && reply.Grant != nil && opName == "create" {
					gid, _ := reply.Grant.Get("id")
					ids.track(gid.(string))
				}
				results = append(results, replyObject(reply))
			case "find":
				argv, err := stringSlice(a)
				if err != nil {
					return nil, err
				}
				autonomous, _ := c.(bool)
				found := store.Find(argv, groundContext(b), autonomous, requestOf(d))
				if found == nil {
					results = append(results, nil)
				} else {
					results = append(results, found)
				}
			case "use":
				id, _ := ids.actual(a).(string)
				store.Use(id, asInt64(b))
				results = append(results, nil)
			case "revoke":
				id, _ := ids.actual(a).(string)
				if r, ok := store.Revoke(id); ok {
					results = append(results, object("grant", r.Grant, "persisted", r.Persisted))
				} else {
					results = append(results, nil)
				}
			case "list":
				results = append(results, objectList(store.List()))
			case "prune":
				store.Prune()
				results = append(results, nil)
			default:
				return nil, errArgs
			}
		}
		var finalFile any
		if text, ok := readText(file).(string); ok {
			finalFile = ids.apply(text)
		}
		_, corrupt := os.Stat(file + ".corrupt")
		return withRaw(setup, readText(file), object("results", results, "events", events, "file", finalFile, "corrupt", corrupt == nil), ids)
	})
}

func queueScriptFn(args []any) (any, error) {
	setup, err := objectArg(args, 0)
	if err != nil {
		return nil, err
	}
	steps, err := stepsArg(args, 1)
	if err != nil {
		return nil, err
	}
	return withDir(func(dir string) (any, error) {
		file := filepath.Join(dir, "queue.jsonl")
		content, _ := setup.Get("file")
		if err := seedFile(file, content, 0o600); err != nil {
			return nil, err
		}
		clock, _ := setup.Get("clock")
		now := asInt64(clock)
		ttl, _ := setup.Get("ttlMs")
		ttlMs, _ := ttl.(float64)
		expired := []any{}
		s := queue.New(file, queue.Hooks{TTLMs: ttlMs, OnExpired: func(e *jscompat.Object) { expired = append(expired, e) }})
		s.Clock = func() int64 { return now }
		s.Log = &discard{}
		results := []any{}
		for _, step := range steps {
			op, _ := step[0].(string)
			a := stepArg(step, 1)
			switch op {
			case "tick":
				now += asInt64(a)
				results = append(results, nil)
			case "add":
				entry, _ := a.(*jscompat.Object)
				if entry == nil {
					return nil, errArgs
				}
				r, err := s.Add(entry)
				if err != nil {
					return nil, err
				}
				if r.Entry == nil {
					results = append(results, object("status", r.Status))
				} else {
					results = append(results, object("status", r.Status, "entry", r.Entry))
				}
			case "list":
				l, err := s.List()
				if err != nil {
					return nil, err
				}
				results = append(results, objectList(l))
			case "get":
				id, _ := a.(float64)
				e, err := s.Get(id)
				if err != nil {
					return nil, err
				}
				if e == nil {
					results = append(results, nil)
				} else {
					results = append(results, e)
				}
			case "remove":
				id, _ := a.(float64)
				ok, err := s.Remove(id)
				if err != nil {
					return nil, err
				}
				results = append(results, ok)
			case "prune":
				p, err := s.Prune()
				if err != nil {
					return nil, err
				}
				results = append(results, objectList(p))
			default:
				return nil, errArgs
			}
		}
		final := readText(file)
		out := object("results", results, "expired", expired, "file", final)
		if raw, _ := setup.Get("raw"); raw == true {
			out.Set("rawFile", final)
		}
		return out, nil
	})
}

func alertScriptFn(args []any) (any, error) {
	setup, err := objectArg(args, 0)
	if err != nil {
		return nil, err
	}
	steps, err := stepsArg(args, 1)
	if err != nil {
		return nil, err
	}
	return withDir(func(dir string) (any, error) {
		file := filepath.Join(dir, "alerts.jsonl")
		content, _ := setup.Get("file")
		if err := seedFile(file, content, 0o600); err != nil {
			return nil, err
		}
		clock, _ := setup.Get("clock")
		now := asInt64(clock)
		ids := newTokens("$a")
		open := func() *alerts.Store {
			s := alerts.New(file)
			s.Clock = func() int64 { return now }
			s.Log = &discard{}
			return s
		}
		store := open()
		results := []any{}
		for _, step := range steps {
			op, _ := step[0].(string)
			a, b, c := stepArg(step, 1), stepArg(step, 2), stepArg(step, 3)
			switch op {
			case "tick":
				now += asInt64(a)
				results = append(results, nil)
			case "reopen":
				store = open()
				results = append(results, nil)
			case "add":
				text, _ := a.(string)
				peer, _ := b.(*jscompat.Object)
				key, _ := c.(string)
				entry, ok, err := store.Add(text, peer, key)
				if err != nil {
					return nil, err
				}
				if ok {
					id, _ := entry.Get("id")
					ids.track(id.(string))
					results = append(results, object("ok", true, "entry", entry))
				} else {
					results = append(results, object("ok", false))
				}
			case "list":
				results = append(results, objectList(store.List()))
			case "dismiss":
				id, _ := ids.actual(a).(string)
				ok, err := store.Dismiss(id)
				if err != nil {
					return nil, err
				}
				results = append(results, ok)
			default:
				return nil, errArgs
			}
		}
		var finalFile any
		if text, ok := readText(file).(string); ok {
			finalFile = ids.apply(text)
		}
		return withRaw(setup, readText(file), object("results", results, "file", finalFile), ids)
	})
}

var errReusedAskID = errors.New("the store reused the id of an ask it had dropped")

func askScriptFn(args []any) (any, error) {
	for {
		out, err := runAskScript(args)
		if !errors.Is(err, errReusedAskID) {
			return out, err
		}
	}
}

func runAskScript(args []any) (any, error) {
	setup, err := objectArg(args, 0)
	if err != nil {
		return nil, err
	}
	steps, err := stepsArg(args, 1)
	if err != nil {
		return nil, err
	}
	return withDir(func(dir string) (any, error) {
		file := filepath.Join(dir, "asks.jsonl")
		content, _ := setup.Get("file")
		if err := seedFile(file, content, 0o600); err != nil {
			return nil, err
		}
		clock, _ := setup.Get("clock")
		now := asInt64(clock)
		ttl, _ := setup.Get("ttlMs")
		ttlMs, _ := ttl.(float64)
		unitsRaw, _ := setup.Get("filerUnits")
		lockdown := false
		ids := newTokens("$k")
		leases := newTokens("$l")
		events := []any{}
		hooks := asks.Hooks{
			TTLMs:      ttlMs,
			FilerUnits: stringsOf(unitsRaw),
			Refusal: func() string {
				if lockdown {
					return "Proxy is in lockdown mode"
				}
				return ""
			},
			OnRefused: func(filer asks.Filer, msg string) { events = append(events, []any{"refused", filer.Unit, msg}) },
			OnEvent: func(kind string, ask *jscompat.Object, detail string) {
				id, _ := ask.Get("id")
				events = append(events, []any{kind, id, detail})
			},
		}
		open := func() *asks.Store {
			s := asks.New(file, hooks)
			s.Clock = func() int64 { return now }
			s.Log = &discard{}
			return s
		}
		store := open()
		results := []any{}
		for _, step := range steps {
			op, _ := step[0].(string)
			a, b := stepArg(step, 1), stepArg(step, 2)
			switch op {
			case "load":
				store.Load()
				results = append(results, nil)
			case "tick":
				now += asInt64(a)
				results = append(results, nil)
			case "lockdown":
				lockdown, _ = a.(bool)
				results = append(results, nil)
			case "restart":
				store = open()
				store.Load()
				results = append(results, nil)
			case "submit":
				fo, _ := b.(*jscompat.Object)
				unit, _ := fieldOf(fo, "unit")
				pid, _ := fieldOf(fo, "pid")
				filer := asks.Filer{Pid: int(asInt64(pid))}
				filer.Unit, _ = unit.(string)
				r, err := store.Submit(a, filer)
				if err != nil {
					return nil, err
				}
				if r.OK {
					if ids.has(r.ID) {
						return nil, errReusedAskID
					}
					ids.track(r.ID)
					o := object("ok", true, "id", r.ID)
					if r.Superseded != "" {
						o.Set("superseded", r.Superseded)
					}
					results = append(results, o)
				} else {
					results = append(results, object("ok", false, "status", float64(r.Status), "error", r.Error))
				}
			case "get":
				id, _ := ids.actual(a).(string)
				if ask := store.Get(id); ask != nil {
					results = append(results, ask)
				} else {
					results = append(results, nil)
				}
			case "list":
				l := store.List()
				for _, ask := range l {
					id, _ := ask.Get("id")
					ids.track(id.(string))
				}
				results = append(results, objectList(l))
			case "approve":
				id, _ := ids.actual(a).(string)
				r, err := store.Approve(id)
				if err != nil {
					return nil, err
				}
				results = append(results, stepObject(r, leases))
			case "settle":
				id, _ := ids.actual(a).(string)
				o, _ := b.(*jscompat.Object)
				pane, errValue, lease := outcomeField(o, "pane"), outcomeField(o, "error"), outcomeField(o, "lease")
				if s, ok := lease.(string); ok {
					lease = leases.actual(s)
				}
				r, err := store.Settle(id, pane, errValue, lease)
				if err != nil {
					return nil, err
				}
				results = append(results, stepObject(r, leases))
			case "deny":
				id, _ := ids.actual(a).(string)
				r, err := store.Deny(id)
				if err != nil {
					return nil, err
				}
				results = append(results, stepObject(r, leases))
			case "prune":
				store.Prune()
				results = append(results, nil)
			default:
				return nil, errArgs
			}
		}
		return withRaw(setup, readText(file), object("results", results, "events", events, "file", readText(file)), ids, leases)
	})
}

func outcomeField(o *jscompat.Object, key string) any {
	if v, ok := fieldOf(o, key); ok {
		return v
	}
	return jscompat.Undefined{}
}

func stepObject(r asks.Step, leases *tokens) *jscompat.Object {
	if !r.OK {
		return object("ok", false, "error", r.Error)
	}
	if r.Lease != "" {
		leases.track(r.Lease)
		return object("ok", true, "id", r.ID, "lease", r.Lease)
	}
	return object("ok", true, "id", r.ID)
}

func withRaw(setup *jscompat.Object, raw any, result *jscompat.Object, sets ...*tokens) (any, error) {
	normalized, err := marshalNormalize(result, sets...)
	if err != nil {
		return nil, err
	}
	if flag, _ := setup.Get("raw"); flag == true {
		if o, ok := normalized.(*jscompat.Object); ok {
			o.Set("rawFile", raw)
		}
	}
	return normalized, nil
}
