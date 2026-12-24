package main

import (
	"bytes"
	"math"
	"strings"

	"broker/internal/audit"
	"broker/internal/jscompat"
	"broker/internal/platform"
	"broker/internal/session"
)

const (
	peercredLogPrefix = "[session] peercred"
	maxSafeInteger    = 1<<53 - 1
)

func safeInt(v any) (int64, bool) {
	f, ok := v.(float64)
	if !ok || f != math.Trunc(f) || math.Abs(f) > maxSafeInteger {
		return 0, false
	}
	return int64(f), true
}

func textField(o *jscompat.Object, key string) string {
	if o == nil {
		return ""
	}
	v, _ := o.Get(key)
	s, _ := v.(string)
	return s
}

func snapshotOf(v any) *platform.Snapshot {
	row, ok := v.(*jscompat.Object)
	if !ok {
		return nil
	}
	pid, _ := fieldOf(row, "pid")
	ppid, _ := fieldOf(row, "ppid")
	start, _ := fieldOf(row, "starttime")
	argvRaw, _ := fieldOf(row, "argv")
	argv, _ := stringSlice(argvRaw)
	if argv == nil {
		argv = []string{}
	}
	return &platform.Snapshot{
		PID:       int(asInt64(pid)),
		Comm:      textField(row, "comm"),
		Argv:      argv,
		ArgvExact: true,
		Exe:       textField(row, "exe"),
		PPID:      int(asInt64(ppid)),
		StartTime: asInt64(start),
	}
}

type procTable struct {
	rows   map[int][]any
	counts map[int]int
}

func newProcTable(raw any) *procTable {
	t := &procTable{rows: map[int][]any{}, counts: map[int]int{}}
	obj, _ := raw.(*jscompat.Object)
	if obj == nil {
		return t
	}
	for _, key := range obj.Keys() {
		v, _ := obj.Get(key)
		pid, ok := safeInt(jscompat.ToNumber(key))
		if !ok {
			continue
		}
		if list, isList := v.([]any); isList {
			t.rows[int(pid)] = list
		} else {
			t.rows[int(pid)] = []any{v}
		}
	}
	return t
}

func (t *procTable) read(pid int) *platform.Snapshot {
	list, ok := t.rows[pid]
	if !ok {
		return nil
	}
	n := t.counts[pid]
	t.counts[pid] = n + 1
	if n >= len(list) {
		n = len(list) - 1
	}
	return snapshotOf(list[n])
}

func optional(o *jscompat.Object, key string, value any) {
	switch x := value.(type) {
	case string:
		if x != "" {
			o.Set(key, x)
		}
	}
}

func identityObject(id *session.Identity) *jscompat.Object {
	return object("pid", float64(id.Pid), "starttime", float64(id.Starttime), "bootId", id.BootID)
}

func resolvedObject(r session.Resolved) *jscompat.Object {
	match := object("status", string(r.Match.Status))
	if r.Match.Identity != nil {
		match.Set("identity", identityObject(r.Match.Identity))
	}
	label := object("status", string(r.Label.Status))
	if r.Label.ID != "" {
		label.Set("id", r.Label.ID)
	}
	if id := r.Label.Identity; id != nil {
		label.Set("pid", float64(id.Pid))
		label.Set("starttime", float64(id.Starttime))
		label.Set("bootId", id.BootID)
	}
	optional(label, "claims", r.Label.Claims)
	optional(label, "herdrPane", r.Label.HerdrPane)
	return object("match", match, "label", label, "audit", auditObject(r.Audit))
}

func auditObject(a audit.Session) *jscompat.Object {
	out := object("status", a.Status)
	if a.ID != nil {
		out.Set("id", *a.ID)
	}
	if a.Claims != nil {
		out.Set("claims", *a.Claims)
	}
	if a.HerdrPane != nil {
		out.Set("herdrPane", *a.HerdrPane)
	}
	return out
}

func auditOf(v any) audit.Session {
	o, _ := v.(*jscompat.Object)
	out := audit.Session{Status: textField(o, "status")}
	if id, ok := o.Get("id"); ok {
		if s, isString := id.(string); isString {
			out.ID = &s
		}
	}
	if c, ok := o.Get("claims"); ok {
		if s, isString := c.(string); isString {
			out.Claims = &s
		}
	}
	if p, ok := o.Get("herdrPane"); ok {
		if s, isString := p.(string); isString {
			out.HerdrPane = &s
		}
	}
	return out
}

func labelOf(v any) session.Label {
	o, _ := v.(*jscompat.Object)
	return session.Label{ID: textField(o, "id"), Status: session.Status(textField(o, "status")), HerdrPane: textField(o, "herdrPane"), Claims: textField(o, "claims")}
}

func optionalNumberString(v any) string {
	s, _ := v.(string)
	return s
}

func sessionScriptCase(args []any) (any, error) {
	setup, err := objectArg(args, 0)
	if err != nil {
		return nil, err
	}
	steps, err := stepsArg(args, 1)
	if err != nil {
		return nil, err
	}
	procsRaw, _ := setup.Get("procs")
	procs := newProcTable(procsRaw)
	uidsRaw, _ := setup.Get("uids")
	uids := []uint64{}
	if list, ok := uidsRaw.([]any); ok {
		for _, u := range list {
			f, _ := u.(float64)
			uids = append(uids, uint64(f))
		}
	}
	bootRaw, _ := setup.Get("boot")
	ticksRaw, _ := setup.Get("ticks")
	maxDepth := 0
	if d, ok := setup.Get("maxDepth"); ok {
		maxDepth = int(asInt64(d))
	}
	log := &bytes.Buffer{}
	read := func(pid int) *platform.Snapshot { return procs.read(pid) }
	arrive := func() (platform.Arrival, error) {
		f, isNumber := ticksRaw.(float64)
		if !isNumber {
			return nil, platform.ErrNoClock
		}
		return session.FixedTicks(f), nil
	}
	tracker := session.NewTracker(session.Options{
		ExpectedUIDs: uids,
		Read:         read,
		BootID: func() (string, error) {
			s, isString := bootRaw.(string)
			if !isString {
				return "", platform.ErrBadBootID
			}
			return s, nil
		},
		Arrive:   arrive,
		MaxDepth: maxDepth,
		Log:      log,
	})
	results := []any{}
	for _, step := range steps {
		op, _ := step[0].(string)
		switch op {
		case "procs":
			procs = newProcTable(stepArg(step, 1))
			results = append(results, nil)
		case "observe":
			peer, peerErr := platform.Peer{}, error(platform.ErrNoPeer)
			if cred, ok := stepArg(step, 1).(*jscompat.Object); ok {
				pid, _ := fieldOf(cred, "pid")
				uid, _ := fieldOf(cred, "uid")
				peer, peerErr = platform.Peer{PID: int(asInt64(pid)), UID: uint32(asInt64(uid)), GID: 1000}, nil
			}
			claim := session.Claim{}
			if o, ok := stepArg(step, 2).(*jscompat.Object); ok {
				claim.Session, _ = o.Get("session")
				claim.HerdrPane, _ = o.Get("herdrPane")
			}
			var arrival platform.Arrival
			if n, isNumber := stepArg(step, 3).(float64); isNumber {
				arrival = session.FixedTicks(n)
			}
			resolved := tracker.Observe(peer, peerErr, claim, arrival)
			shown := resolvedObject(resolved)
			shown.Set("idMismatches", float64(tracker.IDMismatches()))
			results = append(results, shown)
		case "root":
			pid, ok := safeInt(stepArg(step, 1))
			depth := session.WalkMax
			if d, has := stepArg(step, 2).(float64); has {
				depth = int(d)
			}
			var root *session.Identity
			if ok {
				root = session.SessionRoot(int(pid), read, depth)
			}
			if root == nil {
				results = append(results, nil)
			} else {
				results = append(results, object("pid", float64(root.Pid), "starttime", float64(root.Starttime)))
			}
		case "confirm":
			pid, ok := safeInt(stepArg(step, 1))
			var snap *platform.Snapshot
			if ok {
				snap = session.ConfirmProcess(int(pid), read)
			}
			if snap == nil {
				results = append(results, nil)
			} else {
				results = append(results, object("pid", float64(snap.PID), "comm", snap.Comm, "argv0", snap.Argv0(), "argv", stringList(snap.Argv), "exe", snap.Exe, "ppid", float64(snap.PPID), "starttime", float64(snap.StartTime)))
			}
		case "alive":
			pid, okPid := safeInt(stepArg(step, 1))
			start, okStart := safeInt(stepArg(step, 2))
			results = append(results, okPid && okStart && session.ProcessAlive(pid, start, read))
		case "mismatches":
			results = append(results, float64(tracker.IDMismatches()))
		}
	}
	lines := []any{}
	for _, line := range strings.Split(strings.TrimSuffix(log.String(), "\n"), "\n") {
		if line != "" && !strings.HasPrefix(line, peercredLogPrefix) {
			lines = append(lines, line)
		}
	}
	return object("results", results, "log", lines), nil
}

func init() {
	registry["sanitizeSessionId"] = func(args []any) (any, error) {
		var value any
		if len(args) > 0 {
			value = args[0]
		}
		id, ok := session.SanitizeSessionID(value)
		if !ok {
			return jscompat.Undefined{}, nil
		}
		return id, nil
	}
	registry["sanitizeHerdrPane"] = func(args []any) (any, error) {
		var value any
		if len(args) > 0 {
			value = args[0]
		}
		pane, ok := session.SanitizeHerdrPane(value)
		if !ok {
			return jscompat.Undefined{}, nil
		}
		return pane, nil
	}
	registry["sessionIdFromArgv"] = func(args []any) (any, error) {
		if len(args) == 0 || args[0] == nil {
			return jscompat.Undefined{}, nil
		}
		argv, err := stringSlice(args[0])
		if err != nil {
			return nil, err
		}
		id, ok := session.SessionIDFromArgv(argv)
		if !ok {
			return jscompat.Undefined{}, nil
		}
		return id, nil
	}
	registry["sessionDisplayId"] = func(args []any) (any, error) {
		own := ""
		if len(args) > 0 {
			own, _ = args[0].(string)
		}
		pid, err := num(args, 1)
		if err != nil {
			return nil, err
		}
		return session.DisplayID(own, int(pid)), nil
	}
	registry["isClaudeProcess"] = func(args []any) (any, error) {
		comm, err := str(args, 0)
		if err != nil {
			return nil, err
		}
		argv0, err := str(args, 1)
		if err != nil {
			return nil, err
		}
		exe := ""
		if len(args) > 2 {
			exe, _ = args[2].(string)
		}
		return session.IsClaudeProcess(comm, argv0, exe), nil
	}
	registry["assignSessionAudit"] = func(args []any) (any, error) {
		holder := auditOf(stepArg(args, 0))
		session.AssignAudit(&holder, auditOf(stepArg(args, 1)))
		return auditObject(holder), nil
	}
	registry["sessionForWire"] = func(args []any) (any, error) {
		label, ok := stepArg(args, 0).(*jscompat.Object)
		if !ok {
			return nil, nil
		}
		l := labelOf(label)
		return session.WireLabel(&l), nil
	}
	registry["unverifiedSession"] = func(args []any) (any, error) {
		pane := optionalNumberString(stepArg(args, 1))
		return resolvedObject(session.UnverifiedSession(pane)), nil
	}
	registry["sessionScript"] = sessionScriptCase
}
