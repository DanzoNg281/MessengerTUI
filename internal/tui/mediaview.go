package tui

import (
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // decoders for downloaded attachments
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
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
	imageRows            = 8 // inline photo height in rows
	linkPreviewRows      = 6 // inline link card thumbnail height in rows
	stickerRows          = 5
	maxDownloads         = 3
	maxDecodedSide       = 1280
	maxGIFDecodedSide    = 640
	minAnimInterval      = 50 * time.Millisecond // ~20fps cap for smooth low-CPU animation
	gfxSyncInterval      = 30 * time.Millisecond // non-starving throttle interval for graphics sync
	gfxSettleDelay       = 25 * time.Millisecond // trailing settle threshold after recent layout change
	maxKittyPayloadCache = 24
	maxSixelCropCache    = 16
)

type mediaLoadState int

const (
	mediaIdle mediaLoadState = iota
	mediaLoading
	mediaReady
	mediaFailed
)

type mediaEntry struct {
	state         mediaLoadState
	path          string
	img           image.Image
	frames        []termimg.Frame
	frameIdx      int
	nextFrame     time.Time
	videoInfo     *media.VideoInfo
	pendingThen   string
	pendingChatID int64
	err           error
	kitty         uint32   // image id once assigned (static images)
	kittyIDs      []uint32 // per-frame kitty image IDs (animated GIFs)
	blocks        map[[3]int][]string
	sixel         map[[3]int]string
	sixing        map[[3]int]bool
	sixelCrop     map[[5]int]string
	sixingCrop    map[[5]int]bool
}

func newMediaEntry() *mediaEntry {
	return &mediaEntry{
		blocks:     map[[3]int][]string{},
		sixel:      map[[3]int]string{},
		sixing:     map[[3]int]bool{},
		sixelCrop:  map[[5]int]string{},
		sixingCrop: map[[5]int]bool{},
	}
}

func (e *mediaEntry) sixelFor(p placement, frame int) string {
	if e == nil {
		return ""
	}
	if p.isCropped() {
		if e.sixelCrop == nil {
			return ""
		}
		return e.sixelCrop[[5]int{frame, p.cols, p.rows, p.cropTop, p.fullRows}]
	}
	if e.sixel == nil {
		return ""
	}
	return e.sixel[[3]int{frame, p.cols, p.rows}]
}

func (e *mediaEntry) animated() bool {
	return e != nil && len(e.frames) > 1
}

func (e *mediaEntry) currentFrameIdx() int {
	if e == nil || len(e.frames) <= 1 {
		return 0
	}
	if e.frameIdx < 0 || e.frameIdx >= len(e.frames) {
		return 0
	}
	return e.frameIdx
}

func (e *mediaEntry) frameImage(idx int) image.Image {
	if e == nil {
		return nil
	}
	if len(e.frames) > 1 {
		if idx < 0 || idx >= len(e.frames) {
			idx = 0
		}
		return e.frames[idx].Image
	}
	return e.img
}

func (e *mediaEntry) currentImage() image.Image {
	return e.frameImage(e.currentFrameIdx())
}

func (e *mediaEntry) frameDelay(idx int) time.Duration {
	if e == nil || len(e.frames) == 0 {
		return termimg.DefaultGIFDelay
	}
	if idx < 0 || idx >= len(e.frames) {
		idx = 0
	}
	d := e.frames[idx].Delay
	if d < termimg.MinGIFDelay {
		return termimg.DefaultGIFDelay
	}
	return d
}

func (e *mediaEntry) halfBlocks(cols, rows int) []string {
	img := e.currentImage()
	if img == nil {
		return nil
	}
	if e.blocks == nil {
		e.blocks = map[[3]int][]string{}
	}
	key := [3]int{e.currentFrameIdx(), cols, rows}
	if bl, ok := e.blocks[key]; ok {
		return bl
	}
	bl := termimg.HalfBlocks(img, cols, rows)
	e.blocks[key] = bl
	return bl
}

// gfx holds media state shared by all copies of the Model value.
type gfx struct {
	caps             termimg.Caps
	entries          map[string]*mediaEntry
	loading          int
	nextID           uint32
	transmitted      map[uint32]bool
	kittyEncoding    map[uint32]bool
	kittyPayloads    map[uint32]string
	kittyFailed      map[uint32]bool
	sig              string          // placements currently on screen (including frame indices)
	layoutSig        string          // placement geometry on screen (without frame indices)
	pendingLayoutSig string          // target layoutSig while a sync tick is pending
	placedIDs        []uint32        // last kitty image ID placed in each placement slot
	placedFrames     []int           // last frame index placed in each placement slot
	placedRects      []placementRect // last placed geometry per slot
	cleared          bool            // true once active screen placements have been cleared
	dirty            bool            // force a redraw even when sig is unchanged
	seq              int
	syncPending      bool
	lastLayoutChange time.Time
	previews         map[string]*mediaEntry // file picker and GIPHY previews
	spinning         bool
	animSeq          int              // generation guard so animation ticks never multiply
	animScheduled    bool             // true while a tick for animSeq is in flight
	animDue          time.Time        // target fire time of the scheduled animation tick
	nowFn            func() time.Time // optional clock override for tests
}

// resetRendered forces pictures to be placed again after a restyle.
func (g *gfx) resetRendered() { g.dirty = true }

func (g *gfx) clearSyncState(cleared bool) {
	g.sig = ""
	g.layoutSig = ""
	g.pendingLayoutSig = ""
	g.placedIDs = nil
	g.placedFrames = nil
	g.placedRects = nil
	g.syncPending = false
	g.cleared = cleared
}

func (g *gfx) now() time.Time {
	if g != nil && g.nowFn != nil {
		return g.nowFn()
	}
	return time.Now()
}

func (g *gfx) kittyIDForFrame(e *mediaEntry, frame int) uint32 {
	if e.animated() {
		idx := frame
		if idx < 0 || idx >= len(e.frames) {
			idx = 0
		}
		if len(e.kittyIDs) < len(e.frames) {
			grown := make([]uint32, len(e.frames))
			copy(grown, e.kittyIDs)
			e.kittyIDs = grown
		}
		if e.kittyIDs[idx] == 0 {
			g.nextID++
			e.kittyIDs[idx] = g.nextID
		}
		return e.kittyIDs[idx]
	}
	if e.kitty == 0 {
		g.nextID++
		e.kitty = g.nextID
	}
	return e.kitty
}

func (g *gfx) kittyID(e *mediaEntry) uint32 {
	return g.kittyIDForFrame(e, e.currentFrameIdx())
}

func newGfx(caps termimg.Caps) *gfx {
	return &gfx{
		caps:          caps,
		entries:       map[string]*mediaEntry{},
		transmitted:   map[uint32]bool{},
		kittyEncoding: map[uint32]bool{},
		kittyPayloads: map[uint32]string{},
		kittyFailed:   map[uint32]bool{},
		previews:      map[string]*mediaEntry{},
	}
}

func (g *gfx) entry(key string) *mediaEntry {
	e := g.entries[key]
	if e == nil {
		e = newMediaEntry()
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

// placement is one image drawn with kitty/sixel graphics.
type placement struct {
	key                  string
	frame                int
	row, col, cols, rows int
	cropTop, fullRows    int
}

type placementRect struct {
	key                  string
	row, col, cols, rows int
	cropTop, fullRows    int
}

func (p placement) isCropped() bool {
	return p.fullRows > 0 && (p.cropTop > 0 || p.rows < p.fullRows)
}

func (p placement) rect() placementRect {
	r := placementRect{
		key:  p.key,
		row:  p.row,
		col:  p.col,
		cols: p.cols,
		rows: p.rows,
	}
	if p.isCropped() {
		r.cropTop = p.cropTop
		r.fullRows = p.fullRows
	}
	return r
}

// --- messages ---

type mediaReadyMsg struct {
	key       string
	path      string
	img       image.Image
	frames    []termimg.Frame
	videoInfo *media.VideoInfo
	err       error
	then      string // "play", "open", "view", "video", "video-external" or ""
}
type sixelReadyMsg struct {
	key      string
	frame    int
	size     [2]int
	cropTop  int
	fullRows int
	seq      string
}
type kittyEncodedMsg struct {
	id  uint32
	seq string
	err error
}
type gfxSyncMsg struct{ seq int }
type animTickMsg struct {
	seq int
	at  time.Time
}
type playStartedMsg struct {
	p   *playback
	err error
}
type playDoneMsg struct{ key string }
type tickMsg struct{}

func mediaKey(md meta.Media) string {
	if k := md.Key(); k != "" {
		return k
	}
	if md.FileName != "" {
		return "file:" + md.FileName
	}
	return ""
}

func isVisual(md meta.Media) bool {
	if !md.Kind.IsVisual() {
		return false
	}
	return md.MimeType == "" || strings.HasPrefix(md.MimeType, "image/")
}

func isVideo(md meta.Media) bool {
	return md.Kind == meta.MediaVideo
}

// mediaCmd downloads an attachment and, for images or videos, decodes an image
// or extracts a poster thumbnail.
func (m Model) mediaCmd(md meta.Media, then string) tea.Cmd {
	c, ctx, hooks := m.client, m.ctx, m.getVideoHooks()
	if ctx == nil {
		ctx = context.Background()
	}
	return func() tea.Msg {
		path, err := c.MediaPath(ctx, md)
		res := mediaReadyMsg{key: mediaKey(md), path: path, err: err, then: then}
		if err != nil {
			return res
		}
		switch {
		case isVisual(md):
			res.img, res.frames, res.err = decodeImage(path)
		case isVideo(md):
			// Best-effort poster extraction and video probing. A missing ffmpeg
			// binary must never block playback or external opening.
			if dir, derr := media.CacheDir(); derr == nil {
				if posterPath, perr := hooks.extractPoster(ctx, path, dir, res.key); perr == nil {
					if img, _, ierr := decodeImage(posterPath); ierr == nil {
						res.img = img
					}
				}
			}
			if info, perr := hooks.probe(ctx, path); perr == nil {
				res.videoInfo = &info
			}
		}
		return res
	}
}

func hasGIFHeader(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [6]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return false
	}
	s := string(hdr[:])
	return s == "GIF87a" || s == "GIF89a"
}

func hasWebPHeader(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [12]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return false
	}
	return termimg.IsWebP(hdr[:])
}

func decodeImage(path string) (image.Image, []termimg.Frame, error) {
	isGIFHdr := hasGIFHeader(path)
	if isGIFHdr || strings.EqualFold(filepath.Ext(path), ".gif") {
		anim, err := termimg.DecodeGIF(path, maxGIFDecodedSide)
		if err == nil && anim != nil && len(anim.Frames) > 0 {
			if len(anim.Frames) > 1 {
				return anim.Frames[0].Image, anim.Frames, nil
			}
			// Keep 1-frame GIFs on the fast single-frame static path.
			return anim.Frames[0].Image, nil, nil
		}
		if isGIFHdr {
			return nil, nil, fmt.Errorf("can't decode image: %w", err)
		}
		// Misnamed non-GIF file with .gif extension: fall through to static decoder.
	}
	isWebPHdr := hasWebPHeader(path)
	if isWebPHdr || strings.EqualFold(filepath.Ext(path), ".webp") {
		anim, err := termimg.DecodeWebP(path, maxGIFDecodedSide)
		if err == nil && anim != nil && len(anim.Frames) > 0 {
			if len(anim.Frames) > 1 {
				return anim.Frames[0].Image, anim.Frames, nil
			}
			return termimg.Shrink(anim.Frames[0].Image, maxDecodedSide), nil, nil
		}
		if isWebPHdr {
			return nil, nil, fmt.Errorf("can't decode image: %w", err)
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, nil, fmt.Errorf("can't decode image: %w", err)
	}
	return termimg.Shrink(img, maxDecodedSide), nil, nil
}

// requestMedia starts a download unless one is running or done.
func (m *Model) requestMedia(md meta.Media, then string) tea.Cmd {
	key := mediaKey(md)
	e := m.gfx.entry(key)
	switch e.state {
	case mediaLoading:
		if then != "" {
			e.pendingThen = then
			e.pendingChatID = m.openID
		}
		return nil
	case mediaReady:
		if then != "" {
			return func() tea.Msg {
				return mediaReadyMsg{key: key, path: e.path, img: e.img, frames: e.frames, videoInfo: e.videoInfo, then: then}
			}
		}
		return nil
	case mediaFailed:
		if then == "" {
			return nil
		}
	}
	if m.client == nil || !md.Downloadable() {
		return nil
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
	then := msg.then
	fromPending := false
	pendingChatID := int64(0)
	if e.pendingThen != "" {
		if then == "" {
			then = e.pendingThen
			pendingChatID = e.pendingChatID
			fromPending = true
		}
		e.pendingThen = ""
		e.pendingChatID = 0
	}
	clearLoadingNotice := func() {
		if m.notice == "Loading video…" || m.notice == "Loading voice message…" || m.notice == "Opening…" {
			m.notice = ""
		}
	}
	if msg.err != nil {
		e.state, e.err = mediaFailed, msg.err
		if then != "" {
			m.errText = msg.err.Error()
			clearLoadingNotice()
		}
		return m, nil
	}
	e.state, e.path = mediaReady, msg.path
	if msg.img != nil {
		e.img = msg.img
	}
	if msg.videoInfo != nil {
		e.videoInfo = msg.videoInfo
	}
	if len(msg.frames) > 1 && len(e.frames) == 0 {
		e.frames = msg.frames
		e.frameIdx = 0
		e.nextFrame = time.Time{}
		e.kittyIDs = make([]uint32, len(msg.frames))
		if e.img == nil {
			e.img = msg.frames[0].Image
		}
	}
	if fromPending && ((pendingChatID != 0 && pendingChatID != m.openID) || m.overlayOpen()) {
		clearLoadingNotice()
		return m, nil
	}
	switch then {
	case "play":
		return m, m.startPlay(msg.key, msg.path)
	case "open":
		if err := media.OpenExternal(msg.path); err != nil {
			clearLoadingNotice()
			m.errText = "Couldn't open: " + err.Error()
		} else {
			m.notice = "Opened in your default app"
		}
	case "view":
		clearLoadingNotice()
		if e.img != nil {
			m.viewer = msg.key
			m.viewerPaused = false
		} else {
			m.errText = "This attachment can't be shown as an image. Press O to open it"
		}
	case "video":
		clearLoadingNotice()
		return m.openVideoPlayer(msg.key, msg.path)
	case "video-external":
		clearLoadingNotice()
		return m, m.launchVideoExternal(msg.path, m.videoTitleForKey(msg.key, msg.path))
	}
	return m, nil
}

// --- inline rendering ---

func (m Model) mediaLines(md meta.Media, width int) []string {
	key := mediaKey(md)
	selected := m.selAtt != "" && m.selAtt == key
	prefix := "  "
	if selected {
		prefix = m.st.FocusBorder.Render(Icons.Play + " ")
	}
	e := m.gfx.entries[key]
	switch {
	case isVisual(md):
		return m.imageLines(md, e, width, prefix)
	case isVideo(md):
		return m.videoLines(md, e, width, prefix)
	case md.Kind == meta.MediaVoice:
		return []string{prefix + m.voiceLine(md, max(width-2, 10))}
	default:
		label := strings.Trim(md.Kind.Label(), "[]")
		icon := m.st.Dim.Render(Icons.File)
		if md.Kind == meta.MediaGIF {
			icon = m.st.Accent.Render(Icons.Video)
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

func (m Model) videoDuration(md meta.Media, e *mediaEntry) time.Duration {
	if md.Duration > 0 {
		return md.Duration
	}
	if e != nil && e.videoInfo != nil {
		return e.videoInfo.Duration
	}
	return 0
}

func (m Model) videoLines(md meta.Media, e *mediaEntry, width int, prefix string) []string {
	dur := m.videoDuration(md, e)
	label := "video"
	if dur > 0 {
		label += " " + media.FormatDuration(dur)
	}
	maxText := max(width-2, 8)
	fallbackLine := func() []string {
		hint := "  (Enter plays · O pop-out)"
		if m.cfg.EffectiveVideoPlayer() == VideoPlayerFFplay {
			hint = "  (Enter plays in ffplay)"
		}
		text := m.st.Accent.Render(Icons.Video) + " " + m.st.Placeholder.Render(label) + m.st.Dim.Render(hint)
		return []string{prefix + ansi.Truncate(text, maxText, "…")}
	}
	switch {
	case e == nil || e.state == mediaIdle || e.state == mediaLoading:
		if m.gfx.caps.Mode == termimg.ModeOff || !md.Downloadable() {
			return fallbackLine()
		}
		text := m.st.Accent.Render(Icons.Video) + " " + m.st.Placeholder.Render(label+" loading…")
		return []string{prefix + ansi.Truncate(text, maxText, "…")}
	case e.state == mediaFailed:
		text := m.st.Err.Render("[video] couldn't load: ") + m.st.Dim.Render(ansi.Truncate(e.err.Error(), max(width-28, 10), "…"))
		return []string{prefix + ansi.Truncate(text, maxText, "…")}
	case e.img == nil || m.gfx.caps.Mode == termimg.ModeOff:
		return fallbackLine()
	}

	cols, rows := m.imageSize(md, e, width)
	lines := make([]string, rows+1)
	if m.gfx.caps.Mode == termimg.ModeBlocks {
		bl := e.halfBlocks(cols, rows)
		for i := 0; i < rows; i++ {
			lines[i] = prefix + bl[i]
		}
	} else {
		// kitty/sixel: blank cells over rows lines. syncGraphics draws the poster over them.
		for i := 0; i < rows; i++ {
			lines[i] = prefix + strings.Repeat(" ", cols)
		}
	}
	caption := m.st.Accent.Render(Icons.Video) + " " + m.st.Title.Render(label)
	if m.cfg.EffectiveVideoPlayer() == VideoPlayerFFplay {
		caption += m.st.Dim.Render(" · ffplay")
	}
	lines[rows] = "  " + ansi.Truncate(caption, maxText, "…")
	return lines
}

func (m Model) linkPreviewMediaLines(md meta.Media, width int) ([]string, int, int) {
	if m.gfx.caps.Mode == termimg.ModeOff {
		return nil, 0, 0
	}
	e := m.gfx.entries[mediaKey(md)]
	switch {
	case e != nil && e.state == mediaReady && e.img != nil:
	case !md.Downloadable():
		return nil, 0, 0
	case e == nil || e.state == mediaIdle || e.state == mediaLoading:
		return []string{m.st.Dim.Render(Icons.Photo + " loading preview…")}, 0, 0
	default:
		return nil, 0, 0
	}
	b := e.img.Bounds()
	cols, rows := termimg.Fit(b.Dx(), b.Dy(), max(width, 4), linkPreviewRows, m.gfx.caps.CellW, m.gfx.caps.CellH)
	if m.gfx.caps.Mode == termimg.ModeBlocks {
		return e.halfBlocks(cols, rows), cols, rows
	}
	blank := strings.Repeat(" ", cols)
	lines := make([]string, rows)
	for i := range lines {
		lines[i] = blank
	}
	return lines, cols, rows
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
		bl := e.halfBlocks(cols, rows)
		for i := range lines {
			lines[i] = prefix + bl[i]
		}
	}
	// kitty/sixel: blank cells; the picture is drawn over them by syncGraphics.
	return lines
}

func (m Model) voiceLine(md meta.Media, width int) string {
	dur := md.Duration
	icon, timeText := Icons.Play, media.FormatDuration(dur)
	played := 0.0
	if p := m.player; p != nil && p.key == mediaKey(md) {
		el := time.Since(p.started)
		icon = Icons.Stop
		if dur > 0 {
			el = min(el, dur)
			played = el.Seconds() / dur.Seconds()
		}
		timeText = media.FormatDuration(el) + " / " + media.FormatDuration(dur)
	}
	lead := m.st.Accent.Render(Icons.Voice) + " " + m.st.Title.Render(icon) + " " + timeText
	if len(md.Waveform) == 0 {
		return lead + m.st.Dim.Render("  voice message")
	}
	barW := max(min(width-len(timeText)-7, 32), 4)
	bars := []rune(media.WaveBars(md.Waveform, barW))
	cut := int(played * float64(len(bars)))
	wave := m.st.Me.Render(string(bars[:cut])) + m.st.Dim.Render(string(bars[cut:]))
	return lead + "  " + wave
}

// --- visible media, lazy loading and graphics placement ---

type visibleSpan struct {
	span     MediaSpan
	md       meta.Media
	firstRow int // 1-based screen row of the span's first line
	complete bool
}

type visibleLinkSpan struct {
	span     LinkSpan
	firstRow int
	lastRow  int
}

type visibleReactionSpan struct {
	span ReactionSpan
	row  int
}

type visibleReplySpan struct {
	span     ReplySpan
	firstRow int
	lastRow  int
}

type visibleMsgRange struct {
	msgIdx   int
	firstRow int
	lastRow  int
}

// visibleMedia lists attachments currently on screen in the open chat.
func (m Model) visibleMedia() []visibleSpan {
	vis, _, _, _ := m.visibleLayout()
	return vis
}

func (m Model) visibleLayout() ([]visibleSpan, []visibleLinkSpan, []visibleReactionSpan, []visibleMsgRange) {
	ch, ok := m.openChat()
	if !ok || m.showHelp || m.showManual || m.fatal != "" || m.viewer != "" || m.video != nil || m.width == 0 {
		return nil, nil, nil, nil
	}
	st := m.states[ch.ID]
	if st == nil || !st.loaded {
		return nil, nil, nil, nil
	}
	all, layout, prefix := m.messageLinesLayout(ch, st)
	msgH := m.msgAreaHeight()
	off := min(st.offset, max(0, len(all)-msgH))
	end := len(all) - off
	start := max(0, end-msgH)
	pad := msgH - (end - start)

	var outMedia []visibleSpan
	for _, sp := range layout.Media {
		s, e := sp.StartLine+prefix, sp.StartLine+prefix+sp.Lines
		if e <= start || s >= end {
			continue
		}
		md := st.msgs[sp.Msg].Media[sp.Att]
		outMedia = append(outMedia, visibleSpan{
			span:     sp,
			md:       md,
			firstRow: m.msgOriginRow() + pad + (s - start),
			complete: s >= start && e <= end,
		})
	}

	var outLinks []visibleLinkSpan
	for _, sp := range layout.Links {
		s, e := sp.StartLine+prefix, sp.StartLine+prefix+sp.Lines
		if e <= start || s >= end {
			continue
		}
		outLinks = append(outLinks, visibleLinkSpan{
			span:     sp,
			firstRow: m.msgOriginRow() + pad + (s - start),
			lastRow:  m.msgOriginRow() + pad + (e - 1 - start),
		})
	}

	var outReact []visibleReactionSpan
	for _, sp := range layout.Reactions {
		r := sp.Line + prefix
		if r < start || r >= end {
			continue
		}
		outReact = append(outReact, visibleReactionSpan{
			span: sp,
			row:  m.msgOriginRow() + pad + (r - start),
		})
	}

	var outMsgs []visibleMsgRange
	for i := range st.msgs {
		s := layout.Starts[i] + prefix
		e := len(layout.Lines) + prefix
		if i+1 < len(layout.Starts) {
			e = layout.Starts[i+1] + prefix
		}
		if e <= start || s >= end {
			continue
		}
		outMsgs = append(outMsgs, visibleMsgRange{
			msgIdx:   i,
			firstRow: m.msgOriginRow() + pad + (s - start),
			lastRow:  m.msgOriginRow() + pad + (e - 1 - start),
		})
	}
	return outMedia, outLinks, outReact, outMsgs
}

func (m Model) visibleReplies() []visibleReplySpan {
	ch, ok := m.openChat()
	if !ok || m.showHelp || m.showManual || m.fatal != "" || m.viewer != "" || m.video != nil || m.width == 0 {
		return nil
	}
	st := m.states[ch.ID]
	if st == nil || !st.loaded {
		return nil
	}
	all, layout, prefix := m.messageLinesLayout(ch, st)
	if len(layout.Replies) == 0 {
		return nil
	}
	msgH := m.msgAreaHeight()
	off := min(st.offset, max(0, len(all)-msgH))
	end := len(all) - off
	start := max(0, end-msgH)
	pad := msgH - (end - start)

	var out []visibleReplySpan
	for _, sp := range layout.Replies {
		s, e := sp.StartLine+prefix, sp.StartLine+prefix+sp.Lines
		if e <= start || s >= end {
			continue
		}
		out = append(out, visibleReplySpan{
			span:     sp,
			firstRow: m.msgOriginRow() + pad + (s - start),
			lastRow:  m.msgOriginRow() + pad + (e - 1 - start),
		})
	}
	return out
}

func (m Model) lookupPlacementEntry(key string) *mediaEntry {
	if m.gfx == nil || key == "" {
		return nil
	}
	if m.picker != nil || m.gif != nil {
		if e := m.gfx.previews[key]; e != nil {
			return e
		}
	}
	if e := m.gfx.entries[key]; e != nil {
		return e
	}
	return m.gfx.previews[key]
}

// popupPreview describes the active preview image and its exact 1-based screen
// placement inside a split-pane popup (GIPHY search or file picker).
type popupPreview struct {
	key    string
	entry  *mediaEntry
	paneW  int
	paneH  int
	rowOff int      // 0-based row offset of image inside preview pane
	colOff int      // 0-based col offset of image inside preview pane
	row    int      // 1-based screen row of image top-left cell
	col    int      // 1-based screen col of image top-left cell
	cols   int      // image width in cells
	rows   int      // image height in cells
	meta   []string // styled metadata lines rendered below a 1-row gap
}

func (m Model) layoutPopupPreview(key string, e *mediaEntry, paneRow, paneCol, paneW, paneH int, meta []string) popupPreview {
	b := e.img.Bounds()
	reserved := 0
	if len(meta) > 0 {
		reserved = 1 + len(meta)
	}
	cols, rows := termimg.Fit(b.Dx(), b.Dy(), max(paneW-1, 1), max(paneH-reserved, 1), m.gfx.caps.CellW, m.gfx.caps.CellH)
	totalH := rows + reserved
	rowOff := max((paneH-totalH)/2, 0)
	colOff := max((paneW-cols)/2, 0)
	return popupPreview{
		key:    key,
		entry:  e,
		paneW:  paneW,
		paneH:  paneH,
		rowOff: rowOff,
		colOff: colOff,
		row:    paneRow + rowOff,
		col:    paneCol + colOff,
		cols:   cols,
		rows:   rows,
		meta:   meta,
	}
}

func (m Model) renderPopupPreview(pp popupPreview) []string {
	leftPad := strings.Repeat(" ", pp.colOff)
	out := make([]string, 0, pp.paneH)
	for i := 0; i < pp.rowOff; i++ {
		out = append(out, "")
	}
	if m.gfx.caps.Mode == termimg.ModeKitty || m.gfx.caps.Mode == termimg.ModeSixel {
		blank := leftPad + strings.Repeat(" ", pp.cols)
		for i := 0; i < pp.rows; i++ {
			out = append(out, blank)
		}
	} else {
		for _, l := range pp.entry.halfBlocks(pp.cols, pp.rows) {
			out = append(out, leftPad+l)
		}
	}
	if len(pp.meta) > 0 && len(out) < pp.paneH {
		out = append(out, "")
		for _, ml := range pp.meta {
			if len(out) >= pp.paneH {
				break
			}
			pad := strings.Repeat(" ", max((pp.paneW-ansi.StringWidth(ml))/2, 0))
			out = append(out, pad+ml)
		}
	}
	return out
}

func (m Model) activePopupPreview() (popupPreview, bool) {
	if m.width < 60 || m.height < 16 || m.fatal != "" || m.pal != nil || m.dialog != nil {
		return popupPreview{}, false
	}
	switch {
	case m.picker != nil:
		return m.pickerPopupPreview()
	case m.gif != nil:
		return m.gifPopupPreview()
	}
	return popupPreview{}, false
}

// activeAnimatedEntries returns the deduplicated set of multi-frame GIF entries
// currently visible on screen (in chat, full-size viewer, GIPHY search, or file picker).
func (m Model) activeAnimatedEntries(vis []visibleSpan) []*mediaEntry {
	if m.width < 60 || m.height < 16 || m.fatal != "" || m.pal != nil || m.dialog != nil {
		return nil
	}
	if m.picker != nil || m.gif != nil {
		if pp, ok := m.activePopupPreview(); ok && pp.entry.animated() {
			return []*mediaEntry{pp.entry}
		}
		return nil
	}
	if m.vrec != nil || m.react != nil || m.showHelp || m.showManual || m.video != nil {
		return nil
	}
	if m.viewer != "" {
		if m.viewerPaused {
			return nil
		}
		if e := m.gfx.entries[m.viewer]; e != nil && e.animated() {
			return []*mediaEntry{e}
		}
		return nil
	}
	if m.gfx.caps.Mode == termimg.ModeOff {
		return nil
	}
	var out []*mediaEntry
	seen := map[*mediaEntry]bool{}
	for _, v := range vis {
		if !isVisual(v.md) {
			continue
		}
		e := m.gfx.entries[mediaKey(v.md)]
		if e == nil || !e.animated() || seen[e] {
			continue
		}
		seen[e] = true
		out = append(out, e)
	}
	return out
}

// scheduleAnim maintains one coalesced timer firing at the soonest nextFrame
// among currently visible animated GIFs, stopping cleanly when none are visible.
func (m Model) scheduleAnim(vis []visibleSpan) tea.Cmd {
	active := m.activeAnimatedEntries(vis)
	if len(active) == 0 {
		if m.gfx.animScheduled {
			m.gfx.animScheduled = false
			m.gfx.animDue = time.Time{}
			m.gfx.animSeq++
		}
		return nil
	}
	now := m.gfx.now()
	var soonest time.Time
	for _, e := range active {
		if e.nextFrame.IsZero() {
			e.nextFrame = now.Add(e.frameDelay(e.currentFrameIdx()))
		}
		if soonest.IsZero() || e.nextFrame.Before(soonest) {
			soonest = e.nextFrame
		}
	}
	wait := soonest.Sub(now)
	if wait < minAnimInterval {
		wait = minAnimInterval
	}
	due := now.Add(wait)
	if m.gfx.animScheduled && !due.Before(m.gfx.animDue.Add(-10*time.Millisecond)) {
		return nil
	}
	m.gfx.animSeq++
	seq := m.gfx.animSeq
	m.gfx.animScheduled = true
	m.gfx.animDue = due
	return tea.Tick(wait, func(t time.Time) tea.Msg {
		return animTickMsg{seq: seq, at: t}
	})
}

func (m Model) handleAnimTick(msg animTickMsg) (Model, tea.Cmd) {
	if msg.seq != m.gfx.animSeq {
		return m, nil
	}
	m.gfx.animScheduled = false
	m.gfx.animDue = time.Time{}

	now := msg.at
	if now.IsZero() {
		now = m.gfx.now()
	}
	active := m.activeAnimatedEntries(m.visibleMedia())
	if len(active) == 0 {
		return m, nil
	}
	for _, e := range active {
		if e.nextFrame.IsZero() {
			e.nextFrame = now.Add(e.frameDelay(e.currentFrameIdx()))
			continue
		}
		if !now.Before(e.nextFrame) {
			e.frameIdx = (e.frameIdx + 1) % len(e.frames)
			e.nextFrame = now.Add(e.frameDelay(e.frameIdx))
		}
	}
	return m, nil
}

// afterUpdate starts downloads for visible media, keeps kitty/sixel
// pictures in sync with the text layout, and drives animated GIF ticks.
func (m Model) afterUpdate() tea.Cmd {
	var cmds []tea.Cmd
	vis := m.visibleMedia()
	for _, v := range vis {
		if isVisual(v.md) || isVideo(v.md) {
			if c := m.requestMedia(v.md, ""); c != nil {
				cmds = append(cmds, c)
			}
		}
	}
	if mode := m.gfx.caps.Mode; mode == termimg.ModeKitty || mode == termimg.ModeSixel {
		places := m.placements(vis)
		for _, p := range places {
			e := m.lookupPlacementEntry(p.key)
			if mode == termimg.ModeKitty {
				if c := m.kittyEncodeCmd(p, p.frame); c != nil {
					cmds = append(cmds, c)
				}
				if e != nil && e.animated() {
					nextFrame := (p.frame + 1) % len(e.frames)
					if c := m.kittyEncodeCmd(p, nextFrame); c != nil {
						cmds = append(cmds, c)
					}
				}
			} else {
				if c := m.sixelCmd(p, p.frame); c != nil {
					cmds = append(cmds, c)
				}
				if e != nil && e.animated() && !p.isCropped() {
					nextFrame := (p.frame + 1) % len(e.frames)
					if c := m.sixelCmd(p, nextFrame); c != nil {
						cmds = append(cmds, c)
					}
				}
			}
		}

		ready := m.readyPlacements(places)
		sig := placementSig(ready)
		layoutSig := placementLayoutSig(ready)
		needSync := layoutSig != m.gfx.layoutSig || m.gfx.dirty || (m.gfx.cleared && len(ready) > 0)
		switch {
		case needSync:
			shouldClear := !m.gfx.cleared && (m.placedRectsChanged(ready) || (m.gfx.dirty && (len(m.gfx.placedRects) > 0 || m.gfx.layoutSig != "")))
			if shouldClear {
				if mode == termimg.ModeKitty {
					cmds = append(cmds, tea.Raw(termimg.KittyClear))
				} else {
					cmds = append(cmds, tea.ClearScreen)
				}
				m.gfx.cleared = true
				m.gfx.placedRects = nil
			}
			if layoutSig != m.gfx.pendingLayoutSig || m.gfx.dirty {
				m.gfx.pendingLayoutSig = layoutSig
				m.gfx.lastLayoutChange = m.gfx.now()
			}
			if !m.gfx.syncPending {
				m.gfx.seq++
				seq := m.gfx.seq
				m.gfx.syncPending = true
				cmds = append(cmds, tea.Tick(gfxSyncInterval, func(time.Time) tea.Msg { return gfxSyncMsg{seq: seq} }))
			}
		case sig != m.gfx.sig:
			// Layout is identical and only animated frames changed: update in place with zero flicker.
			if mode == termimg.ModeKitty {
				if c := m.kittyFrameSync(ready); c != nil {
					cmds = append(cmds, c)
				}
			} else {
				if c := m.sixelFrameSync(ready); c != nil {
					cmds = append(cmds, c)
				}
			}
		}
	}
	if c := m.scheduleAnim(vis); c != nil {
		cmds = append(cmds, c)
	}
	return tea.Batch(cmds...)
}

func (m Model) placements(vis []visibleSpan) []placement {
	if m.gfx == nil || (m.gfx.caps.Mode != termimg.ModeKitty && m.gfx.caps.Mode != termimg.ModeSixel) {
		return nil
	}
	if m.width < 60 || m.height < 16 || m.fatal != "" || m.pal != nil || m.dialog != nil {
		return nil
	}
	if m.picker != nil || m.gif != nil {
		if pp, ok := m.activePopupPreview(); ok {
			return []placement{{
				key:   pp.key,
				frame: pp.entry.currentFrameIdx(),
				row:   pp.row,
				col:   pp.col,
				cols:  pp.cols,
				rows:  pp.rows,
			}}
		}
		return nil
	}
	if m.vrec != nil || m.react != nil || m.showHelp || m.showManual || m.video != nil {
		return nil
	}
	if m.viewer != "" {
		e := m.gfx.entries[m.viewer]
		if e == nil || e.img == nil {
			return nil
		}
		rowOff, colOff, cols, rows := m.viewerRect(e)
		return []placement{{
			key:   m.viewer,
			frame: e.currentFrameIdx(),
			row:   m.msgOriginRow() + rowOff,
			col:   m.msgOriginCol() + colOff,
			cols:  cols,
			rows:  rows,
		}}
	}
	if m.msgAreaHeight() <= 0 {
		return nil
	}
	minRow := m.msgOriginRow()
	maxRow := minRow + m.msgAreaHeight() - 1
	var out []placement
	for _, v := range vis {
		if !isVisual(v.md) && !isVideo(v.md) {
			continue
		}
		key := mediaKey(v.md)
		e := m.gfx.entries[key]
		if e == nil || e.img == nil {
			continue
		}
		col := m.msgOriginCol() + v.span.Col + 2
		if v.span.ImgCol > 0 {
			col = m.msgOriginCol() + v.span.ImgCol
		}
		cols, fullRows := v.span.ImgCols, v.span.ImgRows
		if cols <= 0 || fullRows <= 0 {
			cols, fullRows = m.imageSize(v.md, e, m.contentWidth())
		}
		visTop := max(v.firstRow, minRow)
		visBot := min(v.firstRow+fullRows-1, maxRow)
		if visTop > visBot {
			continue
		}
		visRows := visBot - visTop + 1
		cropTop := visTop - v.firstRow
		p := placement{
			key:   key,
			frame: e.currentFrameIdx(),
			row:   visTop,
			col:   col,
			cols:  cols,
			rows:  visRows,
		}
		if cropTop > 0 || visRows < fullRows {
			p.cropTop = cropTop
			p.fullRows = fullRows
		}
		out = append(out, p)
	}
	return out
}

func placementLayoutSig(ps []placement) string {
	var b strings.Builder
	for _, p := range ps {
		if p.isCropped() {
			fmt.Fprintf(&b, "%s@%d,%d,%d,%d:%d/%d;", p.key, p.row, p.col, p.cols, p.rows, p.cropTop, p.fullRows)
		} else {
			fmt.Fprintf(&b, "%s@%d,%d,%d,%d;", p.key, p.row, p.col, p.cols, p.rows)
		}
	}
	return b.String()
}

func placementSig(ps []placement) string {
	var b strings.Builder
	for _, p := range ps {
		if p.isCropped() {
			fmt.Fprintf(&b, "%s#%d@%d,%d,%d,%d:%d/%d;", p.key, p.frame, p.row, p.col, p.cols, p.rows, p.cropTop, p.fullRows)
		} else {
			fmt.Fprintf(&b, "%s#%d@%d,%d,%d,%d;", p.key, p.frame, p.row, p.col, p.cols, p.rows)
		}
	}
	return b.String()
}

func kittyPlaceFor(id, pid uint32, p placement, img image.Image) string {
	if p.isCropped() && img != nil {
		b := img.Bounds()
		sx, sy, sw, sh := termimg.CropRect(b.Dx(), b.Dy(), p.cropTop, p.rows, p.fullRows)
		if sw > 0 && sh > 0 {
			return termimg.KittyPlaceCrop(id, pid, p.row, p.col, p.cols, p.rows, sx, sy, sw, sh)
		}
	}
	return termimg.KittyPlace(id, pid, p.row, p.col, p.cols, p.rows)
}

func (m Model) kittyEncodeCmd(p placement, frame int) tea.Cmd {
	e := m.lookupPlacementEntry(p.key)
	if e == nil {
		return nil
	}
	img := e.frameImage(frame)
	if img == nil {
		return nil
	}
	id := m.gfx.kittyIDForFrame(e, frame)
	if m.gfx.transmitted[id] || m.gfx.kittyEncoding[id] || m.gfx.kittyFailed[id] || m.gfx.kittyPayloads[id] != "" {
		return nil
	}
	if m.gfx.kittyEncoding == nil {
		m.gfx.kittyEncoding = map[uint32]bool{}
	}
	m.gfx.kittyEncoding[id] = true
	return func() tea.Msg {
		seq, err := termimg.KittyTransmit(id, img)
		return kittyEncodedMsg{id: id, seq: seq, err: err}
	}
}

func (m Model) handleKittyEncoded(msg kittyEncodedMsg) (Model, tea.Cmd) {
	delete(m.gfx.kittyEncoding, msg.id)
	if msg.err != nil || msg.seq == "" {
		if m.gfx.kittyFailed == nil {
			m.gfx.kittyFailed = map[uint32]bool{}
		}
		m.gfx.kittyFailed[msg.id] = true
		return m, nil
	}
	if m.gfx.caps.Mode != termimg.ModeKitty || m.gfx.transmitted[msg.id] {
		return m, nil
	}
	if m.gfx.kittyPayloads == nil {
		m.gfx.kittyPayloads = map[uint32]string{}
	}
	if len(m.gfx.kittyPayloads) >= maxKittyPayloadCache {
		keep := map[uint32]bool{}
		for _, p := range m.placements(m.visibleMedia()) {
			e := m.lookupPlacementEntry(p.key)
			if e == nil {
				continue
			}
			keep[m.gfx.kittyIDForFrame(e, p.frame)] = true
			if e.animated() && len(e.frames) > 0 {
				keep[m.gfx.kittyIDForFrame(e, (p.frame+1)%len(e.frames))] = true
			}
		}
		for k := range m.gfx.kittyPayloads {
			if !keep[k] {
				delete(m.gfx.kittyPayloads, k)
			}
		}
	}
	m.gfx.kittyPayloads[msg.id] = msg.seq
	return m, nil
}

func (m Model) kittyReadyFor(e *mediaEntry, frame int) bool {
	if e == nil || e.frameImage(frame) == nil {
		return false
	}
	id := m.gfx.kittyIDForFrame(e, frame)
	return m.gfx.transmitted[id] || m.gfx.kittyPayloads[id] != ""
}

func (m Model) readyPlacements(places []placement) []placement {
	if len(places) == 0 || m.gfx == nil {
		return nil
	}
	prevFrameByRect := map[placementRect]int{}
	for i, r := range m.gfx.placedRects {
		if i < len(m.gfx.placedFrames) {
			prevFrameByRect[r] = m.gfx.placedFrames[i]
		}
	}
	out := make([]placement, 0, len(places))
	mode := m.gfx.caps.Mode
	for _, p := range places {
		e := m.lookupPlacementEntry(p.key)
		if e == nil {
			continue
		}
		switch mode {
		case termimg.ModeKitty:
			if m.kittyReadyFor(e, p.frame) {
				out = append(out, p)
				continue
			}
			if e.animated() {
				if prev, ok := prevFrameByRect[p.rect()]; ok && m.kittyReadyFor(e, prev) {
					p.frame = prev
					out = append(out, p)
				}
			}
		case termimg.ModeSixel:
			if e.sixelFor(p, p.frame) != "" {
				out = append(out, p)
				continue
			}
			if e.animated() {
				if prev, ok := prevFrameByRect[p.rect()]; ok && e.sixelFor(p, prev) != "" {
					p.frame = prev
					out = append(out, p)
				}
			}
		}
	}
	return out
}

func (m Model) placedRectsChanged(next []placement) bool {
	if len(m.gfx.placedRects) == 0 {
		return false
	}
	nextSet := make(map[placementRect]bool, len(next))
	for _, p := range next {
		nextSet[p.rect()] = true
	}
	for _, r := range m.gfx.placedRects {
		if !nextSet[r] {
			return true
		}
	}
	return false
}

func (m Model) sixelCmd(p placement, frame int) tea.Cmd {
	e := m.lookupPlacementEntry(p.key)
	if e == nil {
		return nil
	}
	img := e.frameImage(frame)
	if img == nil {
		return nil
	}
	cw, chh, key, size := m.gfx.caps.CellW, m.gfx.caps.CellH, p.key, [2]int{p.cols, p.rows}
	if p.isCropped() {
		if e.sixelCrop == nil {
			e.sixelCrop = map[[5]int]string{}
		}
		if e.sixingCrop == nil {
			e.sixingCrop = map[[5]int]bool{}
		}
		ckey := [5]int{frame, p.cols, p.rows, p.cropTop, p.fullRows}
		if e.sixelCrop[ckey] != "" || e.sixingCrop[ckey] {
			return nil
		}
		e.sixingCrop[ckey] = true
		cropTop, fullRows := p.cropTop, p.fullRows
		return func() tea.Msg {
			b := img.Bounds()
			sx, sy, sw, sh := termimg.CropRect(b.Dx(), b.Dy(), cropTop, size[1], fullRows)
			sr := image.Rect(b.Min.X+sx, b.Min.Y+sy, b.Min.X+sx+sw, b.Min.Y+sy+sh)
			scaled := termimg.ScaleRect(img, sr, size[0]*cw, size[1]*chh)
			return sixelReadyMsg{key: key, frame: frame, size: size, cropTop: cropTop, fullRows: fullRows, seq: termimg.Sixel(scaled)}
		}
	}
	if e.sixel == nil {
		e.sixel = map[[3]int]string{}
	}
	if e.sixing == nil {
		e.sixing = map[[3]int]bool{}
	}
	skey := [3]int{frame, p.cols, p.rows}
	if e.sixel[skey] != "" || e.sixing[skey] {
		return nil
	}
	e.sixing[skey] = true
	return func() tea.Msg {
		scaled := termimg.Scale(img, size[0]*cw, size[1]*chh)
		return sixelReadyMsg{key: key, frame: frame, size: size, seq: termimg.Sixel(scaled)}
	}
}

// kittyFrameSync swaps changed animated frames in place without clearing static images.
func (m Model) kittyFrameSync(places []placement) tea.Cmd {
	var b strings.Builder
	ids := make([]uint32, len(places))
	frames := make([]int, len(places))
	rects := make([]placementRect, len(places))
	copy(ids, m.gfx.placedIDs)
	copy(frames, m.gfx.placedFrames)
	for i, p := range places {
		rects[i] = p.rect()
		e := m.lookupPlacementEntry(p.key)
		img := e.frameImage(p.frame)
		if img == nil {
			continue
		}
		id := m.gfx.kittyIDForFrame(e, p.frame)
		oldID := ids[i]
		if oldID == id {
			continue
		}
		if !m.gfx.transmitted[id] {
			payload := m.gfx.kittyPayloads[id]
			if payload == "" {
				continue
			}
			b.WriteString(payload)
			delete(m.gfx.kittyPayloads, id)
			m.gfx.transmitted[id] = true
		}
		pid := uint32(i + 1)
		b.WriteString(kittyPlaceFor(id, pid, p, img))
		if oldID != 0 {
			// Delete only the previous frame's placement (lowercase d=i keeps image data cached).
			fmt.Fprintf(&b, "\x1b_Ga=d,d=i,i=%d,p=%d,q=2\x1b\\", oldID, pid)
		}
		ids[i] = id
		frames[i] = p.frame
	}
	m.gfx.placedIDs = ids
	m.gfx.placedFrames = frames
	m.gfx.placedRects = rects
	m.gfx.sig = placementSig(places)
	if b.Len() == 0 {
		return nil
	}
	return tea.Raw(b.String())
}

// sixelFrameSync overwrites changed animated frames in place without flashing the screen.
func (m Model) sixelFrameSync(places []placement) tea.Cmd {
	var b strings.Builder
	drawn := make([]placement, len(places))
	copy(drawn, places)
	frames := make([]int, len(places))
	rects := make([]placementRect, len(places))
	for i, p := range places {
		rects[i] = p.rect()
		if i < len(m.gfx.placedFrames) {
			frames[i] = m.gfx.placedFrames[i]
		} else {
			frames[i] = -1
		}
	}
	for i, p := range places {
		if frames[i] == p.frame {
			continue
		}
		e := m.lookupPlacementEntry(p.key)
		if s := e.sixelFor(p, p.frame); s != "" {
			b.WriteString(termimg.SixelAt(s, p.row, p.col))
			frames[i] = p.frame
			continue
		}
		// Keep previous frame in sig so sixelReadyMsg triggers a draw once ready.
		drawn[i].frame = frames[i]
	}
	m.gfx.placedFrames = frames
	m.gfx.placedRects = rects
	m.gfx.sig = placementSig(drawn)
	if b.Len() == 0 {
		return nil
	}
	return tea.Raw(b.String())
}

// syncGraphics emits the escape sequences that redraw kitty/sixel pictures.
func (m Model) syncGraphics(seq int) tea.Cmd {
	if seq != m.gfx.seq || m.video != nil {
		return nil
	}
	m.gfx.syncPending = false
	places := m.readyPlacements(m.placements(m.visibleMedia()))
	var b strings.Builder
	switch m.gfx.caps.Mode {
	case termimg.ModeKitty:
		b.WriteString(termimg.KittyClear)
		drawn := make([]placement, 0, len(places))
		ids := make([]uint32, 0, len(places))
		frames := make([]int, 0, len(places))
		rects := make([]placementRect, 0, len(places))
		for _, p := range places {
			e := m.lookupPlacementEntry(p.key)
			img := e.frameImage(p.frame)
			if img == nil {
				continue
			}
			id := m.gfx.kittyIDForFrame(e, p.frame)
			if !m.gfx.transmitted[id] {
				payload := m.gfx.kittyPayloads[id]
				if payload == "" {
					continue
				}
				b.WriteString(payload)
				delete(m.gfx.kittyPayloads, id)
				m.gfx.transmitted[id] = true
			}
			pid := uint32(len(drawn) + 1)
			b.WriteString(kittyPlaceFor(id, pid, p, img))
			drawn = append(drawn, p)
			ids = append(ids, id)
			frames = append(frames, p.frame)
			rects = append(rects, p.rect())
		}
		m.gfx.placedIDs = ids
		m.gfx.placedFrames = frames
		m.gfx.placedRects = rects
		m.gfx.sig = placementSig(drawn)
		m.gfx.layoutSig = placementLayoutSig(drawn)
		m.gfx.pendingLayoutSig = m.gfx.layoutSig
		m.gfx.cleared = len(drawn) == 0
		m.gfx.dirty = false
	case termimg.ModeSixel:
		drawn := make([]placement, 0, len(places))
		frames := make([]int, 0, len(places))
		rects := make([]placementRect, 0, len(places))
		for _, p := range places {
			e := m.lookupPlacementEntry(p.key)
			if s := e.sixelFor(p, p.frame); s != "" {
				b.WriteString(termimg.SixelAt(s, p.row, p.col))
				drawn = append(drawn, p)
				frames = append(frames, p.frame)
				rects = append(rects, p.rect())
			}
		}
		m.gfx.placedFrames = frames
		m.gfx.placedRects = rects
		m.gfx.sig = placementSig(drawn)
		m.gfx.layoutSig = placementLayoutSig(drawn)
		m.gfx.pendingLayoutSig = m.gfx.layoutSig
		m.gfx.cleared = len(drawn) == 0
		m.gfx.dirty = false
	}
	if b.Len() == 0 {
		return nil
	}
	return tea.Raw(b.String())
}

func (m Model) handleGfxSync(seq int) tea.Cmd {
	if seq != m.gfx.seq || m.video != nil {
		return nil
	}
	rawCmd := m.syncGraphics(seq)
	if !m.gfx.cleared && !m.gfx.lastLayoutChange.IsZero() {
		now := m.gfx.now()
		if !now.Before(m.gfx.lastLayoutChange) && now.Sub(m.gfx.lastLayoutChange) < gfxSettleDelay {
			m.gfx.seq++
			settleSeq := m.gfx.seq
			m.gfx.syncPending = true
			settleCmd := tea.Tick(gfxSettleDelay, func(time.Time) tea.Msg {
				return gfxSyncMsg{seq: settleSeq}
			})
			return tea.Batch(rawCmd, settleCmd)
		}
	}
	return rawCmd
}

// --- full-size viewer ---

func (m Model) viewerSize(e *mediaEntry) (cols, rows int) {
	b := e.img.Bounds()
	return termimg.Fit(b.Dx(), b.Dy(), max(m.contentWidth(), 4), max(m.bodyHeight()-2, 2), m.gfx.caps.CellW, m.gfx.caps.CellH)
}

func (m Model) viewerRect(e *mediaEntry) (rowOff, colOff, cols, rows int) {
	cw := max(m.contentWidth(), 4)
	ch := max(m.bodyHeight()-2, 2)
	cols, rows = m.viewerSize(e)
	rowOff = max((ch-rows)/2, 0)
	colOff = max((cw-cols)/2, 0)
	return
}

func (m Model) viewerBody(w, h int) []string {
	e := m.gfx.entries[m.viewer]
	if e == nil || e.img == nil {
		return centerLines([]string{m.st.Dim.Render(spinnerFrames[m.spin%len(spinnerFrames)] + " Loading…")}, w, h)
	}
	rowOff, colOff, cols, rows := m.viewerRect(e)
	if m.gfx.caps.Mode == termimg.ModeBlocks || m.gfx.caps.Mode == termimg.ModeOff {
		bl := e.halfBlocks(cols, rows)
		out := make([]string, 0, rowOff+len(bl))
		for i := 0; i < rowOff; i++ {
			out = append(out, "")
		}
		pad := strings.Repeat(" ", colOff)
		for _, l := range bl {
			out = append(out, pad+l)
		}
		return out
	}
	return nil // kitty/sixel draw over the empty area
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
		if m.selAtt != "" && mediaKey(md) == m.selAtt {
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

// --- voice playback ---

func (m *Model) togglePlay(md meta.Media) tea.Cmd {
	if m.player != nil {
		key := m.player.key
		media.Stop(m.player.cmd)
		m.player = nil
		if key == mediaKey(md) {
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
		if mediaKey(md) == key {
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

// --- attaching a photo ---

func (m *Model) sendImageCmd(path string) tea.Cmd {
	ch, ok := m.openChat()
	if !ok || m.client == nil {
		return nil
	}
	if ch.Encrypted && m.enc != connUp {
		m.errText = "Encrypted chats aren't connected yet"
		return nil
	}
	path = expandHome(strings.TrimSpace(path))
	if st, err := os.Stat(path); err != nil || st.IsDir() {
		m.errText = "No such file: " + path
		return nil
	}
	c, ctx := m.client, m.ctx
	return m.submit(outgoing{chat: ch, preview: filepath.Base(path), send: func() (meta.Message, error) {
		return c.SendImage(ctx, ch, path)
	}})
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
	m.selAtt = mediaKey(md)
	switch {
	case isVideo(md):
		if m.player != nil {
			media.Stop(m.player.cmd)
			m.player = nil
		}
		m.notice = "Loading video…"
		if external || m.cfg.EffectiveVideoPlayer() == VideoPlayerFFplay {
			return m.requestMedia(md, "video-external")
		}
		return m.requestMedia(md, "video")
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
	if m.gif != nil {
		m.gif.cancelAnim()
	}
	m.closeVideo()
	if m.player != nil {
		media.Stop(m.player.cmd)
	}
	if m.vrec != nil {
		media.Stop(m.vrec.cmd)
		if m.vrec.player != nil {
			media.Stop(m.vrec.player)
		}
		_ = os.Remove(m.vrec.path)
	}
	if m.gfx.caps.Mode == termimg.ModeKitty {
		return tea.Sequence(tea.Raw(termimg.KittyFreeAll), tea.Quit)
	}
	return tea.Quit
}
