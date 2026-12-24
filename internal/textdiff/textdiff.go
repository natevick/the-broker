package textdiff

import (
	"strings"

	"broker/internal/jscompat"
)

const (
	maxChars = 3000
	maxLines = 60
)

func splitLines(s string) []string { return strings.Split(s, "\n") }

func RenderDiff(oldContent *string, newContent string) string {
	newLines := splitLines(newContent)
	out := []string{}
	if oldContent == nil {
		out = append(out, "(new file)")
		for _, l := range newLines {
			out = append(out, "+"+l)
		}
		return truncate(out)
	}
	oldLines := splitLines(*oldContent)
	start := 0
	for start < len(oldLines) && start < len(newLines) && oldLines[start] == newLines[start] {
		start++
	}
	endOld, endNew := len(oldLines)-1, len(newLines)-1
	for endOld >= start && endNew >= start && oldLines[endOld] == newLines[endNew] {
		endOld--
		endNew--
	}
	const ctx = 3
	ctxStart := start - ctx
	if ctxStart < 0 {
		ctxStart = 0
	}
	for i := ctxStart; i < start; i++ {
		out = append(out, " "+oldLines[i])
	}
	for i := start; i <= endOld; i++ {
		out = append(out, "-"+oldLines[i])
	}
	for i := start; i <= endNew; i++ {
		out = append(out, "+"+newLines[i])
	}
	ctxEnd := len(oldLines) - 1
	if endOld+ctx < ctxEnd {
		ctxEnd = endOld + ctx
	}
	for i := endOld + 1; i <= ctxEnd; i++ {
		out = append(out, " "+oldLines[i])
	}
	if len(out) == 0 {
		out = append(out, "(no changes)")
	}
	return truncate(out)
}

func RenderReplacement(note, newContent string) string {
	out := []string{note}
	for _, l := range splitLines(newContent) {
		out = append(out, "+"+l)
	}
	return truncate(out)
}

func truncate(lines []string) string {
	truncated := false
	if len(lines) > maxLines {
		lines = lines[:maxLines]
		truncated = true
	}
	text := strings.Join(lines, "\n")
	if jscompat.Len(text) > maxChars {
		text = jscompat.Slice(text, 0, maxChars)
		truncated = true
	}
	if truncated {
		text += "\n(diff truncated)"
	}
	return text
}
