//go:build rexlive

package main

import (
	"os"
	"path/filepath"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

const (
	helperEnv    = "BROKER_APPROVE_REXLIVE_HELPER"
	helperDirEnv = "BROKER_APPROVE_REXLIVE_DIR"
)

func init() {
	if mode := os.Getenv(helperEnv); mode != "" {
		os.Exit(runHelper(mode, os.Getenv(helperDirEnv)))
	}
}

func touch(dir, name string) { _ = os.WriteFile(filepath.Join(dir, name), nil, 0o600) }

func awaitFile(path string) bool {
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
	}
	return false
}

func runHelper(mode, dir string) int {
	h := newHerdr()
	if h == nil {
		return 3
	}
	switch mode {
	case "signal":
		h.sync([]event{{Context: "natevick/the-broker", Profile: "gh"}})
		touch(dir, "blocked-sent")
		if !awaitFile(filepath.Join(dir, "go-idle")) {
			return 4
		}
		h.sync(nil)
		touch(dir, "idle-sent")
		if !awaitFile(filepath.Join(dir, "go-release")) {
			return 4
		}
		h.release()
		h.close()
		touch(dir, "released")
		return 0
	case "focus":
		_, err := tea.NewProgram(focusProbe(dir), tea.WithAltScreen(), tea.WithReportFocus()).Run()
		if err != nil {
			return 5
		}
		return 0
	}
	return 2
}

type focusProbe string

func (p focusProbe) Init() tea.Cmd { touch(string(p), "up"); return nil }
func (p focusProbe) View() string  { return "probe" }
func (p focusProbe) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg.(type) {
	case tea.FocusMsg:
		touch(string(p), "in")
	case tea.BlurMsg:
		touch(string(p), "out")
	}
	return p, nil
}
