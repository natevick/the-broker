package main

import (
	"strings"
	"testing"
)

func corpus(t *testing.T, ids ...string) []testCase {
	t.Helper()
	var lines []string
	for _, id := range ids {
		lines = append(lines, `{"id":"`+id+`","fn":"f","args":[]}`)
	}
	cases, err := parseCorpus(lines)
	if err != nil {
		t.Fatal(err)
	}
	return cases
}

func known(t *testing.T, lines ...string) map[string]Known {
	t.Helper()
	k, err := ParseKnown(lines)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestCompare(t *testing.T) {
	same := map[string]string{"a": `{"value":1}`}
	other := map[string]string{"a": `{"value":2}`}
	entry := "a\tT6\tdecide"

	cases := []struct {
		name       string
		ts, goOut  map[string]string
		known      []string
		filtered   bool
		unexpected int
		stale      int
		problems   int
		expected   int
		matched    int
	}{
		{name: "match", ts: same, goOut: same, matched: 1},
		{name: "unexpected diff", ts: same, goOut: other, unexpected: 1},
		{name: "known diff", ts: same, goOut: other, known: []string{entry}, expected: 1},
		{name: "stale entry", ts: same, goOut: same, known: []string{entry}, stale: 1},
		{name: "missing go result", ts: same, goOut: map[string]string{}, problems: 1},
		{name: "unknown id", ts: same, goOut: same, known: []string{entry, "zzz\tT6\tgone"}, stale: 1, problems: 1},
		{name: "unknown id ignored when filtered", ts: same, goOut: other, known: []string{entry, "zzz\tT6\tgone"}, filtered: true, expected: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := Compare(corpus(t, "a"), tc.ts, tc.goOut, known(t, tc.known...), tc.filtered)
			if len(r.Unexpected) != tc.unexpected || len(r.Stale) != tc.stale || len(r.Problems) != tc.problems || len(r.Expected) != tc.expected || r.Matched != tc.matched {
				t.Fatalf("got %+v", r)
			}
			if r.Failed() != (tc.unexpected+tc.stale+tc.problems > 0) {
				t.Fatalf("Failed() = %v for %+v", r.Failed(), r)
			}
		})
	}
}

func TestParseKnownRejectsMalformedLines(t *testing.T) {
	if _, err := ParseKnown([]string{"only-an-id"}); err == nil {
		t.Fatal("expected an error")
	}
	if _, err := ParseKnown([]string{"a\tT6\tx", "a\tT7\ty"}); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Fatalf("expected duplicate error, got %v", err)
	}
}

func TestParseCorpusRejectsDuplicateIDs(t *testing.T) {
	_, err := parseCorpus([]string{`{"id":"a","fn":"f"}`, `{"id":"a","fn":"f"}`})
	if err == nil {
		t.Fatal("expected an error")
	}
}

func TestCompareCountsCasesPerFunction(t *testing.T) {
	cases := []testCase{{"a", "f", ""}, {"b", "f", ""}, {"c", "g", ""}}
	same := map[string]string{"a": "1", "b": "1", "c": "1"}
	r := Compare(cases, same, same, nil, false)
	if r.PerFn["f"] != 2 || r.PerFn["g"] != 1 {
		t.Errorf("got %v", r.PerFn)
	}
}
