package main

import (
	"encoding/json"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

const fieldLabelCols = 10

type fieldRow struct {
	Label  string
	Value  string
	Tone   string
	Suffix string
	Wrap   bool
	Role   bool
}

// countdownFilled is how many cells of width are still left. The bar is full
// when now is the start of timeoutMs and empty at expiresAt.
func countdownFilled(nowMs, expiresAt, timeoutMs int64, width int) int {
	if width <= 0 || timeoutMs <= 0 || expiresAt <= 0 {
		return 0
	}
	remain := expiresAt - nowMs
	if remain <= 0 {
		return 0
	}
	if remain > timeoutMs {
		remain = timeoutMs
	}
	filled := int(remain * int64(width) / timeoutMs)
	if filled > width {
		return width
	}
	return filled
}

func sessionToneOf(s *approvalSession) string {
	if s == nil {
		return "dim"
	}
	switch s.Status {
	case "verified":
		return "pass"
	case "mismatch":
		return "fail"
	default:
		return "flake"
	}
}

// awsIdentity is the profile, account, and whether STS has been minted.
// The role is not in this string. It is its own row: the alias can misname
// the role, and the account is context.
func awsIdentity(a *awsID) string {
	minted := "STS not minted"
	if a != nil && a.STSMinted {
		minted = "STS minted"
	}
	if a == nil {
		return "none · " + minted
	}
	var parts []string
	for _, p := range []string{cleanLine(a.Profile), cleanLine(a.AccountID)} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return "none · " + minted
	}
	return strings.Join(parts, " ") + " · " + minted
}

func awsRole(a *awsID) string {
	if a == nil {
		return "none"
	}
	if role := cleanLine(a.RoleName); role != "" {
		return role
	}
	return "none"
}

func credsValue(r event) string {
	var list []string
	for _, c := range r.Credentials {
		if s := cleanLine(c); s != "" {
			list = append(list, s)
		}
	}
	if len(list) == 0 {
		return "none"
	}
	return strings.Join(list, ", ")
}

func awsCompact(a *awsID) string {
	acct, role := cleanLine(a.AccountID), cleanLine(a.RoleName)
	if role == "" {
		role = cleanLine(a.Profile)
	}
	if acct == "" || role == "" {
		return acct + role
	}
	return acct + " · " + role
}

func toneStyle(tone string) lipgloss.Style {
	switch tone {
	case "pass":
		return cGreen
	case "fail":
		return cRed
	case "flake":
		return cYellow
	case "phos":
		return cPhos
	case "dim":
		return cDim
	case "ink":
		return ink
	default:
		return ink
	}
}

func renderFieldGrid(rows []fieldRow, width int) string {
	var b strings.Builder
	for _, row := range rows {
		val := row.Value
		if val == "" {
			val = "none"
		}
		switch {
		case row.Role:
			b.WriteString(renderRoleRow(row.Label, val, row.Tone, width))
		case row.Wrap:
			b.WriteString(renderWrapRow(row.Label, val, row.Tone, width))
		default:
			room := max(4, width-fieldLabelCols-lipgloss.Width(row.Suffix))
			b.WriteString(cPhos.Render(padLabel(row.Label)) + toneStyle(row.Tone).Render(truncate(val, room)) + cDim.Render(row.Suffix) + "\n")
		}
	}
	return b.String()
}

func padLabel(label string) string {
	if lipgloss.Width(label) < fieldLabelCols {
		label += strings.Repeat(" ", fieldLabelCols-lipgloss.Width(label))
	}
	return label
}

// renderWrapRow folds val under an 8-column hanging indent. Nothing in val
// is truncated: a token wider than the column is broken, not cut.
func renderWrapRow(label, val, tone string, width int) string {
	col := max(1, width-fieldLabelCols)
	style := toneStyle(tone)
	var b strings.Builder
	for i, line := range wrapKeep(val, col) {
		prefix := strings.Repeat(" ", fieldLabelCols)
		if i == 0 {
			prefix = padLabel(label)
		}
		b.WriteString(cPhos.Render(prefix) + style.Render(line) + "\n")
	}
	return b.String()
}

// renderRoleRow keeps the role on one line. An 8-column label is used when
// the role still fits beside it. Otherwise the label shrinks to "Role " so a
// long role can use the row. Only then does truncateTail drop characters,
// and it drops them from the left.
func renderRoleRow(label, role, tone string, width int) string {
	if label == "" {
		label = "Role"
	}
	prefix := padLabel(label)
	if lipgloss.Width(role) > width-lipgloss.Width(prefix) {
		prefix = label + " "
	}
	valWidth := width - lipgloss.Width(prefix)
	if valWidth < 2 {
		valWidth = 2
	}
	shown := role
	if lipgloss.Width(shown) > valWidth {
		shown = truncateTail(shown, valWidth)
	}
	return cPhos.Render(prefix) + toneStyle(tone).Render(shown) + "\n"
}

func argvOf(r *event) []string {
	if len(r.Argv) > 0 {
		return r.Argv
	}
	if r.Root {
		return rootArgv(r.Action)
	}
	return nil
}

func rootArgv(action string) []string {
	rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(action), "ROOT"))
	var argv []string
	if json.Unmarshal([]byte(rest), &argv) != nil {
		return nil
	}
	return argv
}

func actionText(r *event) string {
	text := cleanLine(r.Action)
	if r.Root {
		text = strings.TrimPrefix(text, "ROOT ")
	}
	return text
}

func commandText(r *event) string {
	if argv := argvOf(r); len(argv) > 0 {
		return quoteArgv(argv)
	}
	return actionText(r)
}

func commandLines(r *event, width int, plain, quoted lipgloss.Style) []string {
	var text []rune
	var mask []bool
	if argv := argvOf(r); len(argv) > 0 {
		for i, t := range quoteArgvTokens(argv) {
			if i > 0 {
				text, mask = append(text, ' '), append(mask, false)
			}
			for _, c := range t.text {
				text, mask = append(text, c), append(mask, t.quoted)
			}
		}
	} else {
		for _, c := range actionText(r) {
			text, mask = append(text, c), append(mask, false)
		}
	}
	lines := wrapKeep(string(text), width)
	out := make([]string, len(lines))
	pos := 0
	for i, line := range lines {
		runes := []rune(line)
		for pos < len(text) && text[pos] == ' ' && (len(runes) == 0 || runes[0] != ' ') {
			pos++
		}
		if pos+len(runes) > len(text) {
			out[i] = plain.Render(line)
			continue
		}
		var b strings.Builder
		for start := 0; start < len(runes); {
			end := start
			for end < len(runes) && mask[pos+end] == mask[pos+start] {
				end++
			}
			style := plain
			if mask[pos+start] {
				style = quoted
			}
			b.WriteString(style.Render(string(runes[start:end])))
			start = end
		}
		out[i] = b.String()
		pos += len(runes)
	}
	return out
}

// wrapKeep folds s to a visual width without dropping characters. Breaks
// prefer a space. A token wider than width is split.
func wrapKeep(s string, width int) []string {
	if width < 1 {
		width = 1
	}
	s = strings.ReplaceAll(s, "\n", " ")
	if s == "" {
		return []string{""}
	}
	if lipgloss.Width(s) <= width {
		return []string{s}
	}
	var lines []string
	rest := []rune(s)
	for len(rest) > 0 {
		if lipgloss.Width(string(rest)) <= width {
			lines = append(lines, string(rest))
			break
		}
		end := 0
		w := 0
		lastBreak := -1
		for end < len(rest) {
			rw := lipgloss.Width(string(rest[end]))
			if end == 0 && rw > width {
				end = 1
				break
			}
			if w+rw > width {
				break
			}
			if rest[end] == ' ' {
				lastBreak = end
			}
			w += rw
			end++
		}
		if end == 0 {
			end = 1
		}
		cut := end
		next := end
		if lastBreak > 0 && end < len(rest) {
			cut = lastBreak
			next = lastBreak + 1
		}
		line := strings.TrimRight(string(rest[:cut]), " ")
		if line != "" {
			lines = append(lines, line)
		}
		if next <= 0 || next > len(rest) {
			break
		}
		rest = rest[next:]
		for len(rest) > 0 && rest[0] == ' ' {
			rest = rest[1:]
		}
	}
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}
