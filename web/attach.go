package main

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

const attachmentsMax = 10

var attachmentTypeRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]*/[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]*$`)

// cleanAttachment checks an attachment the client sent with a message. The
// path must have the exact shape of one this server's upload hands out; the
// name and type are untrusted text and are cleaned like any other.
func cleanAttachment(in ChatAttachment) (ChatAttachment, bool) {
	if !validUploadPath(in.Path) || in.Size < 1 || in.Size > uploadMax {
		return ChatAttachment{}, false
	}
	out := ChatAttachment{Path: in.Path, Size: in.Size, Name: clip(oneLine(in.Name), uploadShownMax), Type: oneLine(in.Type)}
	if out.Name == "" {
		out.Name = path.Base(in.Path)
	}
	if len(out.Type) > uploadTypeMax || !attachmentTypeRE.MatchString(out.Type) {
		out.Type = uploadDefaultTyp
	}
	return out, true
}

func humanSize(n int64) string {
	switch {
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 10<<10:
		return fmt.Sprintf("%.1f kB", float64(n)/(1<<10))
	case n < 1<<20-512:
		return fmt.Sprintf("%d kB", (n+512)>>10)
	case n < 1<<20:
		return "1.0 MB"
	case n < 10<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%d MB", (n+(1<<19))>>20)
	}
}

// promptWithAttachments is what the agent is sent: the message, then a block that
// names every attached file by its absolute path on this machine.
func promptWithAttachments(text string, attachments []ChatAttachment) string {
	if len(attachments) == 0 {
		return text
	}
	var b strings.Builder
	if strings.TrimSpace(text) != "" {
		b.WriteString(text + "\n\n")
	}
	b.WriteString("Attached files (on this machine; read them with the Read tool):")
	for _, a := range attachments {
		fmt.Fprintf(&b, "\n- %s (%s, %s, %s)", a.Path, a.Name, humanSize(a.Size), a.Type)
	}
	return b.String()
}
