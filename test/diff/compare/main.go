package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"broker/internal/jscompat"
)

type testCase struct {
	ID   string
	Fn   string
	Line string
}

type Known struct {
	ID     string
	Owner  string
	Reason string
}

type Report struct {
	Total      int
	PerFn      map[string]int
	Matched    int
	Expected   []string
	Closed     map[string]int
	Unexpected []string
	Stale      []string
	Problems   []string
}

func (r Report) Failed() bool {
	return len(r.Unexpected)+len(r.Stale)+len(r.Problems) > 0
}

func readLines(r io.Reader) ([]string, error) {
	var lines []string
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 1<<20), 1<<26)
	for s.Scan() {
		if strings.TrimSpace(s.Text()) != "" {
			lines = append(lines, s.Text())
		}
	}
	return lines, s.Err()
}

func parseCorpus(lines []string) ([]testCase, error) {
	var cases []testCase
	seen := map[string]bool{}
	for _, line := range lines {
		v, err := jscompat.Parse(line)
		if err != nil {
			return nil, fmt.Errorf("corpus line %q: %w", line, err)
		}
		obj, ok := v.(*jscompat.Object)
		if !ok {
			return nil, fmt.Errorf("corpus line %q is not an object", line)
		}
		id, _ := obj.Get("id")
		fn, _ := obj.Get("fn")
		ids, ok1 := id.(string)
		fns, ok2 := fn.(string)
		if !ok1 || !ok2 || ids == "" || strings.ContainsAny(ids, "\t\n ") {
			return nil, fmt.Errorf("corpus line %q needs a string id without whitespace and a string fn", line)
		}
		if seen[ids] {
			return nil, fmt.Errorf("duplicate corpus id %s", ids)
		}
		seen[ids] = true
		cases = append(cases, testCase{ID: ids, Fn: fns, Line: line})
	}
	return cases, nil
}

func parseResults(lines []string) (map[string]string, error) {
	out := map[string]string{}
	for _, line := range lines {
		id, payload, ok := strings.Cut(line, "\t")
		if !ok {
			return nil, fmt.Errorf("result line without a tab: %q", line)
		}
		out[id] = payload
	}
	return out, nil
}

func ParseKnown(lines []string) (map[string]Known, error) {
	out := map[string]Known{}
	for _, line := range lines {
		parts := strings.Split(line, "\t")
		if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
			return nil, fmt.Errorf("known divergence %q: want id<TAB>owner<TAB>reason", line)
		}
		if _, dup := out[parts[0]]; dup {
			return nil, fmt.Errorf("known divergence %s listed twice", parts[0])
		}
		out[parts[0]] = Known{parts[0], parts[1], parts[2]}
	}
	return out, nil
}

func Compare(cases []testCase, saved, goOut map[string]string, known map[string]Known, filtered bool) Report {
	r := Report{Total: len(cases), PerFn: map[string]int{}, Closed: map[string]int{}}
	inCorpus := map[string]bool{}
	for _, c := range cases {
		inCorpus[c.ID] = true
		r.PerFn[c.Fn]++
		t, tok := saved[c.ID]
		g, gok := goOut[c.ID]
		if !tok || !gok {
			r.Problems = append(r.Problems, fmt.Sprintf("MISSING  %s: no result from %s", c.ID, missingSide(tok, gok)))
			continue
		}
		_, isKnown := known[c.ID]
		switch {
		case t == g && isKnown:
			r.Stale = append(r.Stale, fmt.Sprintf("STALE    %s: listed in known-divergences.txt but the saved answer and Go now agree\n  input: %s\n  both:  %s", c.ID, c.Line, t))
		case t == g:
			r.Matched++
		case isKnown:
			r.Expected = append(r.Expected, fmt.Sprintf("KNOWN    %s  [%s] %s", c.ID, known[c.ID].Owner, known[c.ID].Reason))
		case ClosedByDesign(c, t, g) != "":
			r.Closed[ClosedByDesign(c, t, g)]++
		default:
			r.Unexpected = append(r.Unexpected, fmt.Sprintf("DIFF     %s\n  input: %s\n  saved: %s\n  go:    %s", c.ID, c.Line, t, g))
		}
	}
	if !filtered {
		for id := range known {
			if !inCorpus[id] {
				r.Problems = append(r.Problems, fmt.Sprintf("UNKNOWN  %s: listed in known-divergences.txt but not in the corpus", id))
			}
		}
	}
	return r
}

func missingSide(saved, goSide bool) string {
	switch {
	case !saved && !goSide:
		return "either side"
	case !saved:
		return "the saved answers; run test/diff/run.sh --accept to save Go's"
	}
	return "Go"
}

func selectCases(suites []suite, filter string) ([]testCase, error) {
	pattern, err := regexp.Compile(filter)
	if err != nil {
		return nil, err
	}
	var cases []testCase
	for _, s := range suites {
		for _, c := range s.cases {
			if pattern.MatchString(c.Line) {
				cases = append(cases, c)
			}
		}
	}
	if len(cases) == 0 {
		return nil, fmt.Errorf("no corpus case matches: %s", filter)
	}
	return cases, nil
}

func main() {
	dir := flag.String("dir", "test/diff", "the harness directory")
	driver := flag.String("driver", "", "the built Go driver")
	filter := flag.String("filter", "", "only the corpus lines that match this regular expression")
	accepting := flag.Bool("accept", false, "save Go's answer for new cases and for cases that read a policy file")
	flag.Parse()

	fail := func(err error) {
		fmt.Fprintln(os.Stderr, "compare:", err)
		os.Exit(2)
	}
	suites, err := loadSuites(*dir)
	if err != nil {
		fail(err)
	}
	overrides, err := loadOverrides(*dir, runtime.GOOS)
	if err != nil {
		fail(err)
	}
	knownLines, err := read(filepath.Join(*dir, "known-divergences.txt"))
	if err != nil {
		fail(err)
	}
	known, err := ParseKnown(knownLines)
	if err != nil {
		fail(err)
	}
	cases, err := selectCases(suites, *filter)
	if err != nil {
		fail(err)
	}
	goOut, err := runDriver(*driver, cases)
	if err != nil {
		fail(err)
	}

	if *accepting {
		changed := accept(suites, overrides, goOut, known)
		for _, line := range changed {
			fmt.Println(line)
		}
		for _, s := range suites {
			if err := s.write(*dir); err != nil {
				fail(err)
			}
		}
		fmt.Printf("accepted %d answers\n", len(changed))
	}

	saved := map[string]string{}
	inCorpus := map[string]bool{}
	var orphans []string
	for _, s := range suites {
		for _, c := range s.cases {
			inCorpus[c.ID] = true
		}
		for id, payload := range s.answers {
			saved[id] = payload
			if !inCorpus[id] {
				orphans = append(orphans, fmt.Sprintf("ORPHAN   %s: an answer in %s without a corpus case", id, s.name))
			}
		}
	}
	for id, payload := range overrides {
		saved[id] = payload
	}

	r := Compare(cases, saved, goOut, known, *filter != "")
	sort.Strings(orphans)
	r.Problems = append(r.Problems, orphans...)
	for _, group := range [][]string{r.Unexpected, r.Stale, r.Problems, r.Expected} {
		for _, entry := range group {
			fmt.Println(entry)
		}
	}
	fns := make([]string, 0, len(r.PerFn))
	for fn := range r.PerFn {
		fns = append(fns, fn)
	}
	sort.Strings(fns)
	for _, fn := range fns {
		fmt.Printf("cases    %-28s %d\n", fn, r.PerFn[fn])
	}
	closed := 0
	for _, rule := range []string{closedList, closedServices, closedPolicy} {
		closed += r.Closed[rule]
		fmt.Printf("closed   %-28s %d\n", rule, r.Closed[rule])
	}
	fmt.Printf("diff: %d cases, %d match, %d known divergences, %d closed by design, %d unexpected diffs, %d stale entries, %d problems\n",
		r.Total, r.Matched, len(r.Expected), closed, len(r.Unexpected), len(r.Stale), len(r.Problems))
	if r.Failed() {
		os.Exit(1)
	}
}
