package tui

import (
	"errors"
	"fmt"
	"image"
	_ "image/gif" // decoders for downloaded attachments
	_ "image/jpeg"
	_ "image/png"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	_ "golang.org/x/image/webp"

	"github.com/truong/messenger-tui/internal/media"
	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/termimg"
)

const (
	imageRows      = 8 // inline photo height in rows
	stickerRows    = 5
	maxDownloads   = 3
	maxDecodedSide = 1280
)

type mediaLoadState int

const (
	mediaIdle mediaLoadState = iota
	mediaLoading
	mediaReady
	mediaFailed
)

type mediaEntry struct {
	state  mediaLoadState
	path   string
	img    image.Image
	err    error
	kitty  uint32 // image id once assigned
	blocks map[[2]int][]string
	sixel  map[[2]int]string
	sixing map[[2]int]bool
}

// gfx holds media state shared by all copies of the Model value.
type gfx struct {
	caps        termimg.Caps
	entries     map[string]*mediaEntry
	loading     int
	nextID      uint32
	transmitted map[uint32]bool
	sig         string // placements currently on screen
	seq         int
}

func newGfx(caps termimg.Caps) *gfx {
	return &gfx{caps: caps, entries: map[string]*mediaEntry{}, transmitted: map[uint32]bool{}}
}

func (g *gfx) entry(key string) *mediaEntry {
	e := g.entries[key]
	if e == nil {
		e = &mediaEntry{blocks: map[[2]int][]string{}, sixel: map[[2]int]string{}, sixing: map[[2]int]bool{}}
		g.entries[key] = e
	}
	return e
}

type playback struct {
	cmd     *exec.Cmd
	key     string
	started time.Time
	dur     time.Duration
}

type recording struct {
	cmd     *exec.Cmd
	path    string
	started time.Time
	chat    meta.Chat
}

// placement is one image drawn with kitty/sixel graphics.
type placement struct {
	key                  string
	row, col, cols, rows int
}

// --- messages ---

type mediaReadyMsg struct {
	key  string
	path string
	img  image.Image
	err  error
	then string // "play", "open", "view" or ""
}
type sixelReadyMsg struct {
	key  string
	size [2]int
	seq  string
}
type gfxSyncMsg struct{ seq int }
type playStartedMsg struct {
	p   *playback
	err error
}
type playDoneMsg struct{ key string }
type tickMsg struct{}
type voiceReadyMsg struct {
	chat meta.Chat
	clip media.VoiceClip
	err  error
}

func isVisual(md meta.Media) bool {
	if !md.Kind.IsVisual() {
		return false
	}
	return md.MimeType == "" || strings.HasPrefix(md.MimeType, "image/")
}

// mediaCmd downloads an attachment and, for images, decodes it.
func (m Model) mediaCmd(md meta.Media, then string) tea.Cmd {
	c, ctx := m.client, m.ctx
	return func() tea.Msg {
		path, err := c.MediaPath(ctx, md)
		res := mediaReadyMsg{key: md.Key(), path: path, err: err, then: then}
		if err == nil && isVisual(md) {
			res.img, res.err = decodeImage(path)
		}
		return res
	}
}

func decodeImage(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, fmt.Errorf("can't decode image: %w", err)
	}
	return termimg.Shrink(img, maxDecodedSide), nil
}

// requestMedia starts a download unless one is running or done.
func (m *Model) requestMedia(md meta.Media, then string) tea.Cmd {
	if m.client == nil || !md.Downloadable() {
		return nil
	}
	e := m.gfx.entry(md.Key())
	switch e.state {
	case mediaLoading:
		return nil
	case mediaReady:
		if then != "" {
			return func() tea.Msg { return mediaReadyMsg{key: md.Key(), path: e.path, img: e.img, then: then} }
		}
		return nil
	case mediaFailed:
		if then == "" {
			return nil
		}
	}
	if then == "" && m.gfx.loading >= maxDownloads {
		return nil
	}
	e.state = mediaLoading
	m.gfx.loading++
	return m.mediaCmd(md, then)
}

func (m Model) handleMediaReady(msg mediaReadyMsg) (Model, tea.Cmd) {
	e := m.gfx.entry(msg.key)
	if e.state == mediaLoading {
		m.gfx.loading--
	}
	if msg.err != nil {
		e.state, e.err = mediaFailed, msg.err
		if msg.then != "" {
			m.errText = msg.err.Error()
		}
		return m, nil
	}
	e.state, e.path = mediaReady, msg.path
	if msg.img != nil {
		e.img = msg.img
	}
	switch msg.then {
	case "play":
		return m, m.startPlay(msg.key, msg.path)
	case "open":
		if err := media.OpenExternal(msg.path); err != nil {
			m.errText = "Couldn't open: " + err.Error()
		} else {
			m.notice = "Opened in your default app"
		}
	case "view":
		if e.img != nil {
			m.viewer = msg.key
		} else {
			m.errText = "This attachment can't be shown as an image; press O to open it"
		}
	}
	return m, nil
}

// --- inline rendering ---

func (m Model) mediaLines(md meta.Media, width int) []string {
	selected := m.selAtt == md.Key()
	prefix := "  "
	if selected {
		prefix = m.st.FocusBorder.Render("▶ ")
	}
	e := m.gfx.entries[md.Key()]
	switch {
	case isVisual(md):
		return m.imageLines(md, e, width, prefix)
	case md.Kind == meta.MediaVoice:
		return []string{prefix + m.voiceLine(md, max(width-2, 10))}
	default:
		label := strings.Trim(md.Kind.Label(), "[]")
		icon := "📎"
		if md.Kind == meta.MediaVideo || md.Kind == meta.MediaGIF {
			icon = "🎬"
		}
		if md.FileName != "" && md.Kind == meta.MediaFile {
			label = md.FileName
		}
		if md.Duration > 0 {
			label += " " + media.FormatDuration(md.Duration)
		}
		return []string{prefix + icon + " " + m.st.Placeholder.Render(label) + m.st.Dim.Render("  (select, O opens it)")}
	}
}

func (m Model) imageSize(md meta.Media, e *mediaEntry, width int) (cols, rows int) {
	rows = imageRows
	if md.Kind == meta.MediaSticker {
		rows = stickerRows
	}
	w, h := md.Width, md.Height
	if e != nil && e.img != nil {
		w, h = e.img.Bounds().Dx(), e.img.Bounds().Dy()
	}
	return termimg.Fit(w, h, max(width-2, 4), rows, m.gfx.caps.CellW, m.gfx.caps.CellH)
}

func (m Model) imageLines(md meta.Media, e *mediaEntry, width int, prefix string) []string {
	cols, rows := m.imageSize(md, e, width)
	label := md.Kind.Label()
	lines := make([]string, rows)
	for i := range lines {
		lines[i] = prefix + strings.Repeat(" ", cols)
	}
	switch {
	case e == nil || e.state == mediaIdle || e.state == mediaLoading:
		lines[0] = prefix + m.st.Placeholder.Render(label+" loading…")
	case e.state == mediaFailed:
		lines[0] = prefix + m.st.Err.Render(label+" couldn't load: ") + m.st.Dim.Render(ansi.Truncate(e.err.Error(), max(width-30, 10), "…"))
		return lines[:1]
	case m.gfx.caps.Mode == termimg.ModeOff:
		lines[0] = prefix + m.st.Placeholder.Render(label) + m.st.Dim.Render("  (select, Enter views it)")
		return lines[:1]
	case m.gfx.caps.Mode == termimg.ModeBlocks:
		size := [2]int{cols, rows}
		bl, ok := e.blocks[size]
		if !ok {
			bl = termimg.HalfBlocks(e.img, cols, rows)
			e.blocks[size] = bl
		}
		for i := range lines {
			lines[i] = prefix + bl[i]
		}
	}
	// kitty/sixel: blank cells; the picture is drawn over them by syncGraphics.
	return lines
}

func (m Model) voiceLine(md meta.Media, width int) string {
	dur := md.Duration
	icon, timeText := "▶", media.FormatDuration(dur)
	played := 0.0
	if p := m.player; p != nil && p.key == md.Key() {
		el := time.Since(p.started)
		icon = "■"
		if dur > 0 {
			el = min(el, dur)
			played = el.Seconds() / dur.Seconds()
		}
		timeText = media.FormatDuration(el) + " / " + media.FormatDuration(dur)
	}
	if len(md.Waveform) == 0 {
		return "🎤 " + m.st.Title.Render(icon) + " " + timeText + m.st.Dim.Render("  voice message")
	}
	barW := max(min(width-len(timeText)-8, 32), 4)
	bars := []rune(media.WaveBars(md.Waveform, barW))
	cut := int(played * float64(len(bars)))
	wave := m.st.Me.Render(string(bars[:cut])) + m.st.Dim.Render(string(bars[cut:]))
	return "🎤 " + m.st.Title.Render(icon) + " " + timeText + "  " + wave
}

// --- visible media, lazy loading and graphics placement ---

type visibleSpan struct {
	span     MediaSpan
	md       meta.Media
	firstRow int // 1-based screen row of the span's first line
	complete bool
}

// visibleMedia lists attachments currently on screen in the open chat.
func (m Model) visibleMedia() []visibleSpan {
	ch, ok := m.openChat()
	if !ok || m.showHelp || m.fatal != "" || m.viewer != "" || m.width == 0 {
		return nil
	}
	st := m.states[ch.ID]
	if st == nil || !st.loaded {
		return nil
	}
	all, spans, prefix := m.messageLinesEx(ch, st)
	msgH := m.msgAreaHeight()
	off := min(st.offset, max(0, len(all)-msgH))
	end := len(all) - off
	start := max(0, end-msgH)
	pad := msgH - (end - start)
	var out []visibleSpan
	for _, sp := range spans {
		s, e := sp.StartLine+prefix, sp.StartLine+prefix+sp.Lines
		if e <= start || s >= end {
			continue
		}
		md := st.msgs[sp.Msg].Media[sp.Att]
		out = append(out, visibleSpan{
			span:     sp,
			md:       md,
			firstRow: 3 + pad + (s - start),
			complete: s >= start && e <= end,
		})
	}
	return out
}

// afterUpdate starts downloads for visible media and keeps kitty/sixel
// pictures in sync with the text layout.
func (m Model) afterUpdate() tea.Cmd {
	var cmds []tea.Cmd
	vis := m.visibleMedia()
	for _, v := range vis {
		if isVisual(v.md) {
			if c := m.requestMedia(v.md, ""); c != nil {
				cmds = append(cmds, c)
			}
		}
	}
	if mode := m.gfx.caps.Mode; mode == termimg.ModeKitty || mode == termimg.ModeSixel {
		places := m.placements(vis)
		sig := placementSig(places)
		if sig != m.gfx.sig {
			m.gfx.seq++
			seq := m.gfx.seq
			if mode == termimg.ModeSixel {
				// Repaint the text first so old pictures disappear.
				cmds = append(cmds, tea.ClearScreen)
			}
			cmds = append(cmds, tea.Tick(40*time.Millisecond, func(time.Time) tea.Msg { return gfxSyncMsg{seq: seq} }))
		}
		if mode == termimg.ModeSixel {
			for _, p := range places {
				if c := m.sixelCmd(p); c != nil {
					cmds = append(cmds, c)
				}
			}
		}
	}
	return tea.Batch(cmds...)
}

func (m Model) placements(vis []visibleSpan) []placement {
	if m.viewer != "" {
		e := m.gfx.entries[m.viewer]
		if e == nil || e.img == nil || m.showHelp {
			return nil
		}
		cols, rows := m.viewerSize(e)
		return []placement{{key: m.viewer, row: 3, col: m.sidebarWidth() + 3, cols: cols, rows: rows}}
	}
	var out []placement
	for _, v := range vis {
		if !v.complete || !isVisual(v.md) {
			continue
		}
		e := m.gfx.entries[v.md.Key()]
		if e == nil || e.img == nil {
			continue
		}
		cols, rows := m.imageSize(v.md, e, m.rightWidth()-1)
		out = append(out, placement{key: v.md.Key(), row: v.firstRow, col: m.sidebarWidth() + 5, cols: cols, rows: rows})
	}
	return out
}

func placementSig(ps []placement) string {
	var b strings.Builder
	for _, p := range ps {
		fmt.Fprintf(&b, "%s@%d,%d,%d,%d;", p.key, p.row, p.col, p.cols, p.rows)
	}
	return b.String()
}

func (m Model) sixelCmd(p placement) tea.Cmd {
	e := m.gfx.entries[p.key]
	size := [2]int{p.cols, p.rows}
	if e == nil || e.img == nil || e.sixel[size] != "" || e.sixing[size] {
		return nil
	}
	e.sixing[size] = true
	img, cw, chh, key := e.img, m.gfx.caps.CellW, m.gfx.caps.CellH, p.key
	return func() tea.Msg {
		scaled := termimg.Scale(img, p.cols*cw, p.rows*chh)
		return sixelReadyMsg{key: key, size: size, seq: termimg.Sixel(scaled)}
	}
}

// syncGraphics emits the escape sequences that redraw kitty/sixel pictures.
func (m Model) syncGraphics(seq int) tea.Cmd {
	if seq != m.gfx.seq {
		return nil
	}
	places := m.placements(m.visibleMedia())
	var b strings.Builder
	switch m.gfx.caps.Mode {
	case termimg.ModeKitty:
		b.WriteString(termimg.KittyClear)
		for _, p := range places {
			e := m.gfx.entries[p.key]
			if e.kitty == 0 {
				m.gfx.nextID++
				e.kitty = m.gfx.nextID
			}
			if !m.gfx.transmitted[e.kitty] {
				tx, err := termimg.KittyTransmit(e.kitty, e.img)
				if err != nil {
					continue
				}
				b.WriteString(tx)
				m.gfx.transmitted[e.kitty] = true
			}
			b.WriteString(termimg.KittyPlace(e.kitty, p.row, p.col, p.cols, p.rows))
		}
		m.gfx.sig = placementSig(places)
	case termimg.ModeSixel:
		drawn := places[:0:0]
		for _, p := range places {
			if s := m.gfx.entries[p.key].sixel[[2]int{p.cols, p.rows}]; s != "" {
				b.WriteString(termimg.SixelAt(s, p.row, p.col))
				drawn = append(drawn, p)
			}
		}
		m.gfx.sig = placementSig(drawn)
	}
	if b.Len() == 0 {
		return nil
	}
	return tea.Raw(b.String())
}

// --- full-size viewer ---

func (m Model) viewerSize(e *mediaEntry) (cols, rows int) {
	b := e.img.Bounds()
	return termimg.Fit(b.Dx(), b.Dy(), max(m.rightWidth()-3, 4), max(m.bodyHeight()-3, 2), m.gfx.caps.CellW, m.gfx.caps.CellH)
}

func (m Model) renderViewer(w, h int) []string {
	lines := []string{
		fit(m.st.FocusBorder.Render("▌")+m.st.Title.Render("Photo")+"  "+m.st.Dim.Render("Esc close · O open in image viewer"), w),
		m.st.Border.Render(strings.Repeat("─", w)),
	}
	e := m.gfx.entries[m.viewer]
	if e == nil || e.img == nil {
		return padLines(append(lines, fit("  Loading…", w)), w, h)
	}
	cols, rows := m.viewerSize(e)
	if m.gfx.caps.Mode == termimg.ModeBlocks || m.gfx.caps.Mode == termimg.ModeOff {
		size := [2]int{cols, rows}
		bl, ok := e.blocks[size]
		if !ok {
			bl = termimg.HalfBlocks(e.img, cols, rows)
			e.blocks[size] = bl
		}
		for _, l := range bl {
			lines = append(lines, fit(" "+l, w))
		}
	}
	return padLines(lines, w, h)
}

// --- attachments in the open chat ---

func (m Model) chatMedia() []meta.Media {
	ch, ok := m.openChat()
	if !ok {
		return nil
	}
	st := m.states[ch.ID]
	if st == nil {
		return nil
	}
	var out []meta.Media
	for _, msg := range st.msgs {
		out = append(out, msg.Media...)
	}
	return out
}

func (m Model) selectedMedia() (meta.Media, bool) {
	all := m.chatMedia()
	for _, md := range all {
		if md.Key() == m.selAtt {
			return md, true
		}
	}
	// Default to the newest attachment on screen, then in the chat.
	vis := m.visibleMedia()
	if len(vis) > 0 {
		return vis[len(vis)-1].md, true
	}
	if len(all) > 0 {
		return all[len(all)-1], true
	}
	return meta.Media{}, false
}

// moveMediaSelection selects the previous (-1) or next (+1) attachment and
// scrolls it into view.
func (m *Model) moveMediaSelection(d int) tea.Cmd {
	all := m.chatMedia()
	if len(all) == 0 {
		m.notice = "No photos or voice messages in this chat yet"
		return nil
	}
	cur := -1
	for i, md := range all {
		if md.Key() == m.selAtt {
			cur = i
		}
	}
	if cur == -1 {
		if vis := m.visibleMedia(); len(vis) > 0 {
			for i, md := range all {
				if md.Key() == vis[len(vis)-1].md.Key() {
					cur = i
				}
			}
			if d < 0 {
				d = 0
			}
		} else {
			cur = len(all)
		}
	}
	next := min(max(cur+d, 0), len(all)-1)
	m.selAtt = all[next].Key()
	m.scrollToMedia(m.selAtt)
	return nil
}

func (m *Model) scrollToMedia(key string) {
	ch, ok := m.openChat()
	if !ok {
		return
	}
	st := m.state(ch.ID)
	all, spans, prefix := m.messageLinesEx(ch, st)
	msgH := m.msgAreaHeight()
	for _, sp := range spans {
		if st.msgs[sp.Msg].Media[sp.Att].Key() != key {
			continue
		}
		s, e := sp.StartLine+prefix, sp.StartLine+prefix+sp.Lines
		end := len(all) - st.offset
		start := end - msgH
		if s < start {
			st.offset = max(0, len(all)-s-msgH)
		} else if e > end {
			st.offset = max(0, len(all)-e)
		}
		st.offset = min(st.offset, max(0, len(all)-msgH))
	}
}

// --- voice playback ---

func (m *Model) togglePlay(md meta.Media) tea.Cmd {
	if m.player != nil {
		key := m.player.key
		media.Stop(m.player.cmd)
		m.player = nil
		if key == md.Key() {
			return nil
		}
	}
	if md.Kind != meta.MediaVoice {
		return nil
	}
	m.notice = "Loading voice message…"
	return m.requestMedia(md, "play")
}

func (m *Model) startPlay(key, path string) tea.Cmd {
	var dur time.Duration
	for _, md := range m.chatMedia() {
		if md.Key() == key {
			dur = md.Duration
		}
	}
	ctx := m.ctx
	return func() tea.Msg {
		cmd, err := media.Play(ctx, path)
		if err != nil {
			return playStartedMsg{err: err}
		}
		return playStartedMsg{p: &playback{cmd: cmd, key: key, started: time.Now(), dur: dur}}
	}
}

func waitPlay(p *playback) tea.Cmd {
	return func() tea.Msg {
		_ = p.cmd.Wait()
		return playDoneMsg{key: p.key}
	}
}

func tick() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg { return tickMsg{} })
}

// --- recording ---

func (m *Model) startRecording() tea.Cmd {
	ch, ok := m.openChat()
	if !ok {
		m.errText = "Open a chat first"
		return nil
	}
	if ch.Encrypted && m.enc != connUp {
		m.errText = "Encrypted chats aren't connected yet"
		return nil
	}
	dir, err := media.CacheDir()
	if err != nil {
		m.errText = err.Error()
		return nil
	}
	path := filepath.Join(dir, "recording-"+strconv.FormatInt(time.Now().UnixNano(), 10)+".wav")
	cmd, err := media.Record(path)
	if err != nil {
		m.errText = err.Error()
		return nil
	}
	m.rec = &recording{cmd: cmd, path: path, started: time.Now(), chat: ch}
	m.errText = ""
	return tick()
}

func (m *Model) finishRecording(send bool) tea.Cmd {
	r := m.rec
	m.rec = nil
	if r == nil {
		return nil
	}
	media.Stop(r.cmd)
	if !send {
		_ = os.Remove(r.path)
		m.notice = "Recording discarded"
		return nil
	}
	if time.Since(r.started) < time.Second {
		_ = os.Remove(r.path)
		m.errText = "Recording too short"
		return nil
	}
	m.sending++
	c, ctx := m.client, m.ctx
	return func() tea.Msg {
		clip, err := media.PrepareVoiceClip(ctx, r.path)
		_ = os.Remove(r.path)
		if err != nil {
			return sentMsg{chat: r.chat, err: err}
		}
		msg, err := c.SendVoice(ctx, r.chat, clip.Path, clip.Duration, clip.Waveform)
		_ = os.Remove(clip.Path)
		return sentMsg{chat: r.chat, msg: msg, err: err}
	}
}

// --- attaching a photo ---

func (m *Model) sendImageCmd(path string) tea.Cmd {
	ch, ok := m.openChat()
	if !ok || m.client == nil {
		return nil
	}
	path = expandHome(strings.TrimSpace(path))
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		m.errText = "No such file: " + path
		return nil
	}
	m.sending++
	c, ctx := m.client, m.ctx
	return func() tea.Msg {
		msg, err := c.SendImage(ctx, ch, path)
		return sentMsg{chat: ch, msg: msg, err: err}
	}
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}

// CompletePath completes a file path like a shell's Tab: it extends to the
// longest common prefix of matches (adding "/" for a single directory) and
// returns up to a few candidate names to show.
func CompletePath(input string) (string, []string) {
	expanded := expandHome(input)
	matches, _ := filepath.Glob(globEscape(expanded) + "*")
	if len(matches) == 0 {
		return input, nil
	}
	sort.Strings(matches)
	common := matches[0]
	for _, mt := range matches[1:] {
		for !strings.HasPrefix(mt, common) {
			common = common[:len(common)-1]
		}
	}
	if len(matches) == 1 {
		if st, err := os.Stat(common); err == nil && st.IsDir() {
			common += "/"
		}
	}
	if strings.HasPrefix(input, "~") {
		if home, err := os.UserHomeDir(); err == nil && strings.HasPrefix(common, home) {
			common = "~" + strings.TrimPrefix(common, home)
		}
	}
	var names []string
	for _, mt := range matches {
		names = append(names, filepath.Base(mt))
	}
	return common, names
}

func globEscape(s string) string {
	r := strings.NewReplacer(`*`, `\*`, `?`, `\?`, `[`, `\[`, `\`, `\\`)
	return r.Replace(s)
}

var errNoMedia = errors.New("no photo or voice message selected")

func (m *Model) openSelected(external bool) tea.Cmd {
	md, ok := m.selectedMedia()
	if !ok {
		m.errText = errNoMedia.Error()
		return nil
	}
	m.selAtt = md.Key()
	switch {
	case external:
		m.notice = "Opening…"
		return m.requestMedia(md, "open")
	case md.Kind == meta.MediaVoice:
		return m.togglePlay(md)
	case isVisual(md):
		return m.requestMedia(md, "view")
	default:
		m.notice = "Opening…"
		return m.requestMedia(md, "open")
	}
}

func (m Model) quit() tea.Cmd {
	if m.player != nil {
		media.Stop(m.player.cmd)
	}
	if m.rec != nil {
		media.Stop(m.rec.cmd)
		_ = os.Remove(m.rec.path)
	}
	if m.gfx.caps.Mode == termimg.ModeKitty {
		return tea.Sequence(tea.Raw(termimg.KittyFreeAll), tea.Quit)
	}
	return tea.Quit
}
