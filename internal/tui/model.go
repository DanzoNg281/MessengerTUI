// Package tui is the full-screen chat interface. It only talks to Messenger
// through internal/meta, and every network call runs in a tea.Cmd so the UI
// never blocks.
package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/media"
	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/session"
	"github.com/truong/messenger-tui/internal/termimg"
)

type focusArea int

const (
	focusSidebar focusArea = iota
	focusMessages
	focusCompose
)

const (
	composeHeight = 3
	historyPage   = 30
)

type connState int

const (
	connPending connState = iota
	connUp
	connDown
)

type chatState struct {
	msgs    []meta.Message
	cursor  string
	hasMore bool
	loading bool
	loaded  bool
	note    string
	err     error
	offset  int // lines scrolled up from the bottom
}

type row struct {
	header  bool
	key     string // selection identity, stable across rebuilds
	section Section
	chat    meta.Chat
}

// Model is the Bubble Tea model for the whole screen.
type Model struct {
	ctx      context.Context
	paths    session.Paths
	opts     meta.Options
	cfg      Config
	st       Styles
	client   *meta.Client
	me       meta.Me
	width    int
	height   int
	focus    focusArea
	showHelp bool

	chats     []meta.Chat
	rows      []row
	sel       int
	sideTop   int
	collapsed map[string]bool
	filtering bool
	filter    textinput.Model

	openID   int64
	states   map[int64]*chatState
	unread   map[int64]int
	readHere map[int64]bool // opened here since the last incoming message

	compose textarea.Model
	sending int

	plain, enc  connState
	phase       string
	notice      string
	errText     string
	fatal       string
	loadingMore bool

	gfx       *gfx
	selAtt    string // key of the selected attachment
	viewer    string // key of the photo shown full size
	player    *playback
	rec       *recording
	attaching bool
	attach    textinput.Model
}

// --- messages produced by commands ---

type openedMsg struct {
	client *meta.Client
	err    error
}
type connectedMsg struct{ err error }
type encConnectedMsg struct{ err error }
type eventMsg struct{ evt meta.Event }
type historyMsg struct {
	chatID int64
	older  bool
	page   meta.HistoryPage
	err    error
}
type sentMsg struct {
	chat meta.Chat
	msg  meta.Message
	text string
	err  error
}
type moreChatsMsg struct {
	more bool
	err  error
}

// New builds the initial model. cfgNote is shown once in the status bar.
func New(ctx context.Context, paths session.Paths, cfg Config, cfgNote string, opts meta.Options, caps termimg.Caps) Model {
	ai := textinput.New()
	ai.Prompt = "📎 "
	ai.Placeholder = "path to a photo (Tab completes, Enter sends, Esc cancels)"

	ti := textinput.New()
	ti.Prompt = "/ "
	ti.Placeholder = "filter chats"

	ta := textarea.New()
	ta.Prompt = ""
	ta.ShowLineNumbers = false
	ta.Placeholder = "Type a message. Enter sends, Alt+Enter adds a new line."
	ta.SetHeight(composeHeight)
	ta.CharLimit = 0
	ta.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("shift+enter", "alt+enter", "ctrl+j"))
	styles := textarea.DefaultStyles(true)
	styles.Focused.CursorLine = lipgloss.NewStyle()
	styles.Focused.Base = lipgloss.NewStyle()
	styles.Blurred.Base = lipgloss.NewStyle()
	styles.Focused.Placeholder = lipgloss.NewStyle().Faint(true)
	styles.Blurred.Placeholder = lipgloss.NewStyle().Faint(true)
	ta.SetStyles(styles)
	ta.Blur()

	return Model{
		ctx:       ctx,
		paths:     paths,
		opts:      opts,
		cfg:       cfg,
		st:        DefaultStyles(),
		collapsed: map[string]bool{},
		states:    map[int64]*chatState{},
		unread:    map[int64]int{},
		readHere:  map[int64]bool{},
		filter:    ti,
		compose:   ta,
		phase:     "Loading your inbox…",
		notice:    cfgNote,
		gfx:       newGfx(caps),
		attach:    ai,
	}
}

// Run starts the TUI and blocks until the user quits.
func Run(ctx context.Context, paths session.Paths, opts meta.Options) error {
	if _, err := session.Load(paths); err != nil {
		return err
	}
	cfgPath := paths.Dir + "/config.toml"
	cfg, created, err := LoadConfig(cfgPath)
	note := ""
	switch {
	case err != nil:
		note = "Config ignored: " + err.Error()
	case created:
		note = "Created " + cfgPath + " (add custom categories there)"
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	caps := termimg.Detect(os.Getenv("MESSENGER_TUI_IMAGES"))
	m := New(ctx, paths, cfg, note, opts, caps)
	final, err := tea.NewProgram(m, tea.WithContext(ctx)).Run()
	if fm, ok := final.(Model); ok {
		if fm.player != nil {
			media.Stop(fm.player.cmd)
		}
		if fm.rec != nil {
			media.Stop(fm.rec.cmd)
			_ = os.Remove(fm.rec.path)
		}
		if fm.client != nil {
			fm.client.Close()
		}
	}
	if errors.Is(err, tea.ErrProgramKilled) || errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func (m Model) Init() tea.Cmd { return m.openCmd() }

// --- commands (all network work happens here, off the UI goroutine) ---

func (m Model) openCmd() tea.Cmd {
	ctx, paths, opts := m.ctx, m.paths, m.opts
	return func() tea.Msg {
		s, err := session.Load(paths)
		if err != nil {
			return openedMsg{err: err}
		}
		c, err := meta.Open(ctx, s, paths, opts)
		return openedMsg{client: c, err: err}
	}
}

func (m Model) connectCmd() tea.Cmd {
	c, ctx := m.client, m.ctx
	return func() tea.Msg { return connectedMsg{err: c.Connect(ctx, false)} }
}

func (m Model) encConnectCmd() tea.Cmd {
	c, ctx := m.client, m.ctx
	return func() tea.Msg { return encConnectedMsg{err: c.ConnectEncryption(ctx)} }
}

func (m Model) waitEvent() tea.Cmd {
	c, ctx := m.client, m.ctx
	return func() tea.Msg {
		select {
		case e := <-c.Events():
			return eventMsg{evt: e}
		case <-ctx.Done():
			return nil
		}
	}
}

func (m Model) historyCmd(chat meta.Chat, cursor string, older bool) tea.Cmd {
	c, ctx := m.client, m.ctx
	return func() tea.Msg {
		page, err := c.History(ctx, chat, cursor, historyPage)
		return historyMsg{chatID: chat.ID, older: older, page: page, err: err}
	}
}

func (m Model) sendCmd(chat meta.Chat, text string) tea.Cmd {
	c, ctx := m.client, m.ctx
	return func() tea.Msg {
		msg, err := c.Send(ctx, chat, text)
		return sentMsg{chat: chat, msg: msg, text: text, err: err}
	}
}

func (m Model) moreChatsCmd() tea.Cmd {
	c, ctx := m.client, m.ctx
	return func() tea.Msg {
		more, err := c.LoadMoreChats(ctx)
		return moreChatsMsg{more: more, err: err}
	}
}

// --- update ---

// Update handles a message, then lazily loads visible media and keeps
// inline pictures in sync with the layout.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	res, cmd := m.update(msg)
	nm, ok := res.(Model)
	if !ok || nm.gfx == nil {
		return res, cmd
	}
	if _, isSync := msg.(gfxSyncMsg); isSync {
		return nm, cmd
	}
	return nm, tea.Batch(cmd, nm.afterUpdate())
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case mediaReadyMsg:
		return m.handleMediaReady(msg)
	case sixelReadyMsg:
		if e := m.gfx.entries[msg.key]; e != nil {
			e.sixel[msg.size] = msg.seq
			delete(e.sixing, msg.size)
		}
		m.gfx.sig = "" // force a redraw with the new picture
		return m, nil
	case gfxSyncMsg:
		return m, m.syncGraphics(msg.seq)
	case playStartedMsg:
		if msg.err != nil {
			m.errText = "Can't play: " + msg.err.Error()
			return m, nil
		}
		m.player = msg.p
		m.notice = ""
		return m, tea.Batch(waitPlay(msg.p), tick())
	case playDoneMsg:
		if m.player != nil && m.player.key == msg.key {
			m.player = nil
		}
		return m, nil
	case tickMsg:
		if m.player != nil || m.rec != nil {
			return m, tick()
		}
		return m, nil
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.layout()
		m.gfx.sig = "" // pictures must be placed again
		return m, nil

	case openedMsg:
		if msg.err != nil {
			m.phase = ""
			if errors.Is(msg.err, meta.ErrSessionExpired) || errors.Is(msg.err, session.ErrNotSignedIn) {
				m.fatal = "Your Facebook session has expired or was signed out. Press q, then run: messenger-tui login"
			} else {
				m.fatal = "Couldn't load Messenger: " + msg.err.Error()
			}
			return m, nil
		}
		m.client = msg.client
		m.me = msg.client.Me()
		m.refreshChats()
		m.phase = "Connecting…"
		return m, m.connectCmd()

	case connectedMsg:
		if msg.err != nil {
			m.plain = connDown
			m.phase = ""
			m.errText = msg.err.Error()
			return m, nil
		}
		m.plain = connUp
		m.phase = "Connecting to encrypted chats…"
		cmds := []tea.Cmd{m.waitEvent(), m.encConnectCmd()}
		if ch, ok := m.openChat(); ok && !m.state(ch.ID).loaded && !m.state(ch.ID).loading {
			cmds = append(cmds, m.loadLatest(ch))
		}
		return m, tea.Batch(cmds...)

	case encConnectedMsg:
		m.phase = ""
		if msg.err != nil {
			m.enc = connDown
			m.errText = msg.err.Error() + " (plain chats still work)"
		} else {
			m.enc = connUp
		}
		return m, nil

	case eventMsg:
		if msg.evt == nil {
			return m, nil
		}
		m.handleEvent(msg.evt)
		return m, m.waitEvent()

	case historyMsg:
		return m.handleHistory(msg)

	case sentMsg:
		m.sending--
		if msg.err != nil {
			m.errText = "Not sent: " + msg.err.Error()
			if strings.TrimSpace(m.compose.Value()) == "" && msg.chat.ID == m.openID {
				m.compose.SetValue(msg.text)
			}
			return m, nil
		}
		m.errText = ""
		st := m.state(msg.chat.ID)
		st.msgs = mergeMessages(st.msgs, []meta.Message{msg.msg})
		st.offset = 0
		m.refreshChats()
		return m, nil

	case moreChatsMsg:
		m.loadingMore = false
		if msg.err != nil {
			m.errText = "Loading more chats: " + msg.err.Error()
		} else if !msg.more {
			m.notice = "No more chats to load."
		} else {
			m.notice = ""
		}
		m.refreshChats()
		return m, nil

	case tea.KeyPressMsg:
		return m.handleKey(msg)

	case tea.MouseWheelMsg:
		return m.handleWheel(msg)

	case tea.PasteMsg:
		if m.focus == focusCompose {
			var cmd tea.Cmd
			m.compose, cmd = m.compose.Update(msg)
			return m, cmd
		}
		if m.filtering {
			var cmd tea.Cmd
			m.filter, cmd = m.filter.Update(msg)
			m.rebuildRows()
			return m, cmd
		}
	}
	return m, nil
}

func (m *Model) handleEvent(evt meta.Event) {
	switch e := evt.(type) {
	case meta.StatusEvent:
		state := connDown
		if e.Connected {
			state = connUp
		}
		if e.Component == "encrypted" {
			m.enc = state
		} else {
			m.plain = state
		}
		if e.Err != nil {
			m.errText = e.Component + ": " + e.Err.Error()
		} else if e.Connected && strings.HasPrefix(m.errText, e.Component+":") {
			m.errText = ""
		}
	case meta.MessageEvent:
		msg := e.Message
		if st, ok := m.states[msg.ChatID]; ok && st.loaded {
			atBottom := st.offset == 0
			st.msgs = mergeMessages(st.msgs, []meta.Message{msg})
			if atBottom {
				st.offset = 0
			}
		}
		if !msg.FromMe && (msg.ChatID != m.openID || m.focus == focusSidebar && m.filtering) {
			m.unread[msg.ChatID]++
			m.readHere[msg.ChatID] = false
		}
		m.refreshChats()
	}
}

func (m Model) handleHistory(msg historyMsg) (tea.Model, tea.Cmd) {
	st := m.state(msg.chatID)
	st.loading = false
	if msg.err != nil {
		if errors.Is(msg.err, meta.ErrNeedHistoryPIN) {
			st.note = "Older encrypted messages are locked. Quit and run `messenger-tui restore-history` once to unlock them. New messages show up here as they arrive."
			st.hasMore = false
			st.loaded = true
		} else {
			st.err = msg.err
			st.loaded = !msg.older && len(st.msgs) > 0 || msg.older
		}
		return m, nil
	}
	st.err = nil
	if msg.page.Note != "" {
		st.note = msg.page.Note
	}
	st.msgs = mergeMessages(st.msgs, msg.page.Messages)
	st.cursor, st.hasMore = msg.page.Cursor, msg.page.HasMore
	if !msg.older {
		st.loaded = true
		st.offset = 0
	}
	// If the first page doesn't fill the screen, fetch one more right away.
	if ch, ok := m.openChat(); ok && ch.ID == msg.chatID && st.hasMore && len(m.messageLines(ch, st)) < m.msgAreaHeight() {
		st.loading = true
		return m, m.historyCmd(ch, st.cursor, true)
	}
	return m, nil
}

// mergeMessages adds msgs to existing, drops duplicates (by ID, or by
// sender+text within a minute for messages without an ID) and sorts by time.
func mergeMessages(existing, msgs []meta.Message) []meta.Message {
	out := slices.Clone(existing)
	for _, n := range msgs {
		dup := false
		for i := range out {
			o := &out[i]
			if n.ID != "" && o.ID == n.ID {
				dup = true
				break
			}
			if (n.ID == "" || o.ID == "") && o.FromMe == n.FromMe && o.Text == n.Text && absDur(o.Time.Sub(n.Time)) < time.Minute {
				if o.ID == "" {
					o.ID = n.ID
				}
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, n)
		}
	}
	slices.SortStableFunc(out, func(a, b meta.Message) int { return a.Time.Compare(b.Time) })
	return out
}

func absDur(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

func (m *Model) state(id int64) *chatState {
	st := m.states[id]
	if st == nil {
		st = &chatState{}
		m.states[id] = st
	}
	return st
}

func (m Model) openChat() (meta.Chat, bool) {
	for _, ch := range m.chats {
		if ch.ID == m.openID {
			return ch, true
		}
	}
	return meta.Chat{}, false
}

func (m *Model) loadLatest(ch meta.Chat) tea.Cmd {
	st := m.state(ch.ID)
	if m.client == nil || st.loading {
		return nil
	}
	st.loading = true
	return m.historyCmd(ch, "", false)
}

func (m *Model) loadOlder() tea.Cmd {
	ch, ok := m.openChat()
	if !ok || m.client == nil {
		return nil
	}
	st := m.state(ch.ID)
	if st.loading || !st.hasMore || !st.loaded {
		return nil
	}
	st.loading = true
	return m.historyCmd(ch, st.cursor, true)
}

func (m *Model) activate(ch meta.Chat) tea.Cmd {
	m.openID = ch.ID
	m.unread[ch.ID] = 0
	m.readHere[ch.ID] = true
	m.errText = ""
	m.notice = ""
	st := m.state(ch.ID)
	m.rebuildRows()
	if !st.loaded && m.plain == connUp {
		return m.loadLatest(ch)
	}
	return nil
}

func (m *Model) refreshChats() {
	if m.client == nil {
		return
	}
	m.chats = m.client.Chats()
	m.rebuildRows()
}

func (m *Model) rebuildRows() {
	selKey := ""
	if m.sel >= 0 && m.sel < len(m.rows) {
		selKey = m.rows[m.sel].key
	}
	var rows []row
	if m.filtering && strings.TrimSpace(m.filter.Value()) != "" {
		sec := Section{Key: "results", Name: "Results"}
		sec.Chats = FilterChats(m.chats, m.filter.Value())
		rows = append(rows, row{header: true, key: "h:results", section: sec})
		for _, ch := range sec.Chats {
			rows = append(rows, row{key: fmt.Sprintf("c:results:%d", ch.ID), section: sec, chat: ch})
		}
		if selKey == "" || !strings.HasPrefix(selKey, "c:results:") {
			selKey = ""
			if len(rows) > 1 {
				selKey = rows[1].key
			}
		}
	} else {
		for _, sec := range BuildSections(m.chats, m.cfg) {
			rows = append(rows, row{header: true, key: "h:" + sec.Key, section: sec})
			if m.collapsed[sec.Key] {
				continue
			}
			for _, ch := range sec.Chats {
				rows = append(rows, row{key: fmt.Sprintf("c:%s:%d", sec.Key, ch.ID), section: sec, chat: ch})
			}
		}
	}
	m.rows = rows
	m.sel = 0
	for i, r := range rows {
		if r.key == selKey {
			m.sel = i
			break
		}
	}
	if selKey == "" && len(rows) > 1 && !m.filtering {
		m.sel = 1
	}
	m.clampSidebar()
}

func (m *Model) clampSidebar() {
	if m.sel >= len(m.rows) {
		m.sel = len(m.rows) - 1
	}
	if m.sel < 0 {
		m.sel = 0
	}
	h := m.sidebarRowsHeight()
	if h <= 0 {
		return
	}
	if m.sel < m.sideTop {
		m.sideTop = m.sel
	}
	if m.sel >= m.sideTop+h {
		m.sideTop = m.sel - h + 1
	}
	if m.sideTop < 0 {
		m.sideTop = 0
	}
}

func (m *Model) setFocus(f focusArea) tea.Cmd {
	m.focus = f
	if f == focusCompose {
		return m.compose.Focus()
	}
	m.compose.Blur()
	return nil
}

func (m Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	if k == "ctrl+c" {
		return m, m.quit()
	}
	if m.showHelp {
		m.showHelp = false
		return m, nil
	}
	if m.fatal != "" {
		if k == "q" || k == "esc" {
			return m, m.quit()
		}
		return m, nil
	}

	// Voice recording: Enter sends, Esc discards.
	if m.rec != nil {
		switch k {
		case "enter", "ctrl+r":
			return m, m.finishRecording(true)
		case "esc":
			return m, m.finishRecording(false)
		}
		return m, nil
	}

	// Photo path prompt.
	if m.attaching {
		switch k {
		case "esc":
			m.attaching = false
			m.attach.SetValue("")
			m.attach.Blur()
			return m, m.setFocus(focusCompose)
		case "enter":
			path := m.attach.Value()
			m.attaching = false
			m.attach.SetValue("")
			m.attach.Blur()
			return m, tea.Batch(m.setFocus(focusCompose), m.sendImageCmd(path))
		case "tab":
			done, names := CompletePath(m.attach.Value())
			m.attach.SetValue(done)
			m.attach.CursorEnd()
			if len(names) > 1 {
				if len(names) > 8 {
					names = append(names[:8], "…")
				}
				m.notice = strings.Join(names, "  ")
			} else {
				m.notice = ""
			}
			return m, nil
		}
		var cmd tea.Cmd
		m.attach, cmd = m.attach.Update(msg)
		return m, cmd
	}

	// Full-size photo viewer.
	if m.viewer != "" {
		switch k {
		case "esc", "q", "o", "enter", "backspace":
			m.viewer = ""
		case "O":
			if e := m.gfx.entries[m.viewer]; e != nil && e.path != "" {
				if err := media.OpenExternal(e.path); err != nil {
					m.errText = err.Error()
				}
			}
		}
		return m, nil
	}

	switch k {
	case "ctrl+r":
		return m, m.startRecording()
	case "ctrl+f":
		if _, ok := m.openChat(); !ok {
			m.errText = "Open a chat first"
			return m, nil
		}
		m.attaching = true
		m.compose.Blur()
		m.focus = focusCompose
		return m, m.attach.Focus()
	}

	if m.filtering {
		switch k {
		case "esc":
			m.filtering = false
			m.filter.SetValue("")
			m.filter.Blur()
			m.rebuildRows()
			return m, nil
		case "enter":
			if m.sel < len(m.rows) && !m.rows[m.sel].header {
				ch := m.rows[m.sel].chat
				m.filtering = false
				m.filter.SetValue("")
				m.filter.Blur()
				cmd := m.activate(ch)
				m.rebuildRows()
				return m, tea.Batch(cmd, m.setFocus(focusCompose))
			}
			return m, nil
		case "up", "ctrl+k", "ctrl+p":
			m.moveSel(-1)
			return m, nil
		case "down", "ctrl+j", "ctrl+n":
			m.moveSel(1)
			return m, nil
		}
		var cmd tea.Cmd
		m.filter, cmd = m.filter.Update(msg)
		m.rebuildRows()
		return m, cmd
	}

	switch k {
	case "tab":
		return m, m.setFocus((m.focus + 1) % 3)
	case "shift+tab":
		return m, m.setFocus((m.focus + 2) % 3)
	}

	if m.focus == focusCompose {
		switch k {
		case "esc":
			return m, m.setFocus(focusSidebar)
		case "enter":
			text := strings.TrimSpace(m.compose.Value())
			ch, ok := m.openChat()
			if text == "" || !ok || m.client == nil {
				return m, nil
			}
			if path, isAttach := strings.CutPrefix(text, "/attach "); isAttach {
				m.compose.Reset()
				return m, m.sendImageCmd(path)
			}
			if ch.Encrypted && m.enc != connUp {
				m.errText = "Encrypted chats aren't connected yet; try again in a moment."
				return m, nil
			}
			m.compose.Reset()
			m.sending++
			return m, m.sendCmd(ch, text)
		case "pgup":
			return m, m.scroll(m.msgAreaHeight() - 1)
		case "pgdown":
			return m, m.scroll(-(m.msgAreaHeight() - 1))
		}
		var cmd tea.Cmd
		m.compose, cmd = m.compose.Update(msg)
		return m, cmd
	}

	switch k {
	case "q":
		return m, m.quit()
	case "?":
		m.showHelp = true
		return m, nil
	case "/":
		m.filtering = true
		m.focus = focusSidebar
		m.compose.Blur()
		m.rebuildRows()
		return m, m.filter.Focus()
	case "ctrl+n":
		if m.client != nil && m.plain == connUp && !m.loadingMore {
			m.loadingMore = true
			m.notice = "Loading more chats…"
			return m, m.moreChatsCmd()
		}
		return m, nil
	case "i":
		if _, ok := m.openChat(); ok {
			return m, m.setFocus(focusCompose)
		}
	}

	if m.focus == focusSidebar {
		switch k {
		case "up", "k":
			m.moveSel(-1)
		case "down", "j":
			m.moveSel(1)
		case "pgup":
			m.moveSel(-m.sidebarRowsHeight())
		case "pgdown":
			m.moveSel(m.sidebarRowsHeight())
		case "home", "g":
			m.sel = 0
			m.clampSidebar()
		case "end", "G":
			m.sel = len(m.rows) - 1
			m.clampSidebar()
		case "left", "h":
			if m.sel < len(m.rows) {
				m.collapsed[m.rows[m.sel].section.Key] = true
				m.selectKey("h:" + m.rows[m.sel].section.Key)
			}
		case "right", "l":
			if m.sel < len(m.rows) {
				m.collapsed[m.rows[m.sel].section.Key] = false
				m.rebuildRows()
			}
		case "enter", "space", " ":
			if m.sel >= len(m.rows) {
				return m, nil
			}
			r := m.rows[m.sel]
			if r.header {
				m.collapsed[r.section.Key] = !m.collapsed[r.section.Key]
				m.rebuildRows()
				return m, nil
			}
			cmd := m.activate(r.chat)
			if k == "enter" {
				return m, tea.Batch(cmd, m.setFocus(focusCompose))
			}
			return m, cmd
		}
		return m, nil
	}

	// focusMessages
	switch k {
	case "up", "k":
		return m, m.scroll(1)
	case "down", "j":
		return m, m.scroll(-1)
	case "pgup", "ctrl+u", "b":
		return m, m.scroll(m.msgAreaHeight() - 1)
	case "pgdown", "ctrl+d", "f":
		return m, m.scroll(-(m.msgAreaHeight() - 1))
	case "home", "g":
		return m, m.scroll(1 << 30)
	case "end", "G":
		if ch, ok := m.openChat(); ok {
			m.state(ch.ID).offset = 0
		}
	case "[", "N":
		return m, m.moveMediaSelection(-1)
	case "]", "n":
		return m, m.moveMediaSelection(1)
	case "enter", "o":
		if len(m.chatMedia()) > 0 {
			return m, m.openSelected(false)
		}
		if k == "enter" {
			if _, ok := m.openChat(); ok {
				return m, m.setFocus(focusCompose)
			}
		}
	case "O":
		return m, m.openSelected(true)
	case "p", "space", " ":
		if md, ok := m.selectedMedia(); ok && md.Kind == meta.MediaVoice {
			m.selAtt = md.Key()
			return m, m.togglePlay(md)
		}
		if m.player != nil {
			media.Stop(m.player.cmd)
			m.player = nil
		}
	case "esc":
		m.selAtt = ""
	}
	return m, nil
}

// handleWheel scrolls whichever pane is under the pointer, so the wheel
// works without first moving focus there with Tab.
func (m Model) handleWheel(msg tea.MouseWheelMsg) (tea.Model, tea.Cmd) {
	if m.showHelp || m.fatal != "" {
		return m, nil
	}
	const step = 3
	d := 0
	switch msg.Button {
	case tea.MouseWheelUp:
		d = step
	case tea.MouseWheelDown:
		d = -step
	default:
		return m, nil
	}
	if msg.X < m.sidebarWidth() {
		m.moveSel(-d)
		return m, nil
	}
	return m, m.scroll(d)
}

func (m *Model) selectKey(k string) {
	m.rebuildRows()
	for i, r := range m.rows {
		if r.key == k {
			m.sel = i
		}
	}
	m.clampSidebar()
}

func (m *Model) moveSel(d int) {
	m.sel += d
	m.clampSidebar()
}

// scroll moves the message view up (positive) or down; reaching the top
// asks for older messages.
func (m *Model) scroll(d int) tea.Cmd {
	ch, ok := m.openChat()
	if !ok {
		return nil
	}
	st := m.state(ch.ID)
	lines := m.messageLines(ch, st)
	maxOff := max(0, len(lines)-m.msgAreaHeight())
	st.offset = min(max(st.offset+d, 0), maxOff)
	if d > 0 && st.offset >= maxOff {
		return m.loadOlder()
	}
	return nil
}

// --- layout ---

func (m Model) sidebarWidth() int {
	return min(max(m.width*30/100, 22), 42)
}

func (m Model) bodyHeight() int { return max(m.height-1, 0) }

func (m Model) sidebarRowsHeight() int { return m.bodyHeight() - 2 }

func (m Model) rightWidth() int { return max(m.width-m.sidebarWidth()-1, 0) }

func (m Model) msgAreaHeight() int { return max(m.bodyHeight()-2-composeHeight-1, 1) }

func (m *Model) layout() {
	m.compose.SetWidth(max(m.rightWidth()-1, 10))
	m.compose.SetHeight(composeHeight)
	m.filter.SetWidth(max(m.sidebarWidth()-4, 5))
	m.clampSidebar()
}

func (m Model) messageLines(ch meta.Chat, st *chatState) []string {
	lines, _, _ := m.messageLinesEx(ch, st)
	return lines
}

// messageLinesEx also returns where attachments are and how many status
// lines come before the rendered messages.
func (m Model) messageLinesEx(ch meta.Chat, st *chatState) ([]string, []MediaSpan, int) {
	w := m.rightWidth() - 1
	var lines []string
	switch {
	case st.loading && st.hasMore:
		lines = append(lines, m.st.Dim.Render("  Loading older messages…"))
	case st.hasMore:
		lines = append(lines, m.st.Dim.Render("  ↑ scroll up for older messages"))
	case st.loaded && st.note == "":
		lines = append(lines, m.st.Dim.Render("  Start of the loaded conversation"))
	}
	if st.note != "" {
		for _, l := range strings.Split(ansi.Wrap(st.note, max(w-2, 8), ""), "\n") {
			lines = append(lines, m.st.Warn.Render("  "+l))
		}
	}
	prefix := len(lines)
	body, spans := RenderMessagesEx(st.msgs, w, time.Now(), m.st, func(_, _ int, md meta.Media, width int) []string {
		return m.mediaLines(md, width)
	})
	lines = append(lines, body...)
	if st.err != nil {
		lines = append(lines, m.st.Err.Render("  Couldn't load messages: "+st.err.Error()))
	}
	return lines, spans, prefix
}
