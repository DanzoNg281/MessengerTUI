package tui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/termimg"
)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func (m Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion // mouse wheel scrolling
	v.WindowTitle = "messenger-tui"
	return v
}

// --- layout ---

func (m Model) sidebarWidth() int {
	if m.width < 90 {
		return min(max(m.width*34/100, 24), 32)
	}
	return min(max(m.width*28/100, 30), 42)
}

func (m Model) rightWidth() int   { return max(m.width-m.sidebarWidth(), 0) }
func (m Model) contentWidth() int { return max(m.rightWidth()-4, 8) }
func (m Model) bodyHeight() int   { return max(m.height-2, 0) } // minus title and status bars

func (m Model) composeH() int {
	if m.height >= 28 {
		return 3
	}
	return 2
}

// msgAreaHeight is the number of message lines inside the chat pane.
func (m Model) msgAreaHeight() int {
	return max(m.bodyHeight()-2-1-m.composeH()-1, 1) // borders, divider, compose, attach bar
}

// sidebarRowsHeight is the number of lines available for chat rows.
func (m Model) sidebarRowsHeight() int { return max(m.bodyHeight()-3, 1) }

// msgOriginRow/Col are the 1-based screen position of the message area.
func (m Model) msgOriginRow() int { return 3 }
func (m Model) msgOriginCol() int { return m.sidebarWidth() + 3 }

func rowLines(r row) int {
	if r.header {
		return 1
	}
	return 2
}

func (m *Model) layout() {
	m.compose.SetWidth(max(m.contentWidth(), 10))
	m.compose.SetHeight(m.composeH())
	m.filter.SetWidth(max(m.sidebarWidth()-8, 5))
	m.clampSidebar()
}

// --- render ---

func (m Model) render() string {
	if m.width == 0 || m.height == 0 {
		return ""
	}
	if m.width < 60 || m.height < 16 {
		return "messenger-tui needs at least 60×16 cells.\nMake the window bigger, or press q to quit."
	}
	lines := []string{m.renderTitleBar()}
	side := m.renderSidebar(m.sidebarWidth(), m.bodyHeight())
	right := m.renderRight(m.rightWidth(), m.bodyHeight())
	for i := 0; i < m.bodyHeight(); i++ {
		lines = append(lines, side[i]+right[i])
	}
	lines = append(lines, m.renderStatus(m.width))

	if pop, w, h := m.popup(); pop != nil {
		x := max((m.width-w)/2, 0)
		y := max((m.height-h)/2, 1)
		lines = overlay(lines, pop, x, y)
	}
	return strings.Join(lines, "\n")
}

func (m Model) renderTitleBar() string {
	bar := m.st.TitleBar
	seg := func(s lipgloss.Style, t string) string { return s.Inherit(bar).Render(t) }
	left := seg(bar.Bold(true), " 💬 messenger-tui ")
	if m.me.Name != "" {
		left += seg(bar, " "+m.me.Name+" ")
	}
	dot := func(name string, s connState) string {
		switch s {
		case connUp:
			return seg(m.st.OK.Background(bar.GetBackground()), "●") + seg(bar, " "+name+"  ")
		case connDown:
			return seg(m.st.Err.Background(bar.GetBackground()), "●") + seg(bar, " "+name+"  ")
		}
		return seg(bar, spinnerFrames[m.spin%len(spinnerFrames)]+" "+name+"  ")
	}
	right := dot("Messenger", m.plain) + dot("Encrypted", m.enc)
	gap := m.width - ansi.StringWidth(left) - ansi.StringWidth(right)
	if gap < 1 {
		return fit(left, m.width)
	}
	return left + bar.Render(strings.Repeat(" ", gap)) + right
}

func (m Model) borderStyle(focused bool) lipgloss.Style {
	if focused {
		return m.st.FocusBorder
	}
	return m.st.Border
}

// frameTop draws "╭─ title ───╮" of width w.
func (m Model) frameTop(title string, w int, focused bool) string {
	bs := m.borderStyle(focused)
	inner := w - 2
	if title == "" {
		return bs.Render("╭" + strings.Repeat("─", inner) + "╮")
	}
	t := ansi.Truncate(" "+title+" ", max(inner-2, 1), "…")
	return bs.Render("╭─") + t + bs.Render(strings.Repeat("─", max(0, inner-1-ansi.StringWidth(t)))+"╮")
}

func (m Model) frameMid(content string, w int, focused bool) string {
	bs := m.borderStyle(focused)
	return bs.Render("│") + " " + fit(content, w-4) + " " + bs.Render("│")
}

func (m Model) frameDivider(title string, w int, focused bool) string {
	bs := m.borderStyle(focused)
	inner := w - 2
	if title == "" {
		return bs.Render("├" + strings.Repeat("─", inner) + "┤")
	}
	t := ansi.Truncate(" "+title+" ", max(inner-2, 1), "…")
	return bs.Render("├─") + t + bs.Render(strings.Repeat("─", max(0, inner-1-ansi.StringWidth(t)))+"┤")
}

func (m Model) frameBottom(w int, focused bool) string {
	return m.borderStyle(focused).Render("╰" + strings.Repeat("─", w-2) + "╯")
}

func (m Model) renderSidebar(w, h int) []string {
	focused := m.focus == focusSidebar && !m.overlayOpen()
	lines := []string{m.frameTop(m.st.Title.Render("Chats"), w, focused)}
	inner := w - 4
	if m.filtering {
		lines = append(lines, m.frameMid(m.filter.View(), w, focused))
	} else {
		lines = append(lines, m.frameMid(m.st.Dim.Render("🔍 Search chats")+fitRight(m.st.Key.Render(" / "), max(inner-16, 3)), w, focused))
	}
	rowsH := h - 3
	var body []string
	if len(m.rows) == 0 {
		msg := "No chats yet"
		if m.client == nil {
			msg = spinnerFrames[m.spin%len(spinnerFrames)] + " Loading your chats…"
		}
		body = append(body, "", m.st.Dim.Render(msg))
	}
	for i := m.sideTop; i < len(m.rows) && len(body) < rowsH; i++ {
		body = append(body, m.renderRow(m.rows[i], i == m.sel, inner)...)
	}
	for len(body) < rowsH {
		body = append(body, "")
	}
	for _, l := range body[:rowsH] {
		lines = append(lines, m.frameMid(l, w, focused))
	}
	lines = append(lines, m.frameBottom(w, focused))
	return lines
}

func (m Model) chatUnread(id int64, chatFlag bool) (count int, dot bool) {
	count = m.unread[id]
	if count > 0 {
		return count, false
	}
	return 0, chatFlag && !m.readHere[id]
}

func (m Model) renderRow(r row, selected bool, w int) []string {
	selBg := m.st.Selected
	if m.focus != focusSidebar {
		selBg = m.st.SelectedDim
	}
	seg := func(s lipgloss.Style, t string) string {
		if selected {
			s = s.Background(selBg.GetBackground())
			if m.st.mono {
				s = s.Reverse(true)
			}
		}
		return s.Render(t)
	}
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
		label := fmt.Sprintf("%s %s  %d", arrow, strings.ToUpper(r.section.Name), len(r.section.Chats))
		if unread > 0 && m.collapsed[r.section.Key] {
			label += fmt.Sprintf(" · %d new", unread)
		}
		return []string{seg(m.st.SectionHeader, fit(label, w))}
	}
	ch := r.chat
	count, dot := m.chatUnread(ch.ID, ch.Unread)
	isUnread := count > 0 || dot
	timeText := RelTime(ch.LastActivity, time.Now())
	if timeText == "Yesterday" {
		timeText = "Yday"
	}
	nameStyle := m.st.Title.UnsetBold()
	if isUnread {
		nameStyle = m.st.Unread
	}
	if ch.ID == m.openID {
		nameStyle = nameStyle.Foreground(m.st.FocusBorder.GetForeground())
	}
	avatar := m.st.Avatar(ch.ID, ch.Name, ch.Group)
	if selected && !m.st.mono {
		avatar = m.st.Avatar(ch.ID, ch.Name, ch.Group) // keeps its colors on the highlight
	}
	nameW := w - 5 - ansi.StringWidth(timeText) - 1
	line1 := avatar + seg(lipgloss.NewStyle(), " ") +
		seg(nameStyle, fit(ansi.Truncate(sanitize(ch.Name), max(nameW, 1), "…"), max(nameW, 1))) +
		seg(lipgloss.NewStyle(), " ") + seg(m.st.Time, timeText)

	preview := sanitize(strings.Join(strings.Fields(ch.Snippet), " "))
	if preview == "" && ch.Encrypted {
		preview = "end-to-end encrypted"
	}
	if t, ok := m.typing[ch.ID]; ok && time.Now().Before(t.until) {
		preview = "typing…"
	}
	lock := ""
	if ch.Encrypted {
		lock = "🔒 "
	}
	badge := ""
	switch {
	case count > 0:
		badge = fmt.Sprintf(" %d ", min(count, 99))
	case dot:
		badge = " ● "
	}
	prevStyle := m.st.Dim
	if isUnread {
		prevStyle = m.st.Unread.UnsetBold()
	}
	prevW := w - 5 - ansi.StringWidth(lock) - ansi.StringWidth(badge)
	line2 := seg(lipgloss.NewStyle(), "     "+lock) +
		seg(prevStyle, fit(ansi.Truncate(preview, max(prevW, 1), "…"), max(prevW, 1)))
	if badge != "" {
		if dot {
			line2 += seg(m.st.FocusBorder, badge)
		} else {
			line2 += m.st.Badge.Render(badge)
		}
	}
	return []string{fit(line1, w), fit(line2, w)}
}

func (m Model) renderRight(w, h int) []string {
	chatFocused := (m.focus == focusMessages || m.focus == focusCompose) && !m.overlayOpen()
	cw := w - 4
	area := h - 2 // inside the frame
	var lines []string
	frame := func(title string, body []string) []string {
		out := []string{m.frameTop(title, w, chatFocused)}
		for i := 0; i < area; i++ {
			l := ""
			if i < len(body) {
				l = body[i]
			}
			out = append(out, m.frameMid(l, w, chatFocused))
		}
		return append(out, m.frameBottom(w, chatFocused))
	}

	switch {
	case m.fatal != "":
		body := []string{""}
		for _, l := range strings.Split(ansi.Wrap(m.fatal, max(cw-2, 10), ""), "\n") {
			body = append(body, m.st.Err.Render(l))
		}
		return frame(m.st.Err.Render("Can't continue"), body)
	case m.showHelp:
		return frame(m.st.Title.Render("Keyboard shortcuts")+m.st.Dim.Render(" · j/k scroll · Esc close"), scrollText(m.helpLines(cw), m.docTop, area))
	case m.showManual:
		return frame(m.st.Title.Render("Manual")+m.st.Dim.Render(" · j/k scroll · Esc close"), scrollText(m.manualLines(cw), m.docTop, area))
	case m.viewer != "":
		return frame(m.st.Title.Render("Photo")+m.st.Dim.Render(" · Esc close · O open in image viewer"), m.viewerBody(cw, area))
	}

	ch, ok := m.openChat()
	if !ok {
		return frame("", m.welcome(cw, area))
	}

	// header in the top border
	title := m.st.Title.Render(sanitize(ch.Name))
	var info []string
	if ch.Group {
		info = append(info, "group")
	} else {
		info = append(info, "direct")
	}
	if ch.Encrypted {
		info = append(info, "🔒 end-to-end encrypted")
	}
	header := m.st.Avatar(ch.ID, ch.Name, ch.Group) + " " + title + m.st.Dim.Render("  "+strings.Join(info, " · "))

	msgFocus := m.focus == focusMessages && !m.overlayOpen()
	lines = append(lines, m.frameTop(header, w, msgFocus || chatFocused))

	st := m.states[ch.ID]
	msgH := m.msgAreaHeight()
	var body []string
	if st == nil || (!st.loaded && st.loading) || (!st.loaded && len(st.msgs) == 0 && st.err == nil) {
		body = []string{"", m.st.Dim.Render(spinnerFrames[m.spin%len(spinnerFrames)] + " Loading messages…")}
		for len(body) < msgH {
			body = append(body, "")
		}
	} else {
		all := m.messageLines(ch, st)
		off := min(st.offset, max(0, len(all)-msgH))
		end := len(all) - off
		start := max(0, end-msgH)
		body = all[start:end]
		for len(body) < msgH {
			body = append([]string{""}, body...)
		}
	}
	for _, l := range body {
		lines = append(lines, m.frameMid(l, w, chatFocused))
	}

	// divider: typing indicator or scroll position
	div := ""
	if t, ok := m.typing[ch.ID]; ok && time.Now().Before(t.until) {
		div = m.st.Accent.Render(t.name + " is typing" + strings.Repeat(".", 1+m.spin%3))
	} else if st != nil && st.offset > 0 {
		div = m.st.Dim.Render("↓ newer messages below · End jumps there")
	}
	lines = append(lines, m.frameDivider(div, w, chatFocused))

	// compose
	cl := strings.Split(m.compose.View(), "\n")
	for i := 0; i < m.composeH(); i++ {
		l := ""
		if i < len(cl) {
			l = cl[i]
		}
		lines = append(lines, m.frameMid(l, w, chatFocused))
	}
	plus := m.st.Accent.Render("＋") + m.st.Dim.Render(" ") + m.st.Key.Render(" ^Space ") +
		m.st.Dim.Render(" a 📷 photo · r 🎤 voice · g 🎞 GIF · f 📎 file")
	if m.sending > 0 {
		plus = m.st.Dim.Render(spinnerFrames[m.spin%len(spinnerFrames)] + " sending…")
	}
	lines = append(lines, m.frameMid(plus, w, chatFocused))
	lines = append(lines, m.frameBottom(w, chatFocused))
	return padLines(lines, w, h)
}

func (m Model) welcome(cw, h int) []string {
	art := []string{
		"",
		m.st.Accent.Render("   ╭───────────╮"),
		m.st.Accent.Render("   │  ") + m.st.FocusBorder.Render("•  •  •") + m.st.Accent.Render("  │"),
		m.st.Accent.Render("   ╰──╮ ╭──────╯"),
		m.st.Accent.Render("      ╰─╯"),
		"",
		"   " + m.st.Title.Render("messenger-tui"),
	}
	msg := "Pick a chat on the left and press Enter."
	if m.client == nil {
		msg = spinnerFrames[m.spin%len(spinnerFrames)] + " Loading your inbox…"
	} else if m.me.Name != "" {
		msg = "Hi " + m.me.Name + "! " + msg
	}
	art = append(art, "", "   "+msg, "",
		"   "+m.st.Key.Render(" ^Space ")+m.st.Dim.Render(" commands   ")+m.st.Key.Render(" ? ")+m.st.Dim.Render(" shortcuts   ")+m.st.Key.Render(" Tab ")+m.st.Dim.Render(" switch pane"))
	return art
}

func scrollText(lines []string, top, h int) []string {
	top = min(max(top, 0), max(len(lines)-h, 0))
	end := min(top+h, len(lines))
	return lines[top:end]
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

func (m Model) renderStatus(w int) string {
	left := " "
	switch {
	case m.errText != "":
		left += m.st.Err.Render("✕ " + m.errText)
	case m.phase != "":
		left += m.st.Warn.Render(spinnerFrames[m.spin%len(spinnerFrames)] + " " + m.phase)
	case m.player != nil:
		left += m.st.OK.Render("♪ playing voice message · p stops")
	case m.notice != "":
		left += m.st.Dim.Render(m.notice)
	}
	k := func(key, label string) string { return m.st.Key.Render(" "+key+" ") + m.st.Dim.Render(" "+label+"  ") }
	right := k("^Space", "commands") + k("?", "keys")
	switch {
	case m.focus == focusCompose && !m.overlayOpen():
		right = k("Enter", "send") + k("Alt+Enter", "new line") + k("^Space", "commands")
	case m.focus == focusMessages && !m.overlayOpen():
		right = k("[ ]", "select") + k("y", "copy") + k("o", "open") + k("^Space", "commands")
	}
	space := w - ansi.StringWidth(right)
	if space < 10 {
		return fit(left, w)
	}
	return fit(left, space) + right
}

// --- shortcuts sheet and manual ---

func (m Model) helpLines(w int) []string {
	k := func(key string) string { return m.st.Key.Render(" " + key + " ") }
	sec := func(t string) string { return m.st.Accent.Render(t) }
	rows := []struct{ key, what string }{}
	var out []string
	add := func(title string, items ...string) {
		out = append(out, "", sec(title))
		for i := 0; i+1 < len(items); i += 2 {
			out = append(out, "  "+fit(k(items[i]), 16)+" "+items[i+1])
		}
	}
	_ = rows
	add("Anywhere",
		"Ctrl+Space", "command palette (then a single key, see below)",
		"Tab / S-Tab", "move between chat list, messages and compose box",
		"?", "this sheet (when not typing)",
		"q / Ctrl+C", "quit (q only when not typing)",
		"wheel", "scroll the pane under the mouse; Shift+drag selects text")
	add("Ctrl+Space then…",
		"a", "send a photo",
		"r", "record a voice message",
		"g", "send a GIF",
		"f", "send a file",
		"/", "search chats",
		"c", "copy the selected message",
		"o", "view / play the selected attachment",
		"n", "load more chats",
		"t", "switch theme",
		"i", "change how images are drawn",
		"?  m", "shortcuts · manual",
		"R", "reload config.toml",
		"Tab", "type to search all commands")
	add("Chat list",
		"j k ↑ ↓", "move",
		"Enter", "open chat and start typing",
		"Space", "open chat, stay in the list",
		"h l", "collapse / expand a category",
		"/", "filter by name (accents optional)",
		"Ctrl+N", "load more chats")
	add("Messages",
		"j k PgUp PgDn", "scroll (the top loads older messages)",
		"g G", "oldest / newest",
		"[ ]", "select previous / next message",
		"{ }", "jump to previous / next photo or voice message",
		"y", "copy the selected message",
		"Enter o", "view photo / play voice message",
		"p", "play / stop voice message",
		"O", "open attachment in your default app",
		"i", "start typing")
	add("Compose box",
		"Enter", "send",
		"Alt+Enter", "new line (Shift+Enter in terminals that support it)",
		"PgUp PgDn", "scroll messages while typing",
		"Esc", "back to the chat list")
	return out
}

func (m Model) manualLines(w int) []string {
	text := manualText
	var out []string
	for _, para := range strings.Split(text, "\n") {
		if strings.HasPrefix(para, "# ") {
			out = append(out, "", m.st.Accent.Render(strings.TrimPrefix(para, "# ")))
			continue
		}
		if para == "" {
			out = append(out, "")
			continue
		}
		indent := ""
		if strings.HasPrefix(para, "  ") {
			indent = "  "
		}
		for _, l := range strings.Split(ansi.Wrap(strings.TrimSpace(para), max(w-2-len(indent), 10), ""), "\n") {
			out = append(out, " "+indent+l)
		}
	}
	return out
}

const manualText = `# Getting started
Run "messenger-tui login" once to sign in through a browser window, then "messenger-tui" to open the app. Chats are grouped in the sidebar: Recent, your own categories, People and Groups. 🔒 marks end-to-end encrypted chats, a blue badge counts new messages.

# Sending
Type in the compose box and press Enter. Alt+Enter adds a new line. Press Ctrl+Space and then a for a photo, g for a GIF, f for a file or r for a voice message. The file browser shows a preview of the highlighted picture; type to filter, Backspace or ← goes up a folder, Tab or : lets you type a path (or paste a GIF link).

# Voice messages
Ctrl+Space r starts recording with a live level meter. Press Enter (or Space) to stop, then p to listen, Enter to send, r to record again or Esc to throw it away. Clips are sent as AAC audio, the format Messenger's apps use. Real-time voice or video calls aren't supported.

# Photos and attachments
Photos and stickers are drawn inline. Select a message with [ and ] (or jump between attachments with { and }), then press Enter to view a photo full size or play a voice message, and O to open it in your default app. Downloads are cached in ~/.cache/messenger-tui/media.

# How images are drawn
At start-up messenger-tui asks the terminal what it supports: the kitty graphics protocol (Konsole, kitty, WezTerm, Ghostty), sixel (foot, VS Code with images enabled) or coloured half-block characters (everywhere, including tmux). Ctrl+Space i cycles through the methods; set MESSENGER_TUI_IMAGES=kitty|sixel|blocks|off to force one. "messenger-tui imgtest photo.jpg" shows a test picture.

# Encrypted chats
Messenger encrypts personal chats. messenger-tui is registered as one of your devices and decrypts messages on this computer. Older encrypted messages live in Messenger's encrypted backup: quit and run "messenger-tui restore-history" once with your 6-digit PIN to see them.

# Config file
~/.config/messenger-tui/config.toml (created on first run with examples):
  theme = "messenger"      (or "light", "dracula"; Ctrl+Space t switches and saves it)
  recent_count = 10        (chats in the Recent section, 0 hides it)
  [[category]] name = "Family" chats = ["Mom", "100001234567890"]
Ctrl+Space R reloads the file without restarting.

# Copying text
Select a message with [ ] and press y (or Ctrl+Space c) to copy its full text. With the mouse, hold Shift while dragging, then Ctrl+Shift+C.

# Troubleshooting
Session expired: quit and run "messenger-tui login".
Pictures look broken: Ctrl+Space i, or start with MESSENGER_TUI_IMAGES=blocks.
No sound: install mpv or ffmpeg (ffplay). Recording needs pw-record, parecord or arecord plus ffmpeg.
Colours look wrong: try another theme (Ctrl+Space t). NO_COLOR=1 turns colours off.
Debug logs: MESSENGER_TUI_DEBUG=1 writes ~/.config/messenger-tui/debug.log.`

// --- popups ---

func (m Model) overlayOpen() bool {
	return m.pal != nil || m.picker != nil || m.vrec != nil || m.showHelp || m.showManual || m.viewer != ""
}

// popup returns a floating box to draw over the screen, if any.
func (m Model) popup() ([]string, int, int) {
	switch {
	case m.pal != nil:
		return m.renderPalette()
	case m.picker != nil:
		return m.renderPicker()
	case m.vrec != nil:
		return m.renderRecorder()
	}
	return nil, 0, 0
}

func (m Model) renderPalette() ([]string, int, int) {
	w := min(64, m.width-4)
	items := m.pal.items()
	h := min(len(items)+5, m.height-2)
	var body []string
	prompt := m.st.Dim.Render("press a key, or Tab to search")
	if m.pal.searching || m.pal.query != "" {
		prompt = m.st.FocusBorder.Render("› ") + m.pal.query + m.st.FocusBorder.Render("▏")
	}
	body = append(body, " "+prompt, m.st.Border.Render(" "+strings.Repeat("─", w-4)))
	for i, c := range items {
		if len(body) >= h-2 {
			break
		}
		keyLabel := "   "
		if c.Key != "" {
			keyLabel = m.st.Key.Render(" " + c.Key + " ")
		}
		line := " " + keyLabel + "  " + c.Title
		if c.Hint != "" {
			line += m.st.Dim.Render("  " + c.Hint)
		}
		if i == m.pal.sel {
			line = m.st.Selected.Render(fit(ansi.Strip(line), w-2))
		}
		body = append(body, line)
	}
	return box(m.st.Accent.Render("⌘ Commands")+m.st.Dim.Render(" · Ctrl+Space"), body, w, h, m.st, true), w, h
}

func (m Model) renderPicker() ([]string, int, int) {
	p := m.picker
	w := min(96, m.width-4)
	h := min(26, m.height-2)
	listW := w - 2
	showPreview := p.kind != pickFile && w >= 70
	if showPreview {
		listW = (w - 2) * 5 / 9
	}
	rows := h - 4
	var left []string
	if p.typing {
		label := "Path"
		if p.kind == pickGIF {
			label = "Path or GIF link"
		}
		left = append(left, " "+label+": "+p.input+m.st.FocusBorder.Render("▏"))
		if len(p.complete) > 1 {
			left = append(left, m.st.Dim.Render(" "+strings.Join(p.complete, "  ")))
		}
	} else {
		loc := strings.Replace(p.dir, homeDir(), "~", 1)
		filterText := ""
		if p.filter != "" {
			filterText = m.st.FocusBorder.Render("  filter: ") + p.filter
		}
		left = append(left, " 📁 "+m.st.Title.Render(ansi.TruncateLeft(loc, max(0, ansi.StringWidth(loc)-(listW-8)), "…"))+filterText)
		v := p.visible()
		top := p.top
		if p.sel < top {
			top = p.sel
		}
		if p.sel >= top+rows-1 {
			top = p.sel - rows + 2
		}
		if len(v) == 0 {
			left = append(left, m.st.Dim.Render("  (nothing here)"))
		}
		for i := max(top, 0); i < len(v) && len(left) < rows; i++ {
			e := v[i]
			icon := "📄 "
			switch {
			case e.dir:
				icon = "📁 "
			case e.isImg:
				icon = "🖼  "
			}
			size := ""
			if !e.dir {
				size = humanSize(e.size)
			}
			nameW := listW - 6 - len(size)
			line := " " + icon + fit(ansi.Truncate(e.name, max(nameW, 1), "…"), max(nameW, 1)) + m.st.Dim.Render(size) + " "
			if i == p.sel {
				line = m.st.Selected.Render(fit(ansi.Strip(line), listW))
			}
			left = append(left, line)
		}
	}
	if p.err != "" {
		left = append(left, m.st.Err.Render(" "+p.err))
	}
	for len(left) < rows {
		left = append(left, "")
	}
	body := make([]string, 0, rows+2)
	var right []string
	if showPreview {
		right = m.pickerPreview(w-2-listW-2, rows)
	}
	for i := 0; i < rows; i++ {
		l := fit(left[i], listW)
		if showPreview {
			r := ""
			if i < len(right) {
				r = right[i]
			}
			l += m.st.Border.Render("│") + " " + r
		}
		body = append(body, l)
	}
	help := " ↑↓ move · Enter choose · ← up · type to filter · Tab path"
	if p.kind == pickGIF {
		help += "/link"
	}
	body = append(body, m.st.Border.Render(" "+strings.Repeat("─", w-4)), m.st.Dim.Render(help+" · Esc cancel"))
	return box(m.st.Accent.Render(p.kind.title()), body, w, h, m.st, true), w, h
}

func (m Model) pickerPreview(w, h int) []string {
	path := m.picker.currentPath()
	if path == "" || !photoExts[strings.ToLower(filepathExt(path))] {
		return []string{"", m.st.Dim.Render("  no preview")}
	}
	e := m.gfx.previews[path]
	if e == nil || e.img == nil {
		if e != nil && e.err != nil {
			return []string{"", m.st.Err.Render("  can't preview")}
		}
		return []string{"", m.st.Dim.Render("  " + spinnerFrames[m.spin%len(spinnerFrames)] + " preview…")}
	}
	b := e.img.Bounds()
	cols, rows := termimg.Fit(b.Dx(), b.Dy(), w-1, h-2, m.gfx.caps.CellW, m.gfx.caps.CellH)
	out := termimg.HalfBlocks(e.img, cols, rows)
	return append(out, m.st.Dim.Render(fmt.Sprintf("%d×%d", b.Dx(), b.Dy())))
}

func (m Model) renderRecorder() ([]string, int, int) {
	r := m.vrec
	w := min(60, m.width-4)
	h := 10
	meterW := w - 6
	var body []string
	switch r.state {
	case recRecording:
		el := time.Since(r.started)
		dot := "●"
		if m.spin%10 >= 5 {
			dot = "○"
		}
		body = append(body, "", "  "+m.st.Err.Render(dot+" Recording")+"  "+m.st.Title.Render(fmtDur(el)))
		level := 0.0
		if len(r.levels) > 0 {
			level = r.levels[len(r.levels)-1]
		}
		filled := int(level * float64(meterW))
		body = append(body, "  "+m.st.OK.Render(strings.Repeat("█", filled))+m.st.Border.Render(strings.Repeat("░", meterW-filled)))
		body = append(body, "  "+m.st.Accent.Render(levelBars(r.levels, meterW)))
		body = append(body, "", m.st.Dim.Render("  Enter/Space stop · Esc discard"))
	case recReview:
		body = append(body, "", "  "+m.st.Title.Render("🎤 Voice message")+"  "+fmtDur(r.dur))
		body = append(body, "  "+m.st.Accent.Render(levelBars(r.levels, meterW)))
		play := "p listen"
		if r.playing {
			play = "p stop"
		}
		body = append(body, "", "  "+m.st.Key.Render(" Enter ")+" send   "+m.st.Key.Render(" p ")+" "+strings.TrimPrefix(play, "p ")+"   "+m.st.Key.Render(" r ")+" re-record   "+m.st.Key.Render(" Esc ")+" discard")
	case recSending:
		body = append(body, "", "  "+spinnerFrames[m.spin%len(spinnerFrames)]+" Sending voice message…")
	}
	return box(m.st.Accent.Render("Voice message")+m.st.Dim.Render(" · "+sanitize(r.chat.Name)), body, w, h, m.st, true), w, h
}

func levelBars(levels []float64, w int) string {
	const bars = "▁▂▃▄▅▆▇█"
	runes := []rune(bars)
	start := max(0, len(levels)-w)
	var b strings.Builder
	for _, l := range levels[start:] {
		b.WriteRune(runes[min(int(l*float64(len(runes)-1)+0.5), len(runes)-1)])
	}
	return b.String()
}

func fmtDur(d time.Duration) string {
	s := int(d.Seconds())
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n>>10)
	}
	return fmt.Sprintf("%d B", n)
}
