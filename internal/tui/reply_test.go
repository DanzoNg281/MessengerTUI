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

func setupReplyModel(w, h int) Model {
	m := testModel(w, h, termimg.ModeBlocks)
	m.me = meta.Me{Name: "Me", FBID: 100}
	m.plain = connUp
	m.enc = connUp
	m.chats = []meta.Chat{
		{ID: 201, Name: "Alice", Encrypted: true, LastActivity: time.Unix(1700000200, 0)},
		{ID: 500, Name: "Bob", Encrypted: false, LastActivity: time.Unix(1700000100, 0)},
	}
	m.openID = 201
	m.states[201] = &chatState{
		loaded: true,
		msgs: []meta.Message{
			{ID: "m1", ChatID: 201, SenderID: 201, SenderName: "Alice", Text: "first question", Body: "first question", Time: time.Unix(1700000000, 0), Encrypted: true},
			{
				ID: "m2", ChatID: 201, SenderID: 100, SenderName: "Me", FromMe: true,
				Text: "replying now", Body: "replying now", Time: time.Unix(1700000060, 0), Encrypted: true,
				ReplyTo: &meta.ReplyPreview{MessageID: "m1"}, // intentionally blank text/name to test fallback lookup
			},
		},
	}
	m.rebuildRows()
	m.layout()
	return m
}

func TestReplyRenderAndFallbackLookup(t *testing.T) {
	m := setupReplyModel(100, 30)
	st := m.states[201]
	layout := RenderMessagesLayout(st.msgs, m.contentWidth(), time.Unix(1700000200, 0), m.st, RenderOpts{Selected: -1})
	joined := ansi.Strip(strings.Join(layout.Lines, "\n"))
	if !strings.Contains(joined, Icons.Reply+" Alice: first question") {
		t.Fatalf("expected fallback quoted preview, got:\n%s", joined)
	}
	if len(layout.Replies) != 1 || layout.Replies[0].TargetID != "m1" {
		t.Fatalf("unexpected ReplySpans: %+v", layout.Replies)
	}
}

func TestReplyWorkflowKeysClicksAndRetry(t *testing.T) {
	m := setupReplyModel(100, 30)
	m.focus = focusMessages
	m.selMsg = "m1"

	var sentText string
	var sentTarget meta.Message
	failNext := true
	m.sendReplyFn = func(_ context.Context, chat meta.Chat, text string, target meta.Message) (meta.Message, error) {
		sentText = text
		sentTarget = target
		if failNext {
			return meta.Message{}, errors.New("network down")
		}
		return meta.Message{
			ID: "m4", ChatID: chat.ID, SenderID: 100, SenderName: "Me", FromMe: true,
			Text: text, Body: text, Time: time.Unix(1700000180, 0), Encrypted: chat.Encrypted,
			ReplyTo: &meta.ReplyPreview{MessageID: target.ID, SenderID: target.SenderID, SenderName: target.SenderName, Text: target.Text},
		}, nil
	}

	// Press 'r' in messages pane to start reply.
	nm, _ := m.update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	m = nm.(Model)
	if m.focus != focusCompose || m.replyBarH() != 1 || m.replyTo == nil || m.replyTo.msg.ID != "m1" {
		t.Fatalf("after r: focus=%v replyBarH=%d replyTo=%+v", m.focus, m.replyBarH(), m.replyTo)
	}

	// Verify cursor and attach bar shift match replyBarH.
	cur := m.activeCursor()
	wantCompY := m.replyBarY() + m.replyBarH()
	if cur == nil || cur.Y != wantCompY {
		t.Fatalf("cursor Y = %v, want %d", cur, wantCompY)
	}

	// A failed reply stays separate from the next draft.
	m.compose.SetValue("sounds good")
	nm, cmd := m.update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = nm.(Model)
	if cmd == nil || m.replyBarH() != 0 {
		t.Fatalf("expected send cmd and cleared replyBar immediately")
	}
	nm, _ = m.update(cmd())
	m = nm.(Model)
	if sentText != "sounds good" || sentTarget.ID != "m1" {
		t.Fatalf("sendReplyFn got text=%q target=%+v", sentText, sentTarget)
	}
	if m.compose.Value() != "" || m.replyTo != nil || m.failedBarH() == 0 {
		t.Fatal("failed reply must be available for retry outside the composer")
	}

	// Retry succeeds with the original quote, leaving the new draft intact.
	m.compose.SetValue("next draft")
	sentText, sentTarget = "", meta.Message{}
	failNext = false
	nm, cmd = m.update(tea.KeyPressMsg{Code: tea.KeyF5})
	m = nm.(Model)
	if cmd == nil || m.failedBarH() != 0 {
		t.Fatal("F5 should take the failed message out of the queue and retry")
	}
	nm, _ = m.update(cmd())
	m = nm.(Model)
	if sentText != "sounds good" || sentTarget.ID != "m1" || m.compose.Value() != "next draft" {
		t.Fatal("retry changed the original reply or overwrote the new draft")
	}
	if m.replyTo != nil || len(m.states[201].msgs) != 3 || m.states[201].msgs[2].ReplyTo == nil {
		t.Fatalf("successful reply did not merge cleanly: replyTo=%+v msgs=%d", m.replyTo, len(m.states[201].msgs))
	}

	// First Esc cancels reply without leaving compose; second Esc leaves compose.
	nm, _ = m.startReply(&m.states[201].msgs[0])
	m = nm.(Model)
	nm, _ = m.update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = nm.(Model)
	if m.replyTo != nil || m.focus != focusCompose {
		t.Fatalf("first Esc should cancel reply and stay in compose: reply=%+v focus=%v", m.replyTo, m.focus)
	}
	nm, _ = m.update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = nm.(Model)
	if m.focus != focusSidebar {
		t.Fatalf("second Esc should return to sidebar, got focus=%v", m.focus)
	}

	// Clicking quote line jumps to original message m1.
	m.selMsg = "m2"
	vrs := m.visibleReplies()
	if len(vrs) == 0 {
		t.Fatal("expected visible reply spans")
	}
	clickX := m.msgOriginCol() - 1 + vrs[0].span.Col
	clickY := vrs[0].firstRow - 1
	nm, _ = m.update(tea.MouseClickMsg{Button: tea.MouseLeft, X: clickX, Y: clickY})
	m = nm.(Model)
	if m.selMsg != "m1" {
		t.Fatalf("clicking quote selected %q, want m1", m.selMsg)
	}

	// Clicking reply bar cancel button clears reply.
	nm, _ = m.startReply(&m.states[201].msgs[0])
	m = nm.(Model)
	cancelX := m.msgOriginCol() - 1 + m.contentWidth() - 2
	nm, _ = m.update(tea.MouseClickMsg{Button: tea.MouseLeft, X: cancelX, Y: m.replyBarY()})
	m = nm.(Model)
	if m.replyTo != nil {
		t.Fatalf("clicking reply bar cancel did not clear replyTo")
	}

	// Switching chats clears active reply.
	nm, _ = m.startReply(&m.states[201].msgs[0])
	m = nm.(Model)
	m.activate(m.chats[1])
	if m.replyTo != nil {
		t.Fatalf("activating another chat should clear replyTo")
	}
}

func TestMergeReplyPreview(t *testing.T) {
	merged := mergeMessages(
		[]meta.Message{{ID: "x1", Time: time.Unix(10, 0), ReplyTo: &meta.ReplyPreview{MessageID: "m0"}}},
		[]meta.Message{{ID: "x1", Time: time.Unix(10, 0), ReplyTo: &meta.ReplyPreview{MessageID: "m0", SenderName: "Alice", Text: "hi"}}},
	)
	if merged[0].ReplyTo.Text != "hi" || merged[0].ReplyTo.SenderName != "Alice" {
		t.Fatalf("mergeMessages did not merge ReplyTo: %+v", merged[0])
	}
}
