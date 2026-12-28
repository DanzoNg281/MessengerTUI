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

	"github.com/truong/messenger-tui/internal/giphy"
	"github.com/truong/messenger-tui/internal/media"
	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/session"
	"github.com/truong/messenger-tui/internal/termimg"
	"github.com/truong/messenger-tui/internal/vnime"
)

type focusArea int

const (
	focusSidebar focusArea = iota
	focusMessages
	focusCompose
)

const (
	historyPage = 30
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

	draft       string
	draftReply  *replyTarget
	sending     int
	failed      []failedSend
	firstUnread string
	unreadCount int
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

	openID      int64
	states      map[int64]*chatState
	unread      map[int64]int
	readHere    map[int64]bool                         // opened here since the last incoming message
	markingRead map[int64]bool                         // per-chat in-flight MarkRead dedup
	markReadFn  func(context.Context, meta.Chat) error // optional override for tests

	compose  textarea.Model
	sending  int
	vn       *vnime.Engine
	vnMethod vnime.Method
	vnActive bool

	plain, enc    connState
	phase         string
	notice        string
	errText       string
	errPage       int
	fatal         string
	loadingMore   bool
	confirmQuit   bool
	blurred       bool
	unreadOnly    bool
	sidebarHidden bool
	dialog        *dialog
	recentEmoji   []string
	clipboardBusy bool
	changing      map[string]bool
	changeFn      func(context.Context, meta.Chat, meta.Message, string, bool) error

	gfx          *gfx
	selAtt       string // key of the selected attachment
	viewer       string // key of the photo shown full size
	viewerPaused bool   // true when an animated GIF in the viewer is paused
	video        *videoPlayer
	videoHooks   *videoHooks
	player       *playback
	pal          *palette
	picker       *picker
	gif          *gifSearch
	giphy        *giphy.Client
	vrec         *voiceRec
	react        *reactionPicker
	reactFn      func(context.Context, meta.Chat, meta.Message, string) error
	replyTo      *replyTarget
	sendReplyFn  func(context.Context, meta.Chat, string, meta.Message) (meta.Message, error)
	openURLFn    func(string) error
	showManual   bool
	docTop       int
	selMsg       string // key of the selected message
	typing       map[int64]typingInfo
	spin         int
	lastDir      map[pickKind]string
	cfgPath      string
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
	outgoing
	msg meta.Message
	err error
}
type moreChatsMsg struct {
	more bool
	err  error
}
type markedReadMsg struct {
	chatID        int64
	err           error
	explicit      bool
	restoreUnread bool
	previousCount int
}
type reactedMsg struct {
	chatID    int64
	msgID     string
	emoji     string
	prevEmoji string
	hadPrev   bool
	err       error
}
type urlOpenedMsg struct {
	url string
	err error
}

// New builds the initial model. cfgNote is shown once in the status bar.
func New(ctx context.Context, paths session.Paths, cfg Config, cfgNote string, opts meta.Options, caps termimg.Caps) Model {
	ti := textinput.New()
	ti.Prompt = "/ "
	ti.Placeholder = "filter chats"
	ti.SetVirtualCursor(false)

	ta := textarea.New()
	ta.Prompt = ""
	ta.ShowLineNumbers = false
	ta.Placeholder = "Aa  Type a message…"
	ta.SetHeight(2)
	ta.CharLimit = 0
	ta.SetVirtualCursor(false)
	ta.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("shift+enter", "alt+enter", "ctrl+j"))
	ta.Blur()

	vnMethod := vnime.Telex
	vnActive := false
	if parsed, ok := vnime.ParseMethod(cfg.EffectiveVietnameseInput()); ok && parsed != vnime.Off {
		vnMethod = parsed
		vnActive = true
	}
	engineMethod := vnime.Off
	if vnActive {
		engineMethod = vnMethod
	}

	st := stylesFor(ThemeByName(cfg.Theme))
	m := Model{
		ctx:         ctx,
		paths:       paths,
		opts:        opts,
		cfg:         cfg,
		st:          st,
		collapsed:   map[string]bool{},
		states:      map[int64]*chatState{},
		unread:      map[int64]int{},
		readHere:    map[int64]bool{},
		markingRead: map[int64]bool{},
		changing:    map[string]bool{},
		filter:      ti,
		compose:     ta,
		vn:          vnime.New(engineMethod),
		vnMethod:    vnMethod,
		vnActive:    vnActive,
		phase:       "Loading your inbox…",
		notice:      cfgNote,
		gfx:         newGfx(caps),
		giphy:       giphy.New(giphy.ResolveAPIKey(cfg.GiphyAPIKey)),
		typing:      map[int64]typingInfo{},
		lastDir:     map[pickKind]string{},
	}
	m.applyComposeStyles()
	return m
}

// applyComposeStyles themes the compose box and filter input.
func (m *Model) applyComposeStyles() {
	styles := textarea.DefaultStyles(true)
	styles.Focused.CursorLine = lipgloss.NewStyle()
	styles.Focused.Base = lipgloss.NewStyle()
	styles.Blurred.Base = lipgloss.NewStyle()
	styles.Focused.Text = lipgloss.NewStyle()
	styles.Blurred.Text = m.st.Dim
	styles.Focused.Placeholder = m.st.Dim
	styles.Blurred.Placeholder = m.st.Dim
	styles.Cursor.Color = nil
	styles.Cursor.Shape = tea.CursorBar
	styles.Cursor.Blink = true
	m.compose.SetStyles(styles)

	fStyles := m.filter.Styles()
	fStyles.Cursor.Color = nil
	fStyles.Cursor.Shape = tea.CursorBar
	fStyles.Cursor.Blink = true
	m.filter.SetStyles(fStyles)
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
	m.cfgPath = cfgPath
	final, err := tea.NewProgram(m, tea.WithContext(ctx)).Run()
	if fm, ok := final.(Model); ok {
		if fm.gif != nil {
			fm.gif.cancelAnim()
		}
		fm.closeVideo()
		if fm.player != nil {
			media.Stop(fm.player.cmd)
		}
		if fm.vrec != nil {
			media.Stop(fm.vrec.cmd)
			if fm.vrec.player != nil {
				media.Stop(fm.vrec.player)
			}
			_ = os.Remove(fm.vrec.path)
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

func (m Model) moreChatsCmd() tea.Cmd {
	c, ctx := m.client, m.ctx
	return func() tea.Msg {
		more, err := c.LoadMoreChats(ctx)
		return moreChatsMsg{more: more, err: err}
	}
}

// markReadCmd schedules an async MarkRead for ch with per-chat in-flight dedup.
// When force is true, it invokes MarkRead even if local unread counters are 0
// (used to flush pending E2EE receipt IDs after history loads).
func (m *Model) markReadCmd(ch meta.Chat, force bool) tea.Cmd {
	if m.cfg.ManualRead || m.blurred {
		return nil
	}
	return m.sendReceipt(ch, force)
}

func (m *Model) sendReceipt(ch meta.Chat, force bool) tea.Cmd {
	if ch.ID == 0 || m.markingRead[ch.ID] {
		return nil
	}
	if m.markReadFn == nil {
		if m.client == nil {
			return nil
		}
		if !ch.Encrypted && m.plain != connUp {
			return nil
		}
		if ch.Encrypted && m.plain != connUp && m.enc != connUp {
			return nil
		}
	}
	if !force && !ch.Unread && ch.UnreadCount <= 0 && m.unread[ch.ID] <= 0 {
		return nil
	}
	if m.markingRead == nil {
		m.markingRead = map[int64]bool{}
	}
	m.markingRead[ch.ID] = true
	c, fn, ctx := m.client, m.markReadFn, m.ctx
	return func() tea.Msg {
		var err error
		if fn != nil {
			err = fn(ctx, ch)
		} else {
			err = c.MarkRead(ctx, ch)
		}
		return markedReadMsg{chatID: ch.ID, err: err}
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
	if nm.errText != m.errText || nm.openID != m.openID || nm.width != m.width {
		nm.errPage = 0
	}
	if _, isSync := msg.(gfxSyncMsg); isSync {
		return nm, cmd
	}
	cmds := []tea.Cmd{cmd, nm.afterUpdate()}
	if !nm.gfx.spinning && nm.busy() {
		nm.gfx.spinning = true
		cmds = append(cmds, spinTick())
	}
	return nm, tea.Batch(cmds...)
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg.(type) {
	case tea.MouseClickMsg, tea.MouseWheelMsg, tea.PasteMsg:
		m.confirmQuit = false
	}
	switch msg := msg.(type) {
	case tea.BlurMsg:
		m.blurred = true
		return m, nil
	case tea.FocusMsg:
		m.blurred = false
		if st := m.states[m.openID]; st != nil && st.loaded && st.offset == 0 && !m.overlayOpen() && !m.filtering {
			cmd := m.readOpen(false)
			return m, cmd
		}
		return m, nil
	case clipboardImageMsg:
		return m.clipboardResult(msg)
	case changedMsg:
		return m.changeResult(msg)
	case notificationErr:
		m.notice = "Desktop notifications unavailable"
		return m, nil
	case mediaReadyMsg:
		return m.handleMediaReady(msg)
	case sixelReadyMsg:
		if e := m.lookupPlacementEntry(msg.key); e != nil {
			if msg.fullRows > 0 && (msg.cropTop > 0 || msg.size[1] < msg.fullRows) {
				if e.sixelCrop == nil {
					e.sixelCrop = map[[5]int]string{}
				}
				ck := [5]int{msg.frame, msg.size[0], msg.size[1], msg.cropTop, msg.fullRows}
				if len(e.sixelCrop) >= maxSixelCropCache {
					clear(e.sixelCrop)
				}
				e.sixelCrop[ck] = msg.seq
				delete(e.sixingCrop, ck)
			} else {
				if e.sixel == nil {
					e.sixel = map[[3]int]string{}
				}
				k := [3]int{msg.frame, msg.size[0], msg.size[1]}
				e.sixel[k] = msg.seq
				delete(e.sixing, k)
			}
		}
		return m, nil
	case kittyEncodedMsg:
		return m.handleKittyEncoded(msg)
	case gfxSyncMsg:
		return m, m.handleGfxSync(msg.seq)
	case animTickMsg:
		return m.handleAnimTick(msg)
	case videoProbedMsg:
		return m.handleVideoProbed(msg)
	case videoStartedMsg:
		return m.handleVideoStarted(msg)
	case videoAudioStartedMsg:
		return m.handleVideoAudioStarted(msg)
	case videoFrameMsg:
		return m.handleVideoFrame(msg)
	case videoTickMsg:
		return m.handleVideoTick(msg)
	case videoExtStartedMsg:
		return m.handleVideoExtStarted(msg)
	case videoExtDoneMsg:
		return m.handleVideoExtDone()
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
		if m.player != nil {
			return m, tick()
		}
		return m, nil
	case spinMsg:
		m.spin++
		m.gfx.spinning = false
		if m.vrec != nil && m.vrec.state == recRecording {
			m.vrec.levels = append(m.vrec.levels, media.TailLevel(m.vrec.path))
			if len(m.vrec.levels) > 400 {
				m.vrec.levels = m.vrec.levels[len(m.vrec.levels)-400:]
			}
		}
		if m.busy() {
			m.gfx.spinning = true
			return m, spinTick()
		}
		return m, nil
	case previewMsg:
		m.gfx.previews[msg.path] = msg.e
		return m, nil
	case gifDebounceMsg:
		return m.handleGifDebounce(msg)
	case gifResultsMsg:
		return m.handleGifResults(msg)
	case gifPreviewMsg:
		m.gfx.previews[msg.key] = msg.e
		return m, nil
	case gifAnimPreviewMsg:
		return m.handleGifAnimPreview(msg)
	case clipMsg:
		return m, nil
	case recPlayDoneMsg:
		if m.vrec != nil {
			m.vrec.playing = false
		}
		return m, nil
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.layout()
		if m.video != nil {
			return m, m.handleVideoResize()
		}
		m.gfx.dirty = true // pictures must be placed again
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
		if ch, ok := m.openChat(); ok {
			if !m.state(ch.ID).loaded && !m.state(ch.ID).loading {
				cmds = append(cmds, m.loadLatest(ch))
			}
			if m.readHere[ch.ID] {
				cmds = append(cmds, m.markReadCmd(ch, false))
			}
		}
		return m, tea.Batch(cmds...)

	case encConnectedMsg:
		m.phase = ""
		if msg.err != nil {
			m.enc = connDown
			m.errText = msg.err.Error() + " (plain chats still work)"
		} else {
			m.enc = connUp
			m.refreshChats()
			if ch, ok := m.openChat(); ok && ch.Encrypted && m.readHere[ch.ID] {
				return m, m.markReadCmd(ch, true)
			}
		}
		return m, nil

	case eventMsg:
		if msg.evt == nil {
			return m, nil
		}
		evtCmd := m.handleEvent(msg.evt)
		return m, tea.Batch(m.waitEvent(), evtCmd)

	case markedReadMsg:
		delete(m.markingRead, msg.chatID)
		if msg.explicit && msg.err != nil {
			if msg.restoreUnread {
				m.readHere[msg.chatID] = false
				m.unread[msg.chatID] += msg.previousCount
				m.rebuildRows()
			}
			m.errText = "Could not mark chat read: " + msg.err.Error()
		}
		if msg.err == nil && m.client != nil {
			m.refreshChats()
		}
		return m, nil

	case reactedMsg:
		if msg.err != nil {
			if st := m.states[msg.chatID]; st != nil {
				for i := range st.msgs {
					if st.msgs[i].ID == msg.msgID {
						prev := ""
						if msg.hadPrev {
							prev = msg.prevEmoji
						}
						applyReaction(&st.msgs[i], m.me.FBID, m.me.Name, true, prev, time.Now())
						break
					}
				}
			}
			m.errText = "Couldn't react: " + msg.err.Error()
			return m, nil
		}
		m.errText = ""
		if msg.emoji == "" {
			m.notice = "Removed reaction"
		} else {
			m.notice = "Reacted " + msg.emoji
		}
		return m, nil

	case urlOpenedMsg:
		if msg.err != nil {
			m.errText = "Couldn't open link: " + msg.err.Error()
		} else {
			m.errText = ""
			m.notice = "Opened link in browser"
		}
		return m, nil

	case historyMsg:
		return m.handleHistory(msg)

	case sentMsg:
		m.finishSend(msg)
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

	case tea.MouseClickMsg:
		return m.handleClick(msg)

	case tea.PasteMsg:
		if m.fatal != "" {
			return m, nil
		}
		if m.dialog != nil {
			return m.dialogPaste(msg)
		}
		if m.pal != nil {
			text := sanitize(strings.ReplaceAll(strings.ReplaceAll(msg.Content, "\r\n", " "), "\n", " "))
			if text != "" {
				m.pal.searching = true
				m.pal.query += text
				m.pal.sel, m.pal.top = 0, 0
			}
			return m, nil
		}
		if m.picker != nil {
			text := strings.TrimSpace(sanitize(strings.ReplaceAll(strings.ReplaceAll(msg.Content, "\r\n", " "), "\n", " ")))
			if text != "" {
				if m.picker.typing {
					m.picker.input += text
					m.picker.err = ""
				} else if strings.HasPrefix(text, "http://") || strings.HasPrefix(text, "https://") || strings.HasPrefix(text, "/") || strings.HasPrefix(text, "~/") {
					m.picker.typing = true
					m.picker.input = text
					m.picker.err = ""
				} else {
					m.picker.filter += text
					m.picker.sel = 0
					m.picker.err = ""
					return m, m.previewCmd()
				}
			}
			return m, nil
		}
		if m.gif != nil {
			return m.handleGifPaste(msg)
		}
		if m.react != nil {
			text := strings.TrimSpace(sanitize(strings.ReplaceAll(strings.ReplaceAll(msg.Content, "\r\n", " "), "\n", " ")))
			if text != "" {
				m.react.custom = true
				m.react.customInput += text
				m.react.err = ""
			}
			return m, nil
		}
		if m.vrec != nil || m.showHelp || m.showManual || m.viewer != "" || m.video != nil {
			return m, nil
		}
		if m.focus == focusCompose {
			if path := droppedFile(msg.Content); path != "" {
				return m.confirmFile(&dialog{path: path})
			}
			m.resetVN()
			var cmd tea.Cmd
			m.compose, cmd = m.compose.Update(msg)
			return m, cmd
		}
		if m.filtering {
			m.resetVN()
			var cmd tea.Cmd
			m.filter, cmd = m.filter.Update(msg)
			m.rebuildRows()
			return m, cmd
		}
	}
	return m, nil
}

func (m *Model) handleEvent(evt meta.Event) tea.Cmd {
	switch e := evt.(type) {
	case meta.ChangeEvent:
		m.applyChange(e)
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
	case meta.TypingEvent:
		if e.Typing {
			m.typing[e.ChatID] = typingInfo{name: e.Name, until: time.Now().Add(8 * time.Second)}
		} else {
			delete(m.typing, e.ChatID)
		}
	case meta.ReadEvent:
		m.unread[e.ChatID] = 0
		m.readHere[e.ChatID] = true
		for i := range m.chats {
			if m.chats[i].ID == e.ChatID {
				m.chats[i].Unread = false
				m.chats[i].UnreadCount = 0
			}
		}
		if m.client != nil {
			m.refreshChats()
		} else {
			m.rebuildRows()
		}
	case meta.ChatsEvent:
		if m.client != nil {
			m.refreshChats()
		} else {
			m.rebuildRows()
		}
	case meta.ReactionEvent:
		if st := m.states[e.ChatID]; st != nil {
			for i := range st.msgs {
				if st.msgs[i].ID == e.MessageID {
					applyReaction(&st.msgs[i], e.SenderID, e.SenderName, e.FromMe, e.Emoji, e.Time)
					break
				}
			}
		}
		if m.react != nil && m.react.chat.ID == e.ChatID && m.react.msg.ID == e.MessageID {
			applyReaction(&m.react.msg, e.SenderID, e.SenderName, e.FromMe, e.Emoji, e.Time)
		}
	case meta.MessageEvent:
		msg := e.Message
		if msg.Unsent {
			m.applyChange(meta.ChangeEvent{ChatID: msg.ChatID, MessageID: msg.ID, Unsend: true})
			return nil
		}
		delete(m.typing, msg.ChatID)
		atBottom := false
		oldLines := 0
		if st, ok := m.states[msg.ChatID]; ok && st.loaded {
			atBottom = st.offset == 0
			oldLen := len(st.msgs)
			if !atBottom && m.openID == msg.ChatID {
				if ch, ok := m.openChat(); ok {
					oldLines = len(m.messageLines(ch, st))
				}
			}
			st.msgs = mergeMessages(st.msgs, []meta.Message{msg})
			if len(st.msgs) == oldLen {
				return nil
			}
		}
		viewingOpen := msg.ChatID == m.openID && atBottom && !m.overlayOpen() && !m.blurred && !m.filtering
		var readCmd tea.Cmd
		if !msg.FromMe {
			if viewingOpen && !m.cfg.ManualRead {
				m.unread[msg.ChatID] = 0
				m.readHere[msg.ChatID] = true
				if ch, ok := m.openChat(); ok {
					readCmd = m.markReadCmd(ch, true)
				}
			} else {
				st := m.state(msg.ChatID)
				if m.readHere[msg.ChatID] || st.firstUnread == "" {
					st.firstUnread = messageKey(msg)
				}
				m.unread[msg.ChatID]++
				m.readHere[msg.ChatID] = false
				if !viewingOpen {
					readCmd = m.notify(msg)
				}
			}
		}
		if oldLines > 0 {
			if ch, ok := m.openChat(); ok {
				st := m.state(ch.ID)
				st.offset += max(0, len(m.messageLines(ch, st))-oldLines)
			}
		}
		if m.client != nil {
			m.refreshChats()
		} else {
			m.rebuildRows()
		}
		return readCmd
	}
	return nil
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
	st.locateUnread()
	st.cursor, st.hasMore = msg.page.Cursor, msg.page.HasMore
	if !msg.older {
		st.loaded = true
		st.offset = 0
	}
	var cmds []tea.Cmd
	if ch, ok := m.openChat(); ok && ch.ID == msg.chatID {
		if !msg.older && ch.Encrypted {
			if c := m.markReadCmd(ch, true); c != nil {
				cmds = append(cmds, c)
			}
		}
		// If the first page doesn't fill the screen, fetch one more right away.
		if st.hasMore && len(m.messageLines(ch, st)) < m.msgAreaHeight() {
			st.loading = true
			cmds = append(cmds, m.historyCmd(ch, st.cursor, true))
		}
	}
	return m, tea.Batch(cmds...)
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
				if o.Unsent || o.Edited {
					dup = true
					break
				}
				if len(o.Reactions) == 0 && len(n.Reactions) > 0 {
					o.Reactions = slices.Clone(n.Reactions)
				}
				if len(o.Links) == 0 && len(n.Links) > 0 {
					o.Links = slices.Clone(n.Links)
				}
				if o.ReplyTo == nil && n.ReplyTo != nil {
					cp := *n.ReplyTo
					o.ReplyTo = &cp
				} else if o.ReplyTo != nil && n.ReplyTo != nil {
					if o.ReplyTo.Text == "" && n.ReplyTo.Text != "" {
						o.ReplyTo.Text = n.ReplyTo.Text
					}
					if o.ReplyTo.SenderName == "" && n.ReplyTo.SenderName != "" {
						o.ReplyTo.SenderName = n.ReplyTo.SenderName
					}
				}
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
	m.resetVN()
	var cmds []tea.Cmd
	if cleanup := m.closeVideo(); cleanup != nil {
		cmds = append(cmds, cleanup)
	}
	if m.openID != ch.ID {
		if m.openID != 0 {
			prev := m.state(m.openID)
			prev.draft, prev.draftReply = m.compose.Value(), m.replyTo
		}
		next := m.state(ch.ID)
		m.compose.SetValue(next.draft)
		m.replyTo = next.draftReply
		next.draft, next.draftReply = "", nil
		m.selMsg = ""
		m.selAtt = ""
		if m.gfx != nil {
			m.gfx.dirty = true
		}
	}
	count, dot := m.chatUnread(ch)
	hadUnread := count > 0 || dot
	m.openID = ch.ID
	st := m.state(ch.ID)
	if hadUnread {
		st.unreadCount = max(1, count)
		st.locateUnread()
	} else {
		st.firstUnread, st.unreadCount = "", 0
	}
	if !m.cfg.ManualRead && !m.blurred {
		m.unread[ch.ID] = 0
		m.readHere[ch.ID] = true
	}
	m.errText = ""
	m.notice = ""
	m.rebuildRows()
	if !st.loaded && m.plain == connUp {
		cmds = append(cmds, m.loadLatest(ch))
	}
	if hadUnread {
		cmds = append(cmds, m.markReadCmd(ch, true))
	}
	return tea.Batch(cmds...)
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
	} else if m.unreadOnly && !m.filtering {
		sec := Section{Key: "unread", Name: "Unread"}
		for _, ch := range m.chats {
			if n, dot := m.chatUnread(ch); n > 0 || dot {
				sec.Chats = append(sec.Chats, ch)
			}
		}
		if len(sec.Chats) > 0 {
			rows = append(rows, row{header: true, key: "h:unread", section: sec})
			if !m.collapsed["unread"] {
				for _, ch := range sec.Chats {
					rows = append(rows, row{key: fmt.Sprintf("c:unread:%d", ch.ID), section: sec, chat: ch})
				}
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
	if (selKey == "" || (m.unreadOnly && m.sel == 0 && selKey != "h:unread")) && len(rows) > 1 && !m.filtering {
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
	if h <= 0 || len(m.rows) == 0 {
		m.sideTop = 0
		return
	}
	if m.sel < m.sideTop {
		m.sideTop = m.sel
	}
	for m.sideTop < m.sel {
		used := 0
		for i := m.sideTop; i <= m.sel; i++ {
			used += rowLines(m.rows[i])
		}
		if used <= h {
			break
		}
		m.sideTop++
	}
	if m.sideTop < 0 {
		m.sideTop = 0
	}
}

func (m *Model) setFocus(f focusArea) tea.Cmd {
	if f == focusSidebar {
		m.showSidebar()
	}
	m.resetVN()
	m.focus = f
	if f == focusCompose {
		return m.compose.Focus()
	}
	m.compose.Blur()
	return nil
}

func (m *Model) vnEngine() *vnime.Engine {
	if m.vn == nil {
		m.vn = vnime.New(m.activeVNMethod())
	}
	return m.vn
}

func (m Model) activeVNMethod() vnime.Method {
	if !m.vnActive {
		return vnime.Off
	}
	if m.vnMethod == vnime.Off {
		return vnime.Telex
	}
	return m.vnMethod
}

func (m *Model) resetVN() {
	if m.vn != nil {
		m.vn.Reset()
	}
}

func (m *Model) applyVietnameseConfig(mode string) {
	parsed, ok := vnime.ParseMethod(mode)
	if ok && parsed != vnime.Off {
		m.vnMethod = parsed
		m.vnActive = true
	} else {
		if m.vnMethod == vnime.Off {
			m.vnMethod = vnime.Telex
		}
		m.vnActive = false
	}
	m.vnEngine().SetMethod(m.activeVNMethod())
}

func (m *Model) toggleVietnamese() {
	if m.vnActive {
		m.vnActive = false
		m.vnEngine().SetMethod(vnime.Off)
		m.notice = "Vietnamese input: Off (EN)"
		return
	}
	if m.vnMethod == vnime.Off {
		m.vnMethod = vnime.Telex
	}
	m.vnActive = true
	m.vnEngine().SetMethod(m.vnMethod)
	m.notice = "Vietnamese input: " + m.vnMethod.Label()
}

func (m *Model) cycleVietnamese() {
	next := m.activeVNMethod().Next()
	if next == vnime.Off {
		m.vnActive = false
		m.cfg.VietnameseInput = VietnameseInputOff
	} else {
		m.vnActive = true
		m.vnMethod = next
		m.cfg.VietnameseInput = next.String()
	}
	m.vnEngine().SetMethod(m.activeVNMethod())
	label := m.activeVNMethod().Label()
	if m.cfgPath != "" {
		if err := WriteVietnameseInput(m.cfgPath, m.cfg.VietnameseInput); err != nil {
			m.notice = "Vietnamese input: " + label + " (couldn't save: " + err.Error() + ")"
		} else {
			m.notice = "Vietnamese input: " + label + " (saved to config.toml)"
		}
	} else {
		m.notice = "Vietnamese input: " + label
	}
}

func vnKeyRune(msg tea.KeyPressMsg) (rune, bool) {
	if msg.Mod&(tea.ModCtrl|tea.ModAlt|tea.ModMeta|tea.ModHyper|tea.ModSuper) != 0 {
		return 0, false
	}
	if len(msg.Text) != 1 {
		return 0, false
	}
	b := msg.Text[0]
	if b < 0x20 || b > 0x7e {
		return 0, false
	}
	return rune(b), true
}

func isBareBackspace(msg tea.KeyPressMsg) bool {
	return msg.Code == tea.KeyBackspace &&
		msg.Mod&(tea.ModCtrl|tea.ModAlt|tea.ModMeta|tea.ModHyper|tea.ModSuper) == 0
}

func (m *Model) routeVNKey(
	msg tea.KeyPressMsg,
	hasSelection bool,
	cursorCol int,
	apply func(tea.Msg) tea.Cmd,
) tea.Cmd {
	if !m.vnActive {
		m.resetVN()
		return apply(msg)
	}
	vn := m.vnEngine()
	if isBareBackspace(msg) {
		if hasSelection {
			vn.Reset()
		} else {
			vn.Backspace()
		}
		return apply(msg)
	}
	r, ok := vnKeyRune(msg)
	if !ok {
		vn.Reset()
		return apply(msg)
	}
	if hasSelection {
		vn.Reset()
	}
	act, handled := vn.Feed(r)
	if !handled {
		return apply(msg)
	}
	var cmds []tea.Cmd
	del := min(act.Delete, max(cursorCol, 0))
	for i := 0; i < del; i++ {
		if cmd := apply(tea.KeyPressMsg{Code: tea.KeyBackspace}); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	if act.Insert != "" {
		insRunes := []rune(act.Insert)
		code := tea.KeyExtended
		if len(insRunes) == 1 {
			code = insRunes[0]
		}
		if cmd := apply(tea.KeyPressMsg{Code: code, Text: act.Insert}); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return tea.Batch(cmds...)
}

func (m *Model) updateComposeKey(ta textarea.Model, msg tea.KeyPressMsg) (textarea.Model, tea.Cmd) {
	cmd := m.routeVNKey(msg, ta.HasSelection(), ta.Column(), func(in tea.Msg) tea.Cmd {
		var c tea.Cmd
		ta, c = ta.Update(in)
		return c
	})
	return ta, cmd
}

func (m *Model) updateFilterKey(ti textinput.Model, msg tea.KeyPressMsg) (textinput.Model, tea.Cmd) {
	cmd := m.routeVNKey(msg, false, ti.Position(), func(in tea.Msg) tea.Cmd {
		var c tea.Cmd
		ti, c = ti.Update(in)
		return c
	})
	return ti, cmd
}

func (m *Model) updateGifInputKey(ti textinput.Model, msg tea.KeyPressMsg) (textinput.Model, tea.Cmd) {
	cmd := m.routeVNKey(msg, false, ti.Position(), func(in tea.Msg) tea.Cmd {
		var c tea.Cmd
		ti, c = ti.Update(in)
		return c
	})
	return ti, cmd
}

func (m Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	if m.confirmQuit {
		m.confirmQuit = false
		if k == "ctrl+c" || (k == "q" && m.focus != focusCompose && !m.filtering && !m.overlayOpen()) {
			return m, m.quit()
		}
		if k == "esc" {
			return m, nil
		}
	}
	if k == "ctrl+c" {
		return m.requestQuit()
	}
	if k == "f2" && m.nextErrorPage() {
		return m, nil
	}
	m.errPage = 0
	if m.fatal != "" {
		if k == "q" || k == "esc" {
			return m, m.quit()
		}
		return m, nil
	}
	if m.dialog != nil {
		return m.dialogKey(msg)
	}

	// Leader key: Ctrl+Space (Konsole sends NUL, decoded as ctrl+space).
	if k == "ctrl+space" || k == "ctrl+@" {
		if m.pal != nil {
			m.pal = nil
			return m, nil
		}
		return m.openPalette()
	}
	if m.pal != nil {
		c, closePal := m.pal.key(k)
		if closePal {
			m.pal = nil
		}
		if c != nil {
			return m.runCommand(c.ID)
		}
		return m, nil
	}
	if m.picker != nil {
		return m.handlePickerKey(k)
	}
	if m.gif != nil {
		return m.handleGifKey(msg)
	}
	if m.vrec != nil {
		return m.handleRecorderKey(k)
	}
	if m.react != nil {
		return m.handleReactionPickerKey(msg)
	}
	if m.showHelp || m.showManual {
		page := max(m.bodyHeight()-4, 1)
		switch k {
		case "esc", "q", "?", "enter":
			m.showHelp, m.showManual = false, false
		case "j", "down":
			m.docTop = min(m.docTop+1, m.maxDocTop())
		case "k", "up":
			m.docTop = max(m.docTop-1, 0)
		case "pgdown", "space", " ", "f":
			m.docTop = min(m.docTop+page, m.maxDocTop())
		case "pgup", "b":
			m.docTop = max(m.docTop-page, 0)
		case "g", "home":
			m.docTop = 0
		case "G", "end":
			m.docTop = m.maxDocTop()
		case "m":
			m.showHelp, m.showManual, m.docTop = false, true, 0
		}
		return m, nil
	}

	// In-terminal video player.
	if m.video != nil {
		return m.handleVideoKey(k)
	}

	// Full-size photo/GIF viewer.
	if m.viewer != "" {
		switch k {
		case "esc", "q", "o", "enter", "backspace":
			m.viewer = ""
			m.viewerPaused = false
		case "space", " ":
			if e := m.gfx.entries[m.viewer]; e != nil && e.animated() {
				m.viewerPaused = !m.viewerPaused
				if !m.viewerPaused {
					e.nextFrame = time.Time{}
				}
			}
		case "O":
			if e := m.gfx.entries[m.viewer]; e != nil && e.path != "" {
				if err := media.OpenExternal(e.path); err != nil {
					m.errText = err.Error()
				}
			}
		}
		return m, nil
	}

	if !m.filtering {
		if id, ok := m.cfg.Shortcuts[k]; ok {
			return m.runCommand(id)
		}
		switch k {
		case "ctrl+p":
			m, cmd := m.openPalette()
			m.pal.searching = true
			return m, cmd
		case "ctrl+k":
			return m.runCommand("search")
		case "ctrl+f":
			return m.openDialog("find")
		case "ctrl+u":
			return m.openPicker(pickAuto)
		case "ctrl+e":
			return m.openDialog("emoji")
		case "ctrl+b":
			return m.runCommand("sidebar")
		case "alt+v":
			return m.pasteImage()
		case "alt+up":
			return m.runCommand("prev_unread")
		case "alt+down":
			return m.runCommand("next_unread")
		case "shift+f10":
			return m.openDialog("actions")
		}
	}
	switch k {
	case "ctrl+r":
		return m, m.startVoice()
	case "ctrl+g":
		return m.openGifSearch()
	case "ctrl+\\":
		m.toggleVietnamese()
		return m, nil
	}

	if m.filtering {
		switch k {
		case "esc":
			m.resetVN()
			m.filtering = false
			m.filter.SetValue("")
			m.filter.Blur()
			m.rebuildRows()
			return m, nil
		case "enter":
			if m.sel < len(m.rows) && !m.rows[m.sel].header {
				ch := m.rows[m.sel].chat
				m.resetVN()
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
		m.filter, cmd = m.updateFilterKey(m.filter, msg)
		m.rebuildRows()
		return m, cmd
	}

	switch k {
	case "tab":
		return m, m.setFocus((m.focus + 1) % 3)
	case "shift+tab":
		return m, m.setFocus((m.focus + 2) % 3)
	}

	if m.focus != focusSidebar && m.failedBarH() > 0 {
		switch k {
		case "f5", "f6", "f8":
			cmd := m.handleFailedAction(k)
			return m, cmd
		}
	}

	if m.focus == focusCompose {
		switch k {
		case "esc":
			if m.replyBarH() > 0 {
				m.clearReply()
				return m, nil
			}
			return m, m.setFocus(focusSidebar)
		case "enter":
			text := strings.TrimSpace(m.compose.Value())
			ch, ok := m.openChat()
			if text == "" || !ok || (m.client == nil && m.sendReplyFn == nil) {
				return m, nil
			}
			if ch.Encrypted && m.enc != connUp {
				m.errText = "Encrypted chats aren't connected yet. Try again shortly."
				return m, nil
			}
			if path, isAttach := strings.CutPrefix(text, "/attach "); isAttach {
				cmd := m.sendImageCmd(path)
				if cmd != nil {
					m.compose.Reset()
					m.resetVN()
				}
				return m, cmd
			}
			var target meta.Message
			if rt, ok := m.activeReply(); ok {
				target = rt.msg
				m.clearReply()
			}
			m.compose.Reset()
			m.resetVN()
			cmd := m.sendTextCmd(ch, text, target)
			return m, cmd
		case "pgup":
			m.resetVN()
			return m, m.scroll(m.msgAreaHeight() - 1)
		case "pgdown":
			m.resetVN()
			return m, m.scroll(-(m.msgAreaHeight() - 1))
		}
		var cmd tea.Cmd
		m.compose, cmd = m.updateComposeKey(m.compose, msg)
		return m, cmd
	}

	switch k {
	case "q":
		return m.requestQuit()
	case "?":
		m.showHelp, m.docTop = true, 0
		return m, nil
	case "/":
		m.resetVN()
		m.showSidebar()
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
		case "u":
			return m.runCommand("unread")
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
	case "pgup", "b":
		return m, m.scroll(m.msgAreaHeight() - 1)
	case "pgdown", "ctrl+d", "f":
		return m, m.scroll(-(m.msgAreaHeight() - 1))
	case "home", "g":
		return m, m.scroll(1 << 30)
	case "end", "G":
		if ch, ok := m.openChat(); ok {
			m.state(ch.ID).offset = 0
			cmd := m.readOpen(false)
			return m, cmd
		}
	case "shift+up", "[":
		m.moveMessageSelection(-1, false)
		return m, m.maybeLoadOlder()
	case "shift+down", "]":
		m.moveMessageSelection(1, false)
	case "{", "N":
		m.moveMessageSelection(-1, true)
		return m, m.maybeLoadOlder()
	case "}", "n":
		m.moveMessageSelection(1, true)
	case "y", "c":
		return m, m.copySelected()
	case "e":
		return m.openReactionPicker(nil)
	case "r":
		return m.startReply(nil)
	case "a":
		return m.openDialog("actions")
	case "u":
		return m.runCommand("first_unread")
	case "enter", "o":
		if msg, ok := m.selectedMessage(); ok {
			standalone := standaloneMediaOf(msg)
			if len(standalone) > 0 {
				m.selAtt = mediaKey(standalone[0])
				return m, m.openSelected(false)
			}
			if u := linkURLOf(msg); u != "" {
				return m, m.openURL(u)
			}
			if len(msg.Media) > 0 {
				m.selAtt = mediaKey(msg.Media[0])
				return m, m.openSelected(false)
			}
		}
		if k == "o" && len(m.chatMedia()) > 0 {
			return m, m.openSelected(false)
		}
		if k == "enter" {
			if _, ok := m.openChat(); ok {
				return m, m.setFocus(focusCompose)
			}
		}
	case "O":
		return m, m.openSelectedAction(true)
	case "p", "space", " ":
		if md, ok := m.selectedMedia(); ok && md.Kind == meta.MediaVoice {
			m.selAtt = mediaKey(md)
			return m, m.togglePlay(md)
		}
		if m.player != nil {
			media.Stop(m.player.cmd)
			m.player = nil
		}
	case "esc":
		m.selAtt, m.selMsg = "", ""
	}
	return m, nil
}

// maybeLoadOlder fetches older history when the view is at the top.
func (m *Model) maybeLoadOlder() tea.Cmd {
	ch, ok := m.openChat()
	if !ok {
		return nil
	}
	st := m.state(ch.ID)
	if st.offset >= max(0, len(m.messageLines(ch, st))-m.msgAreaHeight()) {
		return m.loadOlder()
	}
	return nil
}

func (m Model) maxDocTop() int {
	cw := m.contentWidth()
	area := max(m.bodyHeight()-2, 1)
	var lines []string
	switch {
	case m.showHelp:
		lines = m.helpLines(cw)
	case m.showManual:
		lines = m.manualLines(cw)
	default:
		return 0
	}
	return max(len(lines)-area, 0)
}

// handleWheel scrolls whichever pane or overlay is active.
func (m Model) handleWheel(msg tea.MouseWheelMsg) (tea.Model, tea.Cmd) {
	if m.fatal != "" {
		return m, nil
	}
	const step = 3
	up := false
	switch msg.Button {
	case tea.MouseWheelUp:
		up = true
	case tea.MouseWheelDown:
		up = false
	default:
		return m, nil
	}
	if m.dialog != nil {
		if up {
			m.dialog.move(-1)
		} else {
			m.dialog.move(1)
		}
		return m, m.dialogPreview()
	}
	if m.pal != nil {
		items := m.pal.items()
		if up {
			m.pal.sel = max(m.pal.sel-1, 0)
		} else {
			m.pal.sel = min(m.pal.sel+1, max(len(items)-1, 0))
		}
		return m, nil
	}
	if m.picker != nil {
		if !m.picker.typing {
			v := m.picker.visible()
			if up {
				m.picker.sel = max(m.picker.sel-step, 0)
			} else {
				m.picker.sel = min(m.picker.sel+step, max(len(v)-1, 0))
			}
			return m, m.previewCmd()
		}
		return m, nil
	}
	if m.gif != nil {
		if up {
			return m.gifMove(-step)
		}
		return m.gifMove(step)
	}
	if m.vrec != nil || m.react != nil || m.viewer != "" || m.video != nil {
		return m, nil
	}
	if m.showHelp || m.showManual {
		if up {
			m.docTop = max(m.docTop-step, 0)
		} else {
			m.docTop = min(m.docTop+step, m.maxDocTop())
		}
		return m, nil
	}
	d := -step
	if up {
		d = step
	}
	if msg.X < m.sidebarWidth() {
		m.moveSel(-d)
		return m, nil
	}
	return m, m.scroll(d)
}

func (m *Model) exitFilter() {
	if !m.filtering {
		return
	}
	m.resetVN()
	m.filtering = false
	m.filter.SetValue("")
	m.filter.Blur()
	m.rebuildRows()
}

// handleClick handles left and right mouse clicks on sidebar items, attachments,
// links, reaction pills, attach bar actions, and panes.
func (m Model) handleClick(msg tea.MouseClickMsg) (tea.Model, tea.Cmd) {
	if msg.Button == tea.MouseLeft && msg.Y == m.height-1 && m.nextErrorPage() {
		return m, nil
	}
	m.errPage = 0
	if m.fatal != "" {
		return m, nil
	}
	if m.dialog != nil {
		return m.dialogClick(msg)
	}
	if m.react != nil {
		return m.handleReactionPickerClick(msg)
	}
	if msg.Button != tea.MouseLeft && msg.Button != tea.MouseRight {
		return m, nil
	}
	if m.pal != nil || m.picker != nil {
		return m, nil
	}
	if m.gif != nil {
		return m.handleGifClick(msg)
	}
	if m.overlayOpen() {
		return m, nil
	}
	if msg.Y < 1 || msg.Y > m.bodyHeight() {
		return m, nil
	}
	if msg.Button == tea.MouseRight {
		msgTopY := m.msgOriginRow() - 1
		msgBotY := msgTopY + m.msgAreaHeight() - 1
		if msg.X >= m.sidebarWidth() && msg.Y >= msgTopY && msg.Y <= msgBotY {
			m.exitFilter()
			if ch, ok := m.openChat(); ok {
				if st := m.states[ch.ID]; st != nil {
					_, _, _, visMsgs := m.visibleLayout()
					row := msg.Y + 1
					for _, vm := range visMsgs {
						if row >= vm.firstRow && row <= vm.lastRow && vm.msgIdx < len(st.msgs) {
							target := st.msgs[vm.msgIdx]
							m.selMsg = messageKey(target)
							m.selAtt = ""
							focusCmd := m.setFocus(focusMessages)
							nm, pCmd := m.openDialog("actions")
							return nm, tea.Batch(focusCmd, pCmd)
						}
					}
				}
			}
		}
		return m, nil
	}
	// Sidebar click.
	if msg.X < m.sidebarWidth() {
		if msg.Y == 2 {
			m.resetVN()
			m.filtering = true
			m.focus = focusSidebar
			m.compose.Blur()
			m.rebuildRows()
			return m, m.filter.Focus()
		}
		if msg.Y >= 3 && msg.Y < 3+m.sidebarRowsHeight() {
			relY := msg.Y - 3
			y := 0
			for i := m.sideTop; i < len(m.rows) && y < m.sidebarRowsHeight(); i++ {
				h := rowLines(m.rows[i])
				if relY >= y && relY < y+h {
					m.sel = i
					m.clampSidebar()
					r := m.rows[i]
					if r.header {
						m.collapsed[r.section.Key] = !m.collapsed[r.section.Key]
						m.rebuildRows()
						return m, m.setFocus(focusSidebar)
					}
					m.exitFilter()
					cmd := m.activate(r.chat)
					return m, tea.Batch(cmd, m.setFocus(focusSidebar))
				}
				y += h
			}
		}
		return m, m.setFocus(focusSidebar)
	}

	// Clicking anywhere in the right pane exits sidebar filtering so keys reach messages/compose.
	m.exitFilter()

	// Right pane click.
	msgTopY := m.msgOriginRow() - 1
	msgBotY := msgTopY + m.msgAreaHeight() - 1
	if msg.Y >= msgTopY && msg.Y <= msgBotY {
		if ch, ok := m.openChat(); ok {
			row := msg.Y + 1
			col := msg.X + 1
			minRow := m.msgOriginRow()
			maxRow := m.msgOriginRow() + m.msgAreaHeight() - 1
			visMedia, visLinks, visReacts, visMsgs := m.visibleLayout()
			visReplies := m.visibleReplies()
			st := m.states[ch.ID]

			for _, vrp := range visReplies {
				r0 := max(vrp.firstRow, minRow)
				r1 := min(vrp.lastRow, maxRow)
				c0 := m.msgOriginCol() + vrp.span.Col
				c1 := c0 + max(vrp.span.Width, 1) - 1
				if row >= r0 && row <= r1 && col >= c0 && col <= c1 {
					focusCmd := m.setFocus(focusMessages)
					m.jumpToMessageID(vrp.span.TargetID)
					return m, focusCmd
				}
			}

			for _, vr := range visReacts {
				c0 := m.msgOriginCol() + vr.span.Col
				c1 := c0 + max(vr.span.Width, 1) - 1
				if row == vr.row && col >= c0 && col <= c1 && st != nil && vr.span.Msg < len(st.msgs) {
					focusCmd := m.setFocus(focusMessages)
					target := st.msgs[vr.span.Msg]
					m.selMsg = messageKey(target)
					m.selAtt = ""
					return m, tea.Batch(focusCmd, m.triggerReaction(ch, target, vr.span.Emoji))
				}
			}
			for _, vl := range visLinks {
				r0 := max(vl.firstRow, minRow)
				r1 := min(vl.lastRow, maxRow)
				c0 := m.msgOriginCol() + vl.span.Col
				c1 := c0 + max(vl.span.Width, 1) - 1
				if row >= r0 && row <= r1 && col >= c0 && col <= c1 {
					focusCmd := m.setFocus(focusMessages)
					if st != nil && vl.span.Msg < len(st.msgs) {
						m.selMsg = messageKey(st.msgs[vl.span.Msg])
						m.selAtt = ""
					}
					return m, tea.Batch(focusCmd, m.openURL(vl.span.URL))
				}
			}
			for _, v := range visMedia {
				r0 := max(v.firstRow, minRow)
				r1 := min(v.firstRow+v.span.Lines-1, maxRow)
				c0 := m.msgOriginCol() + v.span.Col
				c1 := c0 + max(v.span.Width, 1) - 1
				if row >= r0 && row <= r1 && col >= c0 && col <= c1 {
					focusCmd := m.setFocus(focusMessages)
					if st != nil && v.span.Msg < len(st.msgs) {
						m.selMsg = messageKey(st.msgs[v.span.Msg])
					}
					m.selAtt = mediaKey(v.md)
					return m, tea.Batch(focusCmd, m.openSelected(false))
				}
			}
			for _, vm := range visMsgs {
				if row >= vm.firstRow && row <= vm.lastRow && st != nil && vm.msgIdx < len(st.msgs) {
					target := st.msgs[vm.msgIdx]
					m.selMsg = messageKey(target)
					m.selAtt = ""
					if standalone := standaloneMediaOf(target); len(standalone) > 0 {
						m.selAtt = mediaKey(standalone[0])
					} else if len(target.Media) > 0 {
						m.selAtt = mediaKey(target.Media[0])
					}
					return m, m.setFocus(focusMessages)
				}
			}
		}
		return m, m.setFocus(focusMessages)
	}
	if msg.Y > msgBotY {
		if _, ok := m.openChat(); ok {
			if msg.Y == msgBotY+1 && m.state(m.openID).offset > 0 {
				m.state(m.openID).offset = 0
				cmd := m.readOpen(false)
				return m, cmd
			}
			if m.failedBarH() > 0 && msg.Y == m.replyBarY()-1 {
				cmd := m.handleFailedAction(m.failedActionAt(msg.X + 1 - m.msgOriginCol()))
				return m, cmd
			}
			if m.replyBarH() > 0 && msg.Y == m.replyBarY() {
				relX := (msg.X + 1) - m.msgOriginCol()
				switch m.replyBarAction(m.contentWidth(), relX) {
				case "reply_cancel":
					m.clearReply()
					return m, m.setFocus(focusCompose)
				case "reply_jump":
					if rt, ok := m.activeReply(); ok {
						focusCmd := m.setFocus(focusMessages)
						m.jumpToMessageID(rt.msg.ID)
						return m, focusCmd
					}
				}
			}
			if msg.Y == m.attachBarY() && !m.sendingHere() {
				relX := (msg.X + 1) - m.msgOriginCol()
				if act := m.attachBarAction(m.contentWidth(), relX); act != "" {
					switch act {
					case "palette":
						return m.openPalette()
					case "photo":
						return m.openPicker(pickPhoto)
					case "voice":
						return m, m.startVoice()
					case "gif":
						return m.openGifSearch()
					case "video":
						return m.openPicker(pickVideo)
					case "file":
						return m.openPicker(pickFile)
					case "vn_toggle":
						m.toggleVietnamese()
						return m, m.setFocus(focusCompose)
					}
				}
			}
			return m, m.setFocus(focusCompose)
		}
	}
	return m, m.setFocus(focusMessages)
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
	if d < 0 && st.offset == 0 {
		return m.readOpen(false)
	}
	return nil
}

func (m Model) messageLines(ch meta.Chat, st *chatState) []string {
	lines, _, _ := m.messageLinesEx(ch, st)
	return lines
}

// messageLinesEx also returns where attachments are and how many status
// lines come before the rendered messages.
func (m Model) messageLinesEx(ch meta.Chat, st *chatState) ([]string, []MediaSpan, int) {
	all, spans, _, prefix := m.messageLinesFull(ch, st)
	return all, spans, prefix
}

// messageLinesFull also returns the first line of each message.
func (m Model) messageLinesFull(ch meta.Chat, st *chatState) ([]string, []MediaSpan, []int, int) {
	lines, layout, prefix := m.messageLinesLayout(ch, st)
	return lines, layout.Media, layout.Starts, prefix
}

func (m Model) messageLinesLayout(ch meta.Chat, st *chatState) ([]string, RenderLayout, int) {
	w := m.contentWidth()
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
	sel := -1
	for i, msg := range st.msgs {
		if m.selMsg != "" && messageKey(msg) == m.selMsg {
			sel = i
		}
	}
	layout := RenderMessagesLayout(st.msgs, w, time.Now(), m.st, RenderOpts{
		Selected:    sel,
		FirstUnread: st.firstUnread,
		Media: func(_, _ int, md meta.Media, width int) []string {
			return m.mediaLines(md, width)
		},
		LinkMedia: func(_, _ int, md meta.Media, width int) ([]string, int, int) {
			return m.linkPreviewMediaLines(md, width)
		},
	})
	lines = append(lines, layout.Lines...)
	if st.err != nil {
		lines = append(lines, m.st.Err.Render("  Couldn't load messages: "+st.err.Error()))
	}
	return lines, layout, prefix
}
