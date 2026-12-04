package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func visibleDetail(m model) string {
	lines := strings.Split(m.screen(), "\n")
	if len(lines) > m.h {
		lines = lines[len(lines)-m.h:]
	}
	top := 4
	if m.layout() != layoutTwoPane {
		top += m.stackedListH() + 1
	}
	cut := 0
	if m.layout() == layoutTwoPane {
		cut = 2 + listWidth(m.innerW()) + 3
	}
	var out []string
	for i, l := range lines {
		l = ansi.Strip(ansi.Truncate(l, m.w, ""))
		if i < top || i >= len(lines)-3 {
			continue
		}
		if r := []rune(l); len(r) > cut {
			out = append(out, string(r[cut:]))
		}
	}
	return strings.Join(out, "\n")
}

func TestApproveIsNeverAllowedForACommandThatIsNotWhollyOnScreen(t *testing.T) {
	c := newClockAt(t)
	checked, cutStates := 0, 0
	reported := 0
	for _, w := range []int{20, 72, 90, 100, 150, 201} {
		for _, h := range []int{8, 9, 14, 24, 40} {
			for _, ntok := range []int{1, 30, 90} {
				for _, pending := range []int{1, 4} {
					for _, armed := range []bool{false, true} {
						for scroll := 0; scroll <= 3; scroll++ {
							m, _ := windowClient(t)
							m.w, m.h = w, h
							for q := 1; q < pending; q++ {
								m.reqs = append(m.reqs, event{RequestID: 500 + q, Argv: []string{"other", fmt.Sprint(q)}})
							}
							argv := []string{"run"}
							for i := 0; i < ntok; i++ {
								argv = append(argv, fmt.Sprintf("Q%03dZ", i))
							}
							m.reqs = append(m.reqs, event{RequestID: 900, Argv: argv, Credentials: []string{"A", "B"}, Reason: "reason words here", AllowAlwaysRule: "run **"})
							m.selID = 900
							m.resize()
							c.advance(t, time.Second)
							for range scroll {
								m, _ = pressNow(m, "pgdown")
							}
							if armed {
								m.armID, m.armDecision, m.armedAt = 900, "always", time.Now().Add(-time.Second)
							}
							if m.commandCut() {
								cutStates++
								continue
							}
							checked++
							flat := strings.Join(strings.Fields(visibleDetail(m)), "")
							for i := range ntok {
								if tok := fmt.Sprintf("Q%03dZ", i); !strings.Contains(flat, tok) {
									if reported++; reported <= 5 {
										t.Errorf("%dx%d tokens %d pending %d armed %v pgdn %d: commandCut is false but %s is not on screen", w, h, ntok, pending, armed, scroll, tok)
									}
									break
								}
							}
						}
					}
				}
			}
		}
	}
	if checked < 200 || cutStates < 200 {
		t.Fatalf("the grid no longer exercises both outcomes: %d allowed, %d cut", checked, cutStates)
	}
}
