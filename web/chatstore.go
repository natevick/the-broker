package main

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	chatMax        = 200
	chatTitleMax   = 60
	chatIndexName  = "index.json"
	chatRoleUser   = "user"
	chatRoleAgent   = "agent"
	chatFileSuffix = ".jsonl"
	chatFileMax    = 16 << 20
)

var (
	chatIDRE         = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	errChatNotFound  = errors.New("no such chat")
	errChatBadID     = errors.New("bad chat id")
	errChatBadRecord = errors.New("bad chat record")
	errChatFileFull  = errors.New("this chat is full, start a new one")
)

func validChatID(id string) bool { return chatIDRE.MatchString(id) }

func newChatID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}

type ChatInfo struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	Started   bool      `json:"started"`
}

type ChatActivity struct {
	Tool    string `json:"tool"`
	Summary string `json:"summary"`
}

type ChatAttachment struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	Type string `json:"type"`
}

type ChatMessage struct {
	Role        string           `json:"role"`
	Text        string           `json:"text"`
	At          time.Time        `json:"at"`
	Attachments []ChatAttachment `json:"attachments,omitempty"`
	Activities  []ChatActivity   `json:"activities,omitempty"`
	Error       string           `json:"error,omitempty"`
	DurationMs  int64            `json:"durationMs,omitempty"`
}

type ChatStore struct {
	mu    sync.Mutex
	dir   string
	clock func() time.Time
	chats []ChatInfo
}

func openChatStore(dir string, clock func() time.Time) (*ChatStore, error) {
	if err := ensureStateDir(dir); err != nil {
		return nil, err
	}
	s := &ChatStore{dir: dir, clock: clock}
	path := filepath.Join(dir, chatIndexName)
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := refuseLooseFile(path, info); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var index struct {
		Chats []ChatInfo `json:"chats"`
	}
	if err := json.Unmarshal(raw, &index); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for _, c := range index.Chats {
		if validChatID(c.ID) {
			s.chats = append(s.chats, c)
		}
	}
	return s, nil
}

func (s *ChatStore) messagesPath(id string) string {
	return filepath.Join(s.dir, id+chatFileSuffix)
}

func (s *ChatStore) saveLocked() error {
	raw, err := json.Marshal(map[string]any{"chats": s.chats})
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(s.dir, chatIndexName), raw)
}

func (s *ChatStore) findLocked(id string) int {
	return slices.IndexFunc(s.chats, func(c ChatInfo) bool { return c.ID == id })
}

func (s *ChatStore) List() []ChatInfo {
	s.mu.Lock()
	out := slices.Clone(s.chats)
	s.mu.Unlock()
	slices.SortStableFunc(out, func(a, b ChatInfo) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return out
}

func (s *ChatStore) Get(id string) (ChatInfo, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.findLocked(id); i >= 0 {
		return s.chats[i], true
	}
	return ChatInfo{}, false
}

func (s *ChatStore) Create() (ChatInfo, error) {
	id, err := newChatID()
	if err != nil {
		return ChatInfo{}, err
	}
	now := s.clock()
	info := ChatInfo{ID: id, CreatedAt: now, UpdatedAt: now}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chats = append(s.chats, info)
	var dropped []string
	for len(s.chats) > chatMax {
		oldest := 0
		for i, c := range s.chats {
			if c.UpdatedAt.Before(s.chats[oldest].UpdatedAt) {
				oldest = i
			}
		}
		dropped = append(dropped, s.chats[oldest].ID)
		s.chats = slices.Delete(s.chats, oldest, oldest+1)
	}
	if err := s.saveLocked(); err != nil {
		return ChatInfo{}, err
	}
	for _, gone := range dropped {
		_ = os.Remove(s.messagesPath(gone))
	}
	return info, nil
}

func chatTitle(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if title := oneLine(line); title != "" {
			return clip(title, chatTitleMax)
		}
	}
	return ""
}

func (s *ChatStore) Append(id string, msg ChatMessage) error {
	if !validChatID(id) {
		return errChatBadID
	}
	if msg.Role != chatRoleUser && msg.Role != chatRoleAgent {
		return errChatBadRecord
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.findLocked(id)
	if i < 0 {
		return errChatNotFound
	}
	f, err := os.OpenFile(s.messagesPath(id), os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	line := append(raw, '\n')
	if tornTail(f) {
		line = append([]byte{'\n'}, line...)
	}
	_, werr := f.Write(line)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return werr
	}
	s.chats[i].UpdatedAt = s.clock()
	if s.chats[i].Title == "" && msg.Role == chatRoleUser {
		s.chats[i].Title = chatTitle(msg.Text)
		if s.chats[i].Title == "" && len(msg.Attachments) > 0 {
			s.chats[i].Title = chatTitle(msg.Attachments[0].Name)
		}
	}
	return s.saveLocked()
}

func tornTail(f *os.File) bool {
	info, err := f.Stat()
	if err != nil || info.Size() == 0 {
		return false
	}
	var last [1]byte
	_, err = f.ReadAt(last[:], info.Size()-1)
	return err == nil && last[0] != '\n'
}

func (s *ChatStore) setStarted(id string, started bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.findLocked(id)
	if i < 0 {
		return errChatNotFound
	}
	if s.chats[i].Started == started {
		return nil
	}
	s.chats[i].Started = started
	return s.saveLocked()
}

func (s *ChatStore) MarkStarted(id string) error { return s.setStarted(id, true) }

func (s *ChatStore) ClearStarted(id string) error { return s.setStarted(id, false) }

func (s *ChatStore) Full(id string) bool {
	info, err := os.Stat(s.messagesPath(id))
	return err == nil && info.Size() > chatFileMax
}

func (s *ChatStore) Messages(id string) ([]ChatMessage, error) {
	if !validChatID(id) {
		return nil, errChatBadID
	}
	s.mu.Lock()
	known := s.findLocked(id) >= 0
	s.mu.Unlock()
	if !known {
		return nil, errChatNotFound
	}
	out := []ChatMessage{}
	f, err := os.Open(s.messagesPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		var msg ChatMessage
		if json.Unmarshal(line, &msg) == nil && (msg.Role == chatRoleUser || msg.Role == chatRoleAgent) && utf8.ValidString(msg.Text) {
			out = append(out, msg)
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func (s *ChatStore) Delete(id string) error {
	if !validChatID(id) {
		return errChatBadID
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.findLocked(id)
	if i < 0 {
		return errChatNotFound
	}
	s.chats = slices.Delete(s.chats, i, i+1)
	if err := s.saveLocked(); err != nil {
		return err
	}
	if err := os.Remove(s.messagesPath(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
