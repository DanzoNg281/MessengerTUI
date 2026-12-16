package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/media"
	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/termimg"
)

const (
	videoTargetFPS      = 12
	videoMaxPixelWidth  = 640
	videoMaxPixelHeight = 480
)

// videoFrameStream abstracts *media.VideoStream so headless tests can stream
// synthetic RGB24 frames without spawning external processes.
type videoFrameStream interface {
	FrameBytes() int
	ReadFrame(buf []byte) error
	Close() error
}

// videoHooks lets tests replace video probing, poster extraction, streaming,
// synced audio, and external ffplay pop-out with headless mocks.
type videoHooks struct {
	probe         func(ctx context.Context, path string) (media.VideoInfo, error)
	extractPoster func(ctx context.Context, videoPath, cacheDir, cacheKey string) (string, error)
	startStream   func(ctx context.Context, path string, w, h, fps int, startAt time.Duration) (videoFrameStream, error)
	playAudioAt   func(ctx context.Context, path string, startAt time.Duration) (*exec.Cmd, error)
	stopAudio     func(cmd *exec.Cmd)
	playExternal  func(ctx context.Context, path, title string) (*exec.Cmd, error)
	waitExternal  func(cmd *exec.Cmd) error
}

func (m Model) getVideoHooks() videoHooks {
	h := videoHooks{
		probe:         media.ProbeVideo,
		extractPoster: media.ExtractVideoPoster,
		startStream: func(ctx context.Context, path string, w, h, fps int, startAt time.Duration) (videoFrameStream, error) {
			return media.StartVideoStream(ctx, path, w, h, fps, startAt)
		},
		playAudioAt:  media.PlayAudioAt,
		stopAudio:    media.Stop,
		playExternal: media.PlayVideoExternal,
		waitExternal: func(cmd *exec.Cmd) error {
			if cmd == nil {
				return nil
			}
			return cmd.Wait()
		},
	}
	if m.videoHooks == nil {
		return h
	}
	if m.videoHooks.probe != nil {
		h.probe = m.videoHooks.probe
	}
	if m.videoHooks.extractPoster != nil {
		h.extractPoster = m.videoHooks.extractPoster
	}
	if m.videoHooks.startStream != nil {
		h.startStream = m.videoHooks.startStream
	}
	if m.videoHooks.playAudioAt != nil {
		h.playAudioAt = m.videoHooks.playAudioAt
	}
	if m.videoHooks.stopAudio != nil {
		h.stopAudio = m.videoHooks.stopAudio
	}
	if m.videoHooks.playExternal != nil {
		h.playExternal = m.videoHooks.playExternal
	}
	if m.videoHooks.waitExternal != nil {
		h.waitExternal = m.videoHooks.waitExternal
	}
	return h
}

// videoPlayer holds state for the in-terminal streaming video overlay.
type videoPlayer struct {
	key        string
	path       string
	title      string
	info       media.VideoInfo
	fps        int
	pixW, pixH int // even RGB24 frame dimensions passed to StartVideoStream
	cols, rows int // cell dimensions inside the right pane

	kittyID      uint32 // dedicated Kitty image ID updated in place
	session      uint64 // monotonic video session ID across opens
	useFakeHooks bool   // true when m.videoHooks test overrides are active

	gen        int // incremented on start, pause, restart, and close
	stream     videoFrameStream
	audioCmd   *exec.Cmd
	audioDone  chan struct{}
	reading    bool
	waitingTmr bool

	paused     bool
	muted      bool
	ended      bool
	loading    bool
	err        string
	baseOffset time.Duration
	startedAt  time.Time
	pausedAt   time.Duration
	frameCount int

	frameRGB        []byte
	frameW          int
	frameH          int
	frameBlocks     []string
	frameBlocksCols int
	frameBlocksRows int
}

// --- messages ---

type videoProbedMsg struct {
	session uint64
	gen     int
	key     string
	info    media.VideoInfo
	err     error
}

type videoStartedMsg struct {
	session  uint64
	gen      int
	stream   videoFrameStream
	audioCmd *exec.Cmd
	err      error
	audioErr error
}

type videoAudioStartedMsg struct {
	session uint64
	gen     int
	cmd     *exec.Cmd
	err     error
}

type videoFrameMsg struct {
	session uint64
	gen     int
	rgb     []byte
	w       int
	h       int
	err     error
}

type videoTickMsg struct {
	session uint64
	gen     int
}

type videoExtStartedMsg struct {
	cmd *exec.Cmd
	err error
}

type videoExtDoneMsg struct{}

func startAudioWait(cmd *exec.Cmd, useFakeHooks bool) chan struct{} {
	if useFakeHooks || cmd == nil || cmd.Process == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = cmd.Wait()
	}()
	return done
}

func (vp *videoPlayer) stopAudio(hooks videoHooks) chan struct{} {
	if vp == nil || vp.audioCmd == nil {
		return nil
	}
	cmd := vp.audioCmd
	done := vp.audioDone
	vp.audioCmd = nil
	vp.audioDone = nil
	if vp.useFakeHooks {
		hooks.stopAudio(cmd)
		return done
	}
	media.SignalStop(cmd, done)
	return done
}

func (vp *videoPlayer) stopActive(hooks videoHooks) chan struct{} {
	if vp == nil {
		return nil
	}
	vp.gen++
	vp.reading = false
	vp.waitingTmr = false
	if vp.stream != nil {
		_ = vp.stream.Close()
		vp.stream = nil
	}
	return vp.stopAudio(hooks)
}

func (vp *videoPlayer) elapsed(now time.Time) time.Duration {
	if vp == nil {
		return 0
	}
	var el time.Duration
	if vp.paused || vp.ended || vp.loading || vp.startedAt.IsZero() {
		el = vp.pausedAt
	} else {
		el = vp.baseOffset + now.Sub(vp.startedAt)
	}
	if el < 0 {
		el = 0
	}
	if vp.info.Duration > 0 && el > vp.info.Duration {
		el = vp.info.Duration
	}
	return el
}

func (vp *videoPlayer) halfBlocks(cols, rows int) []string {
	if vp == nil || len(vp.frameRGB) == 0 || vp.frameW <= 0 || vp.frameH <= 0 {
		return nil
	}
	if len(vp.frameBlocks) == rows && vp.frameBlocksCols == cols && vp.frameBlocksRows == rows {
		return vp.frameBlocks
	}
	vp.frameBlocks = termimg.HalfBlocksRGB(vp.frameRGB, vp.frameW, vp.frameH, cols, rows)
	vp.frameBlocksCols = cols
	vp.frameBlocksRows = rows
	return vp.frameBlocks
}

func (m Model) videoTitleForKey(key, path string) string {
	for _, md := range m.chatMedia() {
		if mediaKey(md) == key && strings.TrimSpace(md.FileName) != "" {
			return sanitize(md.FileName)
		}
	}
	if base := filepath.Base(path); base != "" && base != "." && base != "/" {
		return sanitize(base)
	}
	return "Video"
}

func (m Model) videoMediaForKey(key string) (meta.Media, bool) {
	for _, md := range m.chatMedia() {
		if mediaKey(md) == key {
			return md, true
		}
	}
	return meta.Media{}, false
}

func (m Model) videoRect(vp *videoPlayer) (rowOff, colOff, cols, rows int) {
	cw := max(m.contentWidth(), 4)
	ch := max(m.bodyHeight()-5, 2) // borders (2) + divider/progress/controls (3)
	w, h := 16, 9
	if vp != nil {
		if vp.info.Width > 0 && vp.info.Height > 0 {
			w, h = vp.info.Width, vp.info.Height
		} else if e := m.gfx.entries[vp.key]; e != nil && e.img != nil {
			b := e.img.Bounds()
			if b.Dx() > 0 && b.Dy() > 0 {
				w, h = b.Dx(), b.Dy()
			}
		}
	}
	cols, rows = termimg.Fit(w, h, cw, ch, m.gfx.caps.CellW, m.gfx.caps.CellH)
	rowOff = max((ch-rows)/2, 0)
	colOff = max((cw-cols)/2, 0)
	return
}

func (m Model) videoStreamPixels(cols, rows int) (pixW, pixH int) {
	switch m.gfx.caps.Mode {
	case termimg.ModeKitty, termimg.ModeSixel:
		cw := max(m.gfx.caps.CellW, 8)
		ch := max(m.gfx.caps.CellH, 16)
		pixW = cols * cw
		pixH = rows * ch
		if pixW > videoMaxPixelWidth {
			pixH = pixH * videoMaxPixelWidth / pixW
			pixW = videoMaxPixelWidth
		}
		if pixH > videoMaxPixelHeight {
			pixW = pixW * videoMaxPixelHeight / pixH
			pixH = videoMaxPixelHeight
		}
	default:
		// ModeBlocks and ModeOff render half-block cells directly (1x2 pixels per cell).
		pixW = cols
		pixH = rows * 2
	}
	pixW = max(2, pixW&^1)
	pixH = max(2, pixH&^1)
	return pixW, pixH
}

func (m *Model) closeVideo() tea.Cmd {
	return m.closeVideoWithWait(false)
}

func (m *Model) closeVideoSync() {
	_ = m.closeVideoWithWait(true)
}

func (m *Model) closeVideoWithWait(wait bool) tea.Cmd {
	if m.video == nil {
		return nil
	}
	vp := m.video
	hooks := m.getVideoHooks()
	if m.videoHooks == nil && !wait {
		go vp.stopActive(hooks)
	} else {
		done := vp.stopActive(hooks)
		if wait {
			waitProcessDone(done, 2*time.Second)
		}
	}
	kittyID := vp.kittyID
	m.video = nil
	if m.gfx != nil {
		m.gfx.dirty = true
		m.gfx.syncPending = false
		m.gfx.cleared = true
		m.gfx.placedRects = nil
		switch m.gfx.caps.Mode {
		case termimg.ModeKitty:
			if kittyID != 0 {
				return tea.Raw(fmt.Sprintf("\x1b_Ga=d,d=I,i=%d,q=2\x1b\\", kittyID))
			}
		case termimg.ModeSixel:
			return tea.ClearScreen
		}
	}
	return nil
}

func mergeVideoInfo(base, probed media.VideoInfo) media.VideoInfo {
	out := base
	if probed.Width > 0 {
		out.Width = probed.Width
	}
	if probed.Height > 0 {
		out.Height = probed.Height
	}
	if probed.Duration > 0 {
		out.Duration = probed.Duration
	}
	if probed.FPS > 0 {
		out.FPS = probed.FPS
	}
	if probed.HasAudio {
		out.HasAudio = true
	}
	return out
}

func (m Model) openVideoPlayer(key, path string) (Model, tea.Cmd) {
	cleanupCmd := m.closeVideo()
	if m.player != nil {
		media.SignalStop(m.player.cmd, m.player.done)
		m.player = nil
	}
	m.closeViewer()
	m.errText = ""

	vp := &videoPlayer{
		key:          key,
		path:         path,
		title:        m.videoTitleForKey(key, path),
		fps:          videoTargetFPS,
		loading:      true,
		gen:          1,
		session:      m.gfx.nextVideoSession(),
		useFakeHooks: m.videoHooks != nil,
	}
	if md, ok := m.videoMediaForKey(key); ok {
		vp.info.Width = md.Width
		vp.info.Height = md.Height
		vp.info.Duration = md.Duration
	}
	hasProbed := false
	if e := m.gfx.entries[key]; e != nil && e.videoInfo != nil {
		vp.info = mergeVideoInfo(vp.info, *e.videoInfo)
		hasProbed = true
	}

	m.gfx.nextID++
	vp.kittyID = m.gfx.nextID
	m.video = vp

	// Clear any chat placements immediately and invalidate pending gfxSyncMsg so
	// syncGraphics cannot wipe the first streamed video frame.
	var clearCmd tea.Cmd
	m.gfx.seq++
	m.gfx.clearSyncState(true)
	m.gfx.dirty = false
	switch m.gfx.caps.Mode {
	case termimg.ModeKitty:
		clearCmd = tea.Raw(termimg.KittyClear)
	case termimg.ModeSixel:
		clearCmd = tea.ClearScreen
	}

	var startCmd tea.Cmd
	if hasProbed {
		startCmd = m.startVideoSegment(0)
	} else {
		startCmd = m.videoProbeCmd(vp.session, vp.gen, key, path)
	}
	return m, tea.Batch(cleanupCmd, clearCmd, startCmd)
}

func (m Model) videoProbeCmd(session uint64, gen int, key, path string) tea.Cmd {
	hooks, ctx := m.getVideoHooks(), m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return func() tea.Msg {
		info, err := hooks.probe(ctx, path)
		return videoProbedMsg{session: session, gen: gen, key: key, info: info, err: err}
	}
}

func (m Model) handleVideoProbed(msg videoProbedMsg) (Model, tea.Cmd) {
	if m.video == nil || msg.gen != m.video.gen || (msg.session != 0 && msg.session != m.video.session) {
		return m, nil
	}
	if msg.err == nil {
		m.video.info = mergeVideoInfo(m.video.info, msg.info)
		if e := m.gfx.entries[msg.key]; e != nil {
			infoCopy := m.video.info
			e.videoInfo = &infoCopy
		}
	}
	return m, m.startVideoSegment(0)
}

func (m *Model) startVideoSegment(startAt time.Duration) tea.Cmd {
	vp := m.video
	if vp == nil {
		return nil
	}
	hooks := m.getVideoHooks()
	vp.stopActive(hooks)

	_, _, cols, rows := m.videoRect(vp)
	pixW, pixH := m.videoStreamPixels(cols, rows)
	vp.cols, vp.rows = cols, rows
	vp.pixW, vp.pixH = pixW, pixH
	vp.paused = false
	vp.ended = false
	vp.loading = true
	vp.err = ""
	vp.baseOffset = startAt
	vp.pausedAt = startAt
	vp.frameCount = 0

	session := vp.session
	gen := vp.gen
	path := vp.path
	fps := vp.fps
	hasAudio := vp.info.HasAudio
	muted := vp.muted
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return func() tea.Msg {
		stream, err := hooks.startStream(ctx, path, pixW, pixH, fps, startAt)
		if err != nil {
			return videoStartedMsg{session: session, gen: gen, err: err}
		}
		var audioCmd *exec.Cmd
		var audioErr error
		if hasAudio && !muted {
			audioCmd, audioErr = hooks.playAudioAt(ctx, path, startAt)
		}
		return videoStartedMsg{session: session, gen: gen, stream: stream, audioCmd: audioCmd, audioErr: audioErr}
	}
}

func (m Model) handleVideoStarted(msg videoStartedMsg) (Model, tea.Cmd) {
	hooks := m.getVideoHooks()
	if m.video == nil || msg.gen != m.video.gen || (msg.session != 0 && msg.session != m.video.session) {
		// Video player closed or restarted while starting: clean up immediately.
		if msg.stream != nil {
			_ = msg.stream.Close()
		}
		if msg.audioCmd != nil {
			hooks.stopAudio(msg.audioCmd)
		}
		return m, nil
	}
	vp := m.video
	vp.loading = false
	if msg.err != nil {
		if msg.audioCmd != nil {
			hooks.stopAudio(msg.audioCmd)
		}
		vp.err = msg.err.Error()
		return m, nil
	}
	vp.stream = msg.stream
	if vp.muted && msg.audioCmd != nil {
		hooks.stopAudio(msg.audioCmd)
	} else {
		vp.audioCmd = msg.audioCmd
		vp.audioDone = startAudioWait(msg.audioCmd, vp.useFakeHooks)
	}
	vp.startedAt = m.gfx.now()
	vp.reading = true
	return m, readVideoFrameCmd(vp.session, vp.gen, vp.stream, vp.pixW, vp.pixH)
}

func readVideoFrameCmd(session uint64, gen int, stream videoFrameStream, w, h int) tea.Cmd {
	if stream == nil {
		return nil
	}
	n := stream.FrameBytes()
	return func() tea.Msg {
		if n <= 0 {
			return videoFrameMsg{session: session, gen: gen, err: io.EOF}
		}
		buf := make([]byte, n)
		err := stream.ReadFrame(buf)
		return videoFrameMsg{session: session, gen: gen, rgb: buf, w: w, h: h, err: err}
	}
}

func (m Model) videoFrameRenderCmd(vp *videoPlayer) tea.Cmd {
	if vp == nil || len(vp.frameRGB) == 0 || vp.frameW <= 0 || vp.frameH <= 0 {
		return nil
	}
	rowOff, colOff, cols, rows := m.videoRect(vp)
	row := m.msgOriginRow() + rowOff
	col := m.msgOriginCol() + colOff
	switch m.gfx.caps.Mode {
	case termimg.ModeKitty:
		seq, err := termimg.KittyTransmitRGB(vp.kittyID, 1, vp.frameW, vp.frameH, vp.frameRGB, row, col, cols, rows)
		if err != nil {
			return nil
		}
		return tea.Raw(seq)
	case termimg.ModeSixel:
		seq := termimg.SixelRGB(vp.frameRGB, vp.frameW, vp.frameH)
		if seq == "" {
			return nil
		}
		return tea.Raw(termimg.SixelAt(seq, row, col))
	}
	return nil
}

func (m Model) handleVideoFrame(msg videoFrameMsg) (Model, tea.Cmd) {
	if m.video == nil || msg.gen != m.video.gen || (msg.session != 0 && msg.session != m.video.session) || m.video.paused {
		return m, nil
	}
	vp := m.video
	vp.reading = false
	if msg.err != nil {
		now := m.gfx.now()
		el := vp.elapsed(now)
		vp.stopActive(m.getVideoHooks())
		if errors.Is(msg.err, io.EOF) || errors.Is(msg.err, io.ErrUnexpectedEOF) {
			vp.ended = true
			if vp.info.Duration > 0 {
				vp.pausedAt = vp.info.Duration
			} else {
				vp.pausedAt = el
			}
		} else {
			vp.err = msg.err.Error()
		}
		return m, nil
	}

	vp.frameRGB = msg.rgb
	vp.frameW = msg.w
	vp.frameH = msg.h
	vp.frameBlocks = nil
	vp.frameCount++

	drawCmd := m.videoFrameRenderCmd(vp)
	var nextCmd tea.Cmd
	if vp.stream != nil {
		target := vp.startedAt.Add(time.Duration(vp.frameCount) * time.Second / time.Duration(max(vp.fps, 1)))
		wait := target.Sub(m.gfx.now())
		if wait <= 0 {
			vp.reading = true
			nextCmd = readVideoFrameCmd(vp.session, vp.gen, vp.stream, vp.pixW, vp.pixH)
		} else {
			vp.waitingTmr = true
			session := vp.session
			gen := vp.gen
			nextCmd = tea.Tick(wait, func(time.Time) tea.Msg {
				return videoTickMsg{session: session, gen: gen}
			})
		}
	}
	return m, tea.Batch(drawCmd, nextCmd)
}

func (m Model) handleVideoTick(msg videoTickMsg) (Model, tea.Cmd) {
	if m.video == nil || msg.gen != m.video.gen || (msg.session != 0 && msg.session != m.video.session) || m.video.paused || m.video.ended || m.video.stream == nil || m.video.reading {
		return m, nil
	}
	m.video.waitingTmr = false
	m.video.reading = true
	return m, readVideoFrameCmd(m.video.session, m.video.gen, m.video.stream, m.video.pixW, m.video.pixH)
}

func (m Model) handleVideoAudioStarted(msg videoAudioStartedMsg) (Model, tea.Cmd) {
	hooks := m.getVideoHooks()
	if m.video == nil || msg.gen != m.video.gen || (msg.session != 0 && msg.session != m.video.session) || m.video.muted || m.video.paused || m.video.ended {
		if msg.cmd != nil {
			hooks.stopAudio(msg.cmd)
		}
		return m, nil
	}
	if msg.err == nil && msg.cmd != nil {
		m.video.stopAudio(hooks)
		m.video.audioCmd = msg.cmd
		m.video.audioDone = startAudioWait(msg.cmd, m.video.useFakeHooks)
	}
	return m, nil
}

func (m Model) handleVideoResize() tea.Cmd {
	vp := m.video
	if vp == nil {
		return nil
	}
	vp.frameBlocks = nil
	if !vp.paused && !vp.ended && !vp.loading && vp.err == "" {
		_, _, cols, rows := m.videoRect(vp)
		pixW, pixH := m.videoStreamPixels(cols, rows)
		if pixW != vp.pixW || pixH != vp.pixH || cols != vp.cols || rows != vp.rows {
			return m.startVideoSegment(vp.elapsed(m.gfx.now()))
		}
		return nil
	}
	if len(vp.frameRGB) > 0 {
		return m.videoFrameRenderCmd(vp)
	}
	return nil
}

func (m Model) handleVideoKey(k string) (Model, tea.Cmd) {
	vp := m.video
	if vp == nil {
		return m, nil
	}
	hooks := m.getVideoHooks()
	switch k {
	case "esc", "q":
		return m, m.closeVideo()
	case "space", " ":
		if vp.ended {
			return m, m.startVideoSegment(0)
		}
		if !vp.paused {
			vp.pausedAt = vp.elapsed(m.gfx.now())
			vp.paused = true
			vp.loading = false
			vp.stopActive(hooks)
			return m, nil
		}
		return m, m.startVideoSegment(vp.pausedAt)
	case "m":
		vp.muted = !vp.muted
		if vp.muted {
			vp.stopAudio(hooks)
			return m, nil
		}
		if !vp.paused && !vp.ended && !vp.loading && vp.info.HasAudio && vp.audioCmd == nil {
			session := vp.session
			gen := vp.gen
			path := vp.path
			el := vp.elapsed(m.gfx.now())
			ctx := m.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			return m, func() tea.Msg {
				cmd, err := hooks.playAudioAt(ctx, path, el)
				return videoAudioStartedMsg{session: session, gen: gen, cmd: cmd, err: err}
			}
		}
	case "r":
		return m, m.startVideoSegment(0)
	case "p", "O":
		path, title := vp.path, vp.title
		cleanupCmd := m.closeVideo()
		extCmd := m.launchVideoExternal(path, title)
		return m, tea.Batch(cleanupCmd, extCmd)
	}
	return m, nil
}

// --- external ffplay pop-out mode ---

const ffplayNoticeText = "Playing video in ffplay · Ctrl+Space p switches to in-terminal"

func (m *Model) launchVideoExternal(path, title string) tea.Cmd {
	if m.player != nil {
		media.SignalStop(m.player.cmd, m.player.done)
		m.player = nil
	}
	hooks, ctx := m.getVideoHooks(), m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	m.notice = ffplayNoticeText
	m.errText = ""
	return func() tea.Msg {
		cmd, err := hooks.playExternal(ctx, path, title)
		return videoExtStartedMsg{cmd: cmd, err: err}
	}
}

func (m Model) handleVideoExtStarted(msg videoExtStartedMsg) (Model, tea.Cmd) {
	if msg.err != nil {
		m.errText = "Can't play video: " + msg.err.Error()
		if m.notice == ffplayNoticeText {
			m.notice = ""
		}
		return m, nil
	}
	if msg.cmd == nil {
		return m, nil
	}
	hooks := m.getVideoHooks()
	cmd := msg.cmd
	return m, func() tea.Msg {
		_ = hooks.waitExternal(cmd)
		return videoExtDoneMsg{}
	}
}

func (m Model) handleVideoExtDone() (Model, tea.Cmd) {
	if m.notice == ffplayNoticeText {
		m.notice = ""
	}
	return m, nil
}

// --- rendering ---

func (m Model) videoHeader() string {
	vp := m.video
	if vp == nil {
		return m.st.Title.Render("Video")
	}
	title := m.st.Accent.Render(Icons.Video + " Video")
	if vp.title != "" && vp.title != "Video" {
		title += m.st.Dim.Render(" · ") + m.st.Title.Render(vp.title)
	}
	if vp.info.Width > 0 && vp.info.Height > 0 {
		title += m.st.Dim.Render(fmt.Sprintf(" · %d×%d", vp.info.Width, vp.info.Height))
	}
	if vp.paused {
		title += m.st.Warn.Render(" (paused)")
	} else if vp.ended {
		title += m.st.Dim.Render(" (ended)")
	}
	return title
}

func (m Model) videoBody(w, h int) []string {
	vp := m.video
	if vp == nil {
		return nil
	}
	videoH := max(h-3, 1)
	var out []string

	switch {
	case vp.err != "":
		errLines := []string{
			m.st.Err.Render("Can't play video inline: " + sanitize(vp.err)),
			"",
			m.st.Dim.Render("Press p or O to open in ffplay, or Esc to close"),
		}
		out = centerLines(errLines, w, videoH)
	case len(vp.frameRGB) == 0:
		out = centerLines([]string{
			m.st.Dim.Render(spinnerFrames[m.spin%len(spinnerFrames)] + " Loading video…"),
		}, w, videoH)
	case m.gfx.caps.Mode == termimg.ModeBlocks || m.gfx.caps.Mode == termimg.ModeOff:
		rowOff, colOff, cols, rows := m.videoRect(vp)
		bl := vp.halfBlocks(cols, rows)
		out = make([]string, 0, videoH)
		for i := 0; i < rowOff && len(out) < videoH; i++ {
			out = append(out, "")
		}
		pad := strings.Repeat(" ", colOff)
		for _, l := range bl {
			if len(out) >= videoH {
				break
			}
			out = append(out, pad+l)
		}
		for len(out) < videoH {
			out = append(out, "")
		}
	default:
		// Kitty and Sixel draw streamed frames directly over blank cells.
		out = make([]string, videoH)
	}

	out = append(out, m.st.Border.Render(strings.Repeat("─", max(w, 1))))
	out = append(out, m.videoProgressLine(vp, w))
	out = append(out, m.videoControlsLine(vp, w))
	return out
}

func (m Model) videoProgressLine(vp *videoPlayer, w int) string {
	el := vp.elapsed(m.gfx.now())
	dur := vp.info.Duration
	timeStr := media.FormatDuration(el)
	if dur > 0 {
		timeStr += " / " + media.FormatDuration(dur)
	}

	if vp.ended {
		badge := m.st.Accent.Render("[ended · r replay · Esc close]")
		line := m.st.Dim.Render(Icons.Stop+" "+timeStr+"  ") + badge
		if ansi.StringWidth(line) > w {
			return ansi.Truncate(badge, w, "…")
		}
		return line
	}

	state := m.st.OK.Render(Icons.Play)
	if vp.paused {
		state = m.st.Warn.Render("‖")
	}
	lead := state + " " + m.st.Title.Render(timeStr)

	trail := ""
	if vp.muted {
		trail = "  " + m.st.Warn.Render("muted")
	} else if !vp.info.HasAudio && !vp.loading {
		trail = "  " + m.st.Dim.Render("silent")
	}
	barW := w - ansi.StringWidth(lead) - ansi.StringWidth(trail) - 2
	if barW < 4 {
		return ansi.Truncate(lead+trail, w, "…")
	}
	ratio := 0.0
	if dur > 0 {
		ratio = float64(el) / float64(dur)
		if ratio < 0 {
			ratio = 0
		}
		if ratio > 1 {
			ratio = 1
		}
	}
	filled := int(ratio*float64(barW) + 0.5)
	if filled > barW {
		filled = barW
	}
	bar := m.st.FocusBorder.Render(strings.Repeat("━", filled)) + m.st.Border.Render(strings.Repeat("─", barW-filled))
	return lead + "  " + bar + trail
}

func (m Model) videoControlsLine(vp *videoPlayer, w int) string {
	spaceAct := "pause"
	if vp.ended {
		spaceAct = "replay"
	} else if vp.paused {
		spaceAct = "play"
	}
	muteAct := "mute"
	if vp.muted {
		muteAct = "unmute"
	}
	full := fmt.Sprintf("Space %s · m %s · r restart · p/O ffplay · Esc close", spaceAct, muteAct)
	if ansi.StringWidth(full) <= w {
		return m.st.Dim.Render(full)
	}
	mid := fmt.Sprintf("Spc %s · m %s · r · p ffplay · Esc", spaceAct, muteAct)
	if ansi.StringWidth(mid) <= w {
		return m.st.Dim.Render(mid)
	}
	short := fmt.Sprintf("Spc %s · m · r · p · Esc", spaceAct)
	return m.st.Dim.Render(ansi.Truncate(short, w, "…"))
}
