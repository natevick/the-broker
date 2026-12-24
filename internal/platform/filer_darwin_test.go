package platform

import (
	"strings"
	"testing"
)

func TestTheFilerUnitIsTheKernelReportedUIDOfThePeer(t *testing.T) {
	unit, ok := FilerUnit(Peer{PID: 1, UID: 502})
	if !ok || unit != "/uid/502" {
		t.Fatalf("got %q, %v", unit, ok)
	}
}

func TestNoFilerUnitIsAnAbsolutePathTheSystemSliceDefaultCouldMatch(t *testing.T) {
	for _, uid := range []uint32{0, 1, 501, 502, 4294967295} {
		unit, ok := FilerUnit(Peer{UID: uid})
		if !ok || !strings.HasPrefix(unit, "/uid/") {
			t.Fatalf("uid %d gave %q, %v", uid, unit, ok)
		}
	}
}
