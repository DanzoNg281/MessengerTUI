package tui

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"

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
	state     recState
	chat      meta.Chat
	cmd       *exec.Cmd
	path      string
	started   time.Time
	dur       time.Duration
	levels    []float64
	playing   bool
	recPlayID uint64
	player    *exec.Cmd
	playDone  chan struct{}
}

type spinMsg struct{}
type previewMsg struct {
	path string
	e    *mediaEntry
}
type clipMsg struct{ err error }
type recPlayDoneMsg struct{ id uint64 }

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
	if m.liveRecordingActive() {
		return m, nil
	}
	cleanup := m.closeVideo()
	m.resetVN()
	m.pal = &palette{}
	return m, cleanup
}

func (m Model) runCommand(id string) (Model, tea.Cmd) {
	switch id {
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
		m.closeViewer()
		m.showHelp, m.showManual = false, false
		m.picker = nil
		m.react = nil
		m.closeGifSearch()
		if m.gfx != nil {
			m.gfx.purgePreviews()
		}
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
		if m.cfgPath == "" {
			m.notice = "Theme: " + t.Name
		} else if err := saveThemeSetting(m.cfgPath, t.Name); err != nil {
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
			m.gfx.freeAllKittyData()
			return m, tea.Batch(tea.Raw(termimg.KittyFreeAll), tea.ClearScreen)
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
		return m, m.quit()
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
		if !mediaOnly || len(msg.Media) > 0 || len(msg.Links) > 0 {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		if mediaOnly {
			m.notice = "No photos or voice messages loaded in this chat"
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
	if raw == "" {
		m.errText = "Invalid URL"
		return nil
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			m.errText = "Invalid URL"
			return nil
		}
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		m.errText = "Invalid URL"
		return nil
	}
	fn := m.openURLFn
	return func() tea.Msg {
		var oerr error
		if fn != nil {
			oerr = fn(raw)
		} else {
			oerr = media.OpenExternalURL(raw)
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
	m.react = nil
	if m.gfx != nil {
		m.gfx.pruneIdlePreviews()
	}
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
		if e != nil {
			e.lastUsed = m.gfx.nextTouch()
			if e.animated() {
				e.nextFrame = time.Time{}
			}
		}
		return nil
	}
	m.gfx.previews[path] = newMediaEntry()
	wantKitty := m.gfx != nil && m.gfx.caps.Mode == termimg.ModeKitty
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
					if img, _, ow, oh, err := decodeImageSized(posterPath, maxInlinePhotoSide, maxInlineGIFSide, maxInlineGIFFrames); err == nil {
						e.img = img
						e.origW, e.origH = ow, oh
					}
				}
			}
			if e.img == nil && e.videoInfo == nil && probeErr != nil {
				e.state = mediaFailed
				e.err = probeErr
			} else {
				e.state = mediaReady
				if wantKitty && e.img != nil {
					e.setKittyPNG(0, encodePNG(e.img))
				} else {
					e.byteSize = estimateEntryBytes(e)
				}
			}
			return previewMsg{path: path, e: e}
		}
	}
	return func() tea.Msg {
		return previewMsg{path: path, e: decodePreviewEntry(path, wantKitty)}
	}
}

func (m Model) handlePickerKey(k string) (Model, tea.Cmd) {
	return m.handlePickerKeyInput(k, "", 0)
}

func (m Model) handlePickerKeyMsg(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	if !isExternalTextCommit(msg) && msg.String() == "ctrl+g" {
		m.picker = nil
		return m.openGifSearch()
	}
	page := max(min(26, m.height-2)-7, 1)
	chosen, cancel := m.picker.handleKey(msg, page)
	return m.finishPickerKey(chosen, cancel)
}

func (m Model) handlePickerKeyInput(k, text string, mod tea.KeyMod) (Model, tea.Cmd) {
	if k == "ctrl+g" {
		m.picker = nil
		return m.openGifSearch()
	}
	page := max(min(26, m.height-2)-7, 1)
	chosen, cancel := m.picker.keyWithText(k, text, mod, page)
	return m.finishPickerKey(chosen, cancel)
}

func (m Model) finishPickerKey(chosen string, cancel bool) (Model, tea.Cmd) {
	if cancel {
		m.picker = nil
		m.gfx.purgePreviews()
		return m, nil
	}
	if chosen == "" {
		return m, m.previewCmd()
	}
	kind := m.picker.kind
	m.lastDir[kind] = m.picker.dir
	m.picker = nil
	m.gfx.purgePreviews()
	return m, m.sendFileCmd(kind, chosen)
}

func (m *Model) sendFileCmd(kind pickKind, path string) tea.Cmd {
	ch, ok := m.openChat()
	if !ok || m.client == nil {
		return nil
	}
	if ch.Encrypted && m.enc != connUp {
		m.errText = "Encrypted chats aren't connected yet"
		return nil
	}
	m.sending++
	c, gc, ctx := m.client, m.giphyClient(), m.ctx
	return func() tea.Msg {
		if strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
			if giphy.IsPageURL(path) {
				g, err := gc.ResolveOEmbed(ctx, path)
				if err != nil {
					return sentMsg{chat: ch, err: fmt.Errorf("resolving GIPHY link: %w", err)}
				}
				dir, err := media.CacheDir()
				if err != nil {
					return sentMsg{chat: ch, err: err}
				}
				local, err := gc.DownloadGIF(ctx, g, dir)
				if err != nil {
					return sentMsg{chat: ch, err: fmt.Errorf("downloading GIF: %w", err)}
				}
				msg, err := c.SendGIF(ctx, ch, local)
				return sentMsg{chat: ch, msg: msg, err: err}
			}
			local, err := meta.FetchURL(ctx, path)
			if err != nil {
				return sentMsg{chat: ch, err: fmt.Errorf("downloading the link: %w", err)}
			}
			path = local
		}
		var msg meta.Message
		var err error
		switch {
		case kind == pickGIF || strings.EqualFold(filepath.Ext(path), ".gif"):
			msg, err = c.SendGIF(ctx, ch, path)
		case kind == pickVideo:
			msg, err = c.SendVideo(ctx, ch, path)
		case kind == pickPhoto:
			msg, err = c.SendImage(ctx, ch, path)
		default:
			msg, err = c.SendFile(ctx, ch, path)
		}
		return sentMsg{chat: ch, msg: msg, err: err}
	}
}

// --- voice recorder ---

func (m *Model) startVoice() tea.Cmd {
	if m.vrec != nil && (m.vrec.state == recRecording || m.vrec.state == recSending) {
		return nil
	}
	ch, ok := m.openChat()
	if !ok {
		m.errText = "Open a chat first"
		return nil
	}
	if ch.Encrypted && m.enc != connUp {
		m.errText = "Encrypted chats aren't connected yet"
		return nil
	}
	if m.player != nil {
		media.SignalStop(m.player.cmd, m.player.done)
		m.player = nil
	}
	cleanup := m.closeVideo()
	m.closeViewer()
	m.showHelp, m.showManual = false, false
	m.picker = nil
	m.react = nil
	m.closeGifSearch()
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
			r.cmd = nil
			r.dur = time.Since(r.started)
			r.state = recReview
		case "esc":
			media.Stop(r.cmd)
			r.cmd = nil
			_ = os.Remove(r.path)
			m.vrec = nil
			m.notice = "Recording discarded"
		}
	case recReview:
		switch k {
		case "p", "space", " ":
			if r.playing {
				media.SignalStop(r.player, r.playDone)
				r.playing = false
				return m, nil
			}
			cmd, err := media.Play(m.ctx, r.path)
			if err != nil {
				m.errText = err.Error()
				return m, nil
			}
			done := make(chan struct{})
			playID := m.gfx.nextPlayID()
			r.player, r.playing, r.playDone, r.recPlayID = cmd, true, done, playID
			return m, func() tea.Msg {
				defer close(done)
				_ = cmd.Wait()
				return recPlayDoneMsg{id: playID}
			}
		case "r":
			if r.playing {
				media.SignalStop(r.player, r.playDone)
			}
			_ = os.Remove(r.path)
			m.vrec = nil
			return m, m.startVoice()
		case "esc":
			if r.playing {
				media.SignalStop(r.player, r.playDone)
			}
			_ = os.Remove(r.path)
			m.vrec = nil
			m.notice = "Recording discarded"
		case "enter":
			if r.playing {
				media.SignalStop(r.player, r.playDone)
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
	m.sending++
	c, ctx := m.client, m.ctx
	srcPath, chat := r.path, r.chat
	return func() tea.Msg {
		clip, err := media.PrepareVoiceClip(ctx, srcPath)
		if err != nil {
			return sentMsg{chat: chat, err: err, voice: true}
		}
		msg, err := c.SendVoice(ctx, chat, clip.Path, clip.Duration, clip.Waveform)
		if clip.Path != "" && clip.Path != srcPath {
			_ = os.Remove(clip.Path)
		}
		if err == nil {
			_ = os.Remove(srcPath)
		}
		return sentMsg{chat: chat, msg: msg, err: err, voice: true}
	}
}
