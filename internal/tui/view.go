package tui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/media"
)

const helpText = `Keys

  Tab / Shift+Tab   move between chat list, messages and compose box
  ?                 show this help (any key closes it)
  q / Ctrl+C        quit (q works when you're not typing)
  mouse wheel       scroll the pane under the pointer
                    (hold Shift to select text with the mouse)

Chat list
  j/k or ↑/↓        move          PgUp/PgDn  page
  Enter             open chat and start typing
  Space             open chat, stay in the list
  Enter on a header collapse/expand that category   h/l  collapse/expand
  /                 filter chats by name (accents optional), Esc clears
  Ctrl+N            load more (older) chats

Messages
  j/k or ↑/↓        scroll        PgUp/PgDn  page   g/G  top/bottom
  scrolling to the top loads older messages
  i or Enter        jump to the compose box

Photos and voice messages (in the messages pane)
  [ / ]             select previous / next photo or voice message
  Enter or o        view the photo full size, or play the voice message
  p or Space        play / stop the selected voice message
  O                 open in your default app (image viewer, player)
  Esc               clear the selection; in the photo view, close it

Sending attachments (any pane, with a chat open)
  Ctrl+F            send a photo: type a path, Tab completes, Enter sends
  /attach <path>    the same, typed in the compose box
  Ctrl+R            record a voice message; Enter sends, Esc discards

Compose box
  Enter             send
  Alt+Enter         new line (Shift+Enter too, where the terminal supports it)
  PgUp/PgDn         scroll messages while typing
  Esc               back to the chat list

Custom categories: edit config.toml in your messenger-tui config folder.`

func (m Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion // mouse wheel scrolling
	v.WindowTitle = "messenger-tui"
	return v
}

func (m Model) render() string {
	if m.width == 0 || m.height == 0 {
		return ""
	}
	if m.width < 50 || m.height < 12 {
		return "Terminal too small for messenger-tui.\nMake it at least 50×12. Press q to quit."
	}
	bodyH := m.bodyHeight()
	side := m.renderSidebar(m.sidebarWidth(), bodyH)
	right := m.renderRight(m.rightWidth(), bodyH)
	sepStyle := m.st.Border
	var b strings.Builder
	for i := 0; i < bodyH; i++ {
		b.WriteString(side[i])
		b.WriteString(sepStyle.Render("│"))
		b.WriteString(right[i])
		b.WriteByte('\n')
	}
	b.WriteString(m.renderStatus(m.width))
	return b.String()
}

func (m Model) renderSidebar(w, h int) []string {
	lines := make([]string, 0, h)
	title := m.st.Title.Render(" Chats")
	if m.focus == focusSidebar {
		title = m.st.FocusBorder.Render("▌") + m.st.Title.Render("Chats")
	}
	if m.filtering {
		lines = append(lines, fit(" "+m.filter.View(), w))
	} else {
		hint := m.st.Dim.Render("/ filter")
		gap := w - ansi.StringWidth(title) - ansi.StringWidth(hint) - 1
		lines = append(lines, fit(title+strings.Repeat(" ", max(gap, 1))+hint, w))
	}
	lines = append(lines, m.st.Border.Render(strings.Repeat("─", w)))

	if len(m.rows) == 0 {
		msg := "  No chats yet"
		if m.client == nil {
			msg = "  Loading…"
		}
		lines = append(lines, fit(m.st.Dim.Render(msg), w))
	}
	for i := m.sideTop; i < len(m.rows) && len(lines) < h; i++ {
		lines = append(lines, m.renderRow(m.rows[i], i == m.sel, w))
	}
	for len(lines) < h {
		lines = append(lines, strings.Repeat(" ", w))
	}
	return lines
}

func (m Model) chatUnread(id int64, chatFlag bool) (count int, dot bool) {
	count = m.unread[id]
	if count > 0 {
		return count, false
	}
	return 0, chatFlag && !m.readHere[id]
}

func (m Model) renderRow(r row, selected bool, w int) string {
	if r.header {
		arrow := "▾"
		if m.collapsed[r.section.Key] {
			arrow = "▸"
		}
		unread := 0
		for _, ch := range r.section.Chats {
			if c, dot := m.chatUnread(ch.ID, ch.Unread); c > 0 || dot {
				unread++
			}
		}
		label := fmt.Sprintf("%s %s (%d)", arrow, r.section.Name, len(r.section.Chats))
		if unread > 0 && m.collapsed[r.section.Key] {
			label += fmt.Sprintf(" • %d unread", unread)
		}
		s := fit(m.st.SectionHeader.Render(label), w)
		if selected {
			s = m.selStyle().Render(ansi.Strip(s))
		}
		return s
	}
	ch := r.chat
	lock := "  "
	if ch.Encrypted {
		lock = "🔒"
	}
	count, dot := m.chatUnread(ch.ID, ch.Unread)
	badge := ""
	switch {
	case count > 0:
		badge = fmt.Sprintf(" %d", count)
	case dot:
		badge = " •"
	}
	marker := "  "
	if ch.ID == m.openID {
		marker = "▶ "
	}
	name := sanitize(ch.Name)
	nameW := w - ansi.StringWidth(marker) - 3 - ansi.StringWidth(badge)
	name = fit(ansi.Truncate(name, max(nameW, 1), "…"), max(nameW, 1))
	if count > 0 || dot {
		name = m.st.Unread.Render(name)
	}
	line := marker + lock + " " + name + m.st.Badge.Render(badge)
	line = fit(line, w)
	if selected {
		return m.selStyle().Render(ansi.Strip(line))
	}
	return line
}

func (m Model) selStyle() interface{ Render(...string) string } {
	if m.focus == focusSidebar {
		return m.st.Selected
	}
	return m.st.SelectedDim
}

func (m Model) renderRight(w, h int) []string {
	lines := make([]string, 0, h)
	if m.fatal != "" {
		lines = append(lines, "")
		for _, l := range strings.Split(ansi.Wrap(m.fatal, max(w-4, 10), ""), "\n") {
			lines = append(lines, fit("  "+m.st.Err.Render(l), w))
		}
		return padLines(lines, w, h)
	}
	if m.showHelp {
		for _, l := range strings.Split(helpText, "\n") {
			lines = append(lines, fit(" "+l, w))
		}
		return padLines(lines, w, h)
	}

	if m.viewer != "" {
		return m.renderViewer(w, h)
	}

	ch, ok := m.openChat()
	if !ok {
		lines = append(lines, fit(m.st.Title.Render(" messenger-tui"), w), m.st.Border.Render(strings.Repeat("─", w)), "")
		hello := "Pick a chat on the left and press Enter. Press ? for keys."
		if m.client == nil {
			hello = "Loading your inbox…"
		} else if m.me.Name != "" {
			hello = "Signed in as " + m.me.Name + ". " + hello
		}
		for _, l := range strings.Split(ansi.Wrap(hello, max(w-4, 10), ""), "\n") {
			lines = append(lines, fit("  "+l, w))
		}
		return padLines(lines, w, h)
	}

	// header
	title := sanitize(ch.Name)
	if ch.Encrypted {
		title += " 🔒"
	}
	kind := "direct chat"
	if ch.Group {
		kind = "group"
	}
	if ch.Encrypted {
		kind += ", end-to-end encrypted"
	}
	prefix := " "
	if m.focus == focusMessages {
		prefix = m.st.FocusBorder.Render("▌")
	}
	hdr := prefix + m.st.Title.Render(title) + "  " + m.st.Dim.Render(kind)
	lines = append(lines, fit(hdr, w), m.st.Border.Render(strings.Repeat("─", w)))

	// messages
	st := m.states[ch.ID]
	msgH := m.msgAreaHeight()
	var body []string
	if st == nil || (!st.loaded && st.loading) || (!st.loaded && len(st.msgs) == 0 && st.err == nil) {
		body = []string{m.st.Dim.Render("  Loading messages…")}
	} else {
		all := m.messageLines(ch, st)
		off := min(st.offset, max(0, len(all)-msgH))
		end := len(all) - off
		start := max(0, end-msgH)
		body = all[start:end]
	}
	for len(body) < msgH {
		body = append([]string{""}, body...)
	}
	for _, l := range body {
		lines = append(lines, fit(" "+l, w))
	}

	// compose
	sepStyle := m.st.Border
	if m.focus == focusCompose {
		sepStyle = m.st.FocusBorder
	}
	lines = append(lines, sepStyle.Render(strings.Repeat("─", w)))
	if m.rec != nil {
		el := media.FormatDuration(time.Since(m.rec.started))
		lines = append(lines, fit(" "+m.st.Err.Render("● Recording")+" "+el+m.st.Dim.Render("   Enter sends · Esc discards"), w))
		return padLines(lines, w, h)
	}
	if m.attaching {
		lines = append(lines, fit(" "+m.attach.View(), w))
		return padLines(lines, w, h)
	}
	for _, l := range strings.Split(m.compose.View(), "\n") {
		if len(lines) >= h {
			break
		}
		lines = append(lines, fit(" "+l, w))
	}
	return padLines(lines, w, h)
}

func padLines(lines []string, w, h int) []string {
	if len(lines) > h {
		lines = lines[:h]
	}
	for len(lines) < h {
		lines = append(lines, strings.Repeat(" ", w))
	}
	return lines
}

func (m Model) connLabel(name string, s connState) string {
	switch s {
	case connUp:
		return m.st.OK.Render("●") + " " + name
	case connDown:
		return m.st.Err.Render("●") + " " + name
	}
	return m.st.Warn.Render("○") + " " + name
}

func (m Model) renderStatus(w int) string {
	left := " " + m.connLabel("Messenger", m.plain) + "  " + m.connLabel("Encrypted", m.enc)
	if m.sending > 0 {
		left += m.st.Dim.Render("  sending…")
	}
	if m.player != nil {
		left += m.st.OK.Render("  ♪ playing")
	}
	mid := ""
	switch {
	case m.errText != "":
		mid = m.st.Err.Render(m.errText)
	case m.phase != "":
		mid = m.st.Warn.Render(m.phase)
	case m.notice != "":
		mid = m.st.Dim.Render(m.notice)
	}
	right := m.st.Dim.Render("? help  q quit ")
	if m.focus == focusCompose {
		right = m.st.Dim.Render("Enter send  Esc back ")
	}
	space := w - ansi.StringWidth(left) - ansi.StringWidth(right) - 2
	if space < 4 {
		return fit(left+"  "+mid, w)
	}
	mid = fit(mid, space)
	return fit(left+"  "+mid+right, w)
}
