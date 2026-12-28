package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"

	"github.com/truong/messenger-tui/internal/meta"
)

func (m Model) messageAction(item choice) (Model, tea.Cmd) {
	prev := m.dialog
	target := prev.target
	d := &dialog{kind: item.id, chat: prev.chat, target: target}
	switch item.id {
	case "edit":
		d.title, d.prompt = "Edit message", "To "+d.chat.Name
		d.hint = "Enter save · Alt+Enter new line · Esc cancel"
		ed := textarea.New()
		ed.SetStyles(m.compose.Styles())
		ed.Prompt, ed.ShowLineNumbers, ed.CharLimit = "", false, 0
		ed.SetVirtualCursor(false)
		ed.KeyMap.InsertNewline = m.compose.KeyMap.InsertNewline
		ed.SetValue(target.Body)
		ed.Focus()
		d.editor = &ed
	case "unsend":
		d.title = "Unsend for everyone in " + d.chat.Name + "?"
		d.prompt = replySnippetText(target.Text)
		d.add("cancel", "Cancel")
		d.add("confirm", "Unsend for everyone")
	case "forward":
		d.title, d.prompt = "Forward a copy", "Find a destination chat"
		d.attachment = item.media
		for _, ch := range m.chats {
			d.choices = append(d.choices, choice{chat: ch, label: destinationLabel(ch)})
		}
	default:
		m.dialog = nil
		return m.runCommand(item.id)
	}
	return m.showDialog(d)
}

func destinationLabel(ch meta.Chat) string {
	mode := "plain"
	if ch.Encrypted {
		mode = "encrypted"
	}
	if ch.Group {
		mode += " group"
	}
	return fmt.Sprintf("[%s] %s", mode, sanitize(ch.Name))
}

func forwardText(msg meta.Message) string {
	body := msg.Body
	if body == "" && len(msg.Media) == 0 && len(msg.Links) == 0 {
		body = msg.Text
	}
	for _, link := range msg.Links {
		if link.URL != "" && !strings.Contains(body, link.URL) {
			body = strings.TrimSpace(body + "\n" + link.URL)
		}
	}
	return body
}

func (m Model) confirmCopy(dest meta.Chat) (Model, tea.Cmd) {
	prev := m.dialog
	d := &dialog{kind: "sendCopy", chat: prev.chat, target: prev.target, dest: dest, attachment: prev.attachment}
	d.title = "Send a copy to " + destinationLabel(dest) + "?"
	d.prompt = replySnippetText(forwardText(d.target))
	if d.attachment != nil {
		d.prompt = mediaLabel(*d.attachment)
	}
	d.add("cancel", "Cancel")
	d.add("confirm", "Send copy to "+destinationLabel(dest))
	return m.showDialog(d)
}

func (m Model) sendCopy() (Model, tea.Cmd) {
	d := m.dialog
	dest := d.dest
	found := false
	for _, ch := range m.chats {
		if ch.ID == dest.ID && ch.Encrypted == dest.Encrypted && ch.Name == dest.Name && ch.Group == dest.Group {
			found = true
			break
		}
	}
	if !found {
		m.dialog = nil
		m.errText = "Destination changed. Select it again."
		return m, nil
	}
	if dest.Encrypted && m.enc != connUp {
		m.errText = "Encrypted chats aren't connected yet"
		return m, nil
	}
	c, ctx := m.client, m.ctx
	if c == nil && (m.sendReplyFn == nil || d.attachment != nil) {
		m.errText = "Messenger isn't connected yet"
		return m, nil
	}
	m.dialog = nil
	var cmd tea.Cmd
	if d.attachment == nil {
		req := m.textSend(dest, forwardText(d.target), meta.Message{})
		req.forward = true
		cmd = m.submit(req)
	} else {
		md := *d.attachment
		cmd = m.submit(outgoing{chat: dest, preview: mediaLabel(md), forward: true, send: func() (meta.Message, error) {
			return c.ForwardMedia(ctx, dest, md)
		}})
	}
	m.notice = "Sending copy to " + sanitize(dest.Name)
	return m, cmd
}

type changedMsg struct {
	change meta.ChangeEvent
	err    error
}

func (m Model) submitChange(unsend bool) (Model, tea.Cmd) {
	d := m.dialog
	ch, target := d.chat, d.target
	current, ok := m.selectedMessage()
	if !ok || current.ID != target.ID || target.ID == "" || current.Unsent || !current.FromMe ||
		current.ChatID != ch.ID || current.Body != target.Body {
		m.errText = "Message changed. Select it again."
		return m, nil
	}
	if m.changing[target.ID] {
		m.errText = "A change to this message is still pending"
		return m, nil
	}
	var text string
	if !unsend {
		text = strings.TrimSpace(d.editor.Value())
		if text == "" {
			m.errText = "Enter text to save the edit"
			return m, nil
		}
		if text == target.Body {
			m.dialog = nil
			return m, nil
		}
	}
	fn, ctx := m.changeFn, m.ctx
	if fn == nil {
		if m.client == nil {
			m.errText = "Messenger isn't connected yet"
			return m, nil
		}
		fn = m.client.ChangeMessage
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.resetVN()
	if unsend {
		m.dialog = nil
	} else {
		d.hint = "Saving… · Esc close"
	}
	m.changing[target.ID] = true
	m.errText, m.notice = "", "Updating message…"
	return m, func() tea.Msg {
		err := fn(ctx, ch, target, text, unsend)
		return changedMsg{meta.ChangeEvent{ChatID: ch.ID, MessageID: target.ID, Text: text, Unsend: unsend}, err}
	}
}

func (m Model) changeResult(msg changedMsg) (Model, tea.Cmd) {
	delete(m.changing, msg.change.MessageID)
	m.notice = ""
	if msg.err != nil {
		if d := m.dialog; d != nil && d.kind == "edit" && d.target.ID == msg.change.MessageID {
			d.hint = "Enter retry · Esc cancel"
		}
		m.errText = "Could not change message: " + msg.err.Error()
		return m, nil
	}
	m.applyChange(msg.change)
	m.notice = "Edit sent"
	if msg.change.Unsend {
		m.notice = "Unsend request sent"
	}
	return m, nil
}

func (m *Model) applyChange(change meta.ChangeEvent) {
	if change.MessageID == "" {
		return
	}
	for id, st := range m.states {
		if change.ChatID != 0 && change.ChatID != id {
			continue
		}
		for i := range st.msgs {
			msg := &st.msgs[i]
			if msg.ID != change.MessageID || msg.Unsent || (change.ChatID == 0 && msg.Encrypted) ||
				(change.SenderID != 0 && msg.SenderID != change.SenderID) {
				continue
			}
			if change.Unsend {
				msg.Body, msg.Text = "[message unsent]", "[message unsent]"
				msg.Unsent, msg.Edited = true, false
				msg.ReplyTo, msg.Reactions = nil, nil
			} else {
				msg.Body, msg.Text, msg.Edited = change.Text, change.Text, true
			}
			msg.Media, msg.Links = nil, nil
			for j := range st.msgs {
				if q := st.msgs[j].ReplyTo; q != nil && q.MessageID == msg.ID {
					updated := *q
					updated.Text = msg.Text
					st.msgs[j].ReplyTo = &updated
				}
			}
			for _, rt := range []*replyTarget{st.draftReply, m.replyTo} {
				if rt != nil && rt.chatID == id && rt.msg.ID == msg.ID {
					rt.msg = *msg
				}
			}
			if change.Unsend {
				if m.replyTo != nil && m.replyTo.msg.Unsent {
					m.clearReply()
				}
				if st.draftReply != nil && st.draftReply.msg.Unsent {
					st.draftReply = nil
				}
				if m.react != nil && m.react.chat.ID == id && m.react.msg.ID == msg.ID {
					m.react = nil
				}
			}
			if d := m.dialog; d != nil && d.chat.ID == id && d.target.ID == msg.ID {
				m.dialog = nil
				m.notice = "Message changed. Select it again."
			}
			if d := m.dialog; d != nil && d.chat.ID == id && (d.kind == "find" || d.kind == "gallery") {
				d.choices = slices.DeleteFunc(d.choices, func(item choice) bool { return item.id == msg.ID })
				d.filter()
			}
			if i == len(st.msgs)-1 {
				for j := range m.chats {
					if m.chats[j].ID == id {
						m.chats[j].Snippet = msg.Text
					}
				}
				m.rebuildRows()
			}
			m.gfx.dirty = true
			return
		}
	}
}
