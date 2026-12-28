package tui

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/termimg"
)

func TestRenderReactionsAndLiveEvent(t *testing.T) {
	msgs := []meta.Message{
		{
			ID:         "m1",
			ChatID:     1,
			SenderID:   2,
			SenderName: "Mẹ",
			Text:       "Dinner is ready",
			Time:       ts("2026-12-04 10:00"),
			Reactions: []meta.Reaction{
				{Emoji: "❤️", SenderID: 2, SenderName: "Mẹ"},
				{Emoji: "❤️", SenderID: 1, FromMe: true},
				{Emoji: "😂", SenderID: 3, SenderName: "An"},
			},
		},
	}
	layout := RenderMessagesLayout(msgs, 44, ts("2026-12-04 12:00"), DefaultStyles(), RenderOpts{Selected: 0})
	if len(layout.Reactions) != 2 {
		t.Fatalf("reaction spans = %+v, want 2", layout.Reactions)
	}
	for i, l := range layout.Lines {
		if w := ansi.StringWidth(l); w > 44 {
			t.Errorf("line %d width %d > 44: %q", i, w, ansi.Strip(l))
		}
	}
	joined := ansi.Strip(strings.Join(layout.Lines, "\n"))
	for _, want := range []string{"❤️ 2", "😂", "You", "An"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}

	// NO_COLOR mode wraps pills in brackets and fits width.
	t.Setenv("NO_COLOR", "1")
	monoLayout := RenderMessagesLayout(msgs, 44, ts("2026-12-04 12:00"), stylesFor(Themes[0]), RenderOpts{Selected: -1})
	monoJoined := ansi.Strip(strings.Join(monoLayout.Lines, "\n"))
	if !strings.Contains(monoJoined, "[❤️ 2]") {
		t.Fatalf("NO_COLOR pill missing brackets:\n%s", monoJoined)
	}

	// Live ReactionEvent updates in-place, and mergeMessages preserves Reactions & Links.
	m := testModel(100, 30, termimg.ModeBlocks)
	m.me = meta.Me{Name: "You", FBID: 1}
	m.openID = 1
	st := m.state(1)
	st.loaded = true
	st.msgs = []meta.Message{{ID: "m1", ChatID: 1, SenderID: 2, SenderName: "Mẹ", Text: "hi", Time: ts("2026-12-04 10:00")}}

	m.handleEvent(meta.ReactionEvent{ChatID: 1, MessageID: "m1", SenderID: 2, SenderName: "Mẹ", Emoji: "❤️", Time: ts("2026-12-04 10:01")})
	if len(st.msgs[0].Reactions) != 1 || st.msgs[0].Reactions[0].Emoji != "❤️" {
		t.Fatalf("ReactionEvent add failed: %+v", st.msgs[0].Reactions)
	}
	m.handleEvent(meta.ReactionEvent{ChatID: 1, MessageID: "m1", SenderID: 2, SenderName: "Mẹ", Emoji: "😂", Time: ts("2026-12-04 10:02")})
	if st.msgs[0].Reactions[0].Emoji != "😂" {
		t.Fatalf("ReactionEvent change failed: %+v", st.msgs[0].Reactions)
	}
	m.handleEvent(meta.ReactionEvent{ChatID: 1, MessageID: "m1", SenderID: 2, SenderName: "Mẹ", Emoji: "", Time: ts("2026-12-04 10:03")})
	if len(st.msgs[0].Reactions) != 0 {
		t.Fatalf("ReactionEvent remove failed: %+v", st.msgs[0].Reactions)
	}

	merged := mergeMessages(
		[]meta.Message{{ID: "x1", Text: "post", Links: []meta.LinkPreview{{URL: "https://example.com"}}}},
		[]meta.Message{{ID: "x1", Text: "post", Reactions: []meta.Reaction{{Emoji: "👍", SenderID: 9}}}},
	)
	if len(merged) != 1 || len(merged[0].Links) != 1 || len(merged[0].Reactions) != 1 {
		t.Fatalf("mergeMessages lost links or reactions: %+v", merged)
	}
}

func TestInteractiveReactionPickerAndRollback(t *testing.T) {
	m := testModel(100, 30, termimg.ModeKitty)
	m.me = meta.Me{Name: "You", FBID: 1}
	ch := m.chats[0]
	m.openID = ch.ID
	st := m.state(ch.ID)
	st.loaded = true
	md := meta.Media{FileName: "pic.png", Kind: meta.MediaImage, MimeType: "image/png", Width: 200, Height: 100}
	st.msgs = []meta.Message{
		{ID: "m1", ChatID: ch.ID, SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{md}, Time: ts("2026-12-04 10:00")},
	}
	e := m.gfx.entry(mediaKey(md))
	e.state = mediaReady
	e.img = testImg(200, 100)

	var calls []string
	var failNext error
	m.reactFn = func(_ context.Context, _ meta.Chat, msg meta.Message, emoji string) error {
		calls = append(calls, msg.ID+":"+emoji)
		return failNext
	}

	// Kitty placements active while no popup.
	if len(m.placements(m.visibleMedia())) == 0 {
		t.Fatal("expected kitty placement before reaction picker opens")
	}

	// Focus messages and press 'e' -> auto-selects m1 and opens reaction picker, clearing kitty placements.
	m.focus = focusMessages
	res, _ := m.handleKey(tea.KeyPressMsg{Code: 'e', Text: "e"})
	m = res.(Model)
	if m.react == nil || m.selMsg != "m1" {
		t.Fatalf("expected reaction picker open on m1, got react=%+v selMsg=%q", m.react, m.selMsg)
	}
	if !m.overlayOpen() || len(m.placements(m.visibleMedia())) != 0 {
		t.Fatal("expected kitty placements cleared while reaction picker is open")
	}

	// Quick pick '2' (👍).
	res, cmd := m.handleKey(tea.KeyPressMsg{Code: '2', Text: "2"})
	m = res.(Model)
	if m.react != nil || cmd == nil {
		t.Fatalf("expected picker closed and react cmd returned, react=%v cmd=%v", m.react, cmd)
	}
	if len(st.msgs[0].Reactions) != 1 || st.msgs[0].Reactions[0].Emoji != "👍" {
		t.Fatalf("optimistic add failed: %+v", st.msgs[0].Reactions)
	}
	rm := cmd().(reactedMsg)
	res, _ = m.update(rm)
	m = res.(Model)
	if m.errText != "" || len(calls) != 1 || calls[0] != "m1:👍" {
		t.Fatalf("after reactedMsg: err=%q calls=%v", m.errText, calls)
	}

	// Picking same active reaction via '2' toggles it off.
	res, _ = m.handleKey(tea.KeyPressMsg{Code: 'e', Text: "e"})
	m = res.(Model)
	res, cmd = m.handleKey(tea.KeyPressMsg{Code: '2', Text: "2"})
	m = res.(Model)
	rm = cmd().(reactedMsg)
	res, _ = m.update(rm)
	m = res.(Model)
	if len(st.msgs[0].Reactions) != 0 || calls[1] != "m1:" {
		t.Fatalf("toggle off failed: reactions=%+v calls=%v", st.msgs[0].Reactions, calls)
	}

	// Custom emoji mode + hardware cursor + error rollback.
	failNext = errors.New("network down")
	res, _ = m.handleKey(tea.KeyPressMsg{Code: 'e', Text: "e"})
	m = res.(Model)
	res, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	m = res.(Model)
	if !m.react.custom {
		t.Fatal("expected custom mode after Tab")
	}
	if cur := m.activeCursor(); cur == nil {
		t.Fatal("expected hardware cursor in custom reaction input")
	}
	res, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyExtended, Text: "🎉"})
	m = res.(Model)
	res, cmd = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = res.(Model)
	if len(st.msgs[0].Reactions) != 1 || st.msgs[0].Reactions[0].Emoji != "🎉" {
		t.Fatalf("expected optimistic custom reaction, got %+v", st.msgs[0].Reactions)
	}
	rm = cmd().(reactedMsg)
	res, _ = m.update(rm)
	m = res.(Model)
	if len(st.msgs[0].Reactions) != 0 || !strings.Contains(m.errText, "network down") {
		t.Fatalf("rollback failed: reactions=%+v err=%q", st.msgs[0].Reactions, m.errText)
	}

	// Paste in custom mode and click preset button.
	res, _ = m.openReactionPicker(&st.msgs[0])
	m = res.(Model)
	res, _ = m.update(tea.PasteMsg{Content: "🔥"})
	m = res.(Model)
	if !m.react.custom || m.react.customInput != "🔥" {
		t.Fatalf("paste into reaction picker failed: %+v", m.react)
	}
	m.react.custom = false
	failNext = nil
	_, rects, _, _, _, _ := m.reactionPickerLayout()
	res, cmd = m.handleClick(tea.MouseClickMsg{X: rects[0].col, Y: rects[0].row, Button: tea.MouseLeft})
	m = res.(Model)
	if m.react != nil || cmd == nil || len(st.msgs[0].Reactions) != 1 || st.msgs[0].Reactions[0].Emoji != "❤️" {
		t.Fatalf("mouse click on reaction picker preset failed: react=%v rx=%+v", m.react, st.msgs[0].Reactions)
	}
}

func TestClickableLinksAndPreviewsAndOSC8(t *testing.T) {
	m := testModel(100, 30, termimg.ModeKitty)
	ch := m.chats[0]
	m.openID = ch.ID
	st := m.state(ch.ID)
	st.loaded = true

	thumb := meta.Media{Kind: meta.MediaImage, FileName: "fb-thumb.jpg"}
	st.msgs = []meta.Message{
		{
			ID:         "m-inline",
			ChatID:     ch.ID,
			SenderID:   2,
			SenderName: "Mẹ",
			Text:       "Read https://example.org/docs/guide/page right now",
			Body:       "Read https://example.org/docs/guide/page right now",
			Time:       ts("2026-12-04 10:00"),
		},
		{
			ID:         "m-post",
			ChatID:     ch.ID,
			SenderID:   2,
			SenderName: "Mẹ",
			Text:       "Go 1.27 Released - https://www.facebook.com/golang/posts/123",
			Body:       "",
			Media:      []meta.Media{thumb},
			Links: []meta.LinkPreview{
				{
					URL:        "https://www.facebook.com/golang/posts/123",
					Title:      "Go 1.27 Released",
					Subtitle:   "Compiler and stdlib updates",
					Author:     "Golang",
					Source:     "facebook.com",
					Kind:       "Facebook post",
					MediaIndex: 0,
				},
			},
			Reactions: []meta.Reaction{{Emoji: "👍", SenderID: 1, FromMe: true}},
			Time:      ts("2026-12-04 10:02"),
		},
	}

	e := m.gfx.entry(mediaKey(thumb))
	e.state = mediaReady
	e.img = testImg(320, 180)

	var opened []string
	m.openURLFn = func(u string) error {
		opened = append(opened, u)
		return nil
	}
	var reacted []string
	m.reactFn = func(_ context.Context, _ meta.Chat, msg meta.Message, emoji string) error {
		reacted = append(reacted, msg.ID+":"+emoji)
		return nil
	}

	// Render check: OSC 8 hyperlinks present and no line exceeds width at 80x24 or 60x16.
	out := m.render()
	if !strings.Contains(out, ansi.SetHyperlink("https://www.facebook.com/golang/posts/123")) {
		t.Fatal("missing OSC 8 hyperlink for Facebook post card")
	}
	if !strings.Contains(out, ansi.SetHyperlink("https://example.org/docs/guide/page")) {
		t.Fatal("missing OSC 8 hyperlink for inline URL")
	}

	// Outgoing selected link card aligns right marker across every line, and failed thumbnail degrades cleanly.
	failThumb := meta.Media{Kind: meta.MediaImage, FileName: "broken.jpg"}
	fe := m.gfx.entry(mediaKey(failThumb))
	fe.state = mediaFailed
	mOut := []meta.Message{{
		ID:     "out-post",
		FromMe: true,
		Media:  []meta.Media{failThumb},
		Links: []meta.LinkPreview{{
			URL:        "https://example.com/article",
			Title:      "Short",
			Subtitle:   "Longer subtitle line for alignment",
			Kind:       "Shared link",
			MediaIndex: 0,
		}},
		Time: ts("2026-12-04 10:05"),
	}}
	outLayout := RenderMessagesLayout(mOut, 50, ts("2026-12-04 12:00"), DefaultStyles(), RenderOpts{
		Selected: 0,
		LinkMedia: func(_, _ int, md meta.Media, width int) ([]string, int, int) {
			return m.linkPreviewMediaLines(md, width)
		},
	})
	rightMarkerCols := map[int]bool{}
	for _, l := range outLayout.Lines {
		p := ansi.Strip(l)
		if strings.Contains(p, "couldn't load") {
			t.Fatalf("failed link thumbnail leaked error text: %q", p)
		}
		if strings.HasSuffix(p, "▐") {
			rightMarkerCols[ansi.StringWidth(p)] = true
		}
	}
	if len(rightMarkerCols) != 1 {
		t.Fatalf("outgoing link card right marker columns misaligned: %+v\n%s", rightMarkerCols, ansi.Strip(strings.Join(outLayout.Lines, "\n")))
	}

	for _, sz := range [][2]int{{80, 24}, {60, 16}} {
		m2 := m
		m2.width, m2.height = sz[0], sz[1]
		m2.layout()
		rendered := m2.render()
		lines := strings.Split(rendered, "\n")
		if len(lines) != sz[1] {
			t.Fatalf("%dx%d got %d lines", sz[0], sz[1], len(lines))
		}
		for i, l := range lines {
			if w := ansi.StringWidth(l); w != sz[0] {
				t.Errorf("%dx%d line %d width %d != %d: %q", sz[0], sz[1], i, w, sz[0], ansi.Strip(l))
			}
		}
		// Overlay palette over links resets OSC 8 cleanly without corrupting width.
		m2.pal = &palette{}
		popped := strings.Split(m2.render(), "\n")
		for i, l := range popped {
			if w := ansi.StringWidth(l); w != sz[0] {
				t.Errorf("%dx%d popup overlay line %d width %d != %d", sz[0], sz[1], i, w, sz[0])
			}
		}
	}

	// Kitty placement for link card thumbnail sits inside the ▎ card (ImgCol = Col+2).
	visMedia, visLinks, _, _ := m.visibleLayout()
	if len(visMedia) != 1 || visMedia[0].span.ImgCols <= 0 || visMedia[0].span.ImgCol != visMedia[0].span.Col+2 {
		t.Fatalf("link preview MediaSpan = %+v", visMedia)
	}
	places := m.placements(visMedia)
	if len(places) != 1 || places[0].col != m.msgOriginCol()+visMedia[0].span.ImgCol {
		t.Fatalf("kitty link thumbnail placement = %+v (span=%+v)", places, visMedia[0].span)
	}

	// Clicking inline URL and Facebook post card triggers openURLFn.
	if len(visLinks) < 2 {
		t.Fatalf("expected >= 2 visible LinkSpans, got %+v", visLinks)
	}
	for _, vl := range visLinks {
		clickX := m.msgOriginCol() + vl.span.Col + 1 - 1
		clickY := vl.firstRow - 1
		res, cmd := m.handleClick(tea.MouseClickMsg{X: clickX, Y: clickY, Button: tea.MouseLeft})
		m = res.(Model)
		if cmd == nil {
			t.Fatalf("clicking link %q returned nil cmd", vl.span.URL)
		}
		switch msg := cmd().(type) {
		case tea.BatchMsg:
			for _, c := range msg {
				if c != nil {
					if uo, ok := c().(urlOpenedMsg); ok {
						res, _ = m.update(uo)
						m = res.(Model)
					}
				}
			}
		case urlOpenedMsg:
			res, _ = m.update(msg)
			m = res.(Model)
		}
	}
	if len(opened) < 2 || opened[0] != "https://example.org/docs/guide/page" || opened[len(opened)-1] != "https://www.facebook.com/golang/posts/123" {
		t.Fatalf("opened URLs = %+v", opened)
	}

	// Clicking reaction pill below post toggles off user's 👍 reaction.
	_, visLinksNow, visReactsNow, _ := m.visibleLayout()
	if len(visReactsNow) != 1 {
		t.Fatalf("visReacts = %+v, want 1", visReactsNow)
	}
	vr := visReactsNow[0]
	res, cmd := m.handleClick(tea.MouseClickMsg{X: m.msgOriginCol() + vr.span.Col - 1, Y: vr.row - 1, Button: tea.MouseLeft})
	m = res.(Model)
	if cmd == nil || len(st.msgs[1].Reactions) != 0 {
		t.Fatalf("clicking reaction pill failed: cmd=%v rx=%+v", cmd, st.msgs[1].Reactions)
	}

	// Keyboard: { jumps to m-post, Enter opens link URL, y copies link URL when Body is empty.
	m.focus = focusMessages
	m.selMsg = ""
	res, _ = m.handleKey(tea.KeyPressMsg{Code: '{', Text: "{"})
	m = res.(Model)
	if m.selMsg != "m-post" {
		t.Fatalf("{ did not select m-post: selMsg=%q", m.selMsg)
	}
	_, cmd = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("Enter on link preview message returned nil cmd")
	}
	_ = cmd()
	if opened[len(opened)-1] != "https://www.facebook.com/golang/posts/123" {
		t.Fatalf("Enter did not open link URL: %+v", opened)
	}
	res, _ = m.handleKey(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m = res.(Model)
	if m.notice != "Copied to clipboard" || m.errText != "" {
		t.Fatalf("copying link preview message failed: notice=%q err=%q", m.notice, m.errText)
	}

	// A plain URL without a preview is navigable and opens the same way.
	m = sendKeys(m, tea.KeyPressMsg{Code: '{', Text: "{"})
	if m.selMsg != "m-inline" {
		t.Fatalf("expected to jump to the inline URL, got %q", m.selMsg)
	}
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyEnter}, {Code: 'o', Text: "o"}} {
		res, cmd = m.handleKey(key)
		before := len(opened)
		if cmd == nil || res.(Model).focus != focusMessages {
			t.Fatalf("%s should open the selected URL and keep focus", key.String())
		}
		_ = cmd()
		if len(opened) != before+1 || opened[before] != "https://example.org/docs/guide/page" {
			t.Fatalf("%s opened the wrong URL", key.String())
		}
	}

	// Right-click opens actions for the clicked message, including React.
	_, visLinksNow, _, _ = m.visibleLayout()
	res, _ = m.handleClick(tea.MouseClickMsg{X: m.msgOriginCol() + 3 - 1, Y: visLinksNow[0].firstRow - 1, Button: tea.MouseRight})
	m = res.(Model)
	if m.dialog == nil || m.dialog.kind != "actions" || m.dialog.target.ID != "m-inline" {
		t.Fatal("right click did not open the message actions")
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyDown}, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.react == nil || m.react.msg.ID != "m-inline" {
		t.Fatalf("right click did not open reaction picker on m-inline: %+v", m.react)
	}
}

func TestAnimatedWebPStickerDecodeAndRender(t *testing.T) {
	redVP8L := []byte{86, 80, 56, 76, 15, 0, 0, 0, 47, 3, 192, 0, 0, 7, 16, 245, 143, 254, 7, 34, 162, 255, 1, 0}
	blueVP8L := []byte{86, 80, 56, 76, 15, 0, 0, 0, 47, 3, 192, 0, 0, 7, 16, 209, 255, 254, 7, 34, 162, 255, 1, 0}

	put24 := func(b []byte, v uint32) { b[0], b[1], b[2] = byte(v), byte(v>>8), byte(v>>16) }
	var body bytes.Buffer
	wChunk := func(id string, data []byte) {
		body.WriteString(id)
		var sz [4]byte
		binary.LittleEndian.PutUint32(sz[:], uint32(len(data)))
		body.Write(sz[:])
		body.Write(data)
		if len(data)&1 == 1 {
			body.WriteByte(0)
		}
	}
	var vp8x [10]byte
	vp8x[0] = 0x12
	put24(vp8x[4:7], 3)
	put24(vp8x[7:10], 3)
	wChunk("VP8X", vp8x[:])
	wChunk("ANIM", make([]byte, 6))
	for _, vp := range [][]byte{redVP8L, blueVP8L} {
		var hdr [16]byte
		put24(hdr[6:9], 3)
		put24(hdr[9:12], 3)
		put24(hdr[12:15], 80)
		var fp bytes.Buffer
		fp.Write(hdr[:])
		fp.Write(vp)
		wChunk("ANMF", fp.Bytes())
	}
	var webpBuf bytes.Buffer
	webpBuf.WriteString("RIFF")
	var rsz [4]byte
	binary.LittleEndian.PutUint32(rsz[:], uint32(4+body.Len()))
	webpBuf.Write(rsz[:])
	webpBuf.WriteString("WEBP")
	webpBuf.Write(body.Bytes())

	stkPath := filepath.Join(t.TempDir(), "sticker.webp")
	if err := os.WriteFile(stkPath, webpBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	img, frames, err := decodeImage(stkPath)
	if err != nil {
		t.Fatalf("decodeImage(anim.webp): %v", err)
	}
	if img == nil || len(frames) != 2 {
		t.Fatalf("expected 2 frames from animated WebP sticker, got img=%v len=%d", img != nil, len(frames))
	}

	m := testModel(100, 30, termimg.ModeBlocks)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	m.gfx.nowFn = func() time.Time { return now }
	ch := m.chats[0]
	m.openID = ch.ID
	md := meta.Media{Kind: meta.MediaSticker, MimeType: "image/webp", Width: 96, Height: 96, FileName: "sticker.webp"}
	st := m.state(ch.ID)
	st.loaded = true
	st.msgs = []meta.Message{{ID: "s1", SenderID: 2, SenderName: "Mẹ", Text: "[sticker]", Media: []meta.Media{md}, Time: ts("2026-12-04 10:00")}}

	res, _ := m.handleMediaReady(mediaReadyMsg{key: mediaKey(md), path: stkPath, img: img, frames: frames})
	rendered := ansi.Strip(res.render())
	if strings.Contains(rendered, "[sticker]") {
		t.Fatalf("decoded sticker should render inline instead of [sticker]:\n%s", rendered)
	}
}
