package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
)

type suite struct {
	name    string
	gz      bool
	cases   []testCase
	answers map[string]string
}

func read(path string) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r io.Reader = bytes.NewReader(raw)
	if strings.HasSuffix(path, ".gz") {
		if r, err = gzip.NewReader(r); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return readLines(r)
}

func parseAnswers(lines []string) (map[string]string, error) {
	out := map[string]string{}
	for _, line := range lines {
		id, payload, ok := strings.Cut(line, "\t")
		if !ok {
			return nil, fmt.Errorf("answer without a tab: %q", line)
		}
		if first, same := strings.CutPrefix(payload, "="); same {
			if payload, ok = out[first]; !ok {
				return nil, fmt.Errorf("answer %s repeats %s, which has none above it", id, first)
			}
		}
		if _, dup := out[id]; dup {
			return nil, fmt.Errorf("two answers for %s", id)
		}
		out[id] = payload
	}
	return out, nil
}

func formatAnswers(cases []testCase, answers map[string]string) string {
	first := map[string]string{}
	var b strings.Builder
	for _, c := range cases {
		payload, ok := answers[c.ID]
		if !ok {
			continue
		}
		if id, seen := first[payload]; seen && len(id) < len(payload) {
			payload = "=" + id
		} else if !seen {
			first[payload] = c.ID
		}
		b.WriteString(c.ID + "\t" + payload + "\n")
	}
	return b.String()
}

func (s suite) answersPath(dir string) string {
	path := filepath.Join(dir, "answers", s.name+".tsv")
	if s.gz {
		path += ".gz"
	}
	return path
}

func (s suite) write(dir string) error {
	text := []byte(formatAnswers(s.cases, s.answers))
	if s.gz {
		var b bytes.Buffer
		w, err := gzip.NewWriterLevel(&b, gzip.BestCompression)
		if err != nil {
			return err
		}
		if _, err := w.Write(text); err != nil {
			return err
		}
		if err := w.Close(); err != nil {
			return err
		}
		text = b.Bytes()
	}
	return os.WriteFile(s.answersPath(dir), text, 0o644)
}

func loadSuites(dir string) ([]suite, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "corpus", "*.jsonl*"))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no corpus in %s", dir)
	}
	seen := map[string]bool{}
	var suites []suite
	for _, path := range paths {
		s := suite{gz: strings.HasSuffix(path, ".gz")}
		s.name = strings.TrimSuffix(strings.TrimSuffix(filepath.Base(path), ".gz"), ".jsonl")
		lines, err := read(path)
		if err != nil {
			return nil, err
		}
		if s.cases, err = parseCorpus(lines); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		for _, c := range s.cases {
			if seen[c.ID] {
				return nil, fmt.Errorf("duplicate corpus id %s", c.ID)
			}
			seen[c.ID] = true
		}
		s.answers = map[string]string{}
		if lines, err = read(s.answersPath(dir)); err == nil {
			s.answers, err = parseAnswers(lines)
		} else if os.IsNotExist(err) {
			err = nil
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.answersPath(dir), err)
		}
		suites = append(suites, s)
	}
	return suites, nil
}

func loadOverrides(dir, goos string) (map[string]string, error) {
	lines, err := read(filepath.Join(dir, "answers-"+goos+".tsv"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseAnswers(lines)
}

func runDriver(driver string, cases []testCase) (map[string]string, error) {
	jobs := max(1, min(8, runtime.NumCPU()-2, len(cases)))
	parts := make([]strings.Builder, jobs)
	for i, c := range cases {
		parts[i%jobs].WriteString(c.Line + "\n")
	}
	work, err := os.MkdirTemp("", "broker-diff.")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	outputs, errs := make([][]byte, jobs), make([]error, jobs)
	var wg sync.WaitGroup
	for i := range parts {
		wg.Go(func() {
			file := filepath.Join(work, fmt.Sprintf("%d.jsonl", i))
			if errs[i] = os.WriteFile(file, []byte(parts[i].String()), 0o600); errs[i] != nil {
				return
			}
			cmd := exec.Command(driver, file)
			cmd.Stderr = os.Stderr
			outputs[i], errs[i] = cmd.Output()
		})
	}
	wg.Wait()
	out := map[string]string{}
	for i := range parts {
		if errs[i] != nil {
			return nil, fmt.Errorf("the Go driver failed: %w", errs[i])
		}
		lines, err := readLines(bytes.NewReader(outputs[i]))
		if err != nil {
			return nil, err
		}
		results, err := parseResults(lines)
		if err != nil {
			return nil, err
		}
		for id, payload := range results {
			out[id] = payload
		}
	}
	return out, nil
}

var policyFile = regexp.MustCompile(`"\$file":\s*"policy(\.example)?\.yaml"`)

func accept(suites []suite, overrides, goOut map[string]string, known map[string]Known) []string {
	var changed []string
	for _, s := range suites {
		inCorpus := map[string]bool{}
		for _, c := range s.cases {
			inCorpus[c.ID] = true
			got, ran := goOut[c.ID]
			if _, fixed := overrides[c.ID]; !ran || fixed {
				continue
			}
			saved, exists := s.answers[c.ID]
			if _, isKnown := known[c.ID]; exists && (saved == got || isKnown || !policyFile.MatchString(c.Line) || ClosedByDesign(c, saved, got) != "") {
				continue
			}
			s.answers[c.ID] = got
			if exists {
				changed = append(changed, "CHANGED  "+c.ID+"\n"+difference(saved, got))
			} else {
				changed = append(changed, fmt.Sprintf("NEW      %s\n  answer: %s", c.ID, clip(got, 0)))
			}
		}
		for id := range s.answers {
			if !inCorpus[id] {
				delete(s.answers, id)
				changed = append(changed, "REMOVED  "+id)
			}
		}
	}
	return changed
}

const clipWidth = 300

func clip(text string, from int) string {
	from = min(max(0, from), len(text))
	end := min(len(text), from+clipWidth)
	out := strings.ToValidUTF8(text[from:end], "")
	if from > 0 {
		out = "..." + out
	}
	if end < len(text) {
		out += "..."
	}
	return out
}

func difference(saved, got string) string {
	at := 0
	for at < len(saved) && at < len(got) && saved[at] == got[at] {
		at++
	}
	return fmt.Sprintf("  saved: %s\n  go:    %s", clip(saved, at-60), clip(got, at-60))
}
