package main

import (
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
)

// field is a one-line echo-normal input. bubbles/textinput imports
// github.com/atotto/clipboard, which is not in the module cache. A masked
// echo would also paint `*` for a character the operator did not type.
type field struct {
	value     string
	cursor    int
	CharLimit int
	Width     int
	focused   bool
}

func newField(limit int) field {
	return field{CharLimit: limit, Width: 64}
}

func (f *field) SetValue(s string) {
	r := []rune(cleanLine(s))
	if f.CharLimit > 0 && len(r) > f.CharLimit {
		r = r[:f.CharLimit]
	}
	f.value = string(r)
	f.cursor = len(r)
}

func (f field) Value() string { return f.value }

func (f *field) Focus() tea.Cmd {
	f.focused = true
	return nil
}

func (f *field) Blur() { f.focused = false }

func (f field) Update(msg tea.KeyMsg) (field, tea.Cmd) {
	if !f.focused {
		return f, nil
	}
	runes := []rune(f.value)
	switch msg.Type {
	case tea.KeyRunes:
		for _, r := range msg.Runes {
			runes = f.insert(runes, r)
		}
	case tea.KeySpace:
		runes = f.insert(runes, ' ')
	case tea.KeyBackspace:
		runes = f.backspace(runes)
	case tea.KeyDelete:
		if f.cursor < len(runes) {
			runes = append(runes[:f.cursor], runes[f.cursor+1:]...)
		}
	case tea.KeyLeft:
		if f.cursor > 0 {
			f.cursor--
		}
	case tea.KeyRight:
		if f.cursor < len(runes) {
			f.cursor++
		}
	case tea.KeyHome, tea.KeyCtrlA:
		f.cursor = 0
	case tea.KeyEnd, tea.KeyCtrlE:
		f.cursor = len(runes)
	case tea.KeyCtrlU:
		runes = append([]rune(nil), runes[f.cursor:]...)
		f.cursor = 0
	case tea.KeyCtrlK:
		runes = append([]rune(nil), runes[:f.cursor]...)
	case tea.KeyCtrlW:
		runes = f.deleteWord(runes)
	default:
		switch msg.String() {
		case "backspace":
			runes = f.backspace(runes)
		case "delete":
			if f.cursor < len(runes) {
				runes = append(runes[:f.cursor], runes[f.cursor+1:]...)
			}
		}
	}
	f.value = string(runes)
	if f.cursor > len(runes) {
		f.cursor = len(runes)
	}
	return f, nil
}

func (f *field) insert(runes []rune, r rune) []rune {
	switch {
	case r == '\t':
		r = ' '
	case r == '\n' || r == '\u2028' || r == '\u2029' || unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
		return runes
	}
	if f.CharLimit > 0 && len(runes) >= f.CharLimit {
		return runes
	}
	out := make([]rune, 0, len(runes)+1)
	out = append(out, runes[:f.cursor]...)
	out = append(out, r)
	out = append(out, runes[f.cursor:]...)
	f.cursor++
	return out
}

func (f *field) backspace(runes []rune) []rune {
	if f.cursor == 0 {
		return runes
	}
	out := make([]rune, 0, len(runes)-1)
	out = append(out, runes[:f.cursor-1]...)
	out = append(out, runes[f.cursor:]...)
	f.cursor--
	return out
}

func (f *field) deleteWord(runes []rune) []rune {
	i := f.cursor
	for i > 0 && runes[i-1] == ' ' {
		i--
	}
	for i > 0 && runes[i-1] != ' ' {
		i--
	}
	out := make([]rune, 0, len(runes)-(f.cursor-i))
	out = append(out, runes[:i]...)
	out = append(out, runes[f.cursor:]...)
	f.cursor = i
	return out
}

func (f field) View() string {
	runes := []rune(cleanLine(f.value))
	n := len(runes)
	cursorAt := clamp(f.cursor, 0, n)
	if !f.focused {
		if f.Width > 1 && n > f.Width {
			return base.Render(string(runes[:f.Width-1]) + "…")
		}
		return base.Render(string(runes))
	}
	start, end := 0, n
	if f.Width > 0 {
		if cursorAt >= f.Width {
			start = cursorAt - f.Width + 1
		}
		end = min(n, start+f.Width)
	}
	var b strings.Builder
	cursor := base.Reverse(true)
	for i := start; i < end; i++ {
		ch := string(runes[i])
		switch {
		case i == start && start > 0:
			ch = "…"
		case i == end-1 && end < n:
			ch = "…"
		}
		if i == cursorAt {
			b.WriteString(cursor.Render(ch))
		} else {
			b.WriteString(base.Render(ch))
		}
	}
	if cursorAt >= end {
		b.WriteString(cursor.Render(" "))
	}
	return b.String()
}
