package tui

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/meta"
)

type replyTarget struct {
	chatID int64
	msg    meta.Message
}

func replySenderLabel(fromMe bool, name string) string {
	if fromMe {
		return "You"
	}
	if s := sanitize(strings.TrimSpace(name)); s != "" {
		return s
	}
	return "Someone"
}

func replySnippetText(text string) string {
	s := sanitize(strings.Join(strings.Fields(text), " "))
	if s == "" {
		return "[message]"
	}
	return s
}

func (m Model) activeReply() (*replyTarget, bool) {
	if m.replyTo == nil {
		return nil, false
	}
	ch, ok := m.openChat()
	if !ok || ch.ID != m.replyTo.chatID {
		return nil, false
	}
	return m.replyTo, true
}

func (m Model) replyBarH() int {
	if _, ok := m.activeReply(); ok {
		return 1
	}
	return 0
}

func (m *Model) clearReply() {
	if m.replyTo == nil {
		return
	}
	m.replyTo = nil
	if m.gfx != nil {
		m.gfx.dirty = true
	}
}

func (m Model) startReply(target *meta.Message) (Model, tea.Cmd) {
	ch, ok := m.openChat()
	if !ok {
		m.errText = "Open a chat first"
		return m, nil
	}
	var picked meta.Message
	found := false
	if target != nil {
		picked = *target
		found = true
	} else if sel, ok := m.selectedMessage(); ok {
		picked = sel
		found = true
	} else if st := m.states[ch.ID]; st != nil {
		for i := len(st.msgs) - 1; i >= 0; i-- {
			if st.msgs[i].ID != "" {
				picked = st.msgs[i]
				found = true
				break
			}
		}
	}
	if !found {
		m.errText = "No message selected to reply to"
		return m, nil
	}
	if picked.Unsent {
		m.errText = "This message was unsent"
		return m, nil
	}
	if picked.ID == "" {
		m.errText = "Wait for this message to finish sending before replying"
		return m, nil
	}
	cleanup := m.closeVideo()
	m.selMsg = messageKey(picked)
	m.replyTo = &replyTarget{chatID: ch.ID, msg: picked}
	m.errText = ""
	if m.gfx != nil {
		m.gfx.dirty = true
	}
	return m, tea.Batch(cleanup, m.setFocus(focusCompose))
}

func (m *Model) sendTextCmd(chat meta.Chat, text string, target meta.Message) tea.Cmd {
	return m.submit(m.textSend(chat, text, target))
}

func (m Model) textSend(chat meta.Chat, text string, target meta.Message) outgoing {
	c, fn, ctx := m.client, m.sendReplyFn, m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	preview := text
	if target.ID != "" {
		preview = Icons.Reply + " " + text
	}
	return outgoing{chat: chat, preview: preview, send: func() (meta.Message, error) {
		if fn != nil {
			return fn(ctx, chat, text, target)
		}
		return c.SendReply(ctx, chat, text, target)
	}}
}

func (m *Model) jumpToMessageID(id string) {
	if id == "" {
		return
	}
	ch, ok := m.openChat()
	if !ok {
		return
	}
	st := m.states[ch.ID]
	if st == nil {
		return
	}
	for i := range st.msgs {
		if st.msgs[i].ID == id {
			m.selMsg = messageKey(st.msgs[i])
			m.selAtt = ""
			m.errText = ""
			m.scrollToMessage(i)
			return
		}
	}
	m.notice = "Original message isn't loaded yet (scroll up for older messages)"
}

func (m Model) replyBarSegments(cw int) []attachSeg {
	rt, ok := m.activeReply()
	if !ok {
		return nil
	}
	who := replySenderLabel(rt.msg.FromMe, rt.msg.SenderName)
	snippet := replySnippetText(firstNonEmptyStr(rt.msg.Body, rt.msg.Text))
	cancelText := " " + Icons.Close + " "
	if cw >= 54 {
		cancelText = " " + Icons.Close + " Esc "
	}
	cancelBtn := attachSeg{m.st.Key.Render(cancelText), "reply_cancel"}
	cancelW := ansi.StringWidth(cancelBtn.text)
	avail := max(cw-cancelW-1, 4)
	prefix := m.st.Accent.Render(Icons.Reply+" ") + m.st.Dim.Render("Replying to ") + m.st.Title.UnsetBold().Render(who+": ")
	rem := max(avail-ansi.StringWidth(prefix), 1)
	lead := prefix + m.st.Dim.Render(ansi.Truncate(snippet, rem, "…"))
	if ansi.StringWidth(lead) > avail {
		lead = ansi.Truncate(lead, avail, "…")
	}
	pad := max(cw-ansi.StringWidth(lead)-cancelW, 1)
	return []attachSeg{
		{lead, "reply_jump"},
		{strings.Repeat(" ", pad), ""},
		cancelBtn,
	}
}

func (m Model) renderReplyBar(cw int) string {
	var b strings.Builder
	for _, seg := range m.replyBarSegments(cw) {
		b.WriteString(seg.text)
	}
	return b.String()
}

func (m Model) replyBarAction(cw, relX int) string {
	if relX < 0 || relX >= cw {
		return ""
	}
	col := 0
	for _, seg := range m.replyBarSegments(cw) {
		w := ansi.StringWidth(seg.text)
		if relX >= col && relX < col+w {
			return seg.action
		}
		col += w
	}
	return ""
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
