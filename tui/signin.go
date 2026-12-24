package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
)

const (
	signInKind      = "gcp-login"
	signInHost      = "accounts.google.com"
	signInCodeLimit = 513
	signInPill      = "GCLOUD LOGIN · L"
)

type signInLink struct {
	ID              string `json:"id"`
	Kind            string `json:"kind"`
	VerificationURL string `json:"verificationUrl"`
	ExpiresAt       string `json:"expiresAt"`
}

type signIn struct {
	id, url   string
	expiresAt time.Time
	code      field
	ref       int
	sent      bool
	open      bool
	ended     bool
	status    string
	tone      flashKind
}

type (
	signInLinksMsg  []signInLink
	signInResultMsg struct {
		Ref   int    `json:"ref"`
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
)

func decodeSignInLinks(line string) any {
	var raw struct {
		DeviceCodes []signInLink `json:"deviceCodes"`
	}
	if json.Unmarshal([]byte(line), &raw) != nil {
		return nil
	}
	return signInLinksMsg(raw.DeviceCodes)
}

func decodeSignInResult(line string) any {
	var msg signInResultMsg
	if json.Unmarshal([]byte(line), &msg) != nil {
		return nil
	}
	return msg
}

func (m model) signInOpen() bool { return m.login != nil && m.login.open }

func (m model) signInWaiting() bool { return m.login != nil && !m.login.ended }

func (m *model) applySignInLinks(links signInLinksMsg) tea.Cmd {
	var current *signInLink
	for i := range links {
		if links[i].Kind == signInKind && links[i].ID != "" {
			current = &links[i]
		}
	}
	if current == nil {
		m.endSignIn()
		return nil
	}
	if m.signInWaiting() && m.login.id == current.ID && m.login.url == current.VerificationURL {
		return nil
	}
	open := m.signInOpen()
	expires, _ := time.Parse(time.RFC3339Nano, current.ExpiresAt)
	m.login = &signIn{id: current.ID, url: current.VerificationURL, expiresAt: expires, code: newField(signInCodeLimit), open: open}
	if open {
		m.login.status, m.login.tone = "this is a new link: open it and paste its code", flashInfo
		return tea.Batch(bell(), m.login.code.Focus())
	}
	m.setFlash(flashInfo, "gcloud sign-in waiting: press L")
	return bell()
}

func (m *model) endSignIn() {
	if !m.signInWaiting() {
		return
	}
	text := "gcloud sign-in link withdrawn"
	if m.login.sent {
		text = "gcloud sign-in ended: Activity has the outcome"
	}
	m.setFlash(flashInfo, text)
	m.login.ended, m.login.ref = true, 0
	m.login.code.SetValue("")
	m.login.status, m.login.tone = text, flashInfo
	if !m.login.open {
		m.closeSignIn()
	}
}

func (m *model) closeSignIn() {
	if m.login == nil {
		return
	}
	m.login.open = false
	m.login.code.SetValue("")
	if m.login.ended {
		m.login = nil
	}
	m.guard()
}

func (m *model) applySignInResult(msg signInResultMsg) {
	if m.login == nil || m.login.ref == 0 || msg.Ref != m.login.ref {
		return
	}
	m.login.ref = 0
	if msg.OK {
		m.login.sent = true
		m.login.status, m.login.tone = "✓ code handed to gcloud", flashOK
	} else {
		m.login.status, m.login.tone = "✗ "+cleanLine(msg.Error), flashErr
	}
	m.setFlash(m.login.tone, m.login.status)
}

func (m model) openSignIn() (tea.Model, tea.Cmd) {
	if m.login == nil {
		m.setFlash(flashInfo, "no gcloud sign-in is waiting")
		return m, nil
	}
	m.clearFlash()
	m.login.open = true
	return m, m.login.code.Focus()
}

func (m model) signInKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if key == "esc" {
		m.closeSignIn()
		return m, nil
	}
	if m.login.ended {
		return m, nil
	}
	switch key {
	case "ctrl+y":
		m.setFlash(flashOK, "link sent to the terminal clipboard")
		return m, copyToClipboard(cleanLine(m.login.url))
	case "enter":
		m.sendSignInCode()
		return m, nil
	}
	var cmd tea.Cmd
	m.login.code, cmd = m.login.code.Update(msg)
	return m, cmd
}

func (m *model) sendSignInCode() {
	code := strings.TrimSpace(m.login.code.Value())
	switch {
	case m.conn == nil:
		m.setFlash(flashErr, offlineNote)
		return
	case code == "":
		m.login.status, m.login.tone = "paste the code first", flashInfo
		return
	}
	m.clearFlash()
	m.login.code.SetValue("")
	m.login.ref = m.nextRef()
	m.login.status, m.login.tone = "sending the code…", flashInfo
	m.writeJSON(map[string]any{"type": "gcp.login.code", "code": code, "ref": m.login.ref})
}

func copyToClipboard(text string) tea.Cmd {
	return func() tea.Msg {
		fmt.Printf("\x1b]52;c;%s\a", base64.StdEncoding.EncodeToString([]byte(text)))
		return nil
	}
}

func signInLinkable(raw string) bool {
	if raw != cleanLine(raw) || strings.ContainsAny(raw, " \\") {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.User == nil && strings.EqualFold(u.Host, signInHost)
}

func linkLines(raw string, width int) []string {
	text := cleanLine(raw)
	linked := signInLinkable(raw)
	var out []string
	for len(text) > 0 {
		cut := min(len(text), width)
		for cut < len(text) && !utf8.RuneStart(text[cut]) {
			cut--
		}
		line := cPhos.Render(text[:cut])
		if linked {
			line = "\x1b]8;id=gcp;" + raw + "\x1b\\" + line + "\x1b]8;;\x1b\\"
		}
		out = append(out, line)
		text = text[cut:]
	}
	return out
}

func (m model) signInBody(w, h int) string {
	s := m.login
	if s.ended {
		return fitLines(strings.Join([]string{
			cBold.Render(truncate("gcloud sign-in", w)),
			kindStyle(s.tone).Render(truncate(cleanLine(s.status), w)),
			cDim.Render(truncate("esc closes this; every other key is ignored", w)),
		}, "\n"), w, h)
	}
	title := "gcloud sign-in"
	if !s.expiresAt.IsZero() {
		title += " · link expires in " + humanDur(s.expiresAt.Sub(clock()))
	}
	typed := utf8.RuneCountInString(s.code.Value())
	masked := strings.Repeat("•", min(typed, max(1, w-24)))
	if typed > 0 {
		masked += fmt.Sprintf("  (%d characters)", typed)
	}
	rows := []string{
		cBold.Render(truncate(title, w)),
		cDim.Render(truncate("open the link, paste the code here · Enter sends · ctrl+y copies the link", w)),
		"",
		cPhos.Render("code  ") + ink.Render(masked) + base.Reverse(true).Render(" "),
	}
	if s.status != "" {
		rows = append(rows, kindStyle(s.tone).Render(truncate(cleanLine(s.status), w)))
	}
	if n := len(m.reqs); n > 0 {
		rows = append(rows, cYellow.Render(truncate(fmt.Sprintf("%d pending: esc to see", n), w)))
	}
	rows = append(rows, "")
	rows = append(rows, linkLines(s.url, w)...)
	return fitLines(strings.Join(rows, "\n"), w, h)
}
