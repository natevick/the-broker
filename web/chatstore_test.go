package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openTestChatStore(t *testing.T) (*ChatStore, string, *fakeClock) {
	t.Helper()
	dir := filepath.Join(shortTempDir(t), "chat")
	clock := newFakeClock()
	s, err := openChatStore(dir, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	return s, dir, clock
}

func userMsg(text string, at time.Time) ChatMessage {
	return ChatMessage{Role: chatRoleUser, Text: text, At: at}
}

func TestChatStoreCreatesChatsWithServerGeneratedUUIDs(t *testing.T) {
	s, _, _ := openTestChatStore(t)
	a, err := s.Create()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := s.Create()
	if !validChatID(a.ID) || !validChatID(b.ID) || a.ID == b.ID || a.Started || a.Title != "" {
		t.Fatalf("%+v %+v", a, b)
	}
}

func TestChatStoreSurvivesARestartWithMessagesStartedFlagAndTitle(t *testing.T) {
	s, dir, clock := openTestChatStore(t)
	info, _ := s.Create()
	clock.Advance(time.Minute)
	if err := s.Append(info.ID, userMsg("hello agent", clock.Now())); err != nil {
		t.Fatal(err)
	}
	reply := ChatMessage{Role: chatRoleAgent, Text: "hi", At: clock.Now(), Activities: []ChatActivity{{Tool: "Bash", Summary: "ls"}}, DurationMs: 42}
	if err := s.Append(info.ID, reply); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkStarted(info.ID); err != nil {
		t.Fatal(err)
	}
	again, err := openChatStore(dir, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := again.Get(info.ID)
	if !ok || !got.Started || got.Title != "hello agent" || !got.UpdatedAt.After(got.CreatedAt) {
		t.Fatalf("%+v", got)
	}
	msgs, err := again.Messages(info.ID)
	if err != nil || len(msgs) != 2 || msgs[0].Text != "hello agent" || msgs[1].Activities[0].Tool != "Bash" || msgs[1].DurationMs != 42 {
		t.Fatalf("%+v %v", msgs, err)
	}
}

func TestChatTitleIsTheFirstNonEmptyLineCleanedAndClipped(t *testing.T) {
	long := strings.Repeat("é", 80)
	for text, want := range map[string]string{
		"\n\n  first\tline  \nsecond": "first line",
		"\u202eevil\u200b title":      "evil title",
		long:                          strings.Repeat("é", chatTitleMax),
		"   \n\t\n":                   "",
	} {
		if got := chatTitle(text); got != want {
			t.Errorf("chatTitle(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestChatTitleIsSetOnlyByTheFirstUserMessage(t *testing.T) {
	s, _, clock := openTestChatStore(t)
	info, _ := s.Create()
	s.Append(info.ID, ChatMessage{Role: chatRoleAgent, Text: "unprompted", At: clock.Now()})
	if got, _ := s.Get(info.ID); got.Title != "" {
		t.Fatalf("agent message set the title: %q", got.Title)
	}
	s.Append(info.ID, userMsg("one", clock.Now()))
	s.Append(info.ID, userMsg("two", clock.Now()))
	if got, _ := s.Get(info.ID); got.Title != "one" {
		t.Fatalf("title %q", got.Title)
	}
}

func TestChatStoreKeepsTwoHundredChatsDroppingTheLeastRecentlyUpdatedWithItsFile(t *testing.T) {
	s, dir, clock := openTestChatStore(t)
	var ids []string
	for i := 0; i < chatMax; i++ {
		clock.Advance(time.Second)
		info, err := s.Create()
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, info.ID)
		if err := s.Append(info.ID, userMsg("m", clock.Now())); err != nil {
			t.Fatal(err)
		}
	}
	clock.Advance(time.Second)
	s.Append(ids[0], userMsg("fresh", clock.Now()))
	clock.Advance(time.Second)
	extra, err := s.Create()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.List()) != chatMax {
		t.Fatalf("%d chats", len(s.List()))
	}
	if _, ok := s.Get(ids[1]); ok {
		t.Fatal("the least recently updated chat survived")
	}
	if _, err := os.Stat(filepath.Join(dir, ids[1]+".jsonl")); !os.IsNotExist(err) {
		t.Fatalf("dropped chat's messages file: %v", err)
	}
	for _, id := range []string{ids[0], ids[2], extra.ID} {
		if _, ok := s.Get(id); !ok {
			t.Fatalf("%s was dropped", id)
		}
	}
}

func TestChatListIsNewestFirst(t *testing.T) {
	s, _, clock := openTestChatStore(t)
	a, _ := s.Create()
	clock.Advance(time.Minute)
	b, _ := s.Create()
	clock.Advance(time.Minute)
	s.Append(a.ID, userMsg("bump", clock.Now()))
	list := s.List()
	if list[0].ID != a.ID || list[1].ID != b.ID {
		t.Fatalf("%+v", list)
	}
}

func TestChatDeleteRemovesTheChatAndItsMessagesFile(t *testing.T) {
	s, dir, clock := openTestChatStore(t)
	info, _ := s.Create()
	s.Append(info.ID, userMsg("bye", clock.Now()))
	if err := s.Delete(info.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get(info.ID); ok {
		t.Fatal("chat still listed")
	}
	if _, err := os.Stat(filepath.Join(dir, info.ID+".jsonl")); !os.IsNotExist(err) {
		t.Fatalf("messages file: %v", err)
	}
	if err := s.Delete(info.ID); err != errChatNotFound {
		t.Fatalf("second delete: %v", err)
	}
}

func TestChatStoreRefusesIDsThatAreNotUUIDsBeforeTouchingDisk(t *testing.T) {
	s, dir, clock := openTestChatStore(t)
	outside := filepath.Join(filepath.Dir(dir), "escape")
	for _, id := range []string{"", "../escape", "../../etc/passwd", "index", "A0B1C2D3-0000-4000-8000-000000000000", "00000000-0000-4000-8000-00000000000g", "00000000-0000-1000-8000-000000000000", "00000000-0000-4000-8000-000000000000/../x", "00000000-0000-4000-8000-000000000000\n"} {
		if validChatID(id) {
			t.Errorf("%q passed as a chat id", id)
		}
		if err := s.Append(id, userMsg("x", clock.Now())); err != errChatBadID {
			t.Errorf("append %q: %v", id, err)
		}
		if _, err := s.Messages(id); err != errChatBadID {
			t.Errorf("messages %q: %v", id, err)
		}
		if err := s.Delete(id); err != errChatBadID {
			t.Errorf("delete %q: %v", id, err)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("files appeared: %v", entries)
	}
	if _, err := os.Stat(outside + ".jsonl"); !os.IsNotExist(err) {
		t.Fatalf("wrote outside the chat directory: %v", err)
	}
}

func TestChatAppendToAnUnknownChatCreatesNothing(t *testing.T) {
	s, dir, clock := openTestChatStore(t)
	if err := s.Append("00000000-0000-4000-8000-000000000000", userMsg("x", clock.Now())); err != errChatNotFound {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("files appeared: %v", entries)
	}
}

func TestChatFilesAreOwnerOnly(t *testing.T) {
	s, dir, clock := openTestChatStore(t)
	info, _ := s.Create()
	s.Append(info.ID, userMsg("x", clock.Now()))
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Fatalf("dir %o", st.Mode().Perm())
	}
	for _, name := range []string{chatIndexName, info.ID + ".jsonl"} {
		if st, err := os.Stat(filepath.Join(dir, name)); err != nil || st.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", name, st, err)
		}
	}
	if err := os.Chmod(filepath.Join(dir, chatIndexName), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openChatStore(dir, clock.Now); err == nil {
		t.Fatal("a world-readable index was accepted")
	}
}

func TestChatMessagesSkipATornLastLine(t *testing.T) {
	s, dir, clock := openTestChatStore(t)
	info, _ := s.Create()
	s.Append(info.ID, userMsg("whole", clock.Now()))
	f, _ := os.OpenFile(filepath.Join(dir, info.ID+".jsonl"), os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"role":"agent","text":"torn`)
	f.Close()
	msgs, err := s.Messages(info.ID)
	if err != nil || len(msgs) != 1 || msgs[0].Text != "whole" {
		t.Fatalf("%+v %v", msgs, err)
	}
}

func TestChatStoreHandlesAMegabyteMessage(t *testing.T) {
	s, _, clock := openTestChatStore(t)
	info, _ := s.Create()
	big := strings.Repeat("0123456789abcdef", 1<<16)
	if err := s.Append(info.ID, userMsg(big, clock.Now())); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages(info.ID)
	if err != nil || len(msgs) != 1 || msgs[0].Text != big {
		t.Fatalf("%d messages, %v", len(msgs), err)
	}
}

func TestAppendAfterATornLastLineKeepsTheNewMessage(t *testing.T) {
	s, dir, clock := openTestChatStore(t)
	info, _ := s.Create()
	s.Append(info.ID, userMsg("whole", clock.Now()))
	f, _ := os.OpenFile(filepath.Join(dir, info.ID+".jsonl"), os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"role":"agent","te`)
	f.Close()
	if err := s.Append(info.ID, userMsg("after the crash", clock.Now())); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.Messages(info.ID)
	if err != nil || len(msgs) != 2 || msgs[0].Text != "whole" || msgs[1].Text != "after the crash" {
		t.Fatalf("%+v %v", msgs, err)
	}
}

func TestAppendToAWholeFileAddsNoBlankLine(t *testing.T) {
	s, dir, clock := openTestChatStore(t)
	info, _ := s.Create()
	s.Append(info.ID, userMsg("one", clock.Now()))
	s.Append(info.ID, userMsg("two", clock.Now()))
	raw, _ := os.ReadFile(filepath.Join(dir, info.ID+".jsonl"))
	if strings.Contains(string(raw), "\n\n") || strings.Count(string(raw), "\n") != 2 {
		t.Fatalf("%q", raw)
	}
}

func TestClearStartedUndoesMarkStartedAndSurvivesARestart(t *testing.T) {
	s, dir, clock := openTestChatStore(t)
	info, _ := s.Create()
	s.MarkStarted(info.ID)
	if err := s.ClearStarted(info.ID); err != nil {
		t.Fatal(err)
	}
	again, err := openChatStore(dir, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := again.Get(info.ID); got.Started {
		t.Fatal("still started after a restart")
	}
}
