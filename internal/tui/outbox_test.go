package tui

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/meta"
)

func TestDraftsStayWithTheirChats(t *testing.T) {
	m := setupReplyModel(80, 24)
	a, b := m.chats[0], m.chats[1]
	m, _ = m.startReply(&m.states[a.ID].msgs[0])
	const draft = "  Chào bạn!\nSecond line 🙂  "
	m.compose.SetValue(draft)
	m.activate(b)
	if m.compose.Value() != "" || m.replyTo != nil {
		t.Fatal("opening another conversation exposed the previous draft")
	}
	side := ansi.Strip(strings.Join(m.renderSidebar(m.sidebarWidth(), m.bodyHeight()), "\n"))
	if !strings.Contains(side, "Draft") || strings.Contains(side, "Chào") {
		t.Fatalf("expected a private draft indicator:\n%s", side)
	}
	m.compose.SetValue("other chat")
	m.activate(b)
	if m.compose.Value() != "other chat" {
		t.Fatal("reopening the active chat reset its draft")
	}
	m.activate(a)
	if rt, ok := m.activeReply(); !ok || rt.msg.ID != "m1" || m.compose.Value() != draft {
		t.Fatal("switching back lost the exact draft or its reply target")
	}
	m.compose.Reset()
	m.clearReply()
	m.activate(b)
	if m.compose.Value() != "other chat" || m.replyTo != nil {
		t.Fatal("second conversation's draft was not independent")
	}
	m.activate(a)
	if m.compose.Value() != "" || m.replyTo != nil {
		t.Fatal("cleared draft reappeared after switching chats")
	}
}

func TestLateFailureAndRetryStayWithOriginalChat(t *testing.T) {
	m := setupReplyModel(80, 24)
	a, b := m.chats[0], m.chats[1]
	m.setFocus(focusCompose)
	attempts := 0
	m.sendReplyFn = func(_ context.Context, ch meta.Chat, text string, target meta.Message) (meta.Message, error) {
		attempts++
		if ch.ID != a.ID || text != "first message" || target.ID != "" {
			t.Fatal("attempt used a different chat, message, or quote")
		}
		if attempts == 1 {
			return meta.Message{}, errors.New("temporary network failure")
		}
		return meta.Message{ID: "sent", ChatID: a.ID, Text: text, Time: time.Now()}, nil
	}
	m.compose.SetValue("first message")
	next, pending := m.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if pending == nil || !m.sendingHere() || m.compose.Value() != "" {
		t.Fatal("expected one pending send")
	}
	m, _ = m.startReply(&m.states[a.ID].msgs[1])
	m.compose.SetValue("next draft")
	m.activate(b)
	m.compose.SetValue("unrelated")
	m.errText = "unrelated error"
	next, _ = m.update(pending())
	m = next.(Model)
	if m.sendingHere() || m.failedBarH() != 0 || m.errText != "unrelated error" || m.compose.Value() != "unrelated" {
		t.Fatal("late failure changed the active conversation")
	}
	if !strings.Contains(ansi.Strip(m.render()), "Not sent") {
		t.Fatal("missing sidebar failure indicator")
	}
	m.activate(a)
	if m.failedBarH() == 0 || !strings.Contains(ansi.Strip(m.render()), "first message") {
		t.Fatal("failed message disappeared")
	}
	m.enc = connDown
	next, retry := m.update(tea.KeyPressMsg{Code: tea.KeyF5})
	m = next.(Model)
	if retry != nil || m.failedBarH() == 0 || !strings.Contains(m.errText, "Encrypted") {
		t.Fatal("disconnected retry should keep the original message")
	}
	m.enc = connUp
	next, retry = m.update(tea.MouseClickMsg{Button: tea.MouseLeft, X: m.msgOriginCol() + 2, Y: m.replyBarY() - 1})
	m = next.(Model)
	if retry == nil || !m.sendingHere() || m.failedBarH() != 0 {
		t.Fatal("retry click did not start exactly one send")
	}
	if _, dup := m.update(tea.KeyPressMsg{Code: tea.KeyF5}); dup != nil {
		t.Fatal("repeated retry scheduled a duplicate send")
	}
	m.activate(b)
	next, _ = m.update(retry())
	m = next.(Model)
	if attempts != 2 || m.sending != 0 || m.compose.Value() != "unrelated" || len(m.states[b.ID].msgs) != 0 {
		t.Fatal("retry affected another chat")
	}
	m.activate(a)
	if rt, ok := m.activeReply(); !ok || rt.msg.ID != "m2" || m.compose.Value() != "next draft" || len(m.states[a.ID].msgs) != 3 {
		t.Fatal("retry lost the new draft or failed to merge the sent message")
	}
}

func TestMultipleFailuresAndLayout(t *testing.T) {
	m := setupReplyModel(80, 24)
	m, _ = m.startReply(&m.states[m.openID].msgs[0])
	m.compose.SetValue("another reply")
	fail := func(label string) tea.Cmd {
		return m.submit(outgoing{chat: m.chats[0], preview: label, send: func() (meta.Message, error) {
			return meta.Message{}, errors.New("offline: " + label)
		}})
	}
	first, second := fail("first"), fail("second")
	m.finishSend(second().(sentMsg))
	m.finishSend(first().(sentMsg))
	for _, sz := range [][2]int{{60, 16}, {80, 24}, {130, 40}} {
		m.width, m.height = sz[0], sz[1]
		m.layout()
		lines := strings.Split(ansi.Strip(m.render()), "\n")
		if len(lines) != m.height {
			t.Fatalf("%v: incorrect height", sz)
		}
		for i, line := range lines {
			if ansi.StringWidth(line) != m.width {
				t.Fatalf("%v row %d: incorrect width %q", sz, i, line)
			}
		}
		y := m.replyBarY()
		if !strings.Contains(lines[y-2], "Not sent (2)  second") || !strings.Contains(lines[y-1], "F8 Discard") ||
			!strings.Contains(lines[y], "Replying") || !strings.Contains(lines[m.height-1], "offline: second") {
			t.Fatalf("%v: unexpected composer:\n%s", sz, strings.Join(lines[y-2:], "\n"))
		}
		if c := m.activeCursor(); c == nil || c.Y != y+1 || m.attachBarY() != m.height-3 {
			t.Fatalf("%v: incorrect cursor or attachment row", sz)
		}
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyF6})
	if !strings.Contains(m.renderStatus(80), "offline: first") {
		t.Fatal("F6 did not advance to the other failure")
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyF8})
	if len(m.states[m.openID].failed) != 1 || !strings.Contains(m.renderStatus(80), "offline: second") {
		t.Fatal("F8 did not discard just the visible item")
	}
	next, cmd := m.update(tea.MouseClickMsg{Button: tea.MouseLeft, X: m.msgOriginCol() + 14, Y: m.replyBarY() - 1})
	m = next.(Model)
	if cmd != nil || m.failedBarH() != 0 || m.compose.Value() != "another reply" || m.replyTo == nil {
		t.Fatal("discard click affected the current draft or scheduled a send")
	}
}

func TestAttachmentFailureRetryAndValidation(t *testing.T) {
	m := setupReplyModel(80, 24)
	m.client = &meta.Client{}
	m.setFocus(focusCompose)
	missing := filepath.Join(t.TempDir(), "missing.jpg")
	m.compose.SetValue("/attach " + missing)
	next, cmd := m.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(Model)
	if cmd != nil || m.compose.Value() == "" || !strings.Contains(m.errText, "No such file") {
		t.Fatal("invalid attachment path should remain editable")
	}
	// A missing file fails locally before any network operation.
	cmd = m.sendFileCmd(pickFile, missing)
	m.finishSend(cmd().(sentMsg))
	if m.failedBarH() == 0 || !strings.Contains(m.render(), "missing.jpg") {
		t.Fatal("attachment send failure was not retained")
	}
	retry := m.handleFailedAction("f5")
	if retry == nil {
		t.Fatal("attachment retry missing")
	}
	m.finishSend(retry().(sentMsg))
	if len(m.states[m.openID].failed) != 1 || m.sending != 0 {
		t.Fatal("repeated failure duplicated or lost the attachment")
	}
}

func TestErrorUsesFullStatusBar(t *testing.T) {
	m := setupReplyModel(80, 24)
	m.focus = focusMessages
	m.errText = "Not sent: Encrypted chats aren't connected yet.\nTry again in a moment."
	line := ansi.Strip(m.renderStatus(80))
	if !strings.Contains(line, "yet. Try again in a moment.") || strings.Contains(line, "^Space") || ansi.StringWidth(line) != 80 {
		t.Fatalf("error truncated or split across lines: %q", line)
	}
	m.errText = "Cannot open " + strings.Repeat("文", 40) + ": missing file"
	first := ansi.Strip(m.renderStatus(80))
	if !strings.Contains(first, "F2 more") || ansi.StringWidth(first) != 80 {
		t.Fatalf("expected paging hint: %q", first)
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyF2})
	if !strings.Contains(ansi.Strip(m.renderStatus(80)), "missing file") {
		t.Fatal("F2 didn't reveal the end of the error")
	}
	next, _ := m.update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 76, Y: 23})
	if got := ansi.Strip(next.(Model).renderStatus(80)); got != first {
		t.Fatalf("click didn't wrap back to the first page: %q", got)
	}
}

func TestConfirmQuitWithUnsentWork(t *testing.T) {
	m := setupReplyModel(60, 16)
	quit := tea.KeyPressMsg{Code: 'q', Text: "q"}
	ctrlC := tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	if _, cmd := m.update(quit); cmd == nil {
		t.Fatal("clean session should quit immediately")
	}
	m.compose.SetValue("draft")
	m.activate(m.chats[1])
	res, cmd := m.update(quit)
	m = res.(Model)
	if cmd != nil || !strings.Contains(ansi.Strip(m.renderStatus(60)), "Ctrl+C to quit") {
		t.Fatal("background draft did not trigger the quit warning")
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.confirmQuit {
		t.Fatal("Esc did not dismiss quit warning")
	}
	m.activate(m.chats[0])
	m.setFocus(focusCompose)
	m = sendKeys(m, ctrlC, quit)
	if m.confirmQuit || m.compose.Value() != "draftq" {
		t.Fatal("typing should cancel quit and continue editing the draft")
	}
	m.compose.Reset()
	m.states[m.openID].failed = []failedSend{{reason: "offline"}}
	m, cmd = m.runCommand("quit")
	if cmd != nil || !m.confirmQuit {
		t.Fatal("palette quit should warn about failed sends")
	}
	if _, cmd = m.update(ctrlC); cmd == nil {
		t.Fatal("Ctrl+C should confirm quit")
	}
}
