package tui

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/meta"
)

var defaultReactions = []string{"❤️", "👍", "😂", "😮", "😢", "😠", "🔥", "🎉", "🙏"}

type reactionPicker struct {
	chat        meta.Chat
	msg         meta.Message
	sel         int // 0..len(defaultReactions), where len(defaultReactions) is Remove
	custom      bool
	customInput string
	err         string
}

type reactionBtnRect struct {
	col, row, w int
	emoji       string
	remove      bool
}

func sameReaction(a, b string) bool {
	na := strings.ReplaceAll(strings.TrimSpace(a), "\uFE0F", "")
	nb := strings.ReplaceAll(strings.TrimSpace(b), "\uFE0F", "")
	return na != "" && na == nb
}

func myReactionOn(msg meta.Message) (string, bool) {
	for _, r := range msg.Reactions {
		if r.FromMe && strings.TrimSpace(r.Emoji) != "" {
			return r.Emoji, true
		}
	}
	return "", false
}

func applyReaction(msg *meta.Message, senderID int64, senderName string, fromMe bool, emoji string, at time.Time) {
	if msg == nil {
		return
	}
	emoji = strings.TrimSpace(emoji)
	idx := -1
	for i, r := range msg.Reactions {
		if (fromMe && r.FromMe) || (senderID > 0 && r.SenderID == senderID) {
			idx = i
			break
		}
	}
	if emoji == "" {
		if idx >= 0 {
			msg.Reactions = append(msg.Reactions[:idx], msg.Reactions[idx+1:]...)
		}
		return
	}
	if senderName == "" && !fromMe && senderID > 0 {
		senderName = "Someone"
	}
	entry := meta.Reaction{
		Emoji:      emoji,
		SenderID:   senderID,
		SenderName: senderName,
		FromMe:     fromMe,
		Time:       at,
	}
	if idx >= 0 {
		msg.Reactions[idx] = entry
	} else {
		msg.Reactions = append(msg.Reactions, entry)
	}
}

func (m Model) openReactionPicker(target *meta.Message) (Model, tea.Cmd) {
	if m.liveRecordingActive() || m.vrec != nil {
		return m, nil
	}
	ch, ok := m.openChat()
	if !ok {
		m.errText = "Open a chat first"
		return m, nil
	}
	st := m.states[ch.ID]
	var picked meta.Message
	found := false
	if target != nil {
		picked = *target
		found = true
	} else if sel, ok := m.selectedMessage(); ok {
		picked = sel
		found = true
	} else if st != nil {
		for i := len(st.msgs) - 1; i >= 0; i-- {
			if st.msgs[i].ID != "" {
				picked = st.msgs[i]
				found = true
				break
			}
		}
	}
	if !found {
		m.errText = "No message selected to react to"
		return m, nil
	}
	if picked.ID == "" {
		m.errText = "Wait for this message to finish sending before reacting"
		return m, nil
	}
	m.selMsg = messageKey(picked)
	cleanup := m.closeVideo()
	m.closeViewer()
	m.showHelp, m.showManual = false, false
	m.picker = nil
	m.closeGifSearch()
	m.resetVN()
	sel := 0
	if mine, ok := myReactionOn(picked); ok {
		for i, em := range defaultReactions {
			if sameReaction(mine, em) {
				sel = i
				break
			}
		}
	}
	m.react = &reactionPicker{
		chat: ch,
		msg:  picked,
		sel:  sel,
	}
	return m, cleanup
}

func (m *Model) triggerReaction(ch meta.Chat, msg meta.Message, chosenEmoji string) tea.Cmd {
	if msg.ID == "" {
		m.errText = "Can't react to a message without an ID"
		return nil
	}
	if m.reactFn == nil {
		if m.client == nil {
			m.errText = "Not connected yet"
			return nil
		}
		if !msg.Encrypted && m.plain != connUp {
			m.errText = "Messenger isn't connected yet"
			return nil
		}
		if msg.Encrypted && m.enc != connUp {
			m.errText = "Encrypted chats aren't connected yet"
			return nil
		}
	}
	prevEmoji, hadPrev := myReactionOn(msg)
	nextEmoji := strings.TrimSpace(chosenEmoji)
	if nextEmoji != "" && hadPrev && sameReaction(prevEmoji, nextEmoji) {
		nextEmoji = "" // toggle off active reaction
	}
	if nextEmoji == "" && !hadPrev {
		m.notice = "No reaction to remove"
		return nil
	}

	if st := m.states[ch.ID]; st != nil {
		for i := range st.msgs {
			if st.msgs[i].ID == msg.ID {
				applyReaction(&st.msgs[i], m.me.FBID, m.me.Name, true, nextEmoji, time.Now())
				break
			}
		}
	}

	c, fn, ctx := m.client, m.reactFn, m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return func() tea.Msg {
		var err error
		if fn != nil {
			err = fn(ctx, ch, msg, nextEmoji)
		} else {
			err = c.React(ctx, ch, msg, nextEmoji)
		}
		return reactedMsg{
			chatID:    ch.ID,
			msgID:     msg.ID,
			emoji:     nextEmoji,
			prevEmoji: prevEmoji,
			hadPrev:   hadPrev,
			err:       err,
		}
	}
}

func isPrintableEmojiInput(msg tea.KeyPressMsg) (string, bool) {
	if msg.Mod&(tea.ModCtrl|tea.ModAlt|tea.ModMeta|tea.ModHyper|tea.ModSuper) != 0 {
		return "", false
	}
	t := strings.TrimSpace(msg.Text)
	if t == "" {
		return "", false
	}
	for _, r := range t {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return "", false
		}
	}
	return t, true
}

func hasNonASCII(s string) bool {
	for _, r := range s {
		if r > 0x7f {
			return true
		}
	}
	return false
}

const maxCustomEmojiRunes = 16

func appendCustomEmoji(cur, addition string) string {
	r := []rune(cur)
	if len(r) >= maxCustomEmojiRunes {
		return cur
	}
	add := []rune(addition)
	if len(r)+len(add) > maxCustomEmojiRunes {
		add = add[:maxCustomEmojiRunes-len(r)]
	}
	return string(append(r, add...))
}

func (m Model) handleReactionPickerKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	p := m.react
	k := msg.String()
	extCommit := isExternalTextCommit(msg)
	total := len(defaultReactions) + 1 // +1 for Remove

	if p.custom {
		if !extCommit {
			switch k {
			case "esc":
				if p.customInput == "" {
					m.react = nil
				} else {
					p.custom = false
					p.customInput = ""
					p.err = ""
				}
				return m, nil
			case "tab":
				p.custom = false
				p.err = ""
				return m, nil
			case "enter":
				em := strings.TrimSpace(p.customInput)
				if em == "" {
					p.err = "Enter an emoji first"
					return m, nil
				}
				chat, target := p.chat, p.msg
				m.react = nil
				return m, m.triggerReaction(chat, target, em)
			case "backspace", "shift+backspace", "ctrl+h":
				if r := []rune(p.customInput); len(r) > 0 {
					p.customInput = string(r[:len(r)-1])
				}
				p.err = ""
				return m, nil
			}
		}
		if t, ok := isPrintableEmojiInput(msg); ok {
			p.customInput = appendCustomEmoji(p.customInput, t)
			p.err = ""
		}
		return m, nil
	}

	if !extCommit {
		switch k {
		case "esc", "q":
			m.react = nil
			return m, nil
		case "tab":
			p.custom = true
			p.err = ""
			return m, nil
		case "left", "h":
			p.sel = (p.sel - 1 + total) % total
			return m, nil
		case "right", "l":
			p.sel = (p.sel + 1) % total
			return m, nil
		case "up", "k", "down", "j":
			if p.sel < 5 {
				p.sel += 5
			} else {
				p.sel -= 5
			}
			return m, nil
		case "enter", "space", " ":
			chosen := ""
			if p.sel < len(defaultReactions) {
				chosen = defaultReactions[p.sel]
			}
			chat, target := p.chat, p.msg
			m.react = nil
			return m, m.triggerReaction(chat, target, chosen)
		case "0", "backspace", "delete":
			chat, target := p.chat, p.msg
			m.react = nil
			return m, m.triggerReaction(chat, target, "")
		case "1", "2", "3", "4", "5", "6", "7", "8", "9":
			idx := int(k[0] - '1')
			if idx >= 0 && idx < len(defaultReactions) {
				chat, target := p.chat, p.msg
				m.react = nil
				return m, m.triggerReaction(chat, target, defaultReactions[idx])
			}
			return m, nil
		}
	}
	if t, ok := isPrintableEmojiInput(msg); ok && hasNonASCII(t) {
		p.custom = true
		p.customInput = appendCustomEmoji(p.customInput, t)
		p.err = ""
	}
	return m, nil
}

func (m Model) reactionPickerBoxGeometry() (x, y, w, h int) {
	w = min(56, max(m.width-4, 28))
	h = min(10, max(m.height-2, 8))
	x = max((m.width-w)/2, 0)
	y = max((m.height-h)/2, 1)
	return
}

func (m Model) reactionPickerLayout() ([]string, []reactionBtnRect, int, int, int, int) {
	p := m.react
	x, y, w, h := m.reactionPickerBoxGeometry()
	innerW := max(w-2, 10)
	mine, hasMine := myReactionOn(p.msg)

	snippet := sanitize(strings.Join(strings.Fields(p.msg.Text), " "))
	if snippet == "" {
		snippet = "[message]"
	}
	who := sanitize(p.msg.SenderName)
	if p.msg.FromMe {
		who = "You"
	}
	if who != "" {
		snippet = who + ": " + snippet
	}
	snipLine := "  " + m.st.Dim.Render(ansi.Truncate(snippet, max(innerW-4, 8), "…"))

	renderBtn := func(idx int, keyLabel, emoji string, isRemove bool) (string, string, int) {
		lbl := keyLabel + " " + emoji
		if isRemove {
			lbl = "0 clear"
		}
		pill := " " + lbl + " "
		style := m.st.ReactPill
		switch {
		case p.sel == idx && !p.custom:
			style = m.st.Selected
		case !isRemove && hasMine && sameReaction(mine, emoji):
			style = m.st.ReactPillMine
		}
		rendered := style.Render(pill)
		return rendered, emoji, ansi.StringWidth(rendered)
	}

	buildRow := func(startIdx, count int, includeRemove bool, contentRow int) (string, []reactionBtnRect) {
		var b strings.Builder
		var rects []reactionBtnRect
		b.WriteString("  ")
		col := 2
		for i := 0; i < count; i++ {
			idx := startIdx + i
			isRem := includeRemove && idx == len(defaultReactions)
			var text, em string
			var pw int
			if isRem {
				text, em, pw = renderBtn(idx, "0", "", true)
			} else {
				keyLbl := fmt.Sprintf("%d", idx+1)
				text, em, pw = renderBtn(idx, keyLbl, defaultReactions[idx], false)
			}
			if i > 0 {
				b.WriteByte(' ')
				col++
			}
			rects = append(rects, reactionBtnRect{
				col:    x + 1 + col,
				row:    y + 1 + contentRow,
				w:      pw,
				emoji:  em,
				remove: isRem,
			})
			b.WriteString(text)
			col += pw
		}
		return b.String(), rects
	}

	row1, rects1 := buildRow(0, 5, false, 2)
	row2, rects2 := buildRow(5, 5, true, 3)
	rects := append(rects1, rects2...)

	var customLine string
	if p.custom {
		customLine, _ = renderScrolledInput("  Custom emoji: ", p.customInput, max(w-3, 6))
		if p.err != "" {
			customLine = "  " + m.st.Err.Render(p.err)
		}
	} else {
		hint := "Tab type custom emoji"
		if hasMine {
			hint += " · current: " + sanitize(mine)
		}
		customLine = "  " + m.st.Dim.Render(ansi.Truncate(hint, max(innerW-4, 8), "…"))
	}

	summaryLine := ""
	if groups := aggregateReactions(p.msg.Reactions); len(groups) > 0 {
		var parts []string
		for _, g := range groups {
			parts = append(parts, sanitize(g.emoji)+" "+strings.Join(g.names, ", "))
		}
		summaryLine = "  " + m.st.Dim.Render(ansi.Truncate("Reacted: "+strings.Join(parts, " · "), max(innerW-4, 8), "…"))
	}

	footer := " 1-9 react · 0 clear · Tab custom · Esc close"
	if p.custom {
		footer = " Enter send emoji · Tab presets · Esc back"
	}

	body := []string{
		"",
		snipLine,
		row1,
		row2,
		customLine,
		summaryLine,
		m.st.Border.Render(" " + strings.Repeat("─", max(w-4, 4))),
		m.st.Dim.Render(ansi.Truncate(footer, innerW, "…")),
	}
	return body, rects, x, y, w, h
}

func (m Model) renderReactionPicker() ([]string, int, int) {
	body, _, _, _, w, h := m.reactionPickerLayout()
	return box(m.st.Accent.Render("React"), body, w, h, m.st, true), w, h
}

func (m Model) handleReactionPickerClick(msg tea.MouseClickMsg) (tea.Model, tea.Cmd) {
	if m.react == nil || msg.Button != tea.MouseLeft {
		return m, nil
	}
	_, rects, x, y, w, h := m.reactionPickerLayout()
	if msg.X < x || msg.X >= x+w || msg.Y < y || msg.Y >= y+h {
		m.react = nil
		return m, nil
	}
	for _, r := range rects {
		if msg.Y == r.row && msg.X >= r.col && msg.X < r.col+r.w {
			chat, target := m.react.chat, m.react.msg
			chosen := r.emoji
			if r.remove {
				chosen = ""
			}
			m.react = nil
			return m, m.triggerReaction(chat, target, chosen)
		}
	}
	return m, nil
}
