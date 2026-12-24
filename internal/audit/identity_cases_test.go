package audit

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"broker/internal/jscompat"
)

func readLines(t *testing.T, path string) (string, []string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

func TestGoldenLinesMatchTheTypeScriptWriter(t *testing.T) {
	for _, golden := range []struct {
		events, lines string
		count         int
	}{
		{"events.jsonl", "ts-lines.jsonl", 64},
		{"random-events.jsonl", "random-ts-lines.jsonl", 728},
	} {
		t.Run(golden.events, func(t *testing.T) {
			matchGoldenLines(t, filepath.Join("testdata", golden.events), filepath.Join("testdata", golden.lines), golden.count)
		})
	}
}

func matchGoldenLines(t *testing.T, events, lines string, count int) {
	written := filepath.Join(t.TempDir(), "other", "go.log")
	if out, err := exec.Command("go", "run", "broker/test/auditid", events, written).CombinedOutput(); err != nil {
		t.Fatalf("the Go writer ran every event: %v %s", err, out)
	}

	_, specs := readLines(t, events)
	if len(specs) != count {
		t.Errorf("%s holds %d events, want %d", events, len(specs), count)
	}
	want, wantLines := readLines(t, lines)
	got, gotLines := readLines(t, written)
	if len(gotLines) != len(wantLines) {
		t.Errorf("both writers produced the same number of lines: ts %d, go %d", len(wantLines), len(gotLines))
	}
	for i := range min(len(gotLines), len(wantLines)) {
		if gotLines[i] != wantLines[i] {
			t.Errorf("the audit files are byte-identical: line %d\n  ts: %s\n  go: %s", i+1, wantLines[i], gotLines[i])
		}
	}
	if got != want {
		t.Errorf("the audit files are byte-identical: %d vs %d bytes", len(want), len(got))
	}
	if len(gotLines) != len(specs) {
		t.Errorf("every event kind produced a line: %d events, %d lines", len(specs), len(gotLines))
	}

	families := map[any]bool{}
	for _, spec := range specs {
		parsed, err := jscompat.Parse(spec)
		if err != nil {
			t.Fatal(err)
		}
		family, _ := parsed.(*jscompat.Object).Get("family")
		families[family] = true
	}
	if len(families) != 9 {
		t.Errorf("every family in the script is exercised: %v", families)
	}
	ambient := regexp.MustCompile(`"decision":"allow"[^\n]*"session":\{"status"`)
	exempt := regexp.MustCompile(`"decision":"(grant-[a-z]+|mode)"[^\n]*"session"`)
	if !ambient.MatchString(got) || exempt.MatchString(got) {
		t.Error("the lines carry the ambient session on exec lines and not on grant or mode lines")
	}
	if found := regexp.MustCompile(`[\x{7f}-\x{9f}\x{2028}\x{2029}\x{200b}\x{feff}\x{e0001}]`).FindString(got); found != "" {
		t.Errorf("no raw C1, line separator or format character reaches the file: %q", found)
	}
}

func TestEveryGoAuditCallSiteHasAFamily(t *testing.T) {
	callSite := regexp.MustCompile(`\.(Log|log)\(`)
	found := 0
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			source, err := os.ReadFile(path)
			found += len(callSite.FindAll(source, -1))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if found != 28 {
		t.Errorf("every audit.log call site has a family in testdata/events.jsonl (add one when this count moves): found %d", found)
	}
}
