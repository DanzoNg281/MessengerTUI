package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/termimg"
)

func TestUnreadBadgesCollapsedSectionsAndTitleBar(t *testing.T) {
	m := testModel(80, 24, termimg.ModeBlocks)
	m.cfg.RecentCount = 0 // separate cleanly into People and Groups
	m.me = meta.Me{Name: "A Very Long User Name For Narrow Title Bar"}
	m.chats = []meta.Chat{
		{ID: 1, Name: "Mẹ", LastActivity: ts("2026-12-04 09:00"), Encrypted: true, Unread: true, UnreadCount: 3, Snippet: "hello"},
		{ID: 2, Name: "Nguyễn Văn Tuấn", LastActivity: ts("2026-12-04 08:30"), Unread: true, UnreadCount: 150, Snippet: "lots"},
		{ID: 3, Name: "Shop", LastActivity: ts("2026-12-04 08:00"), Unread: true, UnreadCount: 0, Snippet: "dot only"},
		{ID: 4, Name: "Book club", Group: true, LastActivity: ts("2026-12-04 07:00"), Unread: true, UnreadCount: 4, Snippet: "meeting"},
		{ID: 5, Name: "Work team", Group: true, LastActivity: ts("2026-12-04 06:00"), Unread: true, UnreadCount: 2, Snippet: "ping"},
	}
	m.rebuildRows()

	// Check individual chat rows at 80x24.
	out := m.render()
	plain := ansi.Strip(out)
	for _, want := range []string{" 3 ", " 99+ ", " " + Icons.Dot + " ", "(99+)"} {
		if !strings.Contains(plain, want) {
			t.Errorf("80x24 screen missing %q:\n%s", want, plain)
		}
	}

	// Collapse Groups section -> collapsed header should show total unread " 6 " (4 + 2).
	m.collapsed["groups"] = true
	m.rebuildRows()
	outCollapsed := ansi.Strip(m.render())
	if !strings.Contains(outCollapsed, "GROUPS  2") || !strings.Contains(outCollapsed, " 6 ") {
		t.Errorf("collapsed Groups section should show unread badge 6:\n%s", outCollapsed)
	}

	// Verify exact dimensions and connection dot visibility at 80x24 and 60x16 across themes and NO_COLOR.
	for _, sz := range [][2]int{{80, 24}, {60, 16}} {
		for _, theme := range Themes {
			m.width, m.height = sz[0], sz[1]
			m.st = stylesFor(theme)
			m.layout()
			rendered := m.render()
			lines := strings.Split(rendered, "\n")
			if len(lines) != sz[1] {
				t.Fatalf("%dx%d (%s): got %d lines, want %d", sz[0], sz[1], theme.Name, len(lines), sz[1])
			}
			for i, l := range lines {
				if lw := ansi.StringWidth(l); lw != sz[0] {
					t.Errorf("%dx%d (%s) line %d width %d != %d: %q", sz[0], sz[1], theme.Name, i, lw, sz[0], ansi.Strip(l))
				}
			}
			title := ansi.Strip(lines[0])
			if !strings.Contains(title, "Messenger") && !strings.Contains(title, "Msg") {
				t.Errorf("%dx%d (%s): title dropped Messenger dot: %q", sz[0], sz[1], theme.Name, title)
			}
			if !strings.Contains(title, "Encrypted") && !strings.Contains(title, "Enc") {
				t.Errorf("%dx%d (%s): title dropped Encrypted dot: %q", sz[0], sz[1], theme.Name, title)
			}
		}
	}

	t.Setenv("NO_COLOR", "1")
	m.st = stylesFor(Themes[0])
	m.width, m.height = 80, 24
	m.layout()
	for i, l := range strings.Split(m.render(), "\n") {
		if lw := ansi.StringWidth(l); lw != 80 {
			t.Errorf("NO_COLOR line %d width %d != 80", i, lw)
		}
	}
}

func TestReadEventAndChatsEventLiveSync(t *testing.T) {
	m := testModel(80, 24, termimg.ModeBlocks)
	m.chats = []meta.Chat{
		{ID: 1, Name: "Mẹ", LastActivity: ts("2026-12-04 09:00"), Encrypted: true, Unread: true, UnreadCount: 5},
		{ID: 2, Name: "Shop", LastActivity: ts("2026-12-04 08:00")},
	}
	m.rebuildRows()
	if c, _ := m.chatUnread(m.chats[0]); c != 5 {
		t.Fatalf("initial unread = %d, want 5", c)
	}

	// Remote ReadEvent (read on phone) clears sidebar unread count and title indicator live.
	_ = m.handleEvent(meta.ReadEvent{ChatID: 1, ReadAt: time.Now()})
	if c, d := m.chatUnread(m.chats[0]); c != 0 || d {
		t.Fatalf("after ReadEvent: count=%d dot=%v, want 0/false", c, d)
	}
	if total, d := m.totalUnread(); total != 0 || d {
		t.Fatalf("totalUnread after ReadEvent = %d/%v, want 0/false", total, d)
	}

	// ChatsEvent rebuilds sidebar rows when metadata updates arrive.
	m.chats = append(m.chats, meta.Chat{ID: 99, Name: "Sync95 Encrypted", Encrypted: true, LastActivity: ts("2026-12-04 10:00"), Unread: true, UnreadCount: 2})
	_ = m.handleEvent(meta.ChatsEvent{})
	found := false
	for _, r := range m.rows {
		if !r.header && r.chat.ID == 99 {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("ChatsEvent did not rebuild sidebar rows with new chat")
	}
}

func TestMarkReadTriggersAndDedup(t *testing.T) {
	m := testModel(90, 26, termimg.ModeBlocks)
	m.chats = []meta.Chat{
		{ID: 1, Name: "Plain Unread", LastActivity: ts("2026-12-04 09:00"), Unread: true, UnreadCount: 3},
		{ID: 2, Name: "Plain Read", LastActivity: ts("2026-12-04 08:00")},
		{ID: 3, Name: "E2EE Chat", Encrypted: true, LastActivity: ts("2026-12-04 07:00")},
	}
	m.rebuildRows()

	var calls []int64
	var returnErr error
	m.markReadFn = func(_ context.Context, ch meta.Chat) error {
		calls = append(calls, ch.ID)
		return returnErr
	}

	// 1. Opening an already-read chat does NOT trigger MarkRead.
	cmd := m.activate(m.chats[1])
	for _, msg := range runCmdMsgs(cmd) {
		res, _ := m.update(msg)
		m = res.(Model)
	}
	if len(calls) != 0 {
		t.Fatalf("already-read chat should not call MarkRead, got %v", calls)
	}

	// 2. Opening an unread chat triggers MarkRead and deduplicates while in-flight.
	cmd = m.activate(m.chats[0])
	if !m.markingRead[1] {
		t.Fatal("expected markingRead[1] to be true while MarkRead is in flight")
	}
	// Duplicate trigger while in-flight must return nil.
	if dup := m.markReadCmd(m.chats[0], true); dup != nil {
		t.Fatal("in-flight MarkRead must be deduplicated")
	}
	// Complete the in-flight MarkRead (even with a benign error, must not show errText).
	returnErr = errors.New("temporary offline")
	for _, msg := range runCmdMsgs(cmd) {
		res, _ := m.update(msg)
		m = res.(Model)
	}
	if len(calls) != 1 || calls[0] != 1 {
		t.Fatalf("expected 1 MarkRead call for chat 1, got %v", calls)
	}
	if m.markingRead[1] {
		t.Fatal("markingRead[1] must clear after markedReadMsg")
	}
	if m.errText != "" {
		t.Fatalf("MarkRead errors should stay silent, got errText=%q", m.errText)
	}
	returnErr = nil

	// 3. Loading latest history for open E2EE chat triggers MarkRead; older history does NOT.
	_ = m.activate(m.chats[2])
	res, cmd := m.handleHistory(historyMsg{
		chatID: 3,
		older:  false,
		page:   meta.HistoryPage{Messages: []meta.Message{{ID: "e1", ChatID: 3, Text: "hi", Time: ts("2026-12-04 07:00")}}},
	})
	m = res.(Model)
	for _, msg := range runCmdMsgs(cmd) {
		res, _ = m.update(msg)
		m = res.(Model)
	}
	if len(calls) != 2 || calls[1] != 3 {
		t.Fatalf("latest E2EE history load should trigger MarkRead for chat 3, got %v", calls)
	}
	res, cmd = m.handleHistory(historyMsg{chatID: 3, older: true})
	m = res.(Model)
	for _, msg := range runCmdMsgs(cmd) {
		res, _ = m.update(msg)
		m = res.(Model)
	}
	if len(calls) != 2 {
		t.Fatalf("older history load must not trigger MarkRead, got %v", calls)
	}

	// 4. Incoming MessageEvent while viewing bottom of open chat triggers MarkRead immediately.
	st := m.state(3)
	st.loaded = true
	st.offset = 0
	cmd = m.handleEvent(meta.MessageEvent{Message: meta.Message{ID: "e2", ChatID: 3, Text: "live", Time: ts("2026-12-04 07:01")}})
	for _, msg := range runCmdMsgs(cmd) {
		res, _ = m.update(msg)
		m = res.(Model)
	}
	if len(calls) != 3 || calls[2] != 3 {
		t.Fatalf("live message at bottom of open chat should trigger MarkRead, got %v", calls)
	}
	if m.unread[3] != 0 {
		t.Fatalf("live message at bottom should keep unread=0, got %d", m.unread[3])
	}

	// 5. Incoming MessageEvent while scrolled up does NOT mark read; pressing End does!
	st.offset = 5
	cmd = m.handleEvent(meta.MessageEvent{Message: meta.Message{ID: "e3", ChatID: 3, Text: "while scrolled up", Time: ts("2026-12-04 07:02")}})
	if cmd != nil {
		t.Fatal("incoming message while scrolled up must not trigger MarkRead yet")
	}
	if m.unread[3] != 1 {
		t.Fatalf("scrolled-up incoming message should increment unread to 1, got %d", m.unread[3])
	}
	m.focus = focusMessages
	res, cmd = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnd})
	m = res.(Model)
	for _, msg := range runCmdMsgs(cmd) {
		res, _ = m.update(msg)
		m = res.(Model)
	}
	if len(calls) != 4 || calls[3] != 3 || m.unread[3] != 0 {
		t.Fatalf("jumping to bottom with End should trigger MarkRead and clear unread: calls=%v unread=%d", calls, m.unread[3])
	}
}
