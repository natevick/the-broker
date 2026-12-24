package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeSuite(t *testing.T, dir, name, corpus, answers string) {
	t.Helper()
	for sub, text := range map[string]string{"corpus/" + name + ".jsonl": corpus, "answers/" + name + ".tsv": answers} {
		path := filepath.Join(dir, sub)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

const (
	plainCase   = `{"id":"plain","fn":"f","args":["x"]}`
	twinCase    = `{"id":"twin","fn":"f","args":["y"]}`
	exampleCase = `{"id":"example","fn":"f","args":[{"$file":"policy.example.yaml"}]}`
	liveCase    = `{"id":"live","fn":"f","args":[{"$file": "policy.yaml"}]}`
	otherFile   = `{"id":"other","fn":"f","args":[{"$file":"test/fixtures/x.txt"}]}`
	newCase     = `{"id":"new","fn":"f","args":["z"]}`
	long        = `{"value":"a long enough answer"}`
)

func TestAnswersAreStoredOnceAndReadBackWhole(t *testing.T) {
	cases, err := parseCorpus([]string{plainCase, twinCase, liveCase})
	if err != nil {
		t.Fatal(err)
	}
	answers := map[string]string{"plain": long, "twin": long, "live": `{"value":1}`}
	text := formatAnswers(cases, answers)
	if want := "plain\t" + long + "\ntwin\t=plain\nlive\t{\"value\":1}\n"; text != want {
		t.Fatalf("got %q want %q", text, want)
	}
	back, err := parseAnswers(strings.Split(strings.TrimSuffix(text, "\n"), "\n"))
	if err != nil || !maps.Equal(back, answers) {
		t.Fatalf("read back %v %v", back, err)
	}
}

func TestMalformedAnswersAreRefused(t *testing.T) {
	for name, lines := range map[string][]string{
		"no tab":              {"plain"},
		"two answers":         {"plain\t1", "plain\t2"},
		"repeats nothing":     {"plain\t=gone"},
		"repeats a later one": {"plain\t=twin", "twin\t1"},
	} {
		if got, err := parseAnswers(lines); err == nil {
			t.Errorf("%s: accepted as %v", name, got)
		}
	}
}

func TestAcceptSavesOnlyNewCasesAndCasesThatReadAPolicyFile(t *testing.T) {
	dir := t.TempDir()
	writeSuite(t, dir, "a",
		strings.Join([]string{plainCase, exampleCase, liveCase, otherFile, newCase}, "\n"),
		"plain\t1\nexample\t1\nlive\t1\nother\t1\ngone\t1\n")
	suites, err := loadSuites(dir)
	if err != nil {
		t.Fatal(err)
	}
	goOut := map[string]string{"plain": "2", "example": "2", "live": "2", "other": "2", "new": "2"}
	changed := accept(suites, nil, goOut, nil)
	want := map[string]string{"plain": "1", "example": "2", "live": "2", "other": "1", "new": "2"}
	if !maps.Equal(suites[0].answers, want) || len(changed) != 4 {
		t.Fatalf("answers %v after %v", suites[0].answers, changed)
	}
	if err := suites[0].write(dir); err != nil {
		t.Fatal(err)
	}
	again, err := loadSuites(dir)
	if err != nil || !maps.Equal(again[0].answers, want) {
		t.Fatalf("saved %v %v", again, err)
	}
}

func TestAcceptLeavesKnownDifferencesOverridesAndCasesThatDidNotRun(t *testing.T) {
	dir := t.TempDir()
	writeSuite(t, dir, "a", exampleCase+"\n"+liveCase+"\n"+newCase, "example\t1\nlive\t1\n")
	suites, err := loadSuites(dir)
	if err != nil {
		t.Fatal(err)
	}
	changed := accept(suites, map[string]string{"new": "3"}, map[string]string{"live": "2", "new": "2"}, map[string]Known{"live": {}})
	if want := map[string]string{"example": "1", "live": "1"}; !maps.Equal(suites[0].answers, want) || len(changed) != 0 {
		t.Fatalf("answers %v after %v", suites[0].answers, changed)
	}
}

func TestLoadSuitesRefusesAnIDInTwoFilesAndReadsOverrides(t *testing.T) {
	dir := t.TempDir()
	writeSuite(t, dir, "a", plainCase, "plain\t1\n")
	if err := os.WriteFile(filepath.Join(dir, "answers-linux.tsv"), []byte("plain\t2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := loadOverrides(dir, "linux"); err != nil || got["plain"] != "2" {
		t.Errorf("linux overrides %v %v", got, err)
	}
	if got, err := loadOverrides(dir, "darwin"); err != nil || len(got) != 0 {
		t.Errorf("darwin overrides %v %v", got, err)
	}
	writeSuite(t, dir, "b", plainCase, "")
	if _, err := loadSuites(dir); err == nil {
		t.Error("one id in two corpus files was accepted")
	}
	if _, err := loadSuites(t.TempDir()); err == nil {
		t.Error("an empty harness was accepted")
	}
}

func TestADriverThatFailsOrSkipsACaseFailsTheRun(t *testing.T) {
	cases, err := parseCorpus([]string{plainCase, twinCase, liveCase})
	if err != nil {
		t.Fatal(err)
	}
	script := func(body string) string {
		path := filepath.Join(t.TempDir(), "driver")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	answerAll := `sed 's/{"id":"\([a-z]*\)".*/\1	ok/' "$1"`
	got, err := runDriver(script(answerAll), cases)
	if err != nil || len(got) != 3 || slices.Contains(slices.Collect(maps.Values(got)), "") {
		t.Fatalf("got %v %v", got, err)
	}
	if _, err := runDriver(script(answerAll+"; exit 3"), cases); err == nil {
		t.Error("a driver that exits 3 passed")
	}
	got, err = runDriver(script(`exit 0`), cases)
	if err != nil {
		t.Fatal(err)
	}
	if r := Compare(cases, map[string]string{"plain": "ok", "twin": "ok", "live": "ok"}, got, nil, false); len(r.Problems) != 3 || !r.Failed() {
		t.Errorf("silent driver: %+v", r)
	}
}
