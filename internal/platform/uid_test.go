package platform

import "testing"

func TestParsePasswdUID(t *testing.T) {
	passwd := "root:x:0:0:root:/root:/bin/bash\nagent:x:1001:1001::/home/agent:/bin/bash\nnormal:x:7:7\n"
	if uid, ok := ParsePasswdUID(passwd, "agent"); !ok || uid != 1001 {
		t.Errorf("got %d %v", uid, ok)
	}
	if _, ok := ParsePasswdUID(passwd, "nobody"); ok {
		t.Error("absent user found")
	}
	if uid, ok := ParsePasswdUID("agent:x:bad:1\nagent:x:42:1\n", "agent"); !ok || uid != 42 {
		t.Errorf("a malformed line is skipped, the next one wins: got %d %v", uid, ok)
	}
	if _, ok := ParsePasswdUID("agent:x:-5:1\nagent\nagent:x\n", "agent"); ok {
		t.Error("negative or short lines accepted")
	}
}

func TestParseDsclUniqueID(t *testing.T) {
	cases := []struct {
		in   string
		want uint64
		ok   bool
	}{
		{"UniqueID: 501\n", 501, true},
		{"UniqueID:\n 502\n", 502, true},
		{"UniqueID: 0\n", 0, true},
		{"No such key: UniqueID\n", 0, false},
		{"UniqueID: 5x1\n", 0, false},
		{"UniqueID: -1\n", 0, false},
		{"UniqueID:\n", 0, false},
		{"", 0, false},
	}
	for _, c := range cases {
		got, ok := ParseDsclUniqueID(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("%q: got %d %v, want %d %v", c.in, got, ok, c.want, c.ok)
		}
	}
}
