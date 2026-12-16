// Package tui is the full-screen chat interface. It only talks to Messenger
// through internal/meta, and every network call runs in a tea.Cmd so the UI
// never blocks.
package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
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
	msgs     []meta.Message
	cursor   string
	hasMore  bool
	loading  bool
	loaded   bool
	note     string
	err      error
	offset   int // lines scrolled up from the bottom
	newBelow int // newly arrived messages below the scrolled viewport
	draft    string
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

	plain, enc  connState
	phase       string
	notice      string
	errText     string
	fatal       string
	loadingMore bool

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
	chat  meta.Chat
	msg   meta.Message
	text  string
	err   error
	voice bool
}
type moreChatsMsg struct {
	more bool
	err  error
}
type markedReadMsg struct {
	chatID int64
	err    error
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
	go func() {
		if dir, err := media.CacheDir(); err == nil {
			_ = media.PruneCache(dir, 100<<20)
		}
	}()
	final, err := tea.NewProgram(m, tea.WithContext(ctx)).Run()
	cancel()
	if fm, ok := final.(Model); ok {
		fm.cleanup(true)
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

// markReadCmd schedules an async MarkRead for ch with per-chat in-flight dedup.
// When force is true, it invokes MarkRead even if local unread counters are 0
// (used to flush pending E2EE receipt IDs after history loads).
func (m *Model) markReadCmd(ch meta.Chat, force bool) tea.Cmd {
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
	switch msg.(type) {
	case tea.MouseMotionMsg, tea.MouseReleaseMsg:
		return m, nil
	}
	res, cmd := m.update(msg)
	nm, ok := res.(Model)
	if !ok || nm.gfx == nil {
		return res, cmd
	}
	switch msg.(type) {
	case gfxSyncMsg, spinMsg, tickMsg, clipMsg, kittyReadyMsg:
		return nm, cmd
	}
	cmds := []tea.Cmd{cmd, nm.afterUpdate()}
	if !nm.gfx.spinning && nm.busy() {
		nm.gfx.spinning = true
		cmds = append(cmds, spinTick())
	}
	return nm, tea.Batch(cmds...)
}

func (m Model) tooSmall() bool {
	return m.width > 0 && m.height > 0 && (m.width < 60 || m.height < 16)
}

func (m Model) liveRecordingActive() bool {
	return m.vrec != nil && (m.vrec.state == recRecording || m.vrec.state == recSending)
}

func (m Model) activePreviewPinKey() string {
	if m.picker != nil && !m.picker.typing {
		return m.picker.currentPath()
	}
	if m.gif != nil {
		if g, ok := m.gif.current(); ok {
			key, _ := m.gifActivePreviewEntry(g)
			return key
		}
	}
	return ""
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case mediaReadyMsg:
		return m.handleMediaReady(msg)
	case viewerReadyMsg:
		if m.viewer == msg.key && msg.e != nil && m.gfx != nil {
			prevFrame := 0
			if ve := m.gfx.viewerEntry; ve != nil && m.gfx.viewerKey == msg.key {
				prevFrame = ve.currentFrameIdx()
			} else if orig := m.gfx.entries[msg.key]; orig != nil {
				prevFrame = orig.currentFrameIdx()
			}
			m.gfx.freeEntryKitty(m.gfx.viewerEntry)
			m.gfx.viewerKey = msg.key
			m.gfx.viewerEntry = msg.e
			if msg.e.animated() && prevFrame > 0 {
				msg.e.frameIdx = prevFrame % len(msg.e.frames)
				msg.e.nextFrame = time.Time{}
			}
			m.gfx.dirty = true
		}
		return m, nil
	case kittyReadyMsg:
		e := msg.target
		if e == nil {
			e = m.lookupPlacementEntry(msg.key)
		}
		if e != nil && e.state == mediaReady && e.img != nil {
			delete(e.kittyEncoding, msg.frame)
			alreadySent := false
			if m.gfx != nil {
				if msg.frame < len(e.kittyIDs) && e.kittyIDs[msg.frame] != 0 && m.gfx.transmitted[e.kittyIDs[msg.frame]] {
					alreadySent = true
				} else if !e.animated() && e.kitty != 0 && m.gfx.transmitted[e.kitty] {
					alreadySent = true
				}
			}
			if len(msg.png) > 0 && !alreadySent {
				e.setKittyPNG(msg.frame, msg.png)
			}
		}
		return m, nil
	case sixelReadyMsg:
		e := msg.target
		if e == nil {
			e = m.lookupPlacementEntry(msg.key)
		}
		if e != nil && e.state == mediaReady && e.img != nil {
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
				for sk := range e.sixel {
					if sk[0] == msg.frame && (sk[1] != msg.size[0] || sk[2] != msg.size[1]) {
						delete(e.sixel, sk)
					}
				}
				k := [3]int{msg.frame, msg.size[0], msg.size[1]}
				e.sixel[k] = msg.seq
				delete(e.sixing, k)
			}
			e.byteSize = estimateEntryBytes(e)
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
			if msg.id == 0 || msg.id == m.gfx.playID {
				m.errText = "Can't play: " + msg.err.Error()
			}
			return m, nil
		}
		if msg.id != 0 && m.gfx != nil && msg.id != m.gfx.playID {
			if msg.p != nil && msg.p.cmd != nil {
				media.Stop(msg.p.cmd)
			}
			return m, nil
		}
		if m.player != nil {
			media.SignalStop(m.player.cmd, m.player.done)
			m.player = nil
		}
		m.player = msg.p
		m.notice = ""
		return m, tea.Batch(waitPlay(msg.p), tick())
	case playDoneMsg:
		if m.player != nil && m.player.key == msg.key && (msg.id == 0 || m.player.id == msg.id) {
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
		if m.picker != nil && msg.e != nil && m.gfx != nil {
			msg.e.lastUsed = m.gfx.nextTouch()
			m.gfx.previews[msg.path] = msg.e
			pin := m.activePreviewPinKey()
			if pin == "" {
				pin = msg.path
			}
			m.gfx.evictPreviews(pin)
		}
		return m, nil
	case gifDebounceMsg:
		return m.handleGifDebounce(msg)
	case gifResultsMsg:
		return m.handleGifResults(msg)
	case gifPreviewMsg:
		if m.gif != nil && (msg.session == 0 || msg.session == m.gif.session) && msg.e != nil && m.gfx != nil {
			msg.e.lastUsed = m.gfx.nextTouch()
			m.gfx.previews[msg.key] = msg.e
			pin := m.activePreviewPinKey()
			if pin == "" {
				pin = msg.key
			}
			m.gfx.evictPreviews(pin)
		}
		return m, nil
	case gifAnimPreviewMsg:
		return m.handleGifAnimPreview(msg)
	case clipMsg:
		return m, nil
	case recPlayDoneMsg:
		if m.vrec != nil && (msg.id == 0 || m.vrec.recPlayID == msg.id) {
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
		return m, tea.Batch(m.connectCmd(), freeMemoryCmd())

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
			m.notice = "Reacted " + sanitize(msg.emoji)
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
		m.sending--
		if msg.voice && m.vrec != nil {
			if msg.err != nil {
				m.vrec.state = recReview
			} else {
				m.vrec = nil
			}
		}
		if msg.err != nil {
			m.errText = "Not sent: " + msg.err.Error()
			if !msg.voice && msg.text != "" {
				if msg.chat.ID == m.openID && strings.TrimSpace(m.compose.Value()) == "" {
					m.resetVN()
					m.compose.SetValue(msg.text)
					m.compose.CursorEnd()
					m.syncComposeHeight()
				} else if msg.chat.ID != 0 {
					st := m.state(msg.chat.ID)
					if strings.TrimSpace(st.draft) == "" {
						st.draft = msg.text
					}
				}
			}
			return m, nil
		}
		m.errText = ""
		if m.notice == "Sending GIF…" {
			m.notice = ""
		}
		st := m.state(msg.chat.ID)
		st.msgs = mergeMessages(st.msgs, []meta.Message{msg.msg})
		st.offset = 0
		st.newBelow = 0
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

	case tea.MouseClickMsg:
		return m.handleClick(msg)

	case tea.PasteMsg:
		if m.fatal != "" || m.tooSmall() || m.liveRecordingActive() {
			return m, nil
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
				m.react.customInput = appendCustomEmoji(m.react.customInput, text)
				m.react.err = ""
			}
			return m, nil
		}
		if m.vrec != nil || m.showHelp || m.showManual || m.viewer != "" || m.video != nil {
			return m, nil
		}
		if m.focus == focusCompose {
			m.resetVN()
			var cmd tea.Cmd
			m.compose, cmd = m.compose.Update(msg)
			m.syncComposeHeight()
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
		delete(m.typing, msg.ChatID)
		atBottom := false
		if st, ok := m.states[msg.ChatID]; ok && st.loaded {
			atBottom = st.offset == 0
			oldCount := len(st.msgs)
			oldLen := 0
			if !atBottom {
				if ch, okc := m.chatByID(msg.ChatID); okc {
					oldLen = len(m.messageLines(ch, st))
				}
			}
			st.msgs = mergeMessages(st.msgs, []meta.Message{msg})
			if atBottom {
				st.offset = 0
				st.newBelow = 0
			} else {
				if oldLen > 0 {
					if ch, okc := m.chatByID(msg.ChatID); okc {
						if delta := len(m.messageLines(ch, st)) - oldLen; delta > 0 {
							st.offset += delta
						}
					}
				}
				if added := len(st.msgs) - oldCount; added > 0 {
					st.newBelow += added
				}
			}
		}
		viewingOpen := msg.ChatID == m.openID && atBottom && !m.overlayOpen() && !(m.focus == focusSidebar && m.filtering)
		var readCmd tea.Cmd
		if !msg.FromMe {
			if viewingOpen {
				m.unread[msg.ChatID] = 0
				m.readHere[msg.ChatID] = true
				if ch, ok := m.openChat(); ok {
					readCmd = m.markReadCmd(ch, true)
				}
			} else {
				m.unread[msg.ChatID]++
				m.readHere[msg.ChatID] = false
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
	oldLen := 0
	if msg.older && st.loaded && st.offset > 0 {
		if ch, okc := m.chatByID(msg.chatID); okc {
			oldLen = len(m.messageLines(ch, st))
		}
	}
	st.msgs = mergeMessages(st.msgs, msg.page.Messages)
	st.cursor, st.hasMore = msg.page.Cursor, msg.page.HasMore
	if !msg.older {
		st.loaded = true
		st.offset = 0
		st.newBelow = 0
	} else if oldLen > 0 {
		if ch, okc := m.chatByID(msg.chatID); okc {
			newLines := m.messageLines(ch, st)
			if delta := len(newLines) - oldLen; delta > 0 {
				st.offset = min(st.offset+delta, max(0, len(newLines)-m.msgAreaHeight()))
			}
		}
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
	idIdx := make(map[string]int, len(out)+len(msgs))
	var noIDIdx []int
	for i := range out {
		if out[i].ID != "" {
			idIdx[out[i].ID] = i
		} else {
			noIDIdx = append(noIDIdx, i)
		}
	}
	backfillMeta := func(dst *meta.Message, src meta.Message) {
		if len(dst.Reactions) == 0 && len(src.Reactions) > 0 {
			dst.Reactions = slices.Clone(src.Reactions)
		}
		if len(dst.Links) == 0 && len(src.Links) > 0 {
			dst.Links = slices.Clone(src.Links)
		}
	}
	for _, n := range msgs {
		if n.ID != "" {
			if idx, ok := idIdx[n.ID]; ok {
				backfillMeta(&out[idx], n)
				continue
			}
			matched := false
			for pos, idx := range noIDIdx {
				o := &out[idx]
				if o.FromMe == n.FromMe && o.Text == n.Text && absDur(o.Time.Sub(n.Time)) < time.Minute {
					o.ID = n.ID
					backfillMeta(o, n)
					idIdx[n.ID] = idx
					noIDIdx[pos] = noIDIdx[len(noIDIdx)-1]
					noIDIdx = noIDIdx[:len(noIDIdx)-1]
					matched = true
					break
				}
			}
			if !matched {
				idIdx[n.ID] = len(out)
				out = append(out, n)
			}
			continue
		}
		dup := false
		for i := range out {
			o := &out[i]
			if o.FromMe == n.FromMe && o.Text == n.Text && absDur(o.Time.Sub(n.Time)) < time.Minute {
				backfillMeta(o, n)
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, n)
			noIDIdx = append(noIDIdx, len(out)-1)
		}
	}
	slices.SortStableFunc(out, func(a, b meta.Message) int { return a.Time.Compare(b.Time) })
	return out
}

func freeMemoryCmd() tea.Cmd {
	return func() tea.Msg {
		debug.FreeOSMemory()
		return clipMsg{}
	}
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

func (m Model) chatByID(id int64) (meta.Chat, bool) {
	for _, ch := range m.chats {
		if ch.ID == id {
			return ch, true
		}
	}
	return meta.Chat{}, false
}

func (m Model) openChat() (meta.Chat, bool) {
	return m.chatByID(m.openID)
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
			m.state(m.openID).draft = m.compose.Value()
		}
		m.selMsg = ""
		m.selAtt = ""
		m.react = nil
		m.closeViewer()
	}
	hadUnread := ch.Unread || ch.UnreadCount > 0 || m.unread[ch.ID] > 0
	prevID := m.openID
	m.openID = ch.ID
	m.unread[ch.ID] = 0
	m.readHere[ch.ID] = true
	m.errText = ""
	m.notice = ""
	st := m.state(ch.ID)
	if prevID != ch.ID {
		m.compose.SetValue(st.draft)
		m.compose.CursorEnd()
		m.syncComposeHeight()
	}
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
	if isExternalTextCommit(msg) {
		m.resetVN()
		text := sanitize(strings.ReplaceAll(strings.ReplaceAll(msg.Text, "\r\n", " "), "\n", " "))
		if text == "" {
			return nil
		}
		return apply(tea.PasteMsg{Content: text})
	}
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
	extCommit := isExternalTextCommit(msg)
	if !extCommit && k == "ctrl+c" {
		return m, m.quit()
	}
	if m.tooSmall() {
		if !extCommit && k == "q" {
			return m, m.quit()
		}
		return m, nil
	}
	if m.fatal != "" {
		if !extCommit && (k == "q" || k == "esc") {
			return m, m.quit()
		}
		return m, nil
	}
	if m.liveRecordingActive() {
		return m.handleRecorderKey(k)
	}

	// Leader key: Ctrl+Space (Konsole sends NUL, decoded as ctrl+space) or F2.
	if !extCommit && (k == "ctrl+space" || k == "ctrl+@" || k == "f2") {
		if m.pal != nil {
			m.pal = nil
			return m, nil
		}
		return m.openPalette()
	}
	if m.pal != nil {
		c, closePal := m.pal.handleKey(msg)
		if closePal {
			m.pal = nil
		}
		if c != nil {
			return m.runCommand(c.ID)
		}
		return m, nil
	}
	if m.picker != nil {
		return m.handlePickerKeyMsg(msg)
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
			m.closeViewer()
		case "left", "h":
			return m, m.viewerNav(-1)
		case "right", "l":
			return m, m.viewerNav(1)
		case "space", " ":
			if e := m.viewerMediaEntry(); e != nil && e.animated() {
				m.viewerPaused = !m.viewerPaused
				if !m.viewerPaused {
					e.nextFrame = time.Time{}
				}
			}
		case "O":
			if e := m.viewerMediaEntry(); e != nil {
				path := e.path
				if path == "" && m.gfx != nil {
					if orig := m.gfx.entries[m.viewer]; orig != nil {
						path = orig.path
					}
				}
				if path != "" {
					if err := media.OpenExternal(path); err != nil {
						m.errText = err.Error()
					}
				}
			}
		}
		return m, nil
	}

	if !extCommit {
		switch k {
		case "ctrl+r":
			return m, m.startVoice()
		case "ctrl+f":
			return m.openPicker(pickPhoto)
		case "ctrl+g":
			return m.openGifSearch()
		case "ctrl+\\":
			m.toggleVietnamese()
			return m, nil
		}
	}

	if m.filtering {
		if !extCommit {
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
		}
		var cmd tea.Cmd
		m.filter, cmd = m.updateFilterKey(m.filter, msg)
		m.rebuildRows()
		return m, cmd
	}

	if !extCommit {
		switch k {
		case "tab":
			return m, m.setFocus((m.focus + 1) % 3)
		case "shift+tab":
			return m, m.setFocus((m.focus + 2) % 3)
		}
	}

	if m.focus == focusCompose {
		if !extCommit {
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
					if ch.Encrypted && m.enc != connUp {
						m.errText = "Encrypted chats aren't connected yet; try again in a moment."
						return m, nil
					}
					m.compose.Reset()
					m.state(ch.ID).draft = ""
					m.syncComposeHeight()
					m.resetVN()
					return m, m.sendImageCmd(path)
				}
				if ch.Encrypted && m.enc != connUp {
					m.errText = "Encrypted chats aren't connected yet; try again in a moment."
					return m, nil
				}
				m.compose.Reset()
				m.state(ch.ID).draft = ""
				m.syncComposeHeight()
				m.resetVN()
				m.sending++
				return m, m.sendCmd(ch, text)
			case "pgup":
				m.resetVN()
				return m, m.scroll(m.msgAreaHeight() - 1)
			case "pgdown":
				m.resetVN()
				return m, m.scroll(-(m.msgAreaHeight() - 1))
			}
		}
		var cmd tea.Cmd
		m.compose, cmd = m.updateComposeKey(m.compose, msg)
		m.syncComposeHeight()
		return m, cmd
	}

	switch k {
	case "q":
		return m, m.quit()
	case "?":
		m.showHelp, m.docTop = true, 0
		return m, nil
	case "/":
		m.resetVN()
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
			st := m.state(ch.ID)
			st.offset = 0
			st.newBelow = 0
			if ch.Unread || ch.UnreadCount > 0 || m.unread[ch.ID] > 0 {
				m.unread[ch.ID] = 0
				m.readHere[ch.ID] = true
				return m, m.markReadCmd(ch, true)
			}
		}
	case "[":
		m.moveMessageSelection(-1, false)
		return m, m.maybeLoadOlder()
	case "]":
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
	case "enter", "o":
		if msg, ok := m.selectedMessage(); ok {
			standalone := standaloneMediaOf(msg)
			if len(standalone) > 0 {
				m.selAtt = mediaKey(standalone[0])
				return m, m.openSelected(false)
			}
			if u := linkURLOf(msg); u != "" && (k == "o" || len(msg.Links) > 0) {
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
			media.SignalStop(m.player.cmd, m.player.done)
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
	if m.fatal != "" || m.tooSmall() {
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
	if m.fatal != "" || m.tooSmall() || m.liveRecordingActive() {
		return m, nil
	}
	if msg.Button != tea.MouseLeft && msg.Button != tea.MouseRight {
		return m, nil
	}
	if m.pal != nil {
		if msg.Button != tea.MouseLeft {
			return m, nil
		}
		return m.handlePaletteClick(msg)
	}
	if m.picker != nil {
		if msg.Button != tea.MouseLeft {
			return m, nil
		}
		return m.handlePickerClick(msg)
	}
	if m.gif != nil {
		return m.handleGifClick(msg)
	}
	if m.vrec != nil {
		return m, nil
	}
	if m.react != nil {
		return m.handleReactionPickerClick(msg)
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
							nm, pCmd := m.openReactionPicker(&target)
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
			st := m.states[ch.ID]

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
			if msg.Y == m.attachBarY() {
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

func (m Model) handlePaletteClick(msg tea.MouseClickMsg) (tea.Model, tea.Cmd) {
	if m.pal == nil {
		return m, nil
	}
	x, y, w, h := m.paletteBoxGeometry()
	listRows := max(h-4, 1)
	if msg.X >= x+1 && msg.X < x+w-1 && msg.Y >= y+3 && msg.Y < y+3+listRows {
		items := m.pal.items()
		idx := m.pal.top + (msg.Y - (y + 3))
		if idx >= 0 && idx < len(items) {
			c := items[idx]
			m.pal = nil
			return m.runCommand(c.ID)
		}
	}
	return m, nil
}

func (m Model) handlePickerClick(msg tea.MouseClickMsg) (tea.Model, tea.Cmd) {
	p := m.picker
	if p == nil || p.typing {
		return m, nil
	}
	x, y, _, _, listW, _, listLimit, _ := m.pickerBoxGeometry()
	avail := max(listLimit-2, 1)
	if msg.X >= x+1 && msg.X < x+1+listW && msg.Y >= y+3 && msg.Y < y+3+avail {
		v := p.visible()
		idx := p.top + (msg.Y - (y + 3))
		if idx >= 0 && idx < len(v) {
			p.sel = idx
			return m, m.previewCmd()
		}
	}
	return m, nil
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
	if d != 0 && m.gfx != nil {
		m.gfx.scrollUntil = m.gfx.now().Add(120 * time.Millisecond)
	}
	st := m.state(ch.ID)
	lines := m.messageLines(ch, st)
	maxOff := max(0, len(lines)-m.msgAreaHeight())
	st.offset = min(max(st.offset+d, 0), maxOff)
	if st.offset == 0 {
		st.newBelow = 0
	}
	if d > 0 && st.offset >= maxOff {
		return m.loadOlder()
	}
	if d < 0 && st.offset == 0 && (ch.Unread || ch.UnreadCount > 0 || m.unread[ch.ID] > 0) {
		m.unread[ch.ID] = 0
		m.readHere[ch.ID] = true
		return m.markReadCmd(ch, true)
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
	now := time.Now()
	if m.gfx != nil {
		now = m.gfx.now()
	}
	errStr := ""
	if st.err != nil {
		errStr = st.err.Error()
	}
	var playingKey string
	var playingSec int
	if m.player != nil {
		playingKey = m.player.key
		playingSec = int(max(now.Sub(m.player.started), 0) / (100 * time.Millisecond))
	}
	var cacheKey chatRenderKey
	if m.gfx != nil {
		cacheKey = chatRenderKey{
			chatID:      ch.ID,
			width:       w,
			themeName:   m.st.Theme.Name,
			mono:        m.st.mono,
			imgMode:     m.gfx.caps.Mode,
			cellW:       m.gfx.caps.CellW,
			cellH:       m.gfx.caps.CellH,
			videoPlayer: m.cfg.EffectiveVideoPlayer(),
			selMsg:      m.selMsg,
			selAtt:      m.selAtt,
			playingKey:  playingKey,
			playingSec:  playingSec,
			loading:     st.loading,
			hasMore:     st.hasMore,
			loaded:      st.loaded,
			note:        st.note,
			errText:     errStr,
			msgCount:    len(st.msgs),
			msgHash:     m.hashChatMessages(st.msgs),
		}
		if c := m.gfx.chatCache; c != nil && c.key == cacheKey && now.Before(c.validUntil) {
			return c.lines, c.layout, c.prefix
		}
	}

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
	layout := RenderMessagesLayout(st.msgs, w, now, m.st, RenderOpts{
		Selected: sel,
		Media: func(_, _ int, md meta.Media, width int) []string {
			return m.mediaLines(md, width)
		},
		LinkMedia: func(_, _ int, md meta.Media, width int) ([]string, int, int) {
			return m.linkPreviewMediaLines(md, width)
		},
	})
	lines = append(lines, layout.Lines...)
	if st.err != nil {
		lines = append(lines, m.st.Err.Render("  Couldn't load messages: "+errStr))
	}
	if m.gfx != nil {
		m.gfx.renderCalls++
		m.gfx.chatCache = &chatRenderCache{
			key:        cacheKey,
			validUntil: nextRenderExpiry(st.msgs, now),
			lines:      lines,
			layout:     layout,
			prefix:     prefix,
		}
	}
	return lines, layout, prefix
}

func nextRenderExpiry(msgs []meta.Message, now time.Time) time.Time {
	loc := time.Local
	y, mo, d := now.In(loc).Date()
	until := time.Date(y, mo, d+1, 0, 0, 0, 0, loc)
	for i := range msgs {
		t := msgs[i].Time
		if t.IsZero() {
			continue
		}
		diff := now.Sub(t)
		var next time.Time
		switch {
		case diff <= -time.Minute:
			next = t.Add(-time.Minute + time.Nanosecond)
		case diff < time.Minute:
			next = t.Add(time.Minute)
		case diff < time.Hour:
			mins := int(diff.Minutes())
			next = t.Add(time.Duration(mins+1) * time.Minute)
		}
		if !next.IsZero() && next.After(now) && next.Before(until) {
			until = next
		}
	}
	return until
}

const (
	fnvOffset64 uint64 = 14695981039346656037
	fnvPrime64  uint64 = 1099511628211
)

func fnvMixUint64(h, v uint64) uint64 {
	for i := 0; i < 8; i++ {
		h = (h ^ uint64(byte(v))) * fnvPrime64
		v >>= 8
	}
	return h
}

func fnvMixBool(h uint64, b bool) uint64 {
	if b {
		return (h ^ 1) * fnvPrime64
	}
	return h * fnvPrime64
}

func fnvMixString(h uint64, s string) uint64 {
	h = fnvMixUint64(h, uint64(len(s)))
	for i := 0; i < len(s); i++ {
		h = (h ^ uint64(s[i])) * fnvPrime64
	}
	return h
}

func fnvMixBytes(h uint64, b []byte) uint64 {
	h = fnvMixUint64(h, uint64(len(b)))
	for i := 0; i < len(b); i++ {
		h = (h ^ uint64(b[i])) * fnvPrime64
	}
	return h
}

func (m Model) hashChatMessages(msgs []meta.Message) uint64 {
	h := fnvMixUint64(fnvOffset64, uint64(len(msgs)))
	for i := range msgs {
		msg := &msgs[i]
		h = fnvMixString(h, msg.ID)
		h = fnvMixBool(h, msg.FromMe)
		h = fnvMixUint64(h, uint64(msg.SenderID))
		h = fnvMixString(h, msg.SenderName)
		h = fnvMixUint64(h, uint64(msg.Time.UnixNano()))
		h = fnvMixString(h, msg.Text)
		h = fnvMixString(h, msg.Body)
		h = fnvMixBool(h, msg.Encrypted)
		h = fnvMixUint64(h, uint64(len(msg.Media)))
		for j := range msg.Media {
			md := &msg.Media[j]
			h = fnvMixUint64(h, uint64(md.Kind))
			key := mediaKey(*md)
			h = fnvMixString(h, key)
			h = fnvMixString(h, md.MimeType)
			h = fnvMixString(h, md.FileName)
			h = fnvMixUint64(h, uint64(md.Width))
			h = fnvMixUint64(h, uint64(md.Height))
			h = fnvMixUint64(h, uint64(md.Duration))
			h = fnvMixBytes(h, md.Waveform)
			h = fnvMixBool(h, md.Downloadable())
			if m.gfx != nil && key != "" {
				if e := m.gfx.entries[key]; e != nil {
					h = fnvMixUint64(h, uint64(e.state))
					h = fnvMixUint64(h, e.imgGen)
					h = fnvMixUint64(h, uint64(e.origW))
					h = fnvMixUint64(h, uint64(e.origH))
					if m.gfx.caps.Mode == termimg.ModeBlocks {
						h = fnvMixUint64(h, uint64(e.currentFrameIdx()))
					}
					h = fnvMixBool(h, e.img != nil)
					if e.img != nil {
						b := e.img.Bounds()
						h = fnvMixUint64(h, uint64(b.Dx()))
						h = fnvMixUint64(h, uint64(b.Dy()))
					}
					h = fnvMixUint64(h, uint64(len(e.frames)))
					if e.videoInfo != nil {
						h = fnvMixBool(h, true)
						h = fnvMixUint64(h, uint64(e.videoInfo.Duration))
						h = fnvMixUint64(h, uint64(e.videoInfo.Width))
						h = fnvMixUint64(h, uint64(e.videoInfo.Height))
					} else {
						h = fnvMixBool(h, false)
					}
					if e.err != nil {
						h = fnvMixString(h, e.err.Error())
					}
				}
			}
		}
		h = fnvMixUint64(h, uint64(len(msg.Reactions)))
		for j := range msg.Reactions {
			r := &msg.Reactions[j]
			h = fnvMixString(h, r.Emoji)
			h = fnvMixUint64(h, uint64(r.SenderID))
			h = fnvMixString(h, r.SenderName)
			h = fnvMixBool(h, r.FromMe)
			h = fnvMixUint64(h, uint64(r.Time.UnixNano()))
		}
		h = fnvMixUint64(h, uint64(len(msg.Links)))
		for j := range msg.Links {
			lk := &msg.Links[j]
			h = fnvMixString(h, lk.URL)
			h = fnvMixString(h, lk.Title)
			h = fnvMixString(h, lk.Subtitle)
			h = fnvMixString(h, lk.Author)
			h = fnvMixString(h, lk.Source)
			h = fnvMixString(h, lk.Kind)
			h = fnvMixUint64(h, uint64(lk.MediaIndex))
		}
	}
	return h
}
