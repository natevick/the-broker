package platform

import (
	"os"
	"testing"
)

func TestTheFilerUnitOfThisProcessIsItsCgroup(t *testing.T) {
	raw, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Skip("no /proc/self/cgroup")
	}
	want, wantOK := CgroupUnit(string(raw))
	if !wantOK {
		t.Skip("not a cgroup v2 host")
	}
	got, ok := FilerUnit(Peer{PID: os.Getpid()})
	if !ok || got != want {
		t.Fatalf("got %q, %v, want %q", got, ok, want)
	}
}

func TestNoFilerUnitForAProcessThatIsGone(t *testing.T) {
	if _, ok := FilerUnit(Peer{PID: 0x7ffffff0}); ok {
		t.Fatal("a pid that does not exist gave a unit")
	}
}
