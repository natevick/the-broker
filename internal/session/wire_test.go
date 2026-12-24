package session

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"broker/internal/audit"
	"broker/internal/jscompat"
)

func baseEntry(requestID int64, decision string) *audit.Entry {
	return audit.NewEntry().Set("timestamp", "t").Set("requestId", requestID).Set("action", "id").
		Set("decision", decision).Set("decisionReason", "ok").Set("mode", "normal")
}

func auditLines(t *testing.T, file string) []*jscompat.Object {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var out []*jscompat.Object
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		v, err := jscompat.Parse(line)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, v.(*jscompat.Object))
	}
	return out
}

func sessionOf(line *jscompat.Object) *jscompat.Object {
	v, _ := line.Get("session")
	o, _ := v.(*jscompat.Object)
	return o
}

func field(o *jscompat.Object, key string) any {
	if o == nil {
		return nil
	}
	v, _ := o.Get(key)
	return v
}

func str(s string) *string { return &s }

func TestAnExecAuditLineCarriesTheSessionLabelAndNotThePid(t *testing.T) {
	file := filepath.Join(t.TempDir(), "audit.jsonl")
	log := audit.NewLogger(file, nil)
	holder := &audit.Session{Status: "verified", ID: str("abcd1234"), HerdrPane: str("w1:p1")}
	ctx := RequestAudit(context.Background(), holder)
	log.Log(ctx, baseEntry(1, "allow"))
	log.Log(ctx, baseEntry(2, "grant-use"))
	log.Log(ctx, baseEntry(3, "mode"))
	unverified := jscompat.NewObject()
	unverified.Set("status", "unverified")
	log.Log(ctx, baseEntry(4, "allow").Set("session", unverified))
	lines := auditLines(t, file)
	first := sessionOf(lines[0])
	if field(first, "status") != "verified" || field(first, "id") != "abcd1234" || field(first, "herdrPane") != "w1:p1" || field(first, "pid") != nil {
		t.Errorf("an exec audit line carries the session label and not the pid: %v", first)
	}
	if sessionOf(lines[1]) != nil {
		t.Error("a grant line inside the same request is not tagged as that session")
	}
	if sessionOf(lines[2]) != nil {
		t.Error("a mode line is not tagged as that session")
	}
	if explicit := sessionOf(lines[3]); field(explicit, "status") != "unverified" || field(explicit, "id") != nil {
		t.Errorf("an explicit session on the entry wins: %v", explicit)
	}
}

func TestALaterAuditLineSeesTheResolvedLabelAndEarlierLinesKeepTheirs(t *testing.T) {
	file := filepath.Join(t.TempDir(), "audit.jsonl")
	log := audit.NewLogger(file, nil)
	holder := &audit.Session{Status: "unverified"}
	ctx := RequestAudit(context.Background(), holder)
	log.Log(ctx, baseEntry(5, "deny"))
	AssignAudit(holder, UnverifiedSession("w9:p9").Audit)
	log.Log(ctx, baseEntry(6, "deny"))
	AssignAudit(holder, audit.Session{Status: "mismatch", ID: str("e284de28"), Claims: str("abcd1234")})
	log.Log(ctx, baseEntry(7, "allow"))
	lines := auditLines(t, file)
	early, cheap, full := sessionOf(lines[0]), sessionOf(lines[1]), sessionOf(lines[2])
	if field(early, "status") != "unverified" || field(early, "id") != nil || field(early, "claims") != nil {
		t.Errorf("an early audit line stays unverified: %v", early)
	}
	if field(cheap, "status") != "unverified" || field(cheap, "id") != nil || field(cheap, "claims") != nil || field(cheap, "herdrPane") != "w9:p9" {
		t.Errorf("a cheap label does not adopt the claimed id: %v", cheap)
	}
	if field(full, "status") != "mismatch" || field(full, "id") != "e284de28" || field(full, "claims") != "abcd1234" || field(full, "herdrPane") != nil {
		t.Errorf("a later line sees the resolved label: %v", full)
	}
}
