package tui

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/truong/messenger-tui/internal/giphy"
	"github.com/truong/messenger-tui/internal/media"
	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/termimg"
)

type typingInfo struct {
	name  string
	until time.Time
}

type recState int

const (
	recRecording recState = iota
	recReview
	recSending
)

// voiceRec is the voice-message recorder popup.
type voiceRec struct {
	state   recState
	chat    meta.Chat
	cmd     *exec.Cmd
	path    string
	started time.Time
	dur     time.Duration
	levels  []float64
	playing bool
	player  *exec.Cmd
}

type spinMsg struct{}
type previewMsg struct {
	path string
	e    *mediaEntry
}
type clipMsg struct{ err error }
type recPlayDoneMsg struct{}

func homeDir() string {
	h, _ := os.UserHomeDir()
	return h
}

func filepathExt(p string) string { return filepath.Ext(p) }

// busy reports whether a spinner should animate.
func (m Model) busy() bool {
	if m.phase != "" || m.sending > 0 || m.loadingMore || m.client == nil {
		return true
	}
	if m.vrec != nil && (m.vrec.state == recRecording || m.vrec.state == recSending) {
		return true
	}
	if m.plain == connPending || (m.plain == connUp && m.enc == connPending) {
		return true
	}
	if ch, ok := m.openChat(); ok {
		if st := m.states[ch.ID]; st != nil && st.loading {
			return true
		}
		if t, ok := m.typing[ch.ID]; ok && time.Now().Before(t.until) {
			return true
		}
	}
	if m.video != nil && m.video.loading {
		return true
	}
	if m.picker != nil && m.picker.kind != pickFile && !m.picker.typing {
		if path := m.picker.currentPath(); path != "" {
			ext := strings.ToLower(filepathExt(path))
			if photoExts[ext] || videoExts[ext] {
				if e := m.gfx.previews[path]; e != nil && e.img == nil && e.videoInfo == nil && e.err == nil {
					return true
				}
			}
		}
	}
	if m.gif != nil {
		if m.gif.loading || m.gif.loadingMore {
			return true
		}
		if g, ok := m.gif.current(); ok {
			if e := m.gifActivePreview(g); e != nil && e.img == nil && e.err == nil {
				return true
			}
			if strings.TrimSpace(g.PreviewURL) == "" && strings.TrimSpace(g.AnimPreviewURL) != "" && m.gif.animLoading {
				return true
			}
		}
	}
	return false
}

func spinTick() tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(time.Time) tea.Msg { return spinMsg{} })
}

// --- command palette ---

func (m Model) openPalette() (Model, tea.Cmd) {
	cleanup := m.closeVideo()
	m.resetVN()
	m.pal = &palette{}
	return m, cleanup
}

func (m Model) runCommand(id string) (Model, tea.Cmd) {
	switch id {
	case "attach":
		return m.openPicker(pickAuto)
	case "find", "gallery", "emoji", "actions", "settings":
		return m.openDialog(id)
	case "clipboard":
		return m.pasteImage()
	case "unread", "next_unread", "prev_unread", "first_unread", "mark_read", "pin", "mute", "sidebar":
		cmd := m.navigate(id)
		return m, cmd
	case "photo":
		return m.openPicker(pickPhoto)
	case "gif":
		return m.openGifSearch()
	case "video":
		return m.openPicker(pickVideo)
	case "file":
		return m.openPicker(pickFile)
	case "voice":
		cmd := m.startVoice()
		return m, cmd
	case "search":
		cleanup := m.closeVideo()
		m.showSidebar()
		m.resetVN()
		m.filtering = true
		m.focus = focusSidebar
		m.compose.Blur()
		m.rebuildRows()
		return m, tea.Batch(cleanup, m.filter.Focus())
	case "copy":
		return m, m.copySelected()
	case "open":
		return m, m.openSelectedAction(false)
	case "react":
		return m.openReactionPicker(nil)
	case "reply":
		return m.startReply(nil)
	case "more":
		if m.client != nil && m.plain == connUp && !m.loadingMore {
			m.loadingMore = true
			m.notice = "Loading more chats…"
			return m, m.moreChatsCmd()
		}
	case "theme":
		t := NextTheme(m.st.Theme.Name)
		m.st = stylesFor(t)
		m.cfg.Theme = t.Name
		m.applyComposeStyles()
		m.gfx.resetRendered()
		if err := saveThemeSetting(m.cfgPath, t.Name); err != nil {
			m.notice = "Theme: " + t.Name + " (couldn't save: " + err.Error() + ")"
		} else {
			m.notice = "Theme: " + t.Name + " (saved to config.toml)"
		}
	case "images":
		next := map[termimg.Mode]termimg.Mode{
			termimg.ModeKitty: termimg.ModeSixel, termimg.ModeSixel: termimg.ModeBlocks,
			termimg.ModeBlocks: termimg.ModeOff, termimg.ModeOff: termimg.ModeKitty,
		}
		old := m.gfx.caps.Mode
		m.gfx.caps.Mode = next[old]
		m.gfx.seq++
		m.gfx.clearSyncState(true)
		m.gfx.dirty = true
		m.notice = "Images: " + m.gfx.caps.Mode.String()
		if old == termimg.ModeKitty {
			clear(m.gfx.kittyPayloads)
			return m, tea.Batch(tea.Raw(termimg.KittyClear), tea.ClearScreen)
		}
		return m, tea.ClearScreen
	case "video_player":
		next := VideoPlayerFFplay
		label := "ffplay pop-out"
		if m.cfg.EffectiveVideoPlayer() == VideoPlayerFFplay {
			next = VideoPlayerTerminal
			label = "in-terminal"
		}
		m.cfg.VideoPlayer = next
		if m.cfgPath != "" {
			if err := WriteVideoPlayer(m.cfgPath, next); err != nil {
				m.notice = "Video player: " + label + " (couldn't save: " + err.Error() + ")"
			} else {
				m.notice = "Video player: " + label + " (saved to config.toml)"
			}
		} else {
			m.notice = "Video player: " + label
		}
	case "vietnamese":
		m.cycleVietnamese()
	case "keys":
		cleanup := m.closeVideo()
		m.showHelp, m.docTop = true, 0
		return m, cleanup
	case "manual":
		cleanup := m.closeVideo()
		m.showManual, m.docTop = true, 0
		return m, cleanup
	case "reload":
		cfg, _, err := LoadConfig(m.cfgPath)
		if err != nil {
			m.errText = err.Error()
			return m, nil
		}
		m.cfg = cfg
		nextGiphy := *m.giphyClient()
		nextGiphy.APIKey = giphy.ResolveAPIKey(cfg.GiphyAPIKey)
		m.giphy = &nextGiphy
		if cfg.Theme != "" {
			m.st = stylesFor(ThemeByName(cfg.Theme))
			m.applyComposeStyles()
			m.gfx.resetRendered()
		}
		m.applyVietnameseConfig(cfg.EffectiveVietnameseInput())
		m.rebuildRows()
		m.notice = "Reloaded config.toml"
	case "quit":
		return m.requestQuit()
	}
	return m, nil
}

// --- copying ---

func (m Model) selectedMessage() (meta.Message, bool) {
	ch, ok := m.openChat()
	if !ok {
		return meta.Message{}, false
	}
	st := m.states[ch.ID]
	if st == nil || len(st.msgs) == 0 {
		return meta.Message{}, false
	}
	for _, msg := range st.msgs {
		if messageKey(msg) == m.selMsg {
			return msg, true
		}
	}
	return meta.Message{}, false
}

func messageKey(msg meta.Message) string {
	if msg.ID != "" {
		return msg.ID
	}
	return strconv.FormatInt(msg.Time.UnixNano(), 10) + ":" + msg.Text
}

func (m *Model) copySelected() tea.Cmd {
	msg, ok := m.selectedMessage()
	if !ok {
		m.errText = "Select a message first: Tab to the messages, then [ or ]"
		return nil
	}
	text := msg.Body
	if text == "" && len(msg.Links) > 0 && msg.Links[0].URL != "" {
		text = msg.Links[0].URL
	}
	if text == "" {
		text = msg.Text
	}
	m.notice = "Copied to clipboard"
	m.errText = ""
	return tea.Batch(tea.SetClipboard(text), func() tea.Msg { return clipMsg{err: copyToClipboard(text)} })
}

// moveMessageSelection selects the previous (-1) or next (+1) message, or
// the previous/next one with an attachment when mediaOnly is set.
func (m *Model) moveMessageSelection(d int, mediaOnly bool) {
	ch, ok := m.openChat()
	if !ok {
		return
	}
	st := m.state(ch.ID)
	var idx []int
	for i, msg := range st.msgs {
		if !mediaOnly || len(msg.Media) > 0 || linkURLOf(msg) != "" {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		if mediaOnly {
			m.notice = "No attachments or links loaded in this chat"
		}
		return
	}
	cur := -1
	for j, i := range idx {
		if messageKey(st.msgs[i]) == m.selMsg {
			cur = j
		}
	}
	next := len(idx) - 1
	if cur >= 0 {
		next = min(max(cur+d, 0), len(idx)-1)
	}
	msg := st.msgs[idx[next]]
	m.selMsg = messageKey(msg)
	m.selAtt = ""
	if len(msg.Media) > 0 {
		m.selAtt = mediaKey(msg.Media[0])
	}
	m.scrollToMessage(idx[next])
}

func standaloneMediaOf(msg meta.Message) []meta.Media {
	used := map[int]bool{}
	for _, lp := range msg.Links {
		if lp.MediaIndex >= 0 && lp.MediaIndex < len(msg.Media) {
			used[lp.MediaIndex] = true
		}
	}
	var out []meta.Media
	for i, md := range msg.Media {
		if !used[i] {
			out = append(out, md)
		}
	}
	return out
}

func linkURLOf(msg meta.Message) string {
	for _, lp := range msg.Links {
		if lp.URL != "" {
			return lp.URL
		}
	}
	if urls := findInlineURLs(msg.Body); len(urls) > 0 {
		return urls[0].url
	}
	if urls := findInlineURLs(msg.Text); len(urls) > 0 {
		return urls[0].url
	}
	return ""
}

func (m *Model) openSelectedAction(external bool) tea.Cmd {
	if msg, ok := m.selectedMessage(); ok {
		standalone := standaloneMediaOf(msg)
		if len(standalone) > 0 {
			m.selAtt = mediaKey(standalone[0])
			return m.openSelected(external)
		}
		if u := linkURLOf(msg); u != "" {
			return m.openURL(u)
		}
		if len(msg.Media) > 0 {
			m.selAtt = mediaKey(msg.Media[0])
			return m.openSelected(external)
		}
	}
	return m.openSelected(external)
}

func (m *Model) openURL(raw string) tea.Cmd {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		m.errText = "Invalid URL"
		return nil
	}
	fn := m.openURLFn
	return func() tea.Msg {
		var oerr error
		if fn != nil {
			oerr = fn(raw)
		} else {
			oerr = media.OpenExternal(raw)
		}
		return urlOpenedMsg{url: raw, err: oerr}
	}
}

func (m *Model) scrollToMessage(i int) {
	ch, ok := m.openChat()
	if !ok {
		return
	}
	st := m.state(ch.ID)
	all, _, starts, prefix := m.messageLinesFull(ch, st)
	if i >= len(starts) {
		return
	}
	s := starts[i] + prefix
	e := len(all)
	if i+1 < len(starts) {
		e = starts[i+1] + prefix
	}
	msgH := m.msgAreaHeight()
	end := len(all) - st.offset
	start := end - msgH
	if s < start {
		st.offset = max(0, len(all)-s-msgH)
	} else if e > end {
		st.offset = max(0, len(all)-e)
	}
	st.offset = min(st.offset, max(0, len(all)-msgH))
	if s < msgH && st.hasMore && i == 0 {
		// selecting the oldest loaded message: fetch more
		st.offset = max(0, len(all)-msgH)
	}
}

// --- file picker ---

func (m Model) openPicker(kind pickKind) (Model, tea.Cmd) {
	if _, ok := m.openChat(); !ok {
		m.errText = "Open a chat first"
		return m, nil
	}
	cleanup := m.closeVideo()
	m.closeGifSearch()
	m.resetVN()
	dir := m.lastDir[kind]
	if dir == "" {
		dir = defaultPickDir(kind)
	}
	m.picker = newPicker(kind, dir)
	return m, tea.Batch(cleanup, m.previewCmd())
}

// previewCmd decodes the highlighted picture or video poster for the picker preview.
func (m Model) previewCmd() tea.Cmd {
	if m.picker == nil || m.picker.kind == pickFile {
		return nil
	}
	path := m.picker.currentPath()
	ext := strings.ToLower(filepath.Ext(path))
	isPhoto := photoExts[ext]
	isVid := videoExts[ext]
	if path == "" || (!isPhoto && !isVid) {
		return nil
	}
	if e, ok := m.gfx.previews[path]; ok {
		if e != nil && e.animated() {
			e.nextFrame = time.Time{}
		}
		return nil
	}
	m.gfx.previews[path] = newMediaEntry()
	if isVid {
		ctx := m.ctx
		if ctx == nil {
			ctx = context.Background()
		}
		hooks := m.getVideoHooks()
		return func() tea.Msg {
			e := newMediaEntry()
			e.path = path
			info, probeErr := hooks.probe(ctx, path)
			if probeErr == nil {
				e.videoInfo = &info
			}
			if dir, err := media.CacheDir(); err == nil {
				if posterPath, err := hooks.extractPoster(ctx, path, dir, "pick:"+path); err == nil {
					if img, _, err := decodeImage(posterPath); err == nil {
						e.img = img
					}
				}
			}
			if e.img == nil && e.videoInfo == nil && probeErr != nil {
				e.state = mediaFailed
				e.err = probeErr
			} else {
				e.state = mediaReady
			}
			return previewMsg{path: path, e: e}
		}
	}
	return func() tea.Msg {
		img, frames, err := decodeImage(path)
		e := newMediaEntry()
		e.state = mediaReady
		e.path = path
		e.img = img
		e.err = err
		if err != nil {
			e.state = mediaFailed
		} else if len(frames) > 1 {
			e.frames = frames
			e.kittyIDs = make([]uint32, len(frames))
		}
		return previewMsg{path: path, e: e}
	}
}

func (m Model) handlePickerKey(k string) (Model, tea.Cmd) {
	if k == "ctrl+g" {
		m.picker = nil
		return m.openGifSearch()
	}
	page := max(min(26, m.height-2)-7, 1)
	chosen, cancel := m.picker.key(k, page)
	if cancel {
		m.picker = nil
		return m, nil
	}
	if chosen == "" {
		return m, m.previewCmd()
	}
	kind := m.picker.kind
	m.lastDir[kind] = m.picker.dir
	m.picker = nil
	cmd := m.sendFileCmd(kind, chosen)
	return m, cmd
}

func (m *Model) sendFileCmd(kind pickKind, path string) tea.Cmd {
	if kind == pickAuto {
		kind = autoKind(path)
	}
	ch, ok := m.openChat()
	if !ok || m.client == nil {
		return nil
	}
	if ch.Encrypted && m.enc != connUp {
		m.errText = "Encrypted chats aren't connected yet"
		return nil
	}
	c, gc, ctx := m.client, m.giphyClient(), m.ctx
	isURL := strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://")
	preview := filepath.Base(path)
	if isURL {
		preview = "Linked attachment"
	}
	return m.submit(outgoing{chat: ch, preview: preview, send: func() (meta.Message, error) {
		local := path
		if isURL {
			if giphy.IsPageURL(path) {
				g, err := gc.ResolveOEmbed(ctx, path)
				if err != nil {
					return meta.Message{}, fmt.Errorf("resolving GIPHY link: %w", err)
				}
				dir, err := media.CacheDir()
				if err != nil {
					return meta.Message{}, err
				}
				local, err := gc.DownloadGIF(ctx, g, dir)
				if err != nil {
					return meta.Message{}, fmt.Errorf("downloading GIF: %w", err)
				}
				return c.SendGIF(ctx, ch, local)
			}
			var err error
			local, err = meta.FetchURL(ctx, path)
			if err != nil {
				return meta.Message{}, fmt.Errorf("downloading the link: %w", err)
			}
		}
		switch {
		case kind == pickGIF || strings.EqualFold(filepath.Ext(local), ".gif"):
			return c.SendGIF(ctx, ch, local)
		case kind == pickVideo:
			return c.SendVideo(ctx, ch, local)
		case kind == pickPhoto:
			return c.SendImage(ctx, ch, local)
		default:
			return c.SendFile(ctx, ch, local)
		}
	}})
}

// --- voice recorder ---

func (m *Model) startVoice() tea.Cmd {
	ch, ok := m.openChat()
	if !ok {
		m.errText = "Open a chat first"
		return nil
	}
	if ch.Encrypted && m.enc != connUp {
		m.errText = "Encrypted chats aren't connected yet"
		return nil
	}
	cleanup := m.closeVideo()
	m.resetVN()
	dir, err := media.CacheDir()
	if err != nil {
		m.errText = err.Error()
		return cleanup
	}
	path := filepath.Join(dir, "recording-"+strconv.FormatInt(time.Now().UnixNano(), 10)+".wav")
	cmd, err := media.Record(path)
	if err != nil {
		m.errText = err.Error()
		return cleanup
	}
	m.vrec = &voiceRec{state: recRecording, chat: ch, cmd: cmd, path: path, started: time.Now()}
	m.errText = ""
	return cleanup
}

func (m Model) handleRecorderKey(k string) (Model, tea.Cmd) {
	r := m.vrec
	switch r.state {
	case recRecording:
		switch k {
		case "enter", "space", " ", "ctrl+r", "s":
			media.Stop(r.cmd)
			r.dur = time.Since(r.started)
			r.state = recReview
		case "esc":
			media.Stop(r.cmd)
			_ = os.Remove(r.path)
			m.vrec = nil
			m.notice = "Recording discarded"
		}
	case recReview:
		switch k {
		case "p", "space", " ":
			if r.playing {
				media.Stop(r.player)
				r.playing = false
				return m, nil
			}
			cmd, err := media.Play(m.ctx, r.path)
			if err != nil {
				m.errText = err.Error()
				return m, nil
			}
			r.player, r.playing = cmd, true
			return m, func() tea.Msg { _ = cmd.Wait(); return recPlayDoneMsg{} }
		case "r":
			if r.playing {
				media.Stop(r.player)
			}
			_ = os.Remove(r.path)
			m.vrec = nil
			return m, m.startVoice()
		case "esc":
			if r.playing {
				media.Stop(r.player)
			}
			_ = os.Remove(r.path)
			m.vrec = nil
			m.notice = "Recording discarded"
		case "enter":
			if r.playing {
				media.Stop(r.player)
				r.playing = false
			}
			if r.dur < time.Second {
				m.errText = "Recording too short"
				return m, nil
			}
			r.state = recSending
			return m, m.sendVoiceCmd(r)
		}
	}
	return m, nil
}

func (m *Model) sendVoiceCmd(r *voiceRec) tea.Cmd {
	c, ctx := m.client, m.ctx
	srcPath, chat := r.path, r.chat
	return m.submit(outgoing{chat: chat, voice: true, send: func() (meta.Message, error) {
		clip, err := media.PrepareVoiceClip(ctx, srcPath)
		if err != nil {
			return meta.Message{}, err
		}
		msg, err := c.SendVoice(ctx, chat, clip.Path, clip.Duration, clip.Waveform)
		if clip.Path != "" && clip.Path != srcPath {
			_ = os.Remove(clip.Path)
		}
		if err == nil {
			_ = os.Remove(srcPath)
		}
		return msg, err
	}})
}

// --- config: persist theme, video_player, and vietnamese_input ---

var (
	themeLine           = regexp.MustCompile(`(?m)^[ \t]*#?[ \t]*theme[ \t]*=.*$`)
	videoPlayerLine     = regexp.MustCompile(`(?m)^[ \t]*#?[ \t]*video_player[ \t]*=.*$`)
	vietnameseInputLine = regexp.MustCompile(`(?m)^[ \t]*#?[ \t]*vietnamese_input[ \t]*=.*$`)
)

// saveThemeSetting writes `theme = "name"` into config.toml, replacing an
// existing (even commented-out) theme line or adding one at the top.
func saveThemeSetting(path, name string) error {
	return saveStringSetting(path, "theme", name, themeLine)
}

// WriteVideoPlayer writes `video_player = "mode"` into config.toml, replacing
// an existing (even commented-out) video_player line or adding one at the top.
func WriteVideoPlayer(path, mode string) error {
	return saveStringSetting(path, "video_player", mode, videoPlayerLine)
}

// WriteVietnameseInput writes `vietnamese_input = "mode"` into config.toml,
// replacing an existing (even commented-out) vietnamese_input line or adding
// one before the first table header.
func WriteVietnameseInput(path, mode string) error {
	return saveStringSetting(path, "vietnamese_input", mode, vietnameseInputLine)
}

func saveStringSetting(path, key, value string, re *regexp.Regexp) error {
	return saveSetting(path, key, strconv.Quote(value), re)
}

func saveSetting(path, key, value string, re *regexp.Regexp) error {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	line := key + " = " + value
	s := string(data)
	preambleEnd := len(s)
	if loc := tomlTableHeaderLine.FindStringIndex(s); loc != nil {
		preambleEnd = loc[0]
	}
	if loc := re.FindStringIndex(s[:preambleEnd]); loc != nil {
		s = s[:loc[0]] + line + s[loc[1]:]
	} else {
		s = line + "\n" + s
	}
	if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	if _, err := ParseConfig([]byte(s)); err != nil {
		return fmt.Errorf("config validation failed: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return media.WriteFileAtomic(path, []byte(s))
}
