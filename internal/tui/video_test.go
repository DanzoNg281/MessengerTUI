package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/media"
	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/termimg"
)

type fakeVideoStream struct {
	w, h    int
	frames  [][]byte
	idx     int
	mu      sync.Mutex
	closed  atomic.Bool
	closeN  atomic.Int32
	readErr error
}

func newFakeVideoStream(w, h int, colors [][3]byte) *fakeVideoStream {
	n := w * h * 3
	frames := make([][]byte, len(colors))
	for i, c := range colors {
		buf := make([]byte, n)
		for p := 0; p < n; p += 3 {
			buf[p], buf[p+1], buf[p+2] = c[0], c[1], c[2]
		}
		frames[i] = buf
	}
	return &fakeVideoStream{w: w, h: h, frames: frames}
}

func (f *fakeVideoStream) FrameBytes() int { return f.w * f.h * 3 }

func (f *fakeVideoStream) ReadFrame(buf []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed.Load() {
		return os.ErrClosed
	}
	if f.readErr != nil {
		return f.readErr
	}
	if f.idx >= len(f.frames) {
		return io.EOF
	}
	copy(buf, f.frames[f.idx])
	f.idx++
	return nil
}

func (f *fakeVideoStream) Close() error {
	f.closed.Store(true)
	f.closeN.Add(1)
	return nil
}

func TestVideoPlayerConfigPersistenceAndPaletteToggle(t *testing.T) {
	// ParseConfig defaults, valid values, and validation error.
	cfg, err := ParseConfig([]byte(exampleConfig))
	if err != nil {
		t.Fatalf("exampleConfig must parse: %v", err)
	}
	if cfg.EffectiveVideoPlayer() != VideoPlayerTerminal {
		t.Fatalf("default video player = %q, want %q", cfg.EffectiveVideoPlayer(), VideoPlayerTerminal)
	}
	cfg, err = ParseConfig([]byte("video_player = \"FFPLAY\"\n"))
	if err != nil || cfg.VideoPlayer != VideoPlayerFFplay || cfg.EffectiveVideoPlayer() != VideoPlayerFFplay {
		t.Fatalf("ffplay parse: cfg=%+v err=%v", cfg, err)
	}
	cfg, err = ParseConfig([]byte("video_player = \"terminal\"\n"))
	if err != nil || cfg.EffectiveVideoPlayer() != VideoPlayerTerminal {
		t.Fatalf("terminal parse: cfg=%+v err=%v", cfg, err)
	}
	if _, err := ParseConfig([]byte("video_player = \"vlc\"\n")); err == nil || !strings.Contains(err.Error(), "video_player") {
		t.Fatalf("want invalid video_player error, got %v", err)
	}

	// WriteVideoPlayer persists atomically without duplicating the key.
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgPath, []byte(exampleConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteVideoPlayer(cfgPath, VideoPlayerFFplay); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), "video_player =") != 1 {
		t.Fatalf("expected single video_player line, got:\n%s", data)
	}
	parsed, err := ParseConfig(data)
	if err != nil || parsed.EffectiveVideoPlayer() != VideoPlayerFFplay {
		t.Fatalf("re-parsed config = %+v err=%v", parsed, err)
	}

	// Palette commands v and p exist and have no duplicate keys.
	if c, ok := CommandByKey("v"); !ok || c.ID != "video" {
		t.Fatalf("palette key v -> %+v %v", c, ok)
	}
	if c, ok := CommandByKey("p"); !ok || c.ID != "video_player" {
		t.Fatalf("palette key p -> %+v %v", c, ok)
	}

	// Ctrl+Space p toggles terminal <-> ffplay, writes config.toml, and Ctrl+Space R reloads it.
	m := testModel(100, 30, termimg.ModeBlocks)
	m.cfgPath = cfgPath
	m.openID = m.chats[0].ID

	// Reload picks up "ffplay" written above.
	m, _ = m.runCommand("reload")
	if m.cfg.EffectiveVideoPlayer() != VideoPlayerFFplay {
		t.Fatalf("reload did not load ffplay: %q", m.cfg.VideoPlayer)
	}
	// Toggle ffplay -> terminal.
	m, _ = m.runCommand("video_player")
	if m.cfg.EffectiveVideoPlayer() != VideoPlayerTerminal || !strings.Contains(m.notice, "in-terminal") {
		t.Fatalf("toggle to terminal failed: mode=%q notice=%q", m.cfg.VideoPlayer, m.notice)
	}
	// Toggle terminal -> ffplay.
	m, _ = m.runCommand("video_player")
	if m.cfg.EffectiveVideoPlayer() != VideoPlayerFFplay || !strings.Contains(m.notice, "ffplay") {
		t.Fatalf("toggle to ffplay failed: mode=%q notice=%q", m.cfg.VideoPlayer, m.notice)
	}
	// Confirm persisted on disk.
	diskCfg, _, err := LoadConfig(cfgPath)
	if err != nil || diskCfg.EffectiveVideoPlayer() != VideoPlayerFFplay {
		t.Fatalf("persisted config = %+v err=%v", diskCfg, err)
	}

	// Ctrl+V in compose must NOT hijack terminal paste to open pickVideo.
	_ = m.setFocus(focusCompose)
	res, _ := m.handleKey(tea.KeyPressMsg{Code: 'v', Mod: tea.ModCtrl})
	m = res.(Model)
	if m.picker != nil {
		t.Fatal("Ctrl+V must not open picker in compose")
	}

	// Ctrl+Space v opens pickVideo.
	m, _ = m.runCommand("video")
	if m.picker == nil || m.picker.kind != pickVideo {
		t.Fatalf("video command should open pickVideo, got %+v", m.picker)
	}
}

func TestInlineVideoPosterRenderingAndFallbacks(t *testing.T) {
	md := meta.Media{FileName: "clip.mp4", Kind: meta.MediaVideo, MimeType: "video/mp4", Width: 320, Height: 180, Duration: 15 * time.Second}
	key := mediaKey(md)

	// 1. HalfBlocks mode with decoded poster thumbnail renders half-blocks + caption.
	m := testModel(100, 30, termimg.ModeBlocks)
	ch := m.chats[0]
	m.openID = ch.ID
	st := m.state(ch.ID)
	st.loaded = true
	st.msgs = []meta.Message{{ID: "v1", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{md}, Time: ts("2026-12-04 10:00")}}

	e := m.gfx.entry(key)
	e.state = mediaReady
	e.path = "/tmp/clip.mp4"
	e.img = testImg(320, 180)

	out := m.render()
	plain := ansi.Strip(out)
	if !strings.Contains(out, "▀") {
		t.Fatal("inline video poster in ModeBlocks should render half-blocks")
	}
	if !strings.Contains(plain, Icons.Video+" video 0:15") {
		t.Fatalf("inline video poster missing caption line:\n%s", plain)
	}

	// 2. Kitty mode places poster over blank rows only (leaving caption line uncovered).
	m.gfx.caps.Mode = termimg.ModeKitty
	vis := m.visibleMedia()
	if len(vis) != 1 {
		t.Fatalf("want 1 visible video span, got %d", len(vis))
	}
	places := m.placements(vis)
	if len(places) != 1 || places[0].key != key {
		t.Fatalf("kitty placements for video poster = %+v", places)
	}
	if places[0].rows >= vis[0].span.Lines {
		t.Fatalf("poster placement rows (%d) must leave caption row below uncovered (span lines=%d)", places[0].rows, vis[0].span.Lines)
	}
	primeKittyEncodes(&m)
	_ = m.afterUpdate()
	syncCmd := m.syncGraphics(m.gfx.seq)
	if syncCmd == nil {
		t.Fatal("expected kitty syncGraphics for video poster")
	}
	raw := fmt.Sprint(syncCmd())
	if !strings.Contains(raw, "a=t,") || !strings.Contains(raw, "a=p,") {
		t.Fatalf("kitty sync missing transmit/place for video poster: %q", raw)
	}

	// 3. Fallback when poster is missing (e.g. ffmpeg not installed): clean text placeholder, no placement.
	e.img = nil
	if got := m.placements(m.visibleMedia()); len(got) != 0 {
		t.Fatalf("video without poster must not emit kitty placement, got %+v", got)
	}
	plainFallback := ansi.Strip(m.render())
	if !strings.Contains(plainFallback, Icons.Video+" video 0:15") || !strings.Contains(plainFallback, "Enter plays") {
		t.Fatalf("missing text fallback when poster is nil:\n%s", plainFallback)
	}

	// 4. Fallback when ModeOff even if poster exists.
	e.img = testImg(320, 180)
	m.gfx.caps.Mode = termimg.ModeOff
	plainOff := ansi.Strip(m.render())
	if strings.Contains(plainOff, "▀") || !strings.Contains(plainOff, Icons.Video+" video 0:15") {
		t.Fatalf("ModeOff should render text fallback only:\n%s", plainOff)
	}
}

func TestInTerminalVideoPlayerStreamingAndControls(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	var (
		mu             sync.Mutex
		streams        []*fakeVideoStream
		startOffsets   []time.Duration
		startDims      [][2]int
		audioOffsets   []time.Duration
		audioStopCount atomic.Int32
		extLaunched    atomic.Int32
		extWaited      atomic.Int32
		extPath        string
	)
	fakeAudioCmd := &exec.Cmd{Path: "mock-audio"}
	fakeExtCmd := &exec.Cmd{Path: "mock-ffplay"}

	hooks := &videoHooks{
		probe: func(ctx context.Context, path string) (media.VideoInfo, error) {
			return media.VideoInfo{
				Width:    320,
				Height:   180,
				Duration: 15 * time.Second,
				FPS:      24,
				HasAudio: true,
			}, nil
		},
		startStream: func(ctx context.Context, path string, w, h, fps int, startAt time.Duration) (videoFrameStream, error) {
			mu.Lock()
			defer mu.Unlock()
			startOffsets = append(startOffsets, startAt)
			startDims = append(startDims, [2]int{w, h})
			fs := newFakeVideoStream(w, h, [][3]byte{
				{240, 20, 20},
				{20, 220, 40},
				{20, 60, 240},
			})
			streams = append(streams, fs)
			return fs, nil
		},
		playAudioAt: func(ctx context.Context, path string, startAt time.Duration) (*exec.Cmd, error) {
			mu.Lock()
			audioOffsets = append(audioOffsets, startAt)
			mu.Unlock()
			return fakeAudioCmd, nil
		},
		stopAudio: func(cmd *exec.Cmd) {
			if cmd != nil {
				audioStopCount.Add(1)
			}
		},
		playExternal: func(ctx context.Context, path, title string) (*exec.Cmd, error) {
			extLaunched.Add(1)
			mu.Lock()
			extPath = path
			mu.Unlock()
			return fakeExtCmd, nil
		},
		waitExternal: func(cmd *exec.Cmd) error {
			extWaited.Add(1)
			return nil
		},
	}

	m := testModel(100, 30, termimg.ModeBlocks)
	m.gfx.nowFn = func() time.Time { return now }
	m.videoHooks = hooks
	ch := m.chats[0]
	m.openID = ch.ID
	md := meta.Media{FileName: "demo.mp4", Kind: meta.MediaVideo, MimeType: "video/mp4", Width: 320, Height: 180, Duration: 15 * time.Second}
	key := mediaKey(md)
	st := m.state(ch.ID)
	st.loaded = true
	st.msgs = []meta.Message{{ID: "m1", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{md}, Time: ts("2026-12-04 10:00")}}
	e := m.gfx.entry(key)
	e.state = mediaReady
	e.path = "/tmp/demo.mp4"
	e.img = testImg(320, 180)

	// Helper to run non-timer video commands returned by Update.
	driveVideoStart := func(cmd tea.Cmd) {
		for _, msg := range collectImmediateMsgs(cmd) {
			switch msg.(type) {
			case videoProbedMsg:
				res, next := m.Update(msg)
				m = res.(Model)
				for _, m2 := range collectImmediateMsgs(next) {
					if vs, ok := m2.(videoStartedMsg); ok {
						res2, fcmd := m.Update(vs)
						m = res2.(Model)
						for _, m3 := range collectImmediateMsgs(fcmd) {
							if vf, ok := m3.(videoFrameMsg); ok {
								res3, _ := m.Update(vf)
								m = res3.(Model)
							}
						}
					}
				}
			case videoStartedMsg:
				res, fcmd := m.Update(msg)
				m = res.(Model)
				for _, m3 := range collectImmediateMsgs(fcmd) {
					if vf, ok := m3.(videoFrameMsg); ok {
						res3, _ := m.Update(vf)
						m = res3.(Model)
					}
				}
			}
		}
	}

	// 1. Open video via Enter on selected attachment -> starts probe, stream, audio, and frame 1.
	m.focus = focusMessages
	m.selAtt = key
	res, cmd := m.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	m = res.(Model)
	for _, msg := range collectImmediateMsgs(cmd) {
		if mr, ok := msg.(mediaReadyMsg); ok {
			res, cmd = m.Update(mr)
			m = res.(Model)
			driveVideoStart(cmd)
		}
	}

	if m.video == nil || m.video.frameCount != 1 {
		t.Fatalf("video player should have received frame 1: video=%+v", m.video)
	}
	mu.Lock()
	dims := startDims[0]
	off0 := startOffsets[0]
	aoff0 := audioOffsets[0]
	mu.Unlock()
	if dims[0] < 2 || dims[1] < 2 || dims[0]%2 != 0 || dims[1]%2 != 0 {
		t.Fatalf("video stream pixel dimensions must be even >= 2, got %dx%d", dims[0], dims[1])
	}
	if off0 != 0 || aoff0 != 0 {
		t.Fatalf("initial stream/audio offsets = %v / %v, want 0", off0, aoff0)
	}

	// Render frame 1 (red) in ModeBlocks and verify progress bar, time, and controls.
	now = now.Add(4 * time.Second)
	out1 := m.render()
	plain1 := ansi.Strip(out1)
	if !strings.Contains(out1, "240;20;20") {
		t.Fatal("video frame 1 should render red HalfBlocksRGB")
	}
	if !strings.Contains(plain1, "0:04 / 0:15") || !strings.Contains(plain1, "Space pause") || !strings.Contains(plain1, "ffplay") {
		t.Fatalf("video chrome missing progress/controls:\n%s", plain1)
	}

	// ModeOff also renders HalfBlocksRGB inside the in-terminal player!
	m.gfx.caps.Mode = termimg.ModeOff
	if !strings.Contains(m.render(), "240;20;20") {
		t.Fatal("ModeOff should still render HalfBlocksRGB inside in-terminal video player")
	}
	m.gfx.caps.Mode = termimg.ModeBlocks

	// 2. Space pauses at 4s, closes stream, and stops audio.
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	m = res.(Model)
	if !m.video.paused || m.video.pausedAt != 4*time.Second {
		t.Fatalf("pause state: paused=%v pausedAt=%v", m.video.paused, m.video.pausedAt)
	}
	if !streams[0].closed.Load() || audioStopCount.Load() != 1 {
		t.Fatalf("pause must close stream and stop audio: closed=%v audioStops=%d", streams[0].closed.Load(), audioStopCount.Load())
	}
	if !strings.Contains(ansi.Strip(m.render()), "(paused)") {
		t.Fatal("paused video header should show (paused)")
	}

	// 3. Space resumes -> seeks both stream and audio to 4s.
	res, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	m = res.(Model)
	driveVideoStart(cmd)
	mu.Lock()
	resumeOff := startOffsets[len(startOffsets)-1]
	resumeAudioOff := audioOffsets[len(audioOffsets)-1]
	mu.Unlock()
	if resumeOff != 4*time.Second || resumeAudioOff != 4*time.Second {
		t.Fatalf("resume seek offsets = stream:%v audio:%v, want 4s", resumeOff, resumeAudioOff)
	}

	// 4. m mutes (stops audio immediately), second m unmutes (restarts audio at elapsed time).
	beforeMuteStops := audioStopCount.Load()
	res, _ = m.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	m = res.(Model)
	if !m.video.muted || audioStopCount.Load() != beforeMuteStops+1 || m.video.audioCmd != nil {
		t.Fatalf("mute failed: muted=%v stops=%d audioCmd=%v", m.video.muted, audioStopCount.Load(), m.video.audioCmd)
	}
	if !strings.Contains(ansi.Strip(m.render()), "muted") {
		t.Fatal("muted video should display muted badge")
	}
	now = now.Add(2 * time.Second)
	res, cmd = m.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	m = res.(Model)
	for _, msg := range collectImmediateMsgs(cmd) {
		if vas, ok := msg.(videoAudioStartedMsg); ok {
			res, _ = m.Update(vas)
			m = res.(Model)
		}
	}
	if m.video.muted || m.video.audioCmd == nil {
		t.Fatalf("unmute should restart audio: muted=%v audioCmd=%v", m.video.muted, m.video.audioCmd)
	}
	mu.Lock()
	unmuteOff := audioOffsets[len(audioOffsets)-1]
	mu.Unlock()
	if unmuteOff != 6*time.Second {
		t.Fatalf("unmute audio offset = %v, want 6s", unmuteOff)
	}

	// 5. r restarts from 0s.
	res, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	m = res.(Model)
	driveVideoStart(cmd)
	mu.Lock()
	restartOff := startOffsets[len(startOffsets)-1]
	mu.Unlock()
	if restartOff != 0 {
		t.Fatalf("restart offset = %v, want 0", restartOff)
	}

	// 6. Advance frames to EOF -> holds final frame with [ended · r replay · Esc close] and cleans up stream + audio.
	curStream := streams[len(streams)-1]
	// Read frames 2, 3, then EOF.
	for i := 0; i < 3; i++ {
		res, cmd = m.Update(videoTickMsg{gen: m.video.gen})
		m = res.(Model)
		for _, msg := range collectImmediateMsgs(cmd) {
			if vf, ok := msg.(videoFrameMsg); ok {
				res, _ = m.Update(vf)
				m = res.(Model)
			}
		}
	}
	if !m.video.ended || len(m.video.frameRGB) == 0 || !curStream.closed.Load() {
		t.Fatalf("EOF state: ended=%v hasFrame=%v closed=%v", m.video.ended, len(m.video.frameRGB) > 0, curStream.closed.Load())
	}
	eofOut := m.render()
	if !strings.Contains(eofOut, "20;60;240") {
		t.Fatal("EOF should hold final blue frame on screen")
	}
	if !strings.Contains(ansi.Strip(eofOut), "[ended · r replay · Esc close]") {
		t.Fatalf("EOF missing ended indicator:\n%s", ansi.Strip(eofOut))
	}

	// 7. p pops out immediately to ffplay, closes in-terminal player, and reaps external process.
	res, cmd = m.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	m = res.(Model)
	if m.video != nil {
		t.Fatal("p pop-out should close in-terminal video player")
	}
	for _, msg := range collectImmediateMsgs(cmd) {
		if ves, ok := msg.(videoExtStartedMsg); ok {
			res, rcmd := m.Update(ves)
			m = res.(Model)
			for _, dm := range collectImmediateMsgs(rcmd) {
				res, _ = m.Update(dm)
				m = res.(Model)
			}
		}
	}
	if extLaunched.Load() != 1 || extWaited.Load() != 1 || extPath != "/tmp/demo.mp4" {
		t.Fatalf("pop-out handoff: launched=%d waited=%d path=%q", extLaunched.Load(), extWaited.Load(), extPath)
	}

	// 8. Kitty mode uses KittyTransmitRGB reusing one dedicated Kitty image ID and frees it on Esc.
	m.gfx.caps.Mode = termimg.ModeKitty
	m, cmd = m.openVideoPlayer(key, "/tmp/demo.mp4")
	var openRaw strings.Builder
	for _, msg := range collectImmediateMsgs(cmd) {
		if s := fmt.Sprint(msg); strings.Contains(s, "\x1b_G") {
			openRaw.WriteString(s)
		}
		if vs, ok := msg.(videoStartedMsg); ok {
			res, fcmd := m.Update(vs)
			m = res.(Model)
			for _, fmsg := range collectImmediateMsgs(fcmd) {
				if vf, ok := fmsg.(videoFrameMsg); ok {
					res2, drawCmd := m.Update(vf)
					m = res2.(Model)
					var f1Raw strings.Builder
					for _, dm := range collectImmediateMsgs(drawCmd) {
						if s := fmt.Sprint(dm); strings.Contains(s, "\x1b_G") {
							f1Raw.WriteString(s)
						}
					}
					wantPrefix := fmt.Sprintf("a=T,f=24,s=%d,v=%d,t=d,i=%d,p=1,", m.video.frameW, m.video.frameH, m.video.kittyID)
					if !strings.Contains(f1Raw.String(), wantPrefix) {
						t.Fatalf("kitty video frame 1 missing %q in %q", wantPrefix, f1Raw.String())
					}
				}
			}
		}
	}
	if !strings.Contains(openRaw.String(), termimg.KittyClear) {
		t.Fatalf("opening kitty video player should emit KittyClear, got %q", openRaw.String())
	}
	kittyID := m.video.kittyID
	// Frame 2 reuses the exact same kittyID and p=1.
	res, cmd = m.Update(videoTickMsg{gen: m.video.gen})
	m = res.(Model)
	for _, fmsg := range collectImmediateMsgs(cmd) {
		if vf, ok := fmsg.(videoFrameMsg); ok {
			res2, drawCmd := m.Update(vf)
			m = res2.(Model)
			foundReuse := false
			for _, dm := range collectImmediateMsgs(drawCmd) {
				if strings.Contains(fmt.Sprint(dm), fmt.Sprintf("a=T,f=24,s=%d,v=%d,t=d,i=%d,p=1,", m.video.frameW, m.video.frameH, kittyID)) {
					foundReuse = true
				}
			}
			if !foundReuse {
				t.Fatal("kitty video frame 2 did not reuse dedicated kittyID and p=1")
			}
		}
	}
	// Esc closes stream, stops audio, and frees dedicated kittyID with d=I.
	kittyStream := streams[len(streams)-1]
	res, escCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = res.(Model)
	if m.video != nil || !kittyStream.closed.Load() {
		t.Fatalf("Esc cleanup failed: video=%v closed=%v", m.video, kittyStream.closed.Load())
	}
	foundFree := false
	for _, msg := range collectImmediateMsgs(escCmd) {
		if strings.Contains(fmt.Sprint(msg), fmt.Sprintf("a=d,d=I,i=%d,", kittyID)) {
			foundFree = true
		}
	}
	if !foundFree {
		t.Fatalf("Esc must free dedicated kitty video ID %d", kittyID)
	}

	// 9. Sixel mode emits SixelRGB wrapped in SixelAt.
	m.gfx.caps.Mode = termimg.ModeSixel
	m, cmd = m.openVideoPlayer(key, "/tmp/demo.mp4")
	foundSixel := false
	for _, msg := range collectImmediateMsgs(cmd) {
		if vs, ok := msg.(videoStartedMsg); ok {
			res, fcmd := m.Update(vs)
			m = res.(Model)
			for _, fmsg := range collectImmediateMsgs(fcmd) {
				if vf, ok := fmsg.(videoFrameMsg); ok {
					res2, drawCmd := m.Update(vf)
					m = res2.(Model)
					for _, dm := range collectImmediateMsgs(drawCmd) {
						if strings.Contains(fmt.Sprint(dm), "\x1bP0;1;0q") {
							foundSixel = true
						}
					}
				}
			}
		}
	}
	if !foundSixel {
		t.Fatal("Sixel video player did not emit SixelRGB frame")
	}

	// 10. Chat switch, overlay open, quit, and stale videoStartedMsg all clean up stream + audio!
	sixelStream := streams[len(streams)-1]
	_ = m.activate(m.chats[1])
	if m.video != nil || !sixelStream.closed.Load() {
		t.Fatalf("chat switch must close active video stream: video=%v closed=%v", m.video, sixelStream.closed.Load())
	}

	// Open again, then open command palette (overlay change) -> must close stream.
	m.gfx.caps.Mode = termimg.ModeBlocks
	m, cmd = m.openVideoPlayer(key, "/tmp/demo.mp4")
	driveVideoStart(cmd)
	palStream := streams[len(streams)-1]
	m, _ = m.openPalette()
	if m.video != nil || !palStream.closed.Load() {
		t.Fatalf("opening palette must close active video stream: video=%v closed=%v", m.video, palStream.closed.Load())
	}
	m.pal = nil

	// Open again, then Ctrl+C quit -> must close stream and stop audio.
	m, cmd = m.openVideoPlayer(key, "/tmp/demo.mp4")
	driveVideoStart(cmd)
	quitStream := streams[len(streams)-1]
	stopsBeforeQuit := audioStopCount.Load()
	_ = m.quit()
	if !quitStream.closed.Load() || audioStopCount.Load() <= stopsBeforeQuit {
		t.Fatalf("quit must close stream and stop audio: closed=%v stops %d -> %d", quitStream.closed.Load(), stopsBeforeQuit, audioStopCount.Load())
	}

	// Stale videoStartedMsg arriving after player closed must immediately close late stream & stop late audio!
	lateStream := newFakeVideoStream(16, 16, [][3]byte{{1, 2, 3}})
	stopsBeforeLate := audioStopCount.Load()
	m.video = nil
	res, _ = m.Update(videoStartedMsg{gen: 999, stream: lateStream, audioCmd: fakeAudioCmd})
	m = res.(Model)
	if !lateStream.closed.Load() || audioStopCount.Load() != stopsBeforeLate+1 {
		t.Fatalf("stale videoStartedMsg leaked resources: closed=%v stops=%d", lateStream.closed.Load(), audioStopCount.Load())
	}
}

func TestFFplayPopOutModeAndReaper(t *testing.T) {
	var launched atomic.Int32
	var waited atomic.Int32
	var gotPath, gotTitle string
	mockCmd := &exec.Cmd{Path: "mock-ffplay"}

	m := testModel(100, 30, termimg.ModeBlocks)
	m.cfg.VideoPlayer = VideoPlayerFFplay
	m.videoHooks = &videoHooks{
		playExternal: func(ctx context.Context, path, title string) (*exec.Cmd, error) {
			launched.Add(1)
			gotPath, gotTitle = path, title
			return mockCmd, nil
		},
		waitExternal: func(cmd *exec.Cmd) error {
			waited.Add(1)
			return nil
		},
	}

	ch := m.chats[0]
	m.openID = ch.ID
	md := meta.Media{FileName: "holiday.mp4", Kind: meta.MediaVideo, MimeType: "video/mp4", Duration: 12 * time.Second}
	key := mediaKey(md)
	st := m.state(ch.ID)
	st.loaded = true
	st.msgs = []meta.Message{{ID: "m1", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{md}, Time: ts("2026-12-04 10:00")}}
	e := m.gfx.entry(key)
	e.state = mediaReady
	e.path = "/tmp/holiday.mp4"

	// Pressing o in ffplay mode launches PlayVideoExternal instead of in-terminal player.
	m.focus = focusMessages
	m.selAtt = key
	res, cmd := m.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	m = res.(Model)
	for _, msg := range collectImmediateMsgs(cmd) {
		if mr, ok := msg.(mediaReadyMsg); ok {
			res, cmd2 := m.Update(mr)
			m = res.(Model)
			if m.video != nil {
				t.Fatal("ffplay mode must not open in-terminal video player")
			}
			if !strings.Contains(m.notice, "ffplay") || !strings.Contains(m.notice, "Ctrl+Space p") {
				t.Fatalf("ffplay notice = %q", m.notice)
			}
			for _, m2 := range collectImmediateMsgs(cmd2) {
				if ves, ok := m2.(videoExtStartedMsg); ok {
					res3, reapCmd := m.Update(ves)
					m = res3.(Model)
					for _, dm := range collectImmediateMsgs(reapCmd) {
						res4, _ := m.Update(dm)
						m = res4.(Model)
					}
				}
			}
		}
	}
	if launched.Load() != 1 || waited.Load() != 1 || gotPath != "/tmp/holiday.mp4" || gotTitle != "holiday.mp4" {
		t.Fatalf("ffplay mode launch: launched=%d waited=%d path=%q title=%q", launched.Load(), waited.Load(), gotPath, gotTitle)
	}
	if m.notice != "" {
		t.Fatalf("videoExtDoneMsg should clear ffplay notice, got %q", m.notice)
	}

	// Error from playExternal surfaces cleanly in m.errText.
	m.videoHooks.playExternal = func(ctx context.Context, path, title string) (*exec.Cmd, error) {
		return nil, errors.New("no video player found")
	}
	extCmd := m.launchVideoExternal("/tmp/holiday.mp4", "holiday.mp4")
	res, _ = m.Update(extCmd())
	m = res.(Model)
	if !strings.Contains(m.errText, "no video player found") || m.notice != "" {
		t.Fatalf("expected clean error on playExternal failure: err=%q notice=%q", m.errText, m.notice)
	}
}

func TestPickVideoFilterPreviewAndSend(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	dir := t.TempDir()
	wantVideos := []string{"a.3gp", "b.avi", "c.m4v", "d.mkv", "e.mov", "f.mp4", "g.mpg", "h.ogv", "i.webm"}
	for _, f := range append(append([]string(nil), wantVideos...), "pic.png", "anim.gif", "doc.txt", ".hidden.mp4") {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	p := newPicker(pickVideo, dir)
	var got []string
	for _, e := range p.visible() {
		if e.name != ".." {
			got = append(got, e.name)
			if !e.isVid {
				t.Errorf("video entry %q should have isVid=true", e.name)
			}
		}
	}
	if strings.Join(got, ",") != strings.Join(wantVideos, ",") {
		t.Fatalf("pickVideo listing = %v, want %v", got, wantVideos)
	}

	// Write a tiny poster PNG that our mocked extractPoster returns.
	posterPath := filepath.Join(t.TempDir(), "poster.png")
	var buf bytes.Buffer
	if err := png.Encode(&buf, testImg(48, 32)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(posterPath, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	m := testModel(100, 30, termimg.ModeBlocks)
	m.openID = m.chats[0].ID
	m.videoHooks = &videoHooks{
		probe: func(ctx context.Context, path string) (media.VideoInfo, error) {
			return media.VideoInfo{Width: 1280, Height: 720, Duration: 42 * time.Second}, nil
		},
		extractPoster: func(ctx context.Context, videoPath, cacheDir, cacheKey string) (string, error) {
			return posterPath, nil
		},
	}
	m.picker = p
	cmd := m.previewCmd()
	if cmd == nil {
		t.Fatal("previewCmd should decode highlighted video preview")
	}
	for _, msg := range collectImmediateMsgs(cmd) {
		if pm, ok := msg.(previewMsg); ok {
			res, _ := m.Update(pm)
			m = res.(Model)
		}
	}
	out := m.render()
	plain := ansi.Strip(out)
	if !strings.Contains(out, "▀") {
		t.Fatal("pickVideo preview pane should render half-block poster thumbnail")
	}
	if !strings.Contains(plain, "1280×720") || !strings.Contains(plain, "0:42") {
		t.Fatalf("pickVideo preview pane missing resolution/duration:\n%s", plain)
	}

	// Pasting a video path enters typing mode without leaking to compose.
	_ = m.setFocus(focusCompose)
	res, _ := m.Update(tea.PasteMsg{Content: "/tmp/clip.mp4\n"})
	m = res.(Model)
	if m.compose.Value() != "" || !m.picker.typing || m.picker.input != "/tmp/clip.mp4" {
		t.Fatalf("pickVideo paste failed: compose=%q typing=%v input=%q", m.compose.Value(), m.picker.typing, m.picker.input)
	}

	// E2EE readiness guard prevents SendVideo when encrypted chat is not connected.
	m.client = &meta.Client{}
	m.enc = connPending
	m.picker = nil
	if sendCmd := m.sendFileCmd(pickVideo, filepath.Join(dir, "f.mp4")); sendCmd != nil || !strings.Contains(m.errText, "Encrypted") {
		t.Fatalf("expected E2EE guard on pickVideo send, got err=%q cmd=%v", m.errText, sendCmd)
	}
}

func TestVideoAttachBarPlayerLayoutsAndDocs(t *testing.T) {
	for _, sz := range [][2]int{{60, 16}, {80, 24}, {130, 40}} {
		w, h := sz[0], sz[1]
		m := testModel(w, h, termimg.ModeBlocks)
		ch := m.chats[0]
		m.openID = ch.ID
		st := m.state(ch.ID)
		st.loaded = true
		st.msgs = []meta.Message{{ID: "1", SenderID: 2, SenderName: "Mẹ", Text: "hi", Time: ts("2026-12-04 10:00")}}

		out := m.render()
		lines := strings.Split(out, "\n")
		if len(lines) != h {
			t.Fatalf("%dx%d: got %d lines, want %d", w, h, len(lines), h)
		}
		for i, l := range lines {
			if lw := ansi.StringWidth(l); lw != w {
				t.Errorf("%dx%d line %d width %d != %d: %q", w, h, i, lw, w, ansi.Strip(l))
			}
		}

		// At 80x24 and 130x40, attach bar includes video cleanly without truncation and is clickable.
		if w >= 80 {
			attachPlain := ansi.Strip(lines[h-3])
			for _, tok := range []string{"photo", "voice", "GIF", "video", "file"} {
				if !strings.Contains(attachPlain, tok) {
					t.Errorf("%dx%d attach bar missing %q: %q", w, h, tok, attachPlain)
				}
			}
			idx := strings.Index(attachPlain, "video")
			clickX := ansi.StringWidth(attachPlain[:idx])
			res, _ := m.handleClick(tea.MouseClickMsg{X: clickX, Y: h - 3, Button: tea.MouseLeft})
			mClicked := res.(Model)
			if mClicked.picker == nil || mClicked.picker.kind != pickVideo {
				t.Fatalf("%dx%d clicking video in attach bar should open pickVideo", w, h)
			}
		}

		// Active video player overlay must also fit exact screen geometry at all sizes!
		m.video = &videoPlayer{
			key:      "v1",
			title:    "clip.mp4",
			info:     media.VideoInfo{Width: 320, Height: 180, Duration: 15 * time.Second, HasAudio: true},
			frameRGB: newFakeVideoStream(16, 12, [][3]byte{{80, 160, 240}}).frames[0],
			frameW:   16,
			frameH:   12,
			paused:   true,
			pausedAt: 4 * time.Second,
		}
		vOut := m.render()
		vLines := strings.Split(vOut, "\n")
		if len(vLines) != h {
			t.Fatalf("%dx%d video player got %d lines, want %d", w, h, len(vLines), h)
		}
		for i, l := range vLines {
			if lw := ansi.StringWidth(l); lw != w {
				t.Errorf("%dx%d video player line %d width %d != %d: %q", w, h, i, lw, w, ansi.Strip(l))
			}
		}
	}

	// Verify shortcuts sheet and manual document the new GIF/video features.
	m := testModel(100, 30, termimg.ModeBlocks)
	helpPlain := ansi.Strip(strings.Join(m.helpLines(80), "\n"))
	for _, want := range []string{"send a video clip", "switch video player", "mute / unmute", "pop out video to ffplay"} {
		if !strings.Contains(helpPlain, want) {
			t.Errorf("helpLines missing %q", want)
		}
	}
	manualPlain := ansi.Strip(strings.Join(m.manualLines(80), "\n"))
	for _, want := range []string{"Animated GIFs", "Ctrl+Space p", "video_player", "ffplay", "Ctrl+Space v"} {
		if !strings.Contains(manualPlain, want) {
			t.Errorf("manualLines missing %q", want)
		}
	}
}

func TestRealFFmpegPosterAndStreamHeadless(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}

	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	clipPath := filepath.Join(t.TempDir(), "synthetic.mp4")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	gen := exec.CommandContext(ctx, ffmpegPath,
		"-nostdin", "-y", "-v", "error",
		"-f", "lavfi", "-i", "color=c=0x10aa40:s=64x48:d=0.4:r=10",
		"-c:v", "mpeg4", "-pix_fmt", "yuv420p",
		clipPath,
	)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Skipf("could not generate synthetic mp4 with ffmpeg: %v: %s", err, strings.TrimSpace(string(out)))
	}

	// Headless check: real ExtractVideoPoster + decodeImage + ProbeVideo + StartVideoStream
	// (audio hook explicitly fails if ever called so no audio is ever played).
	m := testModel(90, 26, termimg.ModeBlocks)
	m.videoHooks = &videoHooks{
		playAudioAt: func(ctx context.Context, path string, startAt time.Duration) (*exec.Cmd, error) {
			t.Fatal("playAudioAt must not be called for a silent synthetic video")
			return nil, nil
		},
	}

	cacheDir, err := media.CacheDir()
	if err != nil {
		t.Fatal(err)
	}
	posterPath, err := media.ExtractVideoPoster(ctx, clipPath, cacheDir, "test-synth")
	if err != nil {
		t.Fatalf("ExtractVideoPoster: %v", err)
	}
	img, _, err := decodeImage(posterPath)
	if err != nil || img == nil {
		t.Fatalf("decode poster: img=%v err=%v", img != nil, err)
	}

	m, cmd := m.openVideoPlayer("test-synth", clipPath)
	t.Cleanup(func() { _ = m.closeVideo() })

	// Drive real ProbeVideo -> StartVideoStream -> ReadFrame -> Render -> Esc cleanup!
	for _, msg := range collectImmediateMsgs(cmd) {
		if vp, ok := msg.(videoProbedMsg); ok {
			res, c2 := m.Update(vp)
			m = res.(Model)
			for _, m2 := range collectImmediateMsgs(c2) {
				if vs, ok := m2.(videoStartedMsg); ok {
					res2, c3 := m.Update(vs)
					m = res2.(Model)
					for _, m3 := range collectImmediateMsgs(c3) {
						if vf, ok := m3.(videoFrameMsg); ok {
							res3, _ := m.Update(vf)
							m = res3.(Model)
						}
					}
				}
			}
		}
	}
	if m.video == nil || m.video.frameCount < 1 || len(m.video.frameRGB) == 0 {
		t.Fatalf("expected real ffmpeg RGB24 frame, got video=%+v", m.video)
	}
	if !strings.Contains(m.render(), "▀") {
		t.Fatal("expected rendered half-blocks from real ffmpeg stream")
	}

	res, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = res.(Model)
	if m.video != nil {
		t.Fatal("Esc should close real ffmpeg video stream cleanly")
	}
}

func TestVideoLoadingPendingThenAndProbeFallback(t *testing.T) {
	m := testModel(100, 30, termimg.ModeBlocks)
	m.videoHooks = &videoHooks{
		probe: func(ctx context.Context, path string) (media.VideoInfo, error) {
			// Simulate a WebM where ffprobe reports dimensions and audio, but N/A (0) duration.
			return media.VideoInfo{Width: 640, Height: 360, Duration: 0, HasAudio: true}, nil
		},
		startStream: func(ctx context.Context, path string, w, h, fps int, startAt time.Duration) (videoFrameStream, error) {
			return newFakeVideoStream(w, h, [][3]byte{{40, 180, 90}}), nil
		},
		playAudioAt: func(ctx context.Context, path string, startAt time.Duration) (*exec.Cmd, error) {
			return nil, nil
		},
	}

	ch := m.chats[0]
	m.openID = ch.ID
	md := meta.Media{FileName: "big.webm", Kind: meta.MediaVideo, MimeType: "video/webm", Width: 320, Height: 180, Duration: 22 * time.Second}
	key := mediaKey(md)
	st := m.state(ch.ID)
	st.loaded = true
	st.msgs = []meta.Message{{ID: "m1", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{md}, Time: ts("2026-12-04 10:00")}}

	// 1. Simulate in-flight auto-download from afterUpdate (state == mediaLoading, then == "").
	e := m.gfx.entry(key)
	e.state = mediaLoading
	m.gfx.loading = 1

	// User clicks / presses o while still downloading -> queues pendingThen without dropping the click.
	m.focus = focusMessages
	m.selAtt = key
	res, _ := m.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	m = res.(Model)
	if e.pendingThen != "video" || e.pendingChatID != ch.ID || m.notice != "Loading video…" {
		t.Fatalf("expected queued pendingThen=video while loading: pending=%q chat=%d notice=%q", e.pendingThen, e.pendingChatID, m.notice)
	}

	// Auto-download completes with then == "" -> consumes pendingThen, opens player, clears notice,
	// and preserves md.Duration (22s) when probed videoInfo has Duration == 0!
	probed := media.VideoInfo{Width: 640, Height: 360, Duration: 0, HasAudio: true}
	res, cmd := m.Update(mediaReadyMsg{key: key, path: "/tmp/big.webm", img: testImg(640, 360), videoInfo: &probed})
	m = res.(Model)
	t.Cleanup(func() { _ = m.closeVideo() })
	if m.video == nil || m.video.key != key {
		t.Fatalf("pendingThen should have opened video player on mediaReadyMsg: video=%+v", m.video)
	}
	if e.pendingThen != "" || m.notice != "" {
		t.Fatalf("pendingThen and loading notice must clear after launch: pending=%q notice=%q", e.pendingThen, m.notice)
	}
	if m.video.info.Duration != 22*time.Second || m.video.info.Width != 640 || m.video.info.Height != 360 || !m.video.info.HasAudio {
		t.Fatalf("merged VideoInfo = %+v, want 640x360 22s HasAudio=true", m.video.info)
	}
	// Verify handleVideoProbed also preserves non-zero md.Duration when probing during open.
	m.video.info = media.VideoInfo{Width: 320, Height: 180, Duration: 22 * time.Second}
	m, _ = m.handleVideoProbed(videoProbedMsg{gen: m.video.gen, key: key, info: probed})
	if m.video.info.Duration != 22*time.Second || m.video.info.Width != 640 {
		t.Fatalf("handleVideoProbed dropped fallback duration: %+v", m.video.info)
	}
	_ = cmd
	_ = m.closeVideo()

	// 2. Download failure while pendingThen is queued surfaces errText and clears "Loading video…".
	e.state = mediaLoading
	e.pendingThen = ""
	m.gfx.loading = 1
	res, _ = m.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	m = res.(Model)
	res, _ = m.Update(mediaReadyMsg{key: key, err: errors.New("network dropped")})
	m = res.(Model)
	if !strings.Contains(m.errText, "network dropped") || m.notice != "" || e.pendingThen != "" {
		t.Fatalf("error during pendingThen: err=%q notice=%q pending=%q", m.errText, m.notice, e.pendingThen)
	}

	// 3. Switching chats before auto-download finishes suppresses stale pendingThen.
	e.state = mediaLoading
	e.err = nil
	m.errText = ""
	m.gfx.loading = 1
	res, _ = m.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	m = res.(Model)
	_ = m.activate(m.chats[1])
	res, _ = m.Update(mediaReadyMsg{key: key, path: "/tmp/big.webm", img: testImg(640, 360)})
	m = res.(Model)
	if m.video != nil || e.pendingThen != "" {
		t.Fatalf("switching chats must suppress stale pendingThen: video=%+v pending=%q", m.video, e.pendingThen)
	}
}
