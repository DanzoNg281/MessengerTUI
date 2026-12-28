package tui

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"

	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/termimg"
)

// Keep stable message and chat keys while live events reorder the inbox.
type choice struct {
	id, label string
	chat      meta.Chat
	media     *meta.Media
}

type dialog struct {
	kind, title, prompt, hint string
	chat                      meta.Chat
	target                    meta.Message
	choices, visible          []choice
	sel                       int
	search                    *textinput.Model
	editor                    *textarea.Model
	preview                   *mediaEntry
	path                      string
	image                     []byte
	dest                      meta.Chat
	attachment                *meta.Media
}

func (d *dialog) add(id, label string) {
	d.choices = append(d.choices, choice{id: id, label: label})
}

func (d *dialog) filter() {
	d.sel = 0
	d.visible = d.choices
	if d.search == nil {
		return
	}
	q := foldName(strings.TrimSpace(d.search.Value()))
	if q == "" {
		return
	}
	d.visible = nil
	for _, item := range d.choices {
		if strings.Contains(foldName(item.label), q) {
			d.visible = append(d.visible, item)
		}
	}
}

func (d *dialog) move(delta int) {
	d.sel = max(0, min(d.sel+delta, len(d.visible)-1))
}

func (m Model) openDialog(kind string) (Model, tea.Cmd) {
	ch, ok := m.openChat()
	if !ok && kind != "settings" {
		m.errText = "Open a chat first"
		return m, nil
	}
	d := &dialog{kind: kind, chat: ch}
	switch kind {
	case "settings":
		d.title, d.prompt = "Settings", "Enter to change · saved in config.toml"
		d.add("notifications", "Desktop notifications   "+firstNonEmptyStr(m.cfg.Notifications, "off"))
		d.add("manual_read", "Manual read receipts    "+onOff(m.cfg.ManualRead))
		d.add("compact_sidebar", "Compact sidebar         "+onOff(m.cfg.Compact))
		d.add("theme", "Theme                   "+m.st.Theme.Name)
		d.add("video_player", "Video player            "+m.cfg.EffectiveVideoPlayer())
		d.add("vietnamese", "Vietnamese input        "+m.cfg.EffectiveVietnameseInput())
	case "actions":
		target, ok := m.selectedMessage()
		if !ok || target.Unsent {
			m.errText = "Select a message with [ or ] first"
			return m, nil
		}
		d.target = target
		d.title, d.prompt = "Message actions", replySnippetText(target.Text)
		if target.ID != "" {
			d.add("reply", "Reply")
			d.add("react", "React")
		}
		d.add("copy", "Copy")
		if linkURLOf(target) != "" || len(target.Media) > 0 {
			d.add("open", "Open")
		}
		if forwardText(target) != "" {
			d.add("forward", "Forward text or link…")
		}
		for _, md := range standaloneMediaOf(target) {
			if md.Downloadable() && md.Kind != meta.MediaSticker {
				d.choices = append(d.choices, choice{id: "forward", media: &md, label: "Forward " + mediaLabel(md) + "…"})
			}
		}
		if target.FromMe && target.ID != "" {
			if target.Body != "" && len(target.Media) == 0 {
				d.add("edit", "Edit text…")
			}
			d.add("unsend", "Unsend for everyone…")
		}
	case "find", "gallery":
		d.title, d.prompt = "Search loaded messages", "Search by text, sender or date"
		if kind == "gallery" {
			d.title, d.prompt = "Media in this chat", "Filter loaded attachments"
			d.hint = "Enter open · Tab jump to message · Esc close"
		}
		msgs := m.state(ch.ID).msgs
		for i := len(msgs) - 1; i >= 0; i-- {
			msg := msgs[i]
			if msg.Unsent {
				continue
			}
			prefix := msg.Time.Local().Format("2006-01-02 15:04") + "  " + replySenderLabel(msg.FromMe, msg.SenderName) + "  "
			if kind == "find" {
				d.add(messageKey(msg), prefix+replySnippetText(msg.Text))
			} else {
				for _, md := range standaloneMediaOf(msg) {
					d.choices = append(d.choices, choice{id: messageKey(msg), label: prefix + mediaLabel(md), media: &md})
				}
			}
		}
	case "emoji":
		d.title, d.prompt = "Insert emoji", "Search emoji"
		for _, emoji := range m.recentEmoji {
			d.add(emoji, emoji+"  Recent")
		}
		for _, line := range emojiChoices {
			emoji, _, _ := strings.Cut(line, " ")
			if !slices.Contains(m.recentEmoji, emoji) {
				d.add(emoji, line)
			} else {
				for i := range d.choices {
					if d.choices[i].id == emoji {
						d.choices[i].label = line + " · Recent"
					}
				}
			}
		}
	}
	return m.showDialog(d)
}

func mediaLabel(md meta.Media) string {
	return strings.TrimSpace(md.Kind.Label() + " " + sanitize(md.FileName))
}

var emojiChoices = []string{
	"😀  grin smile", "😂  laugh tears of joy", "❤️  red heart love", "👍  thumbs up like", "🙏  thanks please",
	"🥰  smiling hearts", "😊  happy blush", "😍  heart eyes", "🤣  rolling laugh", "😉  wink",
	"😘  kiss", "😅  sweat smile", "🤔  thinking", "😮  surprised", "😭  crying sad", "😢  tear sad",
	"😡  angry", "😎  cool", "😴  sleep", "🙃  upside down", "🫶  heart hands", "🤗  hug",
	"👋  wave hello", "👌  ok", "👏  clap", "💪  strong", "👎  thumbs down", "🙌  celebrate",
	"🎉  party celebrate", "🎂  birthday cake", "🔥  fire", "✨  sparkles", "🌹  rose", "☕  coffee",
	"✅  check", "🚀  rocket", "💯  hundred", "🐱  cat", "🐶  dog", "🇻🇳  Vietnam",
}

func (m Model) showDialog(d *dialog) (Model, tea.Cmd) {
	m.resetVN()
	m.dialog = d
	m.errText, m.notice = "", ""
	switch d.kind {
	case "find", "gallery", "emoji", "forward":
		q := textinput.New()
		q.Prompt, q.Placeholder = "› ", d.prompt
		q.SetVirtualCursor(false)
		q.Focus()
		d.search = &q
	}
	d.filter()
	m.sizeDialog()
	return m, m.dialogPreview()
}

func (m Model) dialogGeometry() (x, y, w, h, rows, top int) {
	d := m.dialog
	w = max(12, min(78, m.width-4))
	rows = max(1, len(d.visible))
	switch {
	case d.search != nil:
		rows = 12
	case d.editor != nil:
		rows = 5
	}
	h = min(rows+4, max(5, m.height-2))
	if d.preview != nil || d.kind == "gallery" {
		h = min(18, max(9, m.height-2))
	}
	rows = h - 4
	if d.preview != nil || d.kind == "gallery" {
		rows = min(rows/2, max(1, len(d.visible)))
	}
	x, y = max(0, (m.width-w)/2), max(1, (m.height-h)/2)
	top = max(0, min(d.sel-rows/2, len(d.visible)-rows))
	return
}

func (m Model) sizeDialog() {
	if m.dialog == nil {
		return
	}
	_, _, w, _, rows, _ := m.dialogGeometry()
	if q := m.dialog.search; q != nil {
		q.SetWidth(w - 6)
	}
	if ed := m.dialog.editor; ed != nil {
		ed.SetWidth(w - 4)
		ed.SetHeight(rows)
	}
}

func (m Model) dialogCursor() *tea.Cursor {
	d := m.dialog
	x, y, w, h, _, _ := m.dialogGeometry()
	var c *tea.Cursor
	if d.search != nil {
		c = d.search.Cursor()
	}
	if d.editor != nil {
		c = d.editor.Cursor()
		y++
	}
	if c != nil {
		c.X, c.Y = min(x+w-2, x+2+c.X), min(y+h-2, y+1+c.Y)
		c.Shape = tea.CursorBar
		c.Color = nil
	}
	return c
}

func (m Model) dialogPreview() tea.Cmd {
	d := m.dialog
	if d.kind != "gallery" || len(d.visible) == 0 {
		return nil
	}
	md := *d.visible[d.sel].media
	if isVisual(md) || isVideo(md) {
		return m.requestMedia(md, "")
	}
	return nil
}

func (m Model) renderDialog() ([]string, int, int) {
	d := m.dialog
	_, _, w, h, rows, top := m.dialogGeometry()
	prompt := m.st.Dim.Render(sanitize(d.prompt))
	if d.search != nil {
		prompt = d.search.View()
	}
	body := []string{" " + prompt}
	if d.editor != nil {
		for _, line := range strings.Split(d.editor.View(), "\n") {
			body = append(body, " "+line)
		}
	} else {
		for i := top; i < min(top+rows, len(d.visible)); i++ {
			label := sanitize(d.visible[i].label)
			if i == d.sel {
				body = append(body, m.st.Selected.Render(fit(" › "+label, w-2)))
			} else {
				body = append(body, "   "+label)
			}
		}
		if len(d.visible) == 0 {
			body = append(body, m.st.Dim.Render("   No results"))
		}
	}
	e := d.preview
	if d.kind == "gallery" && len(d.visible) > 0 {
		e = m.gfx.entries[mediaKey(*d.visible[d.sel].media)]
	}
	if e != nil && e.img != nil && h-3 > len(body) && m.gfx.caps.Mode != termimg.ModeOff {
		b := e.img.Bounds()
		cols, lines := termimg.Fit(b.Dx(), b.Dy(), w-4, h-3-len(body), 8, 16)
		for _, line := range e.halfBlocks(cols, lines) {
			body = append(body, strings.Repeat(" ", (w-2-cols)/2)+line)
		}
	}
	body = padLines(body, w-2, h-3)
	hint := firstNonEmptyStr(d.hint, "↑ ↓ select · Enter choose · Esc cancel")
	if d.search != nil {
		hint += fmt.Sprintf("  (%d)", len(d.visible))
	}
	body = append(body, m.st.Dim.Render(" "+hint))
	return box(sanitize(d.title), body, w, h, m.st, true), w, h
}

func (m Model) dialogPaste(msg tea.PasteMsg) (Model, tea.Cmd) {
	m.resetVN()
	d := m.dialog
	var cmd tea.Cmd
	if d.editor != nil && !m.changing[d.target.ID] {
		*d.editor, cmd = d.editor.Update(msg)
	}
	if d.search != nil {
		*d.search, cmd = d.search.Update(msg)
		d.filter()
		cmd = tea.Batch(cmd, m.dialogPreview())
	}
	return m, cmd
}

func (m Model) dialogKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	k, d := msg.String(), m.dialog
	if d.editor != nil && m.changing[d.target.ID] && k != "esc" {
		return m, nil
	}
	switch k {
	case "esc":
		m.resetVN()
		m.dialog = nil
		return m, nil
	case "enter":
		if d.editor != nil {
			return m.submitChange(false)
		}
		return m.choose(false)
	case "ctrl+\\":
		m.toggleVietnamese()
		return m, nil
	}
	var cmd tea.Cmd
	if d.editor != nil {
		*d.editor, cmd = m.updateComposeKey(*d.editor, msg)
		return m, cmd
	}
	_, _, _, _, rows, _ := m.dialogGeometry()
	switch k {
	case "up":
		d.move(-1)
	case "down":
		d.move(1)
	case "pgup":
		d.move(-rows)
	case "pgdown":
		d.move(rows)
	case "tab":
		if d.kind == "gallery" {
			return m.choose(true)
		}
	default:
		if d.search != nil {
			old := d.search.Value()
			*d.search, cmd = m.updateFilterKey(*d.search, msg)
			if d.search.Value() != old {
				d.filter()
			}
		} else if k == "j" {
			d.move(1)
		} else if k == "k" {
			d.move(-1)
		}
	}
	return m, tea.Batch(cmd, m.dialogPreview())
}

func (m Model) dialogClick(msg tea.MouseClickMsg) (Model, tea.Cmd) {
	x, y, w, _, rows, top := m.dialogGeometry()
	i := msg.Y - y - 2
	if msg.Button == tea.MouseLeft && msg.X > x && msg.X < x+w-1 && i >= 0 && i < rows && top+i < len(m.dialog.visible) {
		m.dialog.sel = top + i
		return m.choose(false)
	}
	return m, nil
}

func (m Model) choose(jump bool) (Model, tea.Cmd) {
	d := m.dialog
	if len(d.visible) == 0 {
		return m, nil
	}
	item := d.visible[d.sel]
	m.resetVN()
	if item.id == "cancel" && (d.kind == "sendFile" || d.kind == "unsend" || d.kind == "sendCopy") {
		m.dialog = nil
		return m, nil
	}
	if d.kind != "settings" && m.openID != d.chat.ID {
		m.dialog = nil
		m.errText = "Chat changed. Open the action again."
		return m, nil
	}
	switch d.kind {
	case "settings":
		return m.changeSetting(item.id)
	case "find", "gallery":
		m.dialog = nil
		for i, msg := range m.state(m.openID).msgs {
			if messageKey(msg) != item.id || msg.Unsent {
				continue
			}
			m.selMsg, m.selAtt = item.id, ""
			m.scrollToMessage(i)
			focus := m.setFocus(focusMessages)
			if item.media != nil && !jump {
				m.selAtt = mediaKey(*item.media)
				cmd := m.openSelected(false)
				return m, tea.Batch(focus, cmd)
			}
			return m, focus
		}
		m.errText = "Message no longer available"
	case "emoji":
		m.dialog = nil
		focus := m.setFocus(focusCompose)
		m.compose.InsertString(item.id)
		m.recentEmoji = append([]string{item.id}, slices.DeleteFunc(m.recentEmoji, func(s string) bool { return s == item.id })...)
		m.recentEmoji = m.recentEmoji[:min(6, len(m.recentEmoji))]
		return m, focus
	case "actions":
		return m.messageAction(item)
	case "unsend":
		return m.submitChange(true)
	case "forward":
		return m.confirmCopy(item.chat)
	case "sendCopy":
		return m.sendCopy()
	case "sendFile":
		return m.sendConfirmedFile()
	}
	return m, nil
}

func (m Model) changeSetting(id string) (Model, tea.Cmd) {
	sel := m.dialog.sel
	m.errText = ""
	var cmd tea.Cmd
	switch id {
	case "notifications":
		next := map[string]string{"": "private", "off": "private", "private": "sender", "sender": "preview", "preview": "off"}[m.cfg.Notifications]
		if m.savePreference(id, next) {
			m.cfg.Notifications = next
		}
	case "manual_read":
		if m.savePreference(id, !m.cfg.ManualRead) {
			m.cfg.ManualRead = !m.cfg.ManualRead
		}
	case "compact_sidebar":
		if m.savePreference(id, !m.cfg.Compact) {
			m.cfg.Compact = !m.cfg.Compact
			m.rebuildRows()
		}
	default:
		m, cmd = m.runCommand(id)
	}
	errText, notice := m.errText, m.notice
	m, _ = m.openDialog("settings")
	m.dialog.sel = sel
	m.errText, m.notice = errText, notice
	return m, cmd
}
