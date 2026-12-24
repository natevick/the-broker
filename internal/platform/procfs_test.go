package platform

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func statLine(pid, comm, ppid, start string) string {
	fields := make([]string, 20)
	for i := range fields {
		fields[i] = "0"
	}
	fields[0] = "S"
	fields[1] = ppid
	fields[19] = start
	return pid + " (" + comm + ") " + strings.Join(fields, " ")
}

func TestParseStat(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want StatInfo
		ok   bool
	}{
		{"plain", statLine("42", "claude", "7", "12345"), StatInfo{42, "claude", 7, 12345}, true},
		{"comm with spaces and parens", statLine("42", "a (b) c", "7", "9"), StatInfo{42, "a (b) c", 7, 9}, true},
		{"too few fields", "42 (x) S 1 2", StatInfo{}, false},
		{"no parens", "42 x S 1", StatInfo{}, false},
		{"pid zero", statLine("0", "x", "1", "1"), StatInfo{}, false},
		{"negative ppid", statLine("5", "x", "-1", "1"), StatInfo{}, false},
		{"fractional start", statLine("5", "x", "1", "1.5"), StatInfo{}, false},
		{"unsafe start", statLine("5", "x", "1", "9007199254740993"), StatInfo{}, false},
		{"non-numeric ppid", statLine("5", "x", "abc", "1"), StatInfo{}, false},
		{"leading open paren", "(x) S 1", StatInfo{}, false},
	}
	for _, c := range cases {
		got, ok := ParseStat(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("%s: got %+v %v, want %+v %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestParseUptimeTicks(t *testing.T) {
	cases := []struct {
		in   string
		want int64
		ok   bool
	}{
		{"12345.67 8901.23\n", 1234567, true},
		{"  5.5 1", 550, true},
		{"7", 700, true},
		{"7.", 700, true},
		{"0.019999 0", 1, true},
		{"1.2345678", 123, true},
		{"", 0, false},
		{"x1.0", 0, false},
		{".5", 0, false},
		{"99999999999999999999 1", 0, false},
	}
	for _, c := range cases {
		got, ok := ParseUptimeTicks(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("%q: got %d %v, want %d %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestNormalizeBootID(t *testing.T) {
	const lower = "0a4fa1c3-26f2-46c0-8483-77c48d933b1f"
	good := []string{lower, strings.ToUpper(lower), "  " + lower + "\n"}
	for _, in := range good {
		if got, ok := NormalizeBootID(in); !ok || got != lower {
			t.Errorf("%q: got %q %v", in, got, ok)
		}
	}
	bad := []string{"", lower[:35], lower + "0", strings.Replace(lower, "-", "_", 1), strings.Replace(lower, "a", "g", 1)}
	for _, in := range bad {
		if _, ok := NormalizeBootID(in); ok {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestCmdlineArgv(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"claude\x00--session-id\x00abc\x00", []string{"claude", "--session-id", "abc"}},
		{"claude\x00abc", []string{"claude", "abc"}},
		{"a\x00\x00b\x00", []string{"a", "b"}},
		{"a b\x00c d\x00", []string{"a b", "c d"}},
		{"", []string{}},
		{"\xff\x00", []string{"\ufffd"}},
	}
	for _, c := range cases {
		if got := CmdlineArgv([]byte(c.in)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q: got %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCgroupUnit(t *testing.T) {
	cases := []struct {
		in   string
		want string
		ok   bool
	}{
		{"0::/system.slice/agent-webhooks.service\n", "/system.slice/agent-webhooks.service", true},
		{"12:cpu:/x\n0::/a.service\n", "/a.service", true},
		{"0:: /padded \n", "/padded", true},
		{"0::relative\n", "relative", false},
		{"0::\n", "", false},
		{"1:name=systemd:/x\n", "", false},
	}
	for _, c := range cases {
		got, ok := CgroupUnit(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("%q: got %q %v", c.in, got, ok)
		}
	}
}

func writeProc(t *testing.T, root string, pid string, stat string, cmdline []byte, exe string) {
	t.Helper()
	dir := filepath.Join(root, pid)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
	if cmdline != nil {
		if err := os.WriteFile(filepath.Join(dir, "cmdline"), cmdline, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if exe != "" {
		if err := os.Symlink(exe, filepath.Join(dir, "exe")); err != nil {
			t.Fatal(err)
		}
	}
}

func TestReadProcFS(t *testing.T) {
	root := t.TempDir()
	writeProc(t, root, "42", statLine("42", "claude", "7", "555"), []byte("claude\x00--session-id\x00abc\x00"), "/opt/claude/versions/1.2.3 (deleted)")
	snap := ReadProcFS(root, 42)
	if snap == nil {
		t.Fatal("no snapshot")
	}
	want := Snapshot{PID: 42, Comm: "claude", Argv: []string{"claude", "--session-id", "abc"}, ArgvExact: true, Exe: "/opt/claude/versions/1.2.3", PPID: 7, StartTime: 555}
	if !reflect.DeepEqual(*snap, want) {
		t.Errorf("got %+v, want %+v", *snap, want)
	}
	if snap.Argv0() != "claude" {
		t.Errorf("argv0 %q", snap.Argv0())
	}
}

func TestReadProcFSUnreadableParts(t *testing.T) {
	root := t.TempDir()
	writeProc(t, root, "9", statLine("9", "x", "1", "2"), nil, "")
	snap := ReadProcFS(root, 9)
	if snap == nil || snap.Exe != "" || len(snap.Argv) != 0 || snap.Argv0() != "" {
		t.Errorf("unreadable cmdline and exe should read as empty: %+v", snap)
	}
}

func TestReadProcFSRefusals(t *testing.T) {
	root := t.TempDir()
	writeProc(t, root, "10", statLine("11", "x", "1", "2"), nil, "")
	for _, pid := range []int{10, 12, 0, -3} {
		if snap := ReadProcFS(root, pid); snap != nil {
			t.Errorf("pid %d: expected nil, got %+v", pid, snap)
		}
	}
}

func TestReadBootIDFS(t *testing.T) {
	root := t.TempDir()
	if _, err := ReadBootIDFS(root); err == nil {
		t.Error("missing file accepted")
	}
	dir := filepath.Join(root, "sys/kernel/random")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "boot_id"), []byte("0A4FA1C3-26F2-46C0-8483-77C48D933B1F\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if id, err := ReadBootIDFS(root); err != nil || id != "0a4fa1c3-26f2-46c0-8483-77c48d933b1f" {
		t.Errorf("got %q %v", id, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "boot_id"), []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBootIDFS(root); err == nil {
		t.Error("garbage accepted")
	}
}

func TestReadUptimeTicksFS(t *testing.T) {
	root := t.TempDir()
	if _, err := ReadUptimeTicksFS(root); err == nil {
		t.Error("missing file accepted")
	}
	if err := os.WriteFile(filepath.Join(root, "uptime"), []byte("12.34 5.6\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ticks, err := ReadUptimeTicksFS(root); err != nil || ticks != 1234 {
		t.Errorf("got %d %v", ticks, err)
	}
}
