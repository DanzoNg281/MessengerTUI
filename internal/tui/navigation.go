package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"os/exec"
	"regexp"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/meta"
)

func (st *chatState) locateUnread() {
	if st.unreadCount == 0 {
		return
	}
	n := st.unreadCount
	for i := len(st.msgs) - 1; i >= 0; i-- {
		if !st.msgs[i].FromMe {
			st.firstUnread = messageKey(st.msgs[i])
			n--
			if n == 0 {
				st.unreadCount = 0
				return
			}
		}
	}
}

func (m *Model) readOpen(explicit bool) tea.Cmd {
	ch, ok := m.openChat()
	if !ok || (!explicit && (m.cfg.ManualRead || m.blurred)) {
		return nil
	}
	if n, dot := m.chatUnread(ch); !explicit && n == 0 && !dot {
		return nil
	}
	cmd := m.sendReceipt(ch, true)
	if explicit {
		if cmd == nil {
			if m.markingRead[ch.ID] {
				m.notice = "Read receipt already pending"
			} else {
				m.errText = "Can't mark this chat read while disconnected"
			}
			return nil
		}
		previousCount := m.unread[ch.ID]
		previousRead := m.readHere[ch.ID]
		sendReceipt := cmd
		cmd = func() tea.Msg {
			result := sendReceipt().(markedReadMsg)
			result.restoreUnread = !previousRead
			result.previousCount = previousCount
			result.explicit = true
			return result
		}
	}
	m.unread[ch.ID] = 0
	m.readHere[ch.ID] = true
	m.rebuildRows()
	return cmd
}

func (m *Model) showSidebar() {
	if m.sidebarHidden {
		m.sidebarHidden = false
		m.layout()
		m.gfx.dirty = true
	}
}

func (m *Model) navigate(action string) tea.Cmd {
	m.errText, m.notice = "", ""
	switch action {
	case "unread":
		m.exitFilter()
		m.unreadOnly = !m.unreadOnly
		m.rebuildRows()
		if len(m.rows) > 1 {
			m.sel = 1
			m.clampSidebar()
		}
		return m.setFocus(focusSidebar)
	case "sidebar":
		if m.sidebarHidden {
			m.showSidebar()
		} else if m.openID != 0 {
			m.exitFilter()
			if m.focus == focusSidebar {
				m.setFocus(focusMessages)
			}
			m.sidebarHidden = true
			m.layout()
			m.gfx.dirty = true
		}
		return nil
	case "prev_unread", "next_unread":
		if m.vrec != nil || m.gif != nil || m.picker != nil || m.react != nil || m.viewer != "" {
			m.errText = "Close the current viewer or popup before switching chats"
			return nil
		}
		m.exitFilter()
		m.showHelp, m.showManual = false, false
		start, step := -1, 1
		if action == "prev_unread" {
			start, step = 0, -1
		}
		for i, ch := range m.chats {
			if ch.ID == m.openID {
				start = i
			}
		}
		n := len(m.chats)
		for i := 1; i <= n; i++ {
			ch := m.chats[(start+step*i+n)%n]
			count, dot := m.chatUnread(ch)
			if ch.ID == m.openID || (count == 0 && !dot) {
				continue
			}
			cmd := m.activate(ch)
			for j, r := range m.rows {
				if !r.header && r.chat.ID == ch.ID {
					m.sel = j
					m.clampSidebar()
					break
				}
			}
			return tea.Batch(cmd, m.setFocus(focusMessages))
		}
		m.notice = "No other unread chats"
		return nil
	}
	ch, ok := m.openChat()
	if !ok {
		m.errText = "Open a chat first"
		return nil
	}
	switch action {
	case "mark_read":
		return m.readOpen(true)
	case "first_unread":
		st := m.state(ch.ID)
		for i, msg := range st.msgs {
			if messageKey(msg) == st.firstUnread {
				m.selMsg, m.selAtt = st.firstUnread, ""
				m.scrollToMessage(i)
				return m.setFocus(focusMessages)
			}
		}
		m.notice = "No unread messages loaded"
	case "pin", "mute":
		key, current := "pinned", &m.cfg.Pinned
		if action == "mute" {
			key, current = "muted", &m.cfg.Muted
		}
		ids := slices.Clone(*current)
		if slices.Contains(ids, ch.ID) {
			ids = slices.DeleteFunc(ids, func(id int64) bool { return id == ch.ID })
		} else {
			ids = append(ids, ch.ID)
		}
		if m.savePreference(key, ids) {
			*current = ids
			m.rebuildRows()
			m.notice = fmt.Sprintf("%s: %s", key, onOff(slices.Contains(ids, ch.ID)))
		}
	}
	return nil
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func (m *Model) savePreference(key string, value any) bool {
	if m.cfgPath == "" {
		return true
	}
	// These preferences are booleans, numeric arrays or fixed ASCII labels.
	raw, err := json.Marshal(value)
	if err == nil {
		re := regexp.MustCompile(`(?m)^[ \t]*#?[ \t]*` + regexp.QuoteMeta(key) + `[ \t]*=.*$`)
		err = saveSetting(m.cfgPath, key, string(raw), re)
	}
	if err != nil {
		m.errText = "Could not save settings: " + err.Error()
		return false
	}
	return true
}

type notificationErr struct{}

func (m Model) notificationText(msg meta.Message) (string, string) {
	title, body := "Messenger", "New message"
	if m.cfg.Notifications == "sender" || m.cfg.Notifications == "preview" {
		title = replySenderLabel(false, msg.SenderName)
	}
	if m.cfg.Notifications == "preview" {
		body = ansi.Truncate(replySnippetText(msg.Text), 120, "…")
	}
	return title, body
}

func (m Model) notify(msg meta.Message) tea.Cmd {
	if m.cfg.Notifications == "" || m.cfg.Notifications == "off" || slices.Contains(m.cfg.Muted, msg.ChatID) || msg.FromMe {
		return nil
	}
	title, body := m.notificationText(msg)
	parent := m.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(parent, 4*time.Second)
		defer cancel()
		if exec.CommandContext(ctx, "notify-send", "-a", "messenger-tui", "--", html.EscapeString(title), html.EscapeString(body)).Run() != nil {
			return notificationErr{}
		}
		return nil
	}
}
