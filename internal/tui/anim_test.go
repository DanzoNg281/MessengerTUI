package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/giphy"
	"github.com/truong/messenger-tui/internal/media"
	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/termimg"
)

// makeTestAnimGIF encodes a multi-frame GIF where each frame is filled with one
// solid color from colors and uses the matching centisecond delay.
func makeTestAnimGIF(t *testing.T, w, h int, colors []color.RGBA, delaysCS []int) []byte {
	t.Helper()
	g := &gif.GIF{}
	for i, c := range colors {
		pal := color.Palette{c, color.Black}
		img := image.NewPaletted(image.Rect(0, 0, w, h), pal)
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				img.SetColorIndex(x, y, 0)
			}
		}
		g.Image = append(g.Image, img)
		d := 10 // 100ms
		if i < len(delaysCS) {
			d = delaysCS[i]
		}
		g.Delay = append(g.Delay, d)
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		t.Fatalf("encode test gif: %v", err)
	}
	return buf.Bytes()
}

func testAnimFrames(w, h int, delay time.Duration) []termimg.Frame {
	colors := []color.RGBA{
		{R: 240, G: 20, B: 20, A: 255},
		{R: 20, G: 220, B: 40, A: 255},
		{R: 20, G: 60, B: 240, A: 255},
	}
	frames := make([]termimg.Frame, len(colors))
	for i, c := range colors {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				img.SetRGBA(x, y, c)
			}
		}
		frames[i] = termimg.Frame{Image: img, Delay: delay}
	}
	return frames
}

// collectCmdMsgs recursively unpacks tea.BatchMsg without triggering timers.
// For commands that return raw strings or immediate messages, it collects them.
func collectImmediateMsgs(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if msg == nil {
		return nil
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range batch {
			out = append(out, collectImmediateMsgs(c)...)
		}
		return out
	}
	return []tea.Msg{msg}
}

func TestDecodeImageGIFAndStatic(t *testing.T) {
	dir := t.TempDir()
	colors := []color.RGBA{
		{R: 255, G: 0, B: 0, A: 255},
		{R: 0, G: 255, B: 0, A: 255},
		{R: 0, G: 0, B: 255, A: 255},
	}
	gifBytes := makeTestAnimGIF(t, 40, 24, colors, []int{8, 12, 15})

	// 1. Multi-frame .gif decodes all frames.
	gifPath := filepath.Join(dir, "party.gif")
	if err := os.WriteFile(gifPath, gifBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	img, frames, err := decodeImage(gifPath)
	if err != nil {
		t.Fatalf("decodeImage(.gif): %v", err)
	}
	if img == nil || len(frames) != 3 {
		t.Fatalf("expected 3 frames, got img=%v len=%d", img != nil, len(frames))
	}
	if frames[0].Delay != 80*time.Millisecond || frames[1].Delay != 120*time.Millisecond || frames[2].Delay != 150*time.Millisecond {
		t.Fatalf("unexpected delays: %v %v %v", frames[0].Delay, frames[1].Delay, frames[2].Delay)
	}

	// 2. Multi-frame GIF without .gif extension is still detected via magic header.
	noExtPath := filepath.Join(dir, "cached-blob")
	if err := os.WriteFile(noExtPath, gifBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	img2, frames2, err := decodeImage(noExtPath)
	if err != nil || img2 == nil || len(frames2) != 3 {
		t.Fatalf("magic header GIF decode failed: img=%v len=%d err=%v", img2 != nil, len(frames2), err)
	}

	// 3. Single-frame GIF stays on the fast static path (frames == nil).
	oneFrameBytes := makeTestAnimGIF(t, 20, 20, colors[:1], []int{10})
	onePath := filepath.Join(dir, "static.gif")
	if err := os.WriteFile(onePath, oneFrameBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	img3, frames3, err := decodeImage(onePath)
	if err != nil || img3 == nil || len(frames3) != 0 {
		t.Fatalf("1-frame GIF should stay static: img=%v len=%d err=%v", img3 != nil, len(frames3), err)
	}

	// 4. Static PNG stays on the fast static path.
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, testImg(32, 24)); err != nil {
		t.Fatal(err)
	}
	pngPath := filepath.Join(dir, "photo.png")
	if err := os.WriteFile(pngPath, pngBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	img4, frames4, err := decodeImage(pngPath)
	if err != nil || img4 == nil || len(frames4) != 0 {
		t.Fatalf("PNG should stay static: img=%v len=%d err=%v", img4 != nil, len(frames4), err)
	}

	// 5. Misnamed .gif containing PNG bytes falls back cleanly to static decoder.
	misnamedPath := filepath.Join(dir, "actually-png.gif")
	if err := os.WriteFile(misnamedPath, pngBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	img5, frames5, err := decodeImage(misnamedPath)
	if err != nil || img5 == nil || len(frames5) != 0 {
		t.Fatalf("misnamed PNG with .gif ext should fall back cleanly: img=%v len=%d err=%v", img5 != nil, len(frames5), err)
	}
}

func TestInlineGIFAnimationHalfBlocksAndPause(t *testing.T) {
	m := testModel(100, 30, termimg.ModeBlocks)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	m.gfx.nowFn = func() time.Time { return now }

	ch := m.chats[0]
	m.openID = ch.ID
	md := meta.Media{FileName: "wave.gif", Kind: meta.MediaGIF, MimeType: "image/gif", Width: 64, Height: 64}
	st := m.state(ch.ID)
	st.loaded = true
	// Put the same GIF in two visible messages to verify deduplication (no double-speed ticking).
	st.msgs = []meta.Message{
		{ID: "m1", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{md}, Time: ts("2026-12-04 10:00")},
		{ID: "m2", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{md}, Time: ts("2026-12-04 10:01")},
	}

	frames := testAnimFrames(64, 64, 100*time.Millisecond)
	m, _ = m.handleMediaReady(mediaReadyMsg{key: mediaKey(md), path: "/tmp/wave.gif", img: frames[0].Image, frames: frames})
	e := m.gfx.entry(mediaKey(md))
	if !e.animated() || len(e.kittyIDs) != 3 {
		t.Fatalf("expected animated entry with 3 frames, got frames=%d kittyIDs=%d", len(e.frames), len(e.kittyIDs))
	}

	// Render frame 0 and schedule initial coalesced timer.
	render0 := m.render()
	if !strings.Contains(render0, "240;20;20") {
		t.Fatalf("frame 0 should render red half-blocks")
	}
	if cmd := m.afterUpdate(); cmd == nil || !m.gfx.animScheduled {
		t.Fatalf("afterUpdate should schedule animation timer: cmd=%v scheduled=%v", cmd != nil, m.gfx.animScheduled)
	}
	seq1 := m.gfx.animSeq

	// Calling afterUpdate again before tick fires must NOT multiply or reschedule timers.
	if cmd := m.afterUpdate(); cmd != nil || m.gfx.animSeq != seq1 {
		t.Fatalf("redundant afterUpdate should not reschedule existing timer: seq %d -> %d", seq1, m.gfx.animSeq)
	}

	// Stale animTickMsg with old seq must be ignored.
	now = now.Add(100 * time.Millisecond)
	res, _ := m.Update(animTickMsg{seq: seq1 - 1, at: now})
	m = res.(Model)
	if e.frameIdx != 0 {
		t.Fatalf("stale animTickMsg should not advance frame, got %d", e.frameIdx)
	}

	// Valid animTickMsg advances exactly once (0 -> 1) despite two visible spans.
	res, _ = m.Update(animTickMsg{seq: seq1, at: now})
	m = res.(Model)
	if e.frameIdx != 1 {
		t.Fatalf("frameIdx = %d, want 1", e.frameIdx)
	}
	render1 := m.render()
	if render1 == render0 || !strings.Contains(render1, "20;220;40") {
		t.Fatalf("frame 1 should render green half-blocks distinct from frame 0")
	}

	// Advance 1 -> 2 -> 0 (wrap around).
	now = now.Add(100 * time.Millisecond)
	res, _ = m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
	m = res.(Model)
	if e.frameIdx != 2 {
		t.Fatalf("frameIdx = %d, want 2", e.frameIdx)
	}
	if !strings.Contains(m.render(), "20;60;240") {
		t.Fatalf("frame 2 should render blue half-blocks")
	}
	if len(e.blocks) != 3 {
		t.Fatalf("expected 3 cached frame sizes in e.blocks, got %d", len(e.blocks))
	}
	now = now.Add(100 * time.Millisecond)
	res, _ = m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
	m = res.(Model)
	if e.frameIdx != 0 {
		t.Fatalf("frameIdx after wrap = %d, want 0", e.frameIdx)
	}

	// Opening command palette hides chat -> cancels timer and pauses animation.
	prevSeq := m.gfx.animSeq
	m, _ = m.openPalette()
	_ = m.afterUpdate()
	if m.gfx.animScheduled || m.gfx.animSeq == prevSeq {
		t.Fatalf("opening palette must stop animation timer and bump seq: scheduled=%v seq=%d", m.gfx.animScheduled, m.gfx.animSeq)
	}
	now = now.Add(200 * time.Millisecond)
	res, _ = m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
	m = res.(Model)
	if e.frameIdx != 0 || m.gfx.animScheduled {
		t.Fatalf("animation must stay paused behind palette: frameIdx=%d scheduled=%v", e.frameIdx, m.gfx.animScheduled)
	}
	m.pal = nil

	// Closing palette resumes animation.
	_ = m.afterUpdate()
	if !m.gfx.animScheduled {
		t.Fatal("closing palette should resume animation timer")
	}

	// Scrolling the GIF off-screen pauses animation cleanly.
	for i := 0; i < 40; i++ {
		st.msgs = append(st.msgs, meta.Message{
			ID:         fmt.Sprintf("pad-%d", i),
			SenderID:   2,
			SenderName: "Mẹ",
			Text:       fmt.Sprintf("padding message %d", i),
			Time:       ts("2026-12-04 10:02").Add(time.Duration(i) * time.Second),
		})
	}
	st.offset = 0 // newest padding messages are at the bottom, pushing GIF off top of viewport
	if len(m.visibleMedia()) != 0 {
		t.Fatalf("expected GIF to be scrolled off-screen, got %d visible spans", len(m.visibleMedia()))
	}
	_ = m.afterUpdate()
	if m.gfx.animScheduled {
		t.Fatal("off-screen GIF must stop animation timer")
	}
	now = now.Add(200 * time.Millisecond)
	res, _ = m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
	m = res.(Model)
	if e.frameIdx != 0 {
		t.Fatalf("off-screen GIF must not advance, got frameIdx=%d", e.frameIdx)
	}
}

func TestInlineGIFAnimationKittyAndSixel(t *testing.T) {
	t.Run("kitty distinct frame IDs and no flicker", func(t *testing.T) {
		m := testModel(100, 30, termimg.ModeKitty)
		now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
		m.gfx.nowFn = func() time.Time { return now }

		ch := m.chats[0]
		m.openID = ch.ID
		staticMD := meta.Media{FileName: "pic.png", Kind: meta.MediaImage, MimeType: "image/png", Width: 100, Height: 100}
		gifMD := meta.Media{FileName: "anim.gif", Kind: meta.MediaGIF, MimeType: "image/gif", Width: 64, Height: 64}
		st := m.state(ch.ID)
		st.loaded = true
		st.msgs = []meta.Message{
			{ID: "m1", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{staticMD}, Time: ts("2026-12-04 10:00")},
			{ID: "m2", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{gifMD}, Time: ts("2026-12-04 10:01")},
		}

		se := m.gfx.entry(mediaKey(staticMD))
		se.state = mediaReady
		se.img = testImg(100, 100)

		frames := testAnimFrames(64, 64, 100*time.Millisecond)
		m, _ = m.handleMediaReady(mediaReadyMsg{key: mediaKey(gifMD), path: "/tmp/anim.gif", img: frames[0].Image, frames: frames})
		ge := m.gfx.entry(mediaKey(gifMD))

		// Initial layout sync places static photo (p=1) and GIF frame 0 (p=2).
		primeKittyEncodes(&m)
		_ = m.afterUpdate()
		syncCmd := m.syncGraphics(m.gfx.seq)
		if syncCmd == nil {
			t.Fatal("initial syncGraphics returned nil")
		}
		raw0 := fmt.Sprint(syncCmd())
		if !strings.Contains(raw0, termimg.KittyClear) {
			t.Fatalf("initial sync missing KittyClear: %q", raw0)
		}
		idFrame0 := ge.kittyIDs[0]
		if idFrame0 == 0 || se.kitty == 0 || idFrame0 == se.kitty {
			t.Fatalf("unexpected initial kitty IDs: static=%d frame0=%d", se.kitty, idFrame0)
		}
		if !strings.Contains(raw0, fmt.Sprintf("a=p,i=%d,p=2,", idFrame0)) {
			t.Fatalf("initial sync should place frame 0 at p=2: %q", raw0)
		}

		// Tick to frame 1: must transmit new distinct ID and place at same p=2 without KittyClear.
		now = now.Add(100 * time.Millisecond)
		res, cmd := m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
		m = res.(Model)
		if ge.frameIdx != 1 {
			t.Fatalf("frameIdx = %d, want 1", ge.frameIdx)
		}
		idFrame1 := ge.kittyIDs[1]
		if idFrame1 == 0 || idFrame1 == idFrame0 {
			t.Fatalf("frame 1 must have distinct kitty ID from frame 0: f0=%d f1=%d", idFrame0, idFrame1)
		}
		var tickRaw strings.Builder
		for _, msg := range collectImmediateMsgs(cmd) {
			if rm, ok := msg.(tea.RawMsg); ok {
				if s := fmt.Sprint(rm.Msg); strings.Contains(s, "\x1b_G") {
					tickRaw.WriteString(s)
				}
			}
		}
		got1 := tickRaw.String()
		if got1 == "" {
			t.Fatal("expected immediate kitty frame swap escape sequence on animTickMsg")
		}
		if strings.Contains(got1, termimg.KittyClear) {
			t.Fatalf("frame swap must not emit KittyClear (would flicker static photo): %q", got1)
		}
		if !strings.Contains(got1, fmt.Sprintf("a=t,f=100,t=d,i=%d,", idFrame1)) {
			t.Fatalf("frame 1 should transmit under distinct ID %d: %q", idFrame1, got1)
		}
		if !strings.Contains(got1, fmt.Sprintf("a=p,i=%d,p=2,", idFrame1)) {
			t.Fatalf("frame 1 should place at same placement p=2: %q", got1)
		}
		if !strings.Contains(got1, fmt.Sprintf("a=d,d=i,i=%d,p=2,", idFrame0)) {
			t.Fatalf("frame 1 swap should delete old frame placement (i=%d,p=2): %q", idFrame0, got1)
		}
		if strings.Contains(got1, "p=1,") {
			t.Fatalf("unchanged static photo p=1 should not be touched on GIF frame tick: %q", got1)
		}

		// Tick through frame 2 and wrap back to frame 0: frame 0 must NOT re-transmit.
		primeKittyEncodes(&m)
		now = now.Add(100 * time.Millisecond)
		res, _ = m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
		m = res.(Model)
		idFrame2 := ge.kittyIDs[2]
		if idFrame2 == 0 || idFrame2 == idFrame1 || idFrame2 == idFrame0 {
			t.Fatalf("frame 2 must have unique kitty ID: %v", ge.kittyIDs)
		}

		now = now.Add(100 * time.Millisecond)
		res, cmd = m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
		m = res.(Model)
		if ge.frameIdx != 0 {
			t.Fatalf("expected wrap to frame 0, got %d", ge.frameIdx)
		}
		var wrapRaw strings.Builder
		for _, msg := range collectImmediateMsgs(cmd) {
			if rm, ok := msg.(tea.RawMsg); ok {
				if s := fmt.Sprint(rm.Msg); strings.Contains(s, "\x1b_G") {
					wrapRaw.WriteString(s)
				}
			}
		}
		if strings.Contains(wrapRaw.String(), "a=t,") {
			t.Fatalf("cached frame 0 should not re-transmit on second loop: %q", wrapRaw.String())
		}
		if !strings.Contains(wrapRaw.String(), fmt.Sprintf("a=p,i=%d,p=2,", idFrame0)) {
			t.Fatalf("wrap to frame 0 should place i=%d at p=2: %q", idFrame0, wrapRaw.String())
		}

		// Opening an overlay clears Kitty placements cleanly and pauses animation.
		m, _ = m.openPalette()
		_ = m.afterUpdate()
		clearRaw := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
		if !strings.Contains(clearRaw, termimg.KittyClear) || strings.Contains(clearRaw, "a=p,") {
			t.Fatalf("overlay should emit pure KittyClear: %q", clearRaw)
		}
		if m.gfx.animScheduled {
			t.Fatal("overlay must stop animation timer")
		}
	})

	t.Run("sixel frame cache and in-place update", func(t *testing.T) {
		m := testModel(100, 30, termimg.ModeSixel)
		now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
		m.gfx.nowFn = func() time.Time { return now }

		ch := m.chats[0]
		m.openID = ch.ID
		gifMD := meta.Media{FileName: "anim.gif", Kind: meta.MediaGIF, MimeType: "image/gif", Width: 64, Height: 64}
		st := m.state(ch.ID)
		st.loaded = true
		st.msgs = []meta.Message{
			{ID: "m1", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{gifMD}, Time: ts("2026-12-04 10:00")},
		}
		frames := testAnimFrames(64, 64, 100*time.Millisecond)
		m, _ = m.handleMediaReady(mediaReadyMsg{key: mediaKey(gifMD), path: "/tmp/anim.gif", img: frames[0].Image, frames: frames})
		ge := m.gfx.entry(mediaKey(gifMD))

		places := m.placements(m.visibleMedia())
		if len(places) != 1 {
			t.Fatalf("want 1 placement, got %d", len(places))
		}
		p := places[0]
		// Pre-populate frame 0 and frame 1 sixels via sixelCmd.
		for _, f := range []int{0, 1} {
			c := m.sixelCmd(p, f)
			if c == nil {
				t.Fatalf("sixelCmd for frame %d returned nil", f)
			}
			res, _ := m.update(c())
			m = res.(Model)
		}
		if ge.sixel[[3]int{0, p.cols, p.rows}] == "" || ge.sixel[[3]int{1, p.cols, p.rows}] == "" {
			t.Fatal("sixel frames 0 and 1 should be cached by [frameIdx, cols, rows]")
		}

		// Initial sync draws frame 0.
		_ = m.afterUpdate()
		raw0 := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
		if !strings.Contains(raw0, "\x1bP0;1;0q") {
			t.Fatalf("initial sixel sync missing sixel payload: %q", raw0)
		}

		// Tick to frame 1 updates sixel in place without triggering ClearScreen.
		now = now.Add(100 * time.Millisecond)
		res, cmd := m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
		m = res.(Model)
		if ge.frameIdx != 1 {
			t.Fatalf("frameIdx = %d, want 1", ge.frameIdx)
		}
		foundSixel := false
		for _, msg := range collectImmediateMsgs(cmd) {
			if strings.Contains(fmt.Sprint(msg), "\x1bP0;1;0q") {
				foundSixel = true
			}
		}
		if !foundSixel {
			t.Fatal("expected in-place sixel draw on animTickMsg")
		}
	})
}

func TestViewerGIFAnimationAndSpacePause(t *testing.T) {
	m := testModel(100, 30, termimg.ModeBlocks)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	m.gfx.nowFn = func() time.Time { return now }

	ch := m.chats[0]
	m.openID = ch.ID
	gifMD := meta.Media{FileName: "dance.gif", Kind: meta.MediaGIF, MimeType: "image/gif", Width: 64, Height: 64}
	key := mediaKey(gifMD)
	frames := testAnimFrames(64, 64, 100*time.Millisecond)
	m, _ = m.handleMediaReady(mediaReadyMsg{key: key, path: "/tmp/dance.gif", img: frames[0].Image, frames: frames, then: "view"})
	e := m.gfx.entry(key)

	if m.viewer != key || m.viewerPaused {
		t.Fatalf("viewer should open playing: viewer=%q paused=%v", m.viewer, m.viewerPaused)
	}
	v0 := m.render()
	plain0 := ansi.Strip(v0)
	if !strings.Contains(plain0, "GIF") || !strings.Contains(plain0, "Space pause") {
		t.Fatalf("animated viewer header missing GIF/Space indicator:\n%s", strings.Split(plain0, "\n")[1])
	}
	if !strings.Contains(v0, "240;20;20") {
		t.Fatal("viewer frame 0 should render red half-blocks")
	}

	// Schedule and advance frame 0 -> 1.
	_ = m.afterUpdate()
	if !m.gfx.animScheduled {
		t.Fatal("viewer should schedule animation timer")
	}
	now = now.Add(100 * time.Millisecond)
	res, _ := m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
	m = res.(Model)
	if e.frameIdx != 1 {
		t.Fatalf("viewer frameIdx = %d, want 1", e.frameIdx)
	}
	v1 := m.render()
	if v1 == v0 || !strings.Contains(v1, "20;220;40") {
		t.Fatal("viewer frame 1 should update rendered half-blocks to green")
	}

	// Space pauses viewer animation and stops timer.
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	m = res.(Model)
	if !m.viewerPaused || m.gfx.animScheduled {
		t.Fatalf("Space should pause viewer and cancel timer: paused=%v scheduled=%v", m.viewerPaused, m.gfx.animScheduled)
	}
	if plain := ansi.Strip(m.render()); !strings.Contains(plain, "(paused)") || !strings.Contains(plain, "Space play") {
		t.Fatalf("paused viewer header missing paused indicator")
	}
	now = now.Add(200 * time.Millisecond)
	res, _ = m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
	m = res.(Model)
	if e.frameIdx != 1 {
		t.Fatalf("paused viewer must not advance frame, got %d", e.frameIdx)
	}

	// Space resumes viewer animation.
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	m = res.(Model)
	if m.viewerPaused || !m.gfx.animScheduled {
		t.Fatalf("second Space should resume viewer: paused=%v scheduled=%v", m.viewerPaused, m.gfx.animScheduled)
	}
	now = now.Add(100 * time.Millisecond)
	res, _ = m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
	m = res.(Model)
	if e.frameIdx != 2 {
		t.Fatalf("resumed viewer frameIdx = %d, want 2", e.frameIdx)
	}

	// Kitty mode also animates centered viewer placement with distinct frame IDs.
	m.gfx.caps.Mode = termimg.ModeKitty
	m.gfx.sig, m.gfx.layoutSig, m.gfx.placedIDs, m.gfx.dirty = "", "", nil, true
	primeKittyEncodes(&m)
	_ = m.afterUpdate()
	rawInit := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
	if !strings.Contains(rawInit, fmt.Sprintf("a=p,i=%d,p=1,", e.kittyIDs[2])) {
		t.Fatalf("viewer kitty initial placement missing frame 2: %q", rawInit)
	}
	now = now.Add(100 * time.Millisecond)
	res, cmd := m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
	m = res.(Model)
	if e.frameIdx != 0 {
		t.Fatalf("viewer kitty frameIdx = %d, want 0", e.frameIdx)
	}
	foundSwap := false
	for _, msg := range collectImmediateMsgs(cmd) {
		if rm, ok := msg.(tea.RawMsg); ok && strings.Contains(fmt.Sprint(rm.Msg), fmt.Sprintf("a=p,i=%d,p=1,", e.kittyIDs[0])) {
			foundSwap = true
		}
	}
	if !foundSwap {
		t.Fatal("viewer kitty tick should swap to frame 0 at p=1")
	}

	// Esc closes viewer and resets pause state.
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = res.(Model)
	if m.viewer != "" || m.viewerPaused {
		t.Fatalf("Esc should close viewer: viewer=%q paused=%v", m.viewer, m.viewerPaused)
	}
}

func TestGifSearchAnimatedPreviewAndCleanStop(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv(giphy.EnvAPIKey, "")

	stillPNG := tinyPNG(t)
	animGIF1 := makeTestAnimGIF(t, 24, 16, []color.RGBA{
		{R: 250, G: 10, B: 10, A: 255},
		{R: 10, G: 240, B: 20, A: 255},
		{R: 10, G: 30, B: 250, A: 255},
	}, []int{10, 10, 10})
	animGIF2 := makeTestAnimGIF(t, 24, 16, []color.RGBA{
		{R: 240, G: 220, B: 10, A: 255},
		{R: 200, G: 20, B: 220, A: 255},
	}, []int{10, 10})

	var stillHits, animHits atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/media/still-1.png", "/media/still-2.png", "/media/still-3.png":
			stillHits.Add(1)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(stillPNG)
		case "/media/anim-1.gif":
			animHits.Add(1)
			w.Header().Set("Content-Type", "image/gif")
			_, _ = w.Write(animGIF1)
		case "/media/anim-2.gif":
			animHits.Add(1)
			w.Header().Set("Content-Type", "image/gif")
			_, _ = w.Write(animGIF2)
		case "/media/anim-broken.gif":
			http.NotFound(w, r)
		case "/v1/gifs/trending":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{
						"id":    "g1",
						"title": "First Animated",
						"url":   "https://giphy.com/gifs/g1",
						"images": map[string]any{
							"fixed_width_still": map[string]any{"url": srv.URL + "/media/still-1.png", "width": "200", "height": "150"},
							"fixed_width_small": map[string]any{"url": srv.URL + "/media/anim-1.gif", "width": "100", "height": "75", "size": "12000"},
							"original":          map[string]any{"url": srv.URL + "/media/anim-1.gif", "width": "320", "height": "240", "size": "120000"},
						},
					},
					{
						"id":    "g2",
						"title": "Second Animated",
						"url":   "https://giphy.com/gifs/g2",
						"images": map[string]any{
							"fixed_width_still": map[string]any{"url": srv.URL + "/media/still-2.png", "width": "200", "height": "150"},
							"fixed_width_small": map[string]any{"url": srv.URL + "/media/anim-2.gif", "width": "100", "height": "75", "size": "12000"},
							"original":          map[string]any{"url": srv.URL + "/media/anim-2.gif", "width": "320", "height": "240", "size": "120000"},
						},
					},
					{
						"id":    "g3",
						"title": "Still Fallback",
						"url":   "https://giphy.com/gifs/g3",
						"images": map[string]any{
							"fixed_width_still": map[string]any{"url": srv.URL + "/media/still-3.png", "width": "200", "height": "150"},
							"fixed_width_small": map[string]any{"url": srv.URL + "/media/anim-broken.gif", "width": "100", "height": "75", "size": "12000"},
							"original":          map[string]any{"url": srv.URL + "/media/anim-broken.gif", "width": "320", "height": "240", "size": "120000"},
						},
					},
				},
				"pagination": map[string]any{"total_count": 3, "count": 3, "offset": 0},
				"meta":       map[string]any{"status": 200, "msg": "OK"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	m := testModel(100, 30, termimg.ModeBlocks)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	m.gfx.nowFn = func() time.Time { return now }
	m.openID = m.chats[0].ID
	m.giphy = &giphy.Client{
		APIKey:         "test-key",
		BaseURL:        srv.URL + "/v1",
		OEmbedURL:      srv.URL + "/services/oembed",
		HTTPClient:     srv.Client(),
		DownloadClient: srv.Client(),
	}

	// Open GIPHY popup and load trending results.
	res, cmd := m.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	m = res.(Model)
	var pCmd tea.Cmd
	for _, msg := range collectImmediateMsgs(cmd) {
		if gr, ok := msg.(gifResultsMsg); ok {
			var r tea.Model
			r, pCmd = m.Update(gr)
			m = r.(Model)
		}
	}
	if len(m.gif.items) != 3 || m.gif.items[0].AnimPreviewURL == "" {
		t.Fatalf("expected 3 items with AnimPreviewURL, got %+v", m.gif.items)
	}

	// Collect both fast static preview and animated preview messages.
	var stillMsg gifPreviewMsg
	var animMsg gifAnimPreviewMsg
	var gotStill, gotAnim bool
	for _, msg := range collectImmediateMsgs(pCmd) {
		switch v := msg.(type) {
		case gifPreviewMsg:
			stillMsg, gotStill = v, true
		case gifAnimPreviewMsg:
			animMsg, gotAnim = v, true
		}
	}
	if !gotStill || !gotAnim {
		t.Fatalf("expected both still and anim preview commands: gotStill=%v gotAnim=%v", gotStill, gotAnim)
	}
	if stillHits.Load() < 1 || animHits.Load() < 1 {
		t.Fatalf("expected mock server hits for both still and anim: still=%d anim=%d", stillHits.Load(), animHits.Load())
	}

	// 1. Static still arrives first: preview renders immediately without waiting for anim.
	res, _ = m.Update(stillMsg)
	m = res.(Model)
	stillOut := m.render()
	if !strings.Contains(stillOut, "▀") {
		t.Fatal("static preview should render half-blocks immediately")
	}
	if m.gfx.animScheduled {
		t.Fatal("static PNG preview should not start animation timer yet")
	}

	// 2. Animated preview arrives: upgrades preview to multi-frame and starts animation timer!
	res, _ = m.Update(animMsg)
	m = res.(Model)
	ae1 := m.gifActivePreview(m.gif.items[0])
	if ae1 == nil || !ae1.animated() || len(ae1.frames) != 3 {
		t.Fatalf("expected 3-frame animated preview for item 0, got %+v", ae1)
	}
	if !m.gfx.animScheduled {
		t.Fatal("animated GIPHY preview should schedule animation timer")
	}
	popupFrame0 := m.render()
	if !strings.Contains(popupFrame0, "250;10;10") {
		t.Fatal("popup frame 0 should render red frame")
	}

	// Advance frame 0 -> 1 inside popup preview.
	now = now.Add(100 * time.Millisecond)
	res, _ = m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
	m = res.(Model)
	if ae1.frameIdx != 1 {
		t.Fatalf("popup preview frameIdx = %d, want 1", ae1.frameIdx)
	}
	popupFrame1 := m.render()
	if popupFrame1 == popupFrame0 || !strings.Contains(popupFrame1, "10;240;20") {
		t.Fatal("popup frame 1 should update preview to green frame")
	}

	// 3. Move selection down to item 1 -> bumps previewSeq, discards stale anim msg, stops item 0 animation.
	oldPreviewSeq := m.gif.previewSeq
	res, moveCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m = res.(Model)
	if m.gif.sel != 1 || m.gif.previewSeq <= oldPreviewSeq {
		t.Fatalf("moving selection should bump previewSeq: sel=%d seq %d -> %d", m.gif.sel, oldPreviewSeq, m.gif.previewSeq)
	}
	// Stale anim message for old previewSeq must be ignored.
	staleEntry := newMediaEntry()
	staleEntry.img = testImg(10, 10)
	res, _ = m.Update(gifAnimPreviewMsg{seq: oldPreviewSeq, key: gifAnimPreviewKey(m.gif.items[1]), e: staleEntry})
	m = res.(Model)
	if m.gfx.previews[gifAnimPreviewKey(m.gif.items[1])] != nil {
		t.Fatal("stale gifAnimPreviewMsg should be discarded")
	}
	// Deliver real item 1 preview messages.
	for _, msg := range collectImmediateMsgs(moveCmd) {
		switch v := msg.(type) {
		case gifPreviewMsg:
			res, _ = m.Update(v)
			m = res.(Model)
		case gifAnimPreviewMsg:
			res, _ = m.Update(v)
			m = res.(Model)
		}
	}
	ae2 := m.gifActivePreview(m.gif.items[1])
	if ae2 == nil || !ae2.animated() || len(ae2.frames) != 2 {
		t.Fatalf("expected 2-frame animated preview for item 1, got %+v", ae2)
	}
	// Tick advances item 1, NOT old item 0.
	now = now.Add(100 * time.Millisecond)
	res, _ = m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
	m = res.(Model)
	if ae2.frameIdx != 1 {
		t.Fatalf("item 1 frameIdx = %d, want 1", ae2.frameIdx)
	}
	if ae1.frameIdx != 1 {
		t.Fatalf("deselected item 0 should stay paused at frame 1, got %d", ae1.frameIdx)
	}

	// 4. Move to item 2 whose AnimPreviewURL returns 404 -> cleanly falls back to static PreviewURL.
	res, moveCmd = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m = res.(Model)
	for _, msg := range collectImmediateMsgs(moveCmd) {
		switch v := msg.(type) {
		case gifPreviewMsg:
			res, _ = m.Update(v)
			m = res.(Model)
		case gifAnimPreviewMsg:
			res, _ = m.Update(v)
			m = res.(Model)
		}
	}
	fallbackOut := m.render()
	if strings.Contains(ansi.Strip(fallbackOut), "can't preview") || !strings.Contains(fallbackOut, "▀") {
		t.Fatal("failed anim preview should fall back cleanly to static still preview")
	}

	// Move back to item 1 (cached animated preview) so timer is active, then press Esc.
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	m = res.(Model)
	if !m.gfx.animScheduled {
		t.Fatal("returning to cached animated item 1 should restart animation timer")
	}

	// 5. Esc closes popup and cleanly stops animation timer.
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = res.(Model)
	if m.gif != nil {
		t.Fatal("Esc should close GIPHY popup")
	}
	if m.gfx.animScheduled {
		t.Fatal("closing GIPHY popup with no chat GIFs must stop animation timer")
	}
	beforeCloseIdx := ae2.frameIdx
	now = now.Add(200 * time.Millisecond)
	res, _ = m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
	m = res.(Model)
	if ae2.frameIdx != beforeCloseIdx || m.gfx.animScheduled {
		t.Fatalf("closed GIPHY popup preview must not advance: idx %d -> %d scheduled=%v", beforeCloseIdx, ae2.frameIdx, m.gfx.animScheduled)
	}
}

func TestGifSearchCancelsInFlightAnimDownloadOnMoveAndEsc(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv(giphy.EnvAPIKey, "")

	reqStarted := make(chan struct{}, 2)
	reqCanceled := make(chan struct{}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/media/slow-anim.gif" {
			reqStarted <- struct{}{}
			<-r.Context().Done()
			reqCanceled <- struct{}{}
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	m := testModel(100, 30, termimg.ModeBlocks)
	m.openID = m.chats[0].ID
	m.giphy = &giphy.Client{
		APIKey:         "test-key",
		BaseURL:        srv.URL + "/v1",
		HTTPClient:     srv.Client(),
		DownloadClient: srv.Client(),
	}
	m, _ = m.openGifSearch()
	m.gif.loading = false
	m.gif.items = []giphy.GIF{
		{ID: "slow", Title: "Slow GIF", AnimPreviewURL: srv.URL + "/media/slow-anim.gif"},
		{ID: "next", Title: "Next GIF"},
	}

	// Start in-flight animated preview download for item 0.
	animCmd := m.gifPreviewCmd()
	if animCmd == nil || !m.gif.animLoading {
		t.Fatal("expected in-flight anim download for item 0")
	}
	done := make(chan tea.Msg, 1)
	go func() {
		msgs := collectImmediateMsgs(animCmd)
		if len(msgs) > 0 {
			done <- msgs[0]
		} else {
			done <- nil
		}
	}()

	select {
	case <-reqStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow animated preview request to start")
	}

	// Moving selection cancels the in-flight HTTP request cleanly.
	res, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m = res.(Model)
	select {
	case <-reqCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("moving selection did not cancel in-flight animated preview download")
	}
	msg := <-done
	if gam, ok := msg.(gifAnimPreviewMsg); !ok || !gam.canceled {
		t.Fatalf("expected canceled gifAnimPreviewMsg, got %#v", msg)
	}
	// Delivering the canceled result must NOT poison the preview cache.
	res, _ = m.Update(msg)
	m = res.(Model)
	if m.gfx.previews[gifAnimPreviewKey(m.gif.items[0])] != nil {
		t.Fatal("canceled anim preview must not be cached as failed")
	}

	// Moving back to item 0 can start a fresh download, and Esc cancels it cleanly too.
	res, backCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	m = res.(Model)
	done2 := make(chan tea.Msg, 1)
	go func() {
		msgs := collectImmediateMsgs(backCmd)
		for _, mm := range msgs {
			if gam, ok := mm.(gifAnimPreviewMsg); ok {
				done2 <- gam
				return
			}
		}
		done2 <- nil
	}()
	select {
	case <-reqStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for retry animated preview request")
	}
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = res.(Model)
	select {
	case <-reqCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("Esc did not cancel in-flight animated preview download")
	}
	if gam, ok := (<-done2).(gifAnimPreviewMsg); !ok || !gam.canceled {
		t.Fatalf("expected canceled gifAnimPreviewMsg on Esc, got %#v", gam)
	}
}

func TestPickerPopupKittySixelAndAnimatedGIF(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	dir := t.TempDir()
	// 1. Static photo (landscape 96x64).
	var photoBuf bytes.Buffer
	if err := png.Encode(&photoBuf, testImg(96, 64)); err != nil {
		t.Fatal(err)
	}
	photoPath := filepath.Join(dir, "a-photo.png")
	if err := os.WriteFile(photoPath, photoBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Multi-frame animated GIF (portrait 48x72, 3 frames).
	gifBytes := makeTestAnimGIF(t, 48, 72, []color.RGBA{
		{R: 250, G: 20, B: 20, A: 255},
		{R: 20, G: 240, B: 30, A: 255},
		{R: 20, G: 40, B: 250, A: 255},
	}, []int{10, 10, 10})
	gifPath := filepath.Join(dir, "b-party.gif")
	if err := os.WriteFile(gifPath, gifBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Video clip + extracted poster PNG (128x72).
	vidPath := filepath.Join(dir, "c-clip.mp4")
	if err := os.WriteFile(vidPath, []byte("fake-mp4-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	posterPath := filepath.Join(t.TempDir(), "poster.png")
	var posterBuf bytes.Buffer
	if err := png.Encode(&posterBuf, testImg(128, 72)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(posterPath, posterBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, sz := range [][2]int{{80, 24}, {130, 40}} {
		t.Run(fmt.Sprintf("%dx%d", sz[0], sz[1]), func(t *testing.T) {
			w, h := sz[0], sz[1]
			now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
			m := testModel(w, h, termimg.ModeKitty)
			m.gfx.nowFn = func() time.Time { return now }
			m.videoHooks = &videoHooks{
				probe: func(ctx context.Context, path string) (media.VideoInfo, error) {
					return media.VideoInfo{Width: 1920, Height: 1080, Duration: 65 * time.Second}, nil
				},
				extractPoster: func(ctx context.Context, videoPath, cacheDir, cacheKey string) (string, error) {
					return posterPath, nil
				},
			}

			ch := m.chats[0]
			m.openID = ch.ID
			bgMD := meta.Media{FileName: "bg.png", Kind: meta.MediaImage, MimeType: "image/png", Width: 80, Height: 80}
			st := m.state(ch.ID)
			st.loaded = true
			st.msgs = []meta.Message{{ID: "m1", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{bgMD}, Time: ts("2026-12-04 10:00")}}
			bgEntry := m.gfx.entry(mediaKey(bgMD))
			bgEntry.state = mediaReady
			bgEntry.img = testImg(80, 80)
			primeKittyEncodes(&m)
			_ = m.afterUpdate()
			_ = m.syncGraphics(m.gfx.seq)

			m.lastDir[pickPhoto] = dir
			m.lastDir[pickGIF] = dir
			m.lastDir[pickVideo] = dir

			// --- A. pickPhoto in ModeKitty & ModeSixel ---
			var openCmd tea.Cmd
			m, openCmd = m.openPicker(pickPhoto)
			for _, msg := range collectImmediateMsgs(openCmd) {
				if pm, ok := msg.(previewMsg); ok {
					res, _ := m.Update(pm)
					m = res.(Model)
				}
			}
			if m.picker.currentPath() != photoPath {
				t.Fatalf("expected highlighted photo %q, got %q", photoPath, m.picker.currentPath())
			}

			px, py, pw, ph, _, _, _, showPrev := m.pickerBoxGeometry()
			if !showPrev {
				t.Fatal("expected picker showPreview=true")
			}
			mBlocks := m
			mBlocksGfx := *m.gfx
			mBlocksGfx.caps.Mode = termimg.ModeBlocks
			mBlocks.gfx = &mBlocksGfx
			wantRow, wantCol, wantCols, wantRows := findPopupBlockRect(t, mBlocks.render(), px, py, pw, ph)

			places := m.placements(m.visibleMedia())
			if len(places) != 1 || places[0].key != photoPath {
				t.Fatalf("pickPhoto placements = %+v", places)
			}
			p := places[0]
			if p.row != wantRow || p.col != wantCol || p.cols != wantCols || p.rows != wantRows {
				t.Fatalf("pickPhoto placement (%d,%d %dx%d) != HalfBlocks rect (%d,%d %dx%d)",
					p.row, p.col, p.cols, p.rows, wantRow, wantCol, wantCols, wantRows)
			}
			photoLines := strings.Split(m.render(), "\n")
			for r1 := p.row; r1 < p.row+p.rows; r1++ {
				if got := cellSlice(ansi.Strip(photoLines[r1-1]), p.col, p.cols); got != strings.Repeat(" ", p.cols) {
					t.Fatalf("pickPhoto row %d not blank: %q", r1, got)
				}
			}
			belowPhoto := ansi.Strip(strings.Join(photoLines[p.row+p.rows:], "\n"))
			if !strings.Contains(belowPhoto, "a-photo.png") || !strings.Contains(belowPhoto, "96×64") {
				t.Fatalf("pickPhoto metadata missing below image:\n%s", belowPhoto)
			}
			photoEntry := m.gfx.previews[photoPath]
			primeKittyEncodes(&m)
			_ = m.afterUpdate()
			rawPhoto := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
			if !strings.Contains(rawPhoto, termimg.KittyPlace(photoEntry.kitty, 1, p.row, p.col, p.cols, p.rows)) {
				t.Fatalf("pickPhoto KittyPlace mismatch: %q", rawPhoto)
			}
			if strings.Contains(rawPhoto, fmt.Sprintf("i=%d,", bgEntry.kitty)) {
				t.Fatal("background chat image leaked while pickPhoto popup open")
			}

			// --- B. pickGIF multi-frame animation in ModeKitty, ModeSixel, and ModeBlocks ---
			m, openCmd = m.openPicker(pickGIF)
			for _, msg := range collectImmediateMsgs(openCmd) {
				if pm, ok := msg.(previewMsg); ok {
					res, _ := m.Update(pm)
					m = res.(Model)
				}
			}
			gifEntry := m.gfx.previews[gifPath]
			if gifEntry == nil || !gifEntry.animated() || len(gifEntry.frames) != 3 {
				t.Fatalf("pickGIF should decode 3-frame animated GIF: %+v", gifEntry)
			}
			if !m.gfx.animScheduled {
				t.Fatal("pickGIF should schedule animation timer for multi-frame .gif")
			}

			mBlocks = m
			mBlocksGfx = *m.gfx
			mBlocksGfx.caps.Mode = termimg.ModeBlocks
			mBlocks.gfx = &mBlocksGfx
			blocksFrame0 := mBlocks.render()
			if !strings.Contains(blocksFrame0, "250;20;20") {
				t.Fatal("pickGIF ModeBlocks frame 0 should render red half-blocks")
			}
			gRow, gCol, gCols, gRows := findPopupBlockRect(t, blocksFrame0, px, py, pw, ph)

			gPlaces := m.placements(m.visibleMedia())
			if len(gPlaces) != 1 || gPlaces[0].row != gRow || gPlaces[0].col != gCol || gPlaces[0].cols != gCols || gPlaces[0].rows != gRows {
				t.Fatalf("pickGIF placement %+v != (%d,%d %dx%d)", gPlaces, gRow, gCol, gCols, gRows)
			}
			primeKittyEncodes(&m)
			_ = m.afterUpdate()
			rawGIF0 := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
			gid0 := gifEntry.kittyIDs[0]
			if gid0 == 0 || !strings.Contains(rawGIF0, termimg.KittyPlace(gid0, 1, gRow, gCol, gCols, gRows)) {
				t.Fatalf("pickGIF frame 0 KittyPlace mismatch: %q", rawGIF0)
			}

			// Tick frame 0 -> frame 1 in ModeKitty: swaps in place without KittyClear.
			now = now.Add(120 * time.Millisecond)
			res, tickCmd := m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
			m = res.(Model)
			if gifEntry.frameIdx != 1 {
				t.Fatalf("pickGIF frameIdx = %d, want 1", gifEntry.frameIdx)
			}
			gid1 := gifEntry.kittyIDs[1]
			var gifSwap strings.Builder
			for _, msg := range collectImmediateMsgs(tickCmd) {
				if rm, ok := msg.(tea.RawMsg); ok {
					if s := fmt.Sprint(rm.Msg); strings.Contains(s, "\x1b_G") {
						gifSwap.WriteString(s)
					}
				}
			}
			if strings.Contains(gifSwap.String(), termimg.KittyClear) || !strings.Contains(gifSwap.String(), termimg.KittyPlace(gid1, 1, gRow, gCol, gCols, gRows)) {
				t.Fatalf("pickGIF Kitty frame swap failed: %q", gifSwap.String())
			}

			// ModeBlocks also reflects advanced frame 1 (green).
			mBlocks = m
			mBlocksGfx = *m.gfx
			mBlocksGfx.caps.Mode = termimg.ModeBlocks
			mBlocks.gfx = &mBlocksGfx
			if !strings.Contains(mBlocks.render(), "20;240;30") {
				t.Fatal("pickGIF ModeBlocks frame 1 should render green half-blocks")
			}

			// Pressing Tab in pickGIF enters link/path typing mode, clearing placement and pausing timer.
			prevSeq := m.gfx.seq
			res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
			m = res.(Model)
			if !m.picker.typing || len(m.placements(m.visibleMedia())) != 0 || m.gfx.animScheduled || m.gfx.seq == prevSeq {
				t.Fatalf("Tab in pickGIF should enter typing mode, clear placement, and stop timer: typing=%v scheduled=%v", m.picker.typing, m.gfx.animScheduled)
			}
			if clearTyping := fmt.Sprint(m.syncGraphics(m.gfx.seq)()); !strings.Contains(clearTyping, termimg.KittyClear) || strings.Contains(clearTyping, "a=p,") {
				t.Fatalf("expected KittyClear on picker typing mode, got %q", clearTyping)
			}
			// Esc exits typing mode and restores animated GIF preview.
			res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
			m = res.(Model)
			if m.picker == nil || m.picker.typing || len(m.placements(m.visibleMedia())) != 1 || !m.gfx.animScheduled {
				t.Fatal("Esc from typing mode should restore pickGIF preview and animation timer")
			}

			// --- C. pickVideo poster preview in ModeKitty & ModeSixel ---
			m, openCmd = m.openPicker(pickVideo)
			for _, msg := range collectImmediateMsgs(openCmd) {
				if pm, ok := msg.(previewMsg); ok {
					res, _ = m.Update(pm)
					m = res.(Model)
				}
			}
			mBlocks = m
			mBlocksGfx = *m.gfx
			mBlocksGfx.caps.Mode = termimg.ModeBlocks
			mBlocks.gfx = &mBlocksGfx
			vRow, vCol, vCols, vRows := findPopupBlockRect(t, mBlocks.render(), px, py, pw, ph)

			vPlaces := m.placements(m.visibleMedia())
			if len(vPlaces) != 1 || vPlaces[0].key != vidPath || vPlaces[0].row != vRow || vPlaces[0].col != vCol || vPlaces[0].cols != vCols || vPlaces[0].rows != vRows {
				t.Fatalf("pickVideo placement %+v != (%d,%d %dx%d)", vPlaces, vRow, vCol, vCols, vRows)
			}
			vidLines := strings.Split(m.render(), "\n")
			belowVid := ansi.Strip(strings.Join(vidLines[vRow+vRows:], "\n"))
			for _, tok := range []string{"c-clip.mp4", "1920×1080", "1:05"} {
				if !strings.Contains(belowVid, tok) {
					t.Fatalf("pickVideo metadata %q missing below poster:\n%s", tok, belowVid)
				}
			}
			vidEntry := m.gfx.previews[vidPath]
			primeKittyEncodes(&m)
			_ = m.afterUpdate()
			rawVid := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
			if !strings.Contains(rawVid, termimg.KittyPlace(vidEntry.kitty, 1, vRow, vCol, vCols, vRows)) {
				t.Fatalf("pickVideo KittyPlace mismatch: %q", rawVid)
			}

			// Switch to ModeSixel for pickVideo and verify exact SixelAt coordinates.
			m.gfx.caps.Mode = termimg.ModeSixel
			m.gfx.sig, m.gfx.layoutSig, m.gfx.placedFrames, m.gfx.dirty = "", "", nil, true
			sc := m.sixelCmd(vPlaces[0], 0)
			if sc == nil {
				t.Fatal("pickVideo sixelCmd returned nil")
			}
			res, _ = m.Update(sc())
			m = res.(Model)
			sixelVid := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
			if !strings.Contains(sixelVid, fmt.Sprintf("\x1b7\x1b[%d;%dH\x1bP0;1;0q", vRow, vCol)) {
				t.Fatalf("pickVideo ModeSixel missing SixelAt(%d,%d)", vRow, vCol)
			}

			// Esc closes picker and restores background chat placement.
			m.gfx.caps.Mode = termimg.ModeKitty
			m.gfx.sig, m.gfx.layoutSig, m.gfx.placedIDs, m.gfx.dirty = "", "", nil, true
			_ = m.afterUpdate()
			_ = m.syncGraphics(m.gfx.seq)
			res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
			m = res.(Model)
			if m.picker != nil {
				t.Fatal("Esc should close pickVideo")
			}
			restoreVid := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
			if !strings.Contains(restoreVid, termimg.KittyClear) || !strings.Contains(restoreVid, fmt.Sprintf("i=%d,", bgEntry.kitty)) {
				t.Fatalf("closing picker should restore background chat placement, got %q", restoreVid)
			}
		})
	}
}
