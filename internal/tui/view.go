package tui

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/media"
	"github.com/truong/messenger-tui/internal/meta"
)

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func (m Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.ReportFocus = true
	v.MouseMode = tea.MouseModeCellMotion // mouse wheel scrolling
	v.WindowTitle = "messenger-tui"
	v.Cursor = m.activeCursor()
	return v
}

func (m Model) activeCursor() *tea.Cursor {
	if m.width < 60 || m.height < 16 || m.fatal != "" {
		return nil
	}
	makeBar := func(x, y int) *tea.Cursor {
		c := tea.NewCursor(x, y)
		c.Color = nil
		c.Shape = tea.CursorBar
		c.Blink = true
		return c
	}
	if m.dialog != nil {
		return m.dialogCursor()
	}
	if m.pal != nil {
		if !m.pal.searching && m.pal.query == "" {
			return nil
		}
		x, y, w, _ := m.paletteBoxGeometry()
		cx := min(x+4+ansi.StringWidth(m.pal.query), x+w-2)
		return makeBar(cx, y+1)
	}
	if m.picker != nil {
		if !m.picker.typing {
			return nil
		}
		x, y, _, _, listW, _, _, _ := m.pickerBoxGeometry()
		label := pickerPromptLabel(m.picker.kind)
		cx := min(x+2+ansi.StringWidth(label+": "+m.picker.input), x+listW)
		return makeBar(cx, y+1)
	}
	if m.gif != nil {
		x, y, _, _, listW, _, _, _ := m.gifBoxGeometry()
		c := m.gif.input.Cursor()
		if c == nil {
			return nil
		}
		c.X = min(max(c.X+x+2, x+2), x+listW)
		c.Y += y + 1
		c.Color = nil
		c.Shape = tea.CursorBar
		c.Blink = true
		return c
	}
	if m.react != nil {
		if !m.react.custom {
			return nil
		}
		x, y, w, _ := m.reactionPickerBoxGeometry()
		cx := min(x+1+ansi.StringWidth("  Custom emoji: "+m.react.customInput), x+w-2)
		return makeBar(cx, y+5)
	}
	if m.vrec != nil || m.showHelp || m.showManual || m.viewer != "" || m.video != nil {
		return nil
	}
	if m.filtering {
		c := m.filter.Cursor()
		if c == nil {
			return nil
		}
		c.X = min(max(c.X+2, 2), max(m.sidebarWidth()-3, 2))
		c.Y += 2
		c.Color = nil
		c.Shape = tea.CursorBar
		c.Blink = true
		return c
	}
	if m.focus == focusCompose {
		if _, ok := m.openChat(); !ok {
			return nil
		}
		c := m.compose.Cursor()
		if c == nil {
			return nil
		}
		compX := m.msgOriginCol() - 1
		compY := m.replyBarY() + m.replyBarH()
		c.X = min(max(c.X+compX, compX), compX+max(m.contentWidth()-1, 0))
		c.Y = min(max(c.Y+compY, compY), compY+max(m.composeH()-1, 0))
		c.Color = nil
		c.Shape = tea.CursorBar
		c.Blink = true
		return c
	}
	return nil
}

// --- layout ---

func (m Model) sidebarWidth() int {
	if m.sidebarHidden {
		return 0
	}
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
	return max(m.bodyHeight()-2-1-m.failedBarH()-m.replyBarH()-m.composeH()-1, 1)
}

// sidebarRowsHeight is the number of lines available for chat rows.
func (m Model) sidebarRowsHeight() int { return max(m.bodyHeight()-3, 1) }

// msgOriginRow/Col are the 1-based screen position of the message area.
func (m Model) msgOriginRow() int { return 3 }
func (m Model) msgOriginCol() int { return m.sidebarWidth() + 3 }

// replyBarY is the 0-based screen row where the optional compose reply bar sits.
func (m Model) replyBarY() int { return m.msgOriginRow() - 1 + m.msgAreaHeight() + 1 + m.failedBarH() }

// attachBarY is the 0-based screen row of the compose attach bar.
func (m Model) attachBarY() int { return m.replyBarY() + m.replyBarH() + m.composeH() }

func rowLines(r row) int {
	if r.header {
		return 1
	}
	return 2
}

func (m *Model) layout() {
	m.sizeDialog()
	m.compose.SetWidth(max(m.contentWidth(), 10))
	m.compose.SetHeight(m.composeH())
	m.filter.SetWidth(max(m.sidebarWidth()-8, 5))
	if m.gif != nil {
		_, _, _, _, listW, _, _, _ := m.gifBoxGeometry()
		m.gif.input.SetWidth(max(listW-4, 8))
	}
	m.clampSidebar()
}

// --- render ---

func (m Model) render() string {
	if m.width == 0 || m.height == 0 {
		return ""
	}
	if m.width < 60 || m.height < 16 {
		if m.confirmQuit {
			return "Unsent work. Ctrl+C to quit, Esc to stay."
		}
		return "messenger-tui needs at least 60×16 cells.\nMake the window bigger, or press q to quit."
	}
	lines := []string{m.renderTitleBar()}
	side := make([]string, m.bodyHeight())
	if !m.sidebarHidden {
		side = m.renderSidebar(m.sidebarWidth(), m.bodyHeight())
	}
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
	brand := seg(bar.Bold(true), " "+Icons.Brand+" messenger-tui ")
	dot := func(name string, s connState) string {
		switch s {
		case connUp:
			return seg(m.st.OK.Background(bar.GetBackground()), Icons.Dot) + seg(bar, " "+name+"  ")
		case connDown:
			return seg(m.st.Err.Background(bar.GetBackground()), Icons.Dot) + seg(bar, " "+name+"  ")
		}
		return seg(bar, spinnerFrames[m.spin%len(spinnerFrames)]+" "+name+"  ")
	}
	right := dot("Messenger", m.plain) + dot("Encrypted", m.enc)
	if ansi.StringWidth(brand)+ansi.StringWidth(right)+1 > m.width {
		right = dot("Msg", m.plain) + dot("Enc", m.enc)
	}
	left := brand
	if total, hasDot := m.totalUnread(); total > 0 || hasDot {
		pill := "(" + formatUnreadNum(total) + ") "
		if total == 0 {
			pill = Icons.Dot + " "
		}
		if ansi.StringWidth(left)+ansi.StringWidth(pill)+ansi.StringWidth(right)+1 <= m.width {
			left += seg(bar.Bold(true), pill)
		}
	}
	if name := sanitize(m.me.Name); name != "" {
		avail := m.width - ansi.StringWidth(left) - ansi.StringWidth(right) - 1
		if avail >= 4 {
			left += seg(bar, " "+ansi.Truncate(name, avail-2, "…")+" ")
		}
	}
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
	title := "Chats"
	if m.unreadOnly {
		title = "Unread · u all"
	}
	lines := []string{m.frameTop(m.st.Title.Render(title), w, focused)}
	inner := w - 4
	if m.filtering {
		lines = append(lines, m.frameMid(m.filter.View(), w, focused))
	} else {
		hint := Icons.Search + " Search chats"
		lines = append(lines, m.frameMid(m.st.Dim.Render(hint)+fitRight(m.st.Key.Render(" / "), max(inner-ansi.StringWidth(hint), 3)), w, focused))
	}
	rowsH := h - 3
	var body []string
	if m.unreadOnly && !m.filtering && len(m.rows) == 0 {
		body = append(body, m.st.Dim.Render("All caught up"))
	} else if len(m.rows) == 0 {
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

func formatUnreadNum(n int) string {
	if n > 99 {
		return "99+"
	}
	return fmt.Sprintf("%d", n)
}

func formatUnreadBadge(n int) string {
	return " " + formatUnreadNum(n) + " "
}

func (m Model) chatUnread(ch meta.Chat) (count int, dot bool) {
	if m.readHere[ch.ID] {
		return 0, false
	}
	if count = max(m.unread[ch.ID], ch.UnreadCount); count > 0 {
		return count, false
	}
	return 0, ch.Unread
}

func (m Model) totalUnread() (count int, dot bool) {
	for _, ch := range m.chats {
		c, d := m.chatUnread(ch)
		count += c
		if d {
			dot = true
		}
	}
	return count, dot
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
		arrow := Icons.Expanded
		if m.collapsed[r.section.Key] {
			arrow = Icons.Collapsed
		}
		unreadTotal := 0
		unreadDots := 0
		for _, ch := range r.section.Chats {
			if c, dot := m.chatUnread(ch); c > 0 {
				unreadTotal += c
			} else if dot {
				unreadDots++
			}
		}
		label := fmt.Sprintf("%s %s  %d", arrow, strings.ToUpper(r.section.Name), len(r.section.Chats))
		if m.collapsed[r.section.Key] && (unreadTotal > 0 || unreadDots > 0) {
			badge := ""
			if unreadTotal > 0 {
				badge = formatUnreadBadge(unreadTotal + unreadDots)
			} else {
				badge = formatUnreadBadge(unreadDots)
			}
			labelW := max(w-ansi.StringWidth(badge)-1, 1)
			return []string{fit(seg(m.st.SectionHeader, fit(ansi.Truncate(label, labelW, "…"), labelW))+seg(lipgloss.NewStyle(), " ")+m.st.Badge.Render(badge), w)}
		}
		return []string{seg(m.st.SectionHeader, fit(label, w))}
	}
	ch := r.chat
	count, dot := m.chatUnread(ch)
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
	avatar := m.st.AvatarOn(ch.ID, ch.Name, ch.Group, selBg, selected)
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
	tags := ""
	tagW := 0
	if ch.Encrypted {
		tags += seg(m.st.OK, Icons.Encrypted) + seg(lipgloss.NewStyle(), " ")
		tagW += 2
	}
	if ch.Group {
		tags += seg(m.st.Dim, Icons.Group) + seg(lipgloss.NewStyle(), " ")
		tagW += 2
	}
	badge := ""
	switch {
	case count > 0:
		badge = formatUnreadBadge(count)
	case dot:
		badge = " " + Icons.Dot + " "
	}
	prevStyle := m.st.Dim
	if isUnread {
		prevStyle = m.st.Unread.UnsetBold()
	}
	if st := m.states[ch.ID]; st != nil {
		switch {
		case len(st.failed) > 0:
			preview, prevStyle = "Not sent", m.st.Err
		case st.sending > 0:
			preview, prevStyle = "Sending…", m.st.Dim
		case st.draft != "" || st.draftReply != nil:
			preview, prevStyle = "Draft", m.st.Warn
		}
	}
	prevW := w - 5 - tagW - ansi.StringWidth(badge)
	line2 := seg(lipgloss.NewStyle(), "     ") + tags +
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
	case m.video != nil:
		return frame(m.videoHeader(), m.videoBody(cw, area))
	case m.viewer != "":
		title := m.st.Title.Render("Photo") + m.st.Dim.Render(" · Esc close · O open in image viewer")
		if e := m.gfx.entries[m.viewer]; e != nil && e.animated() {
			if m.viewerPaused {
				title = m.st.Accent.Render(Icons.GIF+" GIF") + m.st.Warn.Render(" (paused)") + m.st.Dim.Render(" · Space play · Esc close · O open")
			} else {
				title = m.st.Accent.Render(Icons.GIF+" GIF") + m.st.Dim.Render(" · Space pause · Esc close · O open")
			}
		}
		return frame(title, m.viewerBody(cw, area))
	}

	ch, ok := m.openChat()
	if !ok {
		return frame("", m.welcome(cw, area))
	}

	// header in the top border
	title := m.st.Title.Render(sanitize(ch.Name))
	header := m.st.Avatar(ch.ID, ch.Name, ch.Group) + " " + title
	if ch.Group {
		header += m.st.Dim.Render("  " + Icons.Group + " group")
	} else {
		header += m.st.Dim.Render("  direct")
	}
	if ch.Encrypted {
		header += m.st.Dim.Render(" · ") + m.st.OK.Render(Icons.Encrypted) + m.st.Dim.Render(" encrypted")
	}

	msgFocused := m.focus == focusMessages && !m.overlayOpen()
	compFocused := m.focus == focusCompose && !m.overlayOpen()
	lines = append(lines, m.frameTop(header, w, msgFocused))

	st := m.states[ch.ID]
	msgH := m.msgAreaHeight()
	var body []string
	if st == nil || (!st.loaded && st.loading) || (!st.loaded && len(st.msgs) == 0 && st.err == nil) {
		body = centerLines([]string{m.st.Dim.Render(spinnerFrames[m.spin%len(spinnerFrames)] + " Loading messages…")}, cw, msgH)
	} else if st.loaded && len(st.msgs) == 0 {
		body = m.emptyChatState(st, cw, msgH)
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
		lines = append(lines, m.frameMid(l, w, msgFocused))
	}

	// divider: typing indicator or scroll position
	div := ""
	if st != nil && st.offset > 0 && m.unread[ch.ID] > 0 {
		div = m.st.Accent.Render(fmt.Sprintf("↓ %d new · End or click", m.unread[ch.ID]))
	} else if t, ok := m.typing[ch.ID]; ok && time.Now().Before(t.until) {
		div = m.st.Accent.Render(sanitize(t.name) + " is typing" + strings.Repeat(".", 1+m.spin%3))
	} else if st != nil && st.offset > 0 {
		div = m.st.Dim.Render("↓ newer messages below · End jumps there")
	}
	lines = append(lines, m.frameDivider(div, w, msgFocused || compFocused))

	// compose
	if m.failedBarH() > 0 {
		preview, actions := m.renderFailedBar()
		lines = append(lines, m.frameMid(preview, w, compFocused), m.frameMid(actions, w, compFocused))
	}
	if m.replyBarH() > 0 {
		lines = append(lines, m.frameMid(m.renderReplyBar(cw), w, compFocused))
	}
	cl := strings.Split(m.compose.View(), "\n")
	for i := 0; i < m.composeH(); i++ {
		l := ""
		if i < len(cl) {
			l = cl[i]
		}
		lines = append(lines, m.frameMid(l, w, compFocused))
	}
	plus := m.renderAttachBar(cw)
	lines = append(lines, m.frameMid(plus, w, compFocused))
	lines = append(lines, m.frameBottom(w, compFocused))
	return padLines(lines, w, h)
}

type attachSeg struct {
	text   string
	action string
}

func (m Model) vnBadgeSegment(padded bool) attachSeg {
	label := m.activeVNMethod().Label()
	if padded {
		label = " " + label + " "
	}
	if m.vnActive {
		return attachSeg{m.st.Badge.Render(label), "vn_toggle"}
	}
	return attachSeg{m.st.Dim.Render(label), "vn_toggle"}
}

func (m Model) attachBarSegments(cw int) []attachSeg {
	switch {
	case cw >= 73:
		return []attachSeg{
			{m.st.Accent.Render(Icons.Plus) + " " + m.st.Key.Render(" ^Space "), "palette"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("a " + Icons.Photo + " photo"), "photo"},
			{m.st.Dim.Render(" · "), ""},
			{m.st.Dim.Render("w " + Icons.Voice + " voice"), "voice"},
			{m.st.Dim.Render(" · "), ""},
			{m.st.Dim.Render("g " + Icons.GIF + " GIF"), "gif"},
			{m.st.Dim.Render(" · "), ""},
			{m.st.Dim.Render("v " + Icons.Video + " video"), "video"},
			{m.st.Dim.Render(" · "), ""},
			{m.st.Dim.Render("f " + Icons.File + " file"), "file"},
			{m.st.Dim.Render("  "), ""},
			m.vnBadgeSegment(true),
		}
	case cw >= 63:
		return []attachSeg{
			{m.st.Accent.Render(Icons.Plus) + " " + m.st.Key.Render(" ^Space "), "palette"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("a photo"), "photo"},
			{m.st.Dim.Render(" · "), ""},
			{m.st.Dim.Render("w voice"), "voice"},
			{m.st.Dim.Render(" · "), ""},
			{m.st.Dim.Render("g GIF"), "gif"},
			{m.st.Dim.Render(" · "), ""},
			{m.st.Dim.Render("v video"), "video"},
			{m.st.Dim.Render(" · "), ""},
			{m.st.Dim.Render("f file"), "file"},
			{m.st.Dim.Render("  "), ""},
			m.vnBadgeSegment(true),
		}
	case cw >= 55:
		return []attachSeg{
			{m.st.Accent.Render(Icons.Plus) + " " + m.st.Key.Render("^Space"), "palette"},
			{m.st.Dim.Render("  "), ""},
			{m.st.Dim.Render("a photo"), "photo"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("w voice"), "voice"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("g GIF"), "gif"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("v video"), "video"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("f file"), "file"},
			{m.st.Dim.Render("  "), ""},
			m.vnBadgeSegment(true),
		}
	case cw >= 49:
		return []attachSeg{
			{m.st.Key.Render("^Space"), "palette"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("a photo"), "photo"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("w voice"), "voice"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("g GIF"), "gif"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("v video"), "video"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("f file"), "file"},
			{m.st.Dim.Render(" "), ""},
			m.vnBadgeSegment(false),
		}
	case cw >= 43:
		return []attachSeg{
			{m.st.Key.Render("^Space"), "palette"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("a:pic"), "photo"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("w:mic"), "voice"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("g:GIF"), "gif"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("v:vid"), "video"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("f:file"), "file"},
			{m.st.Dim.Render(" "), ""},
			m.vnBadgeSegment(false),
		}
	default:
		return []attachSeg{
			{m.st.Key.Render("^Space"), "palette"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("a" + Icons.Photo), "photo"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("w" + Icons.Voice), "voice"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("g" + Icons.GIF), "gif"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("v" + Icons.Video), "video"},
			{m.st.Dim.Render(" "), ""},
			{m.st.Dim.Render("f" + Icons.File), "file"},
			{m.st.Dim.Render(" "), ""},
			m.vnBadgeSegment(true),
		}
	}
}

func (m Model) attachBarAction(cw, relX int) string {
	if relX < 0 || relX >= cw {
		return ""
	}
	col := 0
	for _, seg := range m.attachBarSegments(cw) {
		w := ansi.StringWidth(seg.text)
		if relX >= col && relX < col+w {
			return seg.action
		}
		col += w
	}
	return ""
}

func (m Model) renderAttachBar(cw int) string {
	if m.sendingHere() {
		return m.st.Dim.Render(spinnerFrames[m.spin%len(spinnerFrames)] + " sending…")
	}
	var b strings.Builder
	for _, seg := range m.attachBarSegments(cw) {
		b.WriteString(seg.text)
	}
	return b.String()
}

func (m Model) emptyChatState(st *chatState, cw, msgH int) []string {
	var block []string
	maxW := min(max(cw-4, 10), 56)
	switch {
	case st.err != nil:
		for _, l := range strings.Split(ansi.Wrap("Couldn't load messages: "+st.err.Error(), maxW, ""), "\n") {
			block = append(block, m.st.Err.Render(l))
		}
	case st.note != "":
		block = append(block, m.st.OK.Render(Icons.Encrypted)+" "+m.st.Title.Render("Encrypted history locked"), "")
		for _, l := range strings.Split(ansi.Wrap(st.note, maxW, ""), "\n") {
			block = append(block, m.st.Warn.Render(l))
		}
	default:
		block = append(block, m.st.Dim.Render("No messages yet"))
	}
	return centerLines(block, cw, msgH)
}

// centerLines centers each line horizontally and the whole block vertically.
func centerLines(lines []string, w, h int) []string {
	out := make([]string, 0, h)
	top := max((h-len(lines))/2, 0)
	for i := 0; i < top; i++ {
		out = append(out, "")
	}
	for _, l := range lines {
		if len(out) >= h {
			break
		}
		pad := max((w-ansi.StringWidth(l))/2, 0)
		out = append(out, strings.Repeat(" ", pad)+l)
	}
	for len(out) < h {
		out = append(out, "")
	}
	return out
}

// centerBlock centers a fixed-width art block horizontally without shifting
// lines relative to each other.
func centerBlock(lines []string, w int) []string {
	maxW := 0
	for _, l := range lines {
		maxW = max(maxW, ansi.StringWidth(l))
	}
	pad := strings.Repeat(" ", max((w-maxW)/2, 0))
	out := make([]string, len(lines))
	for i, l := range lines {
		if l == "" {
			continue
		}
		out[i] = pad + l
	}
	return out
}

func (m Model) welcome(cw, h int) []string {
	ac := m.st.Accent.Render
	fb := m.st.FocusBorder.Render
	bubbleArt := centerBlock([]string{
		ac("╭──────────────╮"),
		ac("│") + "     " + fb("╱╲") + "  " + fb("╱") + ac(Icons.Brand) + "   " + ac("│"),
		ac("│") + "   " + ac(Icons.Brand) + fb("╱") + "  " + fb("╲╱") + "     " + ac("│"),
		ac("╰──╮ ╭─────────╯"),
		ac("   ╰─╯"),
	}, cw)
	msg := "Pick a chat on the left and press Enter."
	if m.client == nil {
		msg = spinnerFrames[m.spin%len(spinnerFrames)] + " Loading your inbox…"
	} else if name := sanitize(m.me.Name); name != "" {
		msg = "Hi " + name + "! " + msg
	}
	hints := m.st.Key.Render(" ^Space ") + m.st.Dim.Render(" commands   ") +
		m.st.Key.Render(" ? ") + m.st.Dim.Render(" shortcuts   ") +
		m.st.Key.Render(" Tab ") + m.st.Dim.Render(" switch pane")
	if ansi.StringWidth(hints) > cw {
		hints = m.st.Key.Render("^Space") + m.st.Dim.Render(" cmds  ") +
			m.st.Key.Render("?") + m.st.Dim.Render(" keys  ") +
			m.st.Key.Render("Tab") + m.st.Dim.Render(" pane")
	}
	centerLine := func(s string) string {
		return strings.Repeat(" ", max((cw-ansi.StringWidth(s))/2, 0)) + s
	}
	block := append([]string{}, bubbleArt...)
	block = append(block, "", centerLine(m.st.Title.Render("messenger-tui")), "")
	for _, l := range strings.Split(ansi.Wrap(msg, max(cw-4, 10), ""), "\n") {
		block = append(block, centerLine(l))
	}
	block = append(block, "", centerLine(hints))
	out := make([]string, 0, h)
	top := max((h-len(block))/2, 0)
	for i := 0; i < top; i++ {
		out = append(out, "")
	}
	out = append(out, block...)
	return out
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

const moreErrorHint = " F2 more "

func (m Model) errorLines(w int) []string {
	errText := m.errText
	if errText == "" && !m.overlayOpen() && m.failedBarH() > 0 {
		errText = m.states[m.openID].failed[0].reason
	}
	if errText == "" {
		return nil
	}
	line := sanitize(strings.Join(strings.Fields(errText), " "))
	if ansi.StringWidth(line) <= w-3 {
		return []string{line}
	}
	limit := max(1, w-3-ansi.StringWidth(moreErrorHint))
	return strings.Split(ansi.Hardwrap(line, limit, false), "\n")
}

func (m *Model) nextErrorPage() bool {
	if n := len(m.errorLines(m.width)); n > 1 {
		m.errPage = (m.errPage + 1) % n
		return true
	}
	return false
}

func (m Model) renderStatus(w int) string {
	if m.confirmQuit {
		return fit(m.st.Warn.Render(" Unsent work will be lost. Ctrl+C to quit · Esc to stay"), w)
	}
	left := " "
	if lines := m.errorLines(w); len(lines) > 0 {
		hint := ""
		if len(lines) > 1 {
			hint = m.st.Key.Render(moreErrorHint)
		}
		left += m.st.Err.Render(Icons.Close + " " + lines[m.errPage%len(lines)])
		return fit(left, w-ansi.StringWidth(hint)) + hint
	}
	switch {
	case m.phase != "":
		left += m.st.Warn.Render(spinnerFrames[m.spin%len(spinnerFrames)] + " " + m.phase)
	case m.player != nil:
		left += m.st.OK.Render(Icons.Voice + " playing voice message · p stops")
	case m.notice != "":
		left += m.st.Dim.Render(m.notice)
	}
	k := func(key, label string) string { return m.st.Key.Render(" "+key+" ") + m.st.Dim.Render(" "+label+"  ") }
	right := k("^Space", "commands") + k("?", "keys")
	switch {
	case m.focus == focusCompose && !m.overlayOpen():
		if m.replyBarH() > 0 {
			right = k("Enter", "reply") + k("Esc", "cancel") + k("^Space", "commands")
		} else {
			right = k("Enter", "send") + k("Alt+Enter", "new line") + k("^\\", "VI/EN") + k("^Space", "commands")
			if ansi.StringWidth(right) > w-12 {
				right = k("Enter", "send") + k("^\\", "VI/EN") + k("^Space", "commands")
			}
		}
	case m.focus == focusMessages && !m.overlayOpen():
		right = k("[ ]", "select") + k("r", "reply") + k("e", "react") + k("a", "actions") + k("^Space", "commands")
		if ansi.StringWidth(right) > w-12 {
			right = k("r", "reply") + k("a", "actions") + k("^Space", "commands")
		}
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
	var out []string
	add := func(title string, items ...string) {
		out = append(out, "", sec(title))
		for i := 0; i+1 < len(items); i += 2 {
			out = append(out, "  "+fit(k(items[i]), 16)+" "+items[i+1])
		}
	}
	add("Anywhere",
		"Ctrl+Space", "command palette (then a single key, see below)",
		"F2", "page through a long error",
		"Ctrl+\\", "toggle Vietnamese typing (Telex/VNI <-> EN)",
		"Ctrl+P", "search commands",
		"Ctrl+K / F", "search chats / loaded messages",
		"Ctrl+B", "hide or show sidebar",
		"Alt+↑ / ↓", "previous / next unread chat",
		"Ctrl+U / G / R", "attach · GIPHY search · voice recorder",
		"Ctrl+E", "insert emoji",
		"Alt+V", "preview a PNG from the clipboard",
		"Tab / S-Tab", "move between chat list, messages and compose box",
		"?", "this sheet (when not typing)",
		"q / Ctrl+C", "quit (q only when not typing)",
		"click / wheel", "click chats, attachments, attach bar or panes, wheel scrolls")
	add("Ctrl+Space then…",
		"a", "send a photo",
		"w", "record a voice message",
		"g", "search GIPHY, local .gif or link",
		"v", "send a video clip",
		"f", "send a file",
		"/", "search chats",
		"c", "copy the selected message",
		"o", "view / play / open link",
		"e", "react to a message",
		"r or >", "reply to the selected message",
		"s / y", "search loaded messages / media gallery",
		"u / [ / ]", "unread only / previous / next unread chat",
		"j / d", "first unread message / mark chat read",
		"b / z", "pin / mute open chat (toggle)",
		"h / k", "toggle sidebar / message actions",
		": / A / I", "emoji / attach / clipboard image",
		",", "settings and privacy",
		"n", "load more chats",
		"t", "switch theme",
		"i", "change how images are drawn",
		"p", "switch video player (in-terminal / ffplay)",
		"l", "switch Vietnamese input (off / telex / vni)",
		"?  m", "shortcuts · manual",
		"R", "reload config.toml",
		"Tab", "type to search all commands")
	add("Chat list",
		"u", "toggle unread chats only",
		"j k ↑ ↓", "move",
		"Enter", "open chat and start typing",
		"Space", "open chat, stay in the list",
		"h l", "collapse / expand a category",
		"/", "filter by name (accents optional)",
		"Ctrl+N", "load more chats")
	add("Messages",
		"j k PgUp PgDn", "scroll (the top loads older messages)",
		"g G", "oldest / newest",
		"[ ] or Shift+↑↓", "select previous / next message",
		"u", "jump to the first unread message",
		"a / Shift+F10", "actions: reply, react, edit, unsend, forward",
		"{ }", "jump to previous / next attachment or link",
		"y", "copy the selected message",
		"r", "reply to the selected (or latest) message",
		"e", "react to a message (1-9 presets, 0 remove, Tab custom)",
		"Enter o", "view photo/GIF, play voice/video, or open shared link",
		"p", "play / stop voice message",
		"O", "open attachment, link or pop out video externally",
		"right-click", "show message actions",
		"i", "start typing")
	add("Photo / GIF viewer & video player",
		"Space", "pause / resume GIF or video",
		"m", "mute / unmute video audio",
		"r", "restart video from the beginning",
		"p / O", "pop out video to ffplay (or open photo externally)",
		"Esc q", "close viewer or player")
	add("Compose box",
		"Enter", "send",
		"Alt+Enter", "new line (Shift+Enter in terminals that support it)",
		"PgUp PgDn", "scroll messages while typing",
		"Esc", "cancel reply or return to the chat list")
	add("Failed sends (messages or compose)",
		"F5", "retry",
		"F6", "next failure",
		"F8", "discard")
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
Run "messenger-tui" to sign in and open the app. ◈ marks encrypted chats. Ctrl+P searches commands. Ctrl+K searches chats. Ctrl+B hides or shows the sidebar. Press u in the sidebar to show only unread chats, Alt+↑ or Alt+↓ to move between them, and u in Messages to jump to the first loaded unread message. Click the divider above the composer to return to the newest messages.

# Settings and privacy
Press Ctrl+Space then , for settings. By default opening a chat marks it read. Enable manual read receipts to send them only with Ctrl+Space d. Ctrl+Space b pins the open chat. Ctrl+Space z mutes its local desktop alerts. Notifications start off. Private shows a generic alert, sender adds a name, and preview also shows message text. These alerts can appear on the lock screen.

# Search and actions
Ctrl+F searches loaded messages in the current chat by text, name or date. Ctrl+Space y opens the media gallery. Type to filter, Enter to open or Tab to jump to the original. Scroll up in the chat to load older history before searching.

Right-click a message or select it with [ or ] and press a for actions. Edit your own text with Enter to save. Unsend requests removal for everyone. Forward sends a new copy of text, links or one attachment. Confirm the destination and check whether it is encrypted before sending.

# Sending
Enter sends. Alt+Enter adds a new line. Ctrl+E inserts an emoji. Ctrl+U picks a file and detects its type. Alt+V previews a clipboard PNG. Pasting a single local file path into compose lets you send the attachment or insert the path as text. Press Ctrl+Space then a for a photo, g for GIF search, v for a video, f for a file, or w for voice. In the file browser, type to filter, Backspace or ← goes up a folder, Tab or : lets you type a path or paste a link.

# Drafts and failed sends
Switching chats keeps your text and reply target in the original chat. Drafts and failed sends stay in memory until you quit. If warned about unsent work, press Esc to stay or Ctrl+C to quit.

Open a chat marked Not sent to see the failed message above the composer. Click an action or press F5 to retry, F6 to cycle through failures, or F8 to discard while in messages or compose. Check for delivery before retrying after a timeout. Retrying an attachment reads the file or link again. Failed voice messages return to the recorder for review.

# Vietnamese typing
Press Ctrl+\ (or click the EN/TELEX/VNI badge on the attach bar) to toggle built-in Vietnamese input while typing in the compose box, chat filter, or GIPHY search. Press Ctrl+Space then l to cycle off, telex, and vni and save your default to config.toml. Keeping your OS keyboard on English avoids any hover preedit bubble.

# GIPHY GIF search
Ctrl+Space g (or Ctrl+G) opens live GIPHY search with trending GIFs and an animated inline preview. Type to search, move with ↑/↓ or the mouse wheel, press Enter (or click twice) to send, and press Tab to switch to local .gif files or direct links. Live search needs a free API key from developers.giphy.com, set via GIPHY_API_KEY or giphy_api_key in config.toml. Without a key, pasting any giphy.com or gph.is page link still resolves and sends via oEmbed.

# Voice messages
Ctrl+Space w or Ctrl+R starts recording with a live level meter. Press Enter (or Space) to stop, then p to listen, Enter to send, r to record again or Esc to throw it away. Clips are sent as AAC audio, the format Messenger's apps use. Real-time voice or video calls aren't supported.

# Replies
Select any message and press r (or Ctrl+Space then >) to quote and reply to it. Press Esc in the compose box (or click the close chip on the reply bar) to cancel the reply, and click any quoted preview above a message to jump to the original.

# Photos, animated GIFs and videos
Photos, stickers, animated GIFs and video poster thumbnails are drawn inline. Animated GIFs play smoothly in chat bubbles, the full-size viewer (press Space to pause or resume) and the GIPHY preview pane. Click any photo, GIF, video, voice message or file with the mouse to view or play it, or select a message with [ and ] (and jump between attachments with { and }), then press Enter to open it and O to pop out in an external app.

# Reactions and shared links
Select a message and press e or choose React from its actions. Press 1-9 for quick emojis, 0 or Backspace to remove your reaction, or Tab to type a custom emoji. Clicking an existing reaction pill below a message toggles your reaction directly.

Shared Facebook posts and external links show a preview card with title, author, thumbnail when available, and clickable links (both OSC 8 terminal links and left-click / Enter / o to open in your browser).

Videos can play right inside the terminal (default, streaming frames via ffmpeg with synced audio) or pop out in ffplay. Press Ctrl+Space p to switch between in-terminal and ffplay modes and save your choice to config.toml, and press Ctrl+Space v (or click video in the attach bar) to send a video clip. Inside the in-terminal video player, press Space to pause or resume, m to mute or unmute, r to restart, p or O to pop out to ffplay, and Esc or q to close. Downloads and posters are cached in ~/.cache/messenger-tui/media.

# How images are drawn
At start-up messenger-tui asks the terminal what it supports: the kitty graphics protocol (Konsole, kitty, WezTerm, Ghostty), sixel (foot, VS Code with images enabled) or coloured half-block characters (everywhere, including tmux). Ctrl+Space i cycles through the methods, or set MESSENGER_TUI_IMAGES=kitty|sixel|blocks|off to force one. "messenger-tui imgtest photo.jpg" shows a test picture.

# Encrypted chats
Messenger encrypts personal chats. messenger-tui is registered as one of your devices and decrypts messages on this computer. Older encrypted messages live in Messenger's encrypted backup: quit and run "messenger-tui restore-history" once with your 6-digit PIN to see them.

# Config file
~/.config/messenger-tui/config.toml (created on first run with examples):
  theme = "messenger"      (or "light", "dracula", Ctrl+Space t switches and saves it)
  recent_count = 10        (chats in the Recent section, 0 hides it)
  giphy_api_key = ""       (optional GIPHY key, or set GIPHY_API_KEY env var)
  video_player = "terminal" (or "ffplay", Ctrl+Space p switches and saves it)
  vietnamese_input = "off"  (or "telex", "vni", Ctrl+Space l switches and saves it)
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
	return m.dialog != nil || m.pal != nil || m.picker != nil || m.gif != nil || m.vrec != nil || m.react != nil || m.showHelp || m.showManual || m.viewer != "" || m.video != nil
}

// popup returns a floating box to draw over the screen, if any.
func (m Model) popup() ([]string, int, int) {
	if m.fatal != "" {
		return nil, 0, 0
	}
	switch {
	case m.dialog != nil:
		return m.renderDialog()
	case m.pal != nil:
		return m.renderPalette()
	case m.picker != nil:
		return m.renderPicker()
	case m.gif != nil:
		return m.renderGifSearch()
	case m.vrec != nil:
		return m.renderRecorder()
	case m.react != nil:
		return m.renderReactionPicker()
	}
	return nil, 0, 0
}

func (m Model) paletteBoxGeometry() (x, y, w, h int) {
	w = min(64, m.width-4)
	items := m.pal.items()
	h = min(max(len(items), 1)+5, m.height-2)
	x = max((m.width-w)/2, 0)
	y = max((m.height-h)/2, 1)
	return
}

func (m Model) renderPalette() ([]string, int, int) {
	_, _, w, h := m.paletteBoxGeometry()
	items := m.pal.items()
	listRows := max(h-4, 1)
	if len(items) > 0 {
		m.pal.sel = min(max(m.pal.sel, 0), len(items)-1)
	} else {
		m.pal.sel = 0
	}
	top := m.pal.top
	if m.pal.sel < top {
		top = m.pal.sel
	}
	if m.pal.sel >= top+listRows {
		top = m.pal.sel - listRows + 1
	}
	top = min(max(top, 0), max(len(items)-listRows, 0))
	m.pal.top = top

	var body []string
	prompt := m.st.Dim.Render("press a key, or Tab to search")
	if m.pal.searching || m.pal.query != "" {
		prompt = m.st.FocusBorder.Render("› ") + m.pal.query
	}
	body = append(body, " "+prompt, m.st.Border.Render(" "+strings.Repeat("─", w-4)))
	if len(items) == 0 {
		body = append(body, m.st.Dim.Render("  (no matching commands)"))
	}
	for i := top; i < len(items) && len(body) < h-2; i++ {
		c := items[i]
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
	return box(m.st.Accent.Render(Icons.Command+" Commands")+m.st.Dim.Render(" · Ctrl+Space"), body, w, h, m.st, true), w, h
}

func pickerPromptLabel(k pickKind) string {
	switch k {
	case pickGIF:
		return "Path or GIF link"
	case pickVideo:
		return "Path or video link"
	default:
		return "Path"
	}
}

func (m Model) renderPicker() ([]string, int, int) {
	p := m.picker
	_, _, w, h, listW, rows, listLimit, showPreview := m.pickerBoxGeometry()
	var left []string
	if p.typing {
		label := pickerPromptLabel(p.kind)
		left = append(left, " "+label+": "+p.input)
		if len(p.complete) > 1 && len(left) < listLimit {
			left = append(left, m.st.Dim.Render(" "+strings.Join(p.complete, "  ")))
		}
	} else {
		loc := strings.Replace(p.dir, homeDir(), "~", 1)
		filterText := ""
		if p.filter != "" {
			filterText = m.st.FocusBorder.Render("  filter: ") + p.filter
		}
		left = append(left, " "+m.st.Accent.Render(Icons.Folder)+" "+m.st.Title.Render(ansi.TruncateLeft(loc, max(0, ansi.StringWidth(loc)-(listW-6)), "…"))+filterText)
		v := p.visible()
		avail := max(listLimit-1, 1)
		top := p.top
		if p.sel < top {
			top = p.sel
		}
		if p.sel >= top+avail {
			top = p.sel - avail + 1
		}
		top = min(max(top, 0), max(len(v)-avail, 0))
		p.top = top
		if len(v) == 0 && len(left) < listLimit {
			left = append(left, m.st.Dim.Render("  (nothing here)"))
		}
		for i := top; i < len(v) && len(left) < listLimit; i++ {
			e := v[i]
			icon := m.st.Dim.Render(Icons.Item) + " "
			switch {
			case e.dir:
				icon = m.st.Accent.Render(Icons.Folder) + " "
			case e.isImg:
				icon = m.st.OK.Render(Icons.Photo) + " "
			case e.isVid:
				icon = m.st.Accent.Render(Icons.Video) + " "
			}
			sizeCol := ""
			if !e.dir {
				sizeCol = " " + humanSize(e.size)
			}
			nameW := max(listW-4-len(sizeCol), 1)
			line := " " + icon + fit(ansi.Truncate(sanitize(e.name), nameW, "…"), nameW) + m.st.Dim.Render(sizeCol) + " "
			if i == p.sel {
				line = m.st.Selected.Render(fit(ansi.Strip(line), listW))
			}
			left = append(left, line)
		}
	}
	for len(left) < listLimit {
		left = append(left, "")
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
	if p.kind == pickGIF || p.kind == pickVideo {
		help += "/link"
	}
	body = append(body, m.st.Border.Render(" "+strings.Repeat("─", w-4)), m.st.Dim.Render(help+" · Esc cancel"))
	return box(m.st.Accent.Render(p.kind.title()), body, w, h, m.st, true), w, h
}

func (m Model) pickerVideoMetaLine(e *mediaEntry, paneW int) string {
	var metaParts []string
	if e != nil && e.videoInfo != nil {
		if e.videoInfo.Width > 0 && e.videoInfo.Height > 0 {
			metaParts = append(metaParts, fmt.Sprintf("%d×%d", e.videoInfo.Width, e.videoInfo.Height))
		}
		if e.videoInfo.Duration > 0 {
			metaParts = append(metaParts, media.FormatDuration(e.videoInfo.Duration))
		}
	}
	if len(metaParts) == 0 && e != nil && e.img != nil {
		b := e.img.Bounds()
		metaParts = append(metaParts, fmt.Sprintf("%d×%d", b.Dx(), b.Dy()))
	}
	line := m.st.Accent.Render(Icons.Video)
	if len(metaParts) > 0 {
		line += " " + m.st.Dim.Render(strings.Join(metaParts, " · "))
	}
	return ansi.Truncate(line, max(paneW-1, 1), "…")
}

func (m Model) pickerPopupPreview() (popupPreview, bool) {
	p := m.picker
	if p == nil || p.typing {
		return popupPreview{}, false
	}
	x, y, w, _, listW, rows, _, showPreview := m.pickerBoxGeometry()
	if !showPreview {
		return popupPreview{}, false
	}
	path := p.currentPath()
	ext := strings.ToLower(filepathExt(path))
	isPhoto := photoExts[ext]
	isVid := videoExts[ext]
	if path == "" || (!isPhoto && !isVid) {
		return popupPreview{}, false
	}
	e := m.gfx.previews[path]
	if e == nil || e.img == nil {
		return popupPreview{}, false
	}
	paneRow, paneCol, paneW := popupPaneOrigin(x, y, w, listW)
	var meta []string
	if cur, ok := p.current(); ok && !cur.dir && cur.name != "" {
		meta = append(meta, m.st.Title.Render(ansi.Truncate(sanitize(cur.name), max(paneW-1, 1), "…")))
	}
	if isVid {
		meta = append(meta, m.pickerVideoMetaLine(e, paneW))
	} else {
		b := e.img.Bounds()
		dims := fmt.Sprintf("%d×%d", b.Dx(), b.Dy())
		if cur, ok := p.current(); ok && !cur.dir && cur.size > 0 {
			dims += " · " + humanSize(cur.size)
		}
		meta = append(meta, m.st.Dim.Render(ansi.Truncate(dims, max(paneW-1, 1), "…")))
	}
	return m.layoutPopupPreview(path, e, paneRow, paneCol, paneW, rows, meta), true
}

func (m Model) pickerPreview(w, h int) []string {
	if m.picker == nil || m.picker.typing {
		return centerLines([]string{m.st.Dim.Render("no preview")}, w, h)
	}
	path := m.picker.currentPath()
	ext := strings.ToLower(filepathExt(path))
	isPhoto := photoExts[ext]
	isVid := videoExts[ext]
	if path == "" || (!isPhoto && !isVid) {
		return centerLines([]string{m.st.Dim.Render("no preview")}, w, h)
	}
	e := m.gfx.previews[path]
	if isVid {
		if e == nil || (e.img == nil && e.videoInfo == nil && e.err == nil) {
			return centerLines([]string{m.st.Dim.Render(spinnerFrames[m.spin%len(spinnerFrames)] + " preview…")}, w, h)
		}
		if e.img == nil && e.videoInfo == nil && e.err != nil {
			return centerLines([]string{m.st.Err.Render("can't preview")}, w, h)
		}
		if e.img == nil {
			var lines []string
			if cur, ok := m.picker.current(); ok && !cur.dir && cur.name != "" {
				lines = append(lines, m.st.Title.Render(ansi.Truncate(sanitize(cur.name), max(w-1, 1), "…")))
			}
			lines = append(lines, m.pickerVideoMetaLine(e, w))
			return centerLines(lines, w, h)
		}
	} else if e == nil || e.img == nil {
		if e != nil && e.err != nil {
			return centerLines([]string{m.st.Err.Render("can't preview")}, w, h)
		}
		return centerLines([]string{m.st.Dim.Render(spinnerFrames[m.spin%len(spinnerFrames)] + " preview…")}, w, h)
	}
	if pp, ok := m.pickerPopupPreview(); ok {
		return m.renderPopupPreview(pp)
	}
	return nil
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
		dot := Icons.Dot
		if m.spin%10 >= 5 {
			dot = Icons.DotHollow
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
		body = append(body, "", "  "+m.st.Accent.Render(Icons.Voice)+" "+m.st.Title.Render("Voice message")+"  "+fmtDur(r.dur))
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
