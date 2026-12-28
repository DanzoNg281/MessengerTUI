package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/meta"
)

// An attempt captures its original chat and payload, never the live composer.
// Retrying runs the same operation, including file reads and URL downloads.
type outgoing struct {
	chat    meta.Chat
	preview string
	voice   bool
	forward bool
	send    func() (meta.Message, error)
}

type failedSend struct {
	outgoing
	reason string
}

func (m Model) requestQuit() (Model, tea.Cmd) {
	m.confirmQuit = m.sending > 0 || len(m.changing) > 0 || m.compose.Value() != "" || m.replyTo != nil ||
		(m.dialog != nil && m.dialog.editor != nil && m.dialog.editor.Value() != m.dialog.target.Body)
	for _, st := range m.states {
		if st.draft != "" || st.draftReply != nil || len(st.failed) > 0 {
			m.confirmQuit = true
			break
		}
	}
	if m.confirmQuit {
		return m, nil
	}
	return m, m.quit()
}

func (m *Model) submit(req outgoing) tea.Cmd {
	m.sending++
	m.state(req.chat.ID).sending++
	m.errText = ""
	m.notice = ""
	return func() tea.Msg {
		msg, err := req.send()
		return sentMsg{outgoing: req, msg: msg, err: err}
	}
}

func (m *Model) finishSend(result sentMsg) {
	st := m.state(result.chat.ID)
	if result.forward {
		m.notice = "Sent copy to " + sanitize(result.chat.Name)
		if result.err != nil {
			m.errText = "Copy not sent. Open " + sanitize(result.chat.Name) + " to retry"
			m.notice = ""
		}
	}
	m.sending--
	st.sending--
	if result.voice && m.vrec != nil {
		if result.err != nil {
			m.vrec.state = recReview
			m.errText = "Not sent: " + result.err.Error()
			return
		}
		m.vrec = nil
	}
	if result.err != nil {
		st.failed = append(st.failed, failedSend{result.outgoing, result.err.Error()})
		if result.chat.ID == m.openID && len(st.failed) == 1 {
			m.errText = ""
			if m.gfx != nil {
				m.gfx.dirty = true
			}
		}
		return
	}
	st.msgs = mergeMessages(st.msgs, []meta.Message{result.msg})
	st.offset = 0
	m.refreshChats()
}

func (m Model) sendingHere() bool {
	st := m.states[m.openID]
	return st != nil && st.sending > 0
}

func (m Model) failedBarH() int {
	if st := m.states[m.openID]; st != nil && len(st.failed) > 0 {
		return 2
	}
	return 0
}

func (m *Model) handleFailedAction(key string) tea.Cmd {
	ch, ok := m.openChat()
	if !ok || m.failedBarH() == 0 {
		return nil
	}
	st := m.states[ch.ID]
	item := st.failed[0]
	switch key {
	case "f5":
		if ch.Encrypted != item.chat.Encrypted {
			m.errText = "Chat encryption changed. Please send a new message."
			return nil
		}
		if ch.Encrypted && m.enc != connUp {
			m.errText = "Encrypted chats aren't connected yet"
			return nil
		}
	case "f6":
		if len(st.failed) > 1 {
			copy(st.failed, st.failed[1:])
			st.failed[len(st.failed)-1] = item
			m.errText = ""
		}
		return nil
	case "f8":
		m.errText = ""
		m.notice = "Discarded unsent message"
	default:
		return nil
	}
	// Remove before scheduling a retry so the same item cannot be sent twice.
	st.failed[0] = failedSend{}
	st.failed = st.failed[1:]
	if len(st.failed) == 0 && m.gfx != nil {
		m.gfx.dirty = true
	}
	if key == "f5" {
		return m.submit(item.outgoing)
	}
	return nil
}

func (m Model) failedActions() []attachSeg {
	actions := []attachSeg{{m.st.Key.Render(" F5 Retry "), "f5"}}
	if len(m.states[m.openID].failed) > 1 {
		actions = append(actions, attachSeg{m.st.Key.Render(" F6 Next "), "f6"})
	}
	return append(actions, attachSeg{m.st.Key.Render(" F8 Discard "), "f8"})
}

func (m Model) failedActionAt(x int) string {
	if x < 0 || x >= m.contentWidth() {
		return ""
	}
	for _, a := range m.failedActions() {
		x -= ansi.StringWidth(a.text)
		if x < 0 {
			return a.action
		}
	}
	return ""
}

func (m Model) renderFailedBar() (string, string) {
	items := m.states[m.openID].failed
	label := "Not sent"
	if len(items) > 1 {
		label += fmt.Sprintf(" (%d)", len(items))
	}
	preview := sanitize(strings.Join(strings.Fields(items[0].preview), " "))
	var actions strings.Builder
	for _, a := range m.failedActions() {
		actions.WriteString(a.text)
	}
	return m.st.Err.Render(label) + "  " + preview, actions.String()
}
