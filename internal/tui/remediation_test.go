package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/giphy"
	"github.com/truong/messenger-tui/internal/media"
	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/termimg"
)

func TestQuitPointerSyncAndModeOffPlaceholder(t *testing.T) {
	m := testModel(100, 30, termimg.ModeKitty)
	ch := m.chats[0]
	m.openID = ch.ID
	m.viewer = "img-1"
	m.gfx.transmitted[77] = true

	cmd := m.quit()
	if cmd == nil {
		t.Fatal("quit() returned nil cmd")
	}
	if m.viewer != "" || len(m.gfx.previews) != 0 {
		t.Fatalf("quit() did not clean up model via pointer receiver: viewer=%q previews=%d", m.viewer, len(m.gfx.previews))
	}
	var out strings.Builder
	msg := cmd()
	rv := reflect.ValueOf(msg)
	if rv.IsValid() && rv.Kind() == reflect.Slice {
		for i := 0; i < rv.Len(); i++ {
			if c, ok := rv.Index(i).Interface().(tea.Cmd); ok && c != nil {
				out.WriteString(fmt.Sprint(c()))
			}
		}
	} else {
		out.WriteString(fmt.Sprint(msg))
	}
	if !strings.Contains(out.String(), termimg.KittyFreeAll) {
		t.Fatalf("quit in ModeKitty should emit KittyFreeAll, got %q", out.String())
	}

	// Switching away from ModeKitty frees all kitty GPU IDs.
	m2 := testModel(100, 30, termimg.ModeKitty)
	e := m2.gfx.entry("k1")
	e.state = mediaReady
	e.img = testImg(32, 32)
	e.kitty = 55
	m2.gfx.transmitted[55] = true
	m2, modeCmd := m2.runCommand("images")
	if m2.gfx.caps.Mode == termimg.ModeKitty || e.kitty != 0 || len(m2.gfx.transmitted) != 0 {
		t.Fatalf("leaving ModeKitty did not reset kitty state: mode=%v kitty=%d tx=%d", m2.gfx.caps.Mode, e.kitty, len(m2.gfx.transmitted))
	}
	if modeCmd == nil {
		t.Fatal("mode switch returned nil cmd")
	}

	// ModeOff renders a stable 1-line placeholder regardless of load state and skips auto-download.
	mOff := testModel(100, 30, termimg.ModeOff)
	mOff.openID = ch.ID
	md := meta.Media{Kind: meta.MediaImage, FileName: "pic.png", MimeType: "image/png"}
	st := mOff.state(ch.ID)
	st.loaded = true
	st.msgs = []meta.Message{{ID: "m1", SenderName: "Mẹ", Media: []meta.Media{md}, Time: ts("2026-12-04 10:00")}}
	if lines := mOff.imageLines(md, nil, 60, "  "); len(lines) != 1 {
		t.Fatalf("ModeOff idle imageLines = %d lines, want 1", len(lines))
	}
	if lines := mOff.imageLines(md, &mediaEntry{state: mediaReady, img: testImg(100, 100)}, 60, "  "); len(lines) != 1 {
		t.Fatalf("ModeOff ready imageLines = %d lines, want 1", len(lines))
	}
}

func TestStaleSessionAndTargetGuards(t *testing.T) {
	m := testModel(100, 30, termimg.ModeKitty)
	ch1 := m.chats[0]
	ch2 := m.chats[1]
	m.openID = ch1.ID

	// Cross-chat mediaReadyMsg caches decoded media without hijacking current chat with viewer.
	cmdMsg := mediaReadyMsg{
		key: "fb:photo1", chatID: ch1.ID, path: "/tmp/p.png",
		img: testImg(64, 64), then: "view",
	}
	m.openID = ch2.ID
	m, _ = m.handleMediaReady(cmdMsg)
	if m.viewer != "" {
		t.Fatalf("stale-chat mediaReadyMsg opened viewer in another chat: viewer=%q", m.viewer)
	}
	if e := m.gfx.entries["fb:photo1"]; e == nil || e.state != mediaReady {
		t.Fatal("cross-chat mediaReadyMsg should still cache decoded entry")
	}

	// kittyReadyMsg for an evicted entry (target != nil but mediaIdle) is safely ignored.
	evicted := newMediaEntry()
	evicted.state = mediaIdle
	res, _ := m.update(kittyReadyMsg{key: "fb:photo1", target: evicted, frame: 0, png: []byte{1, 2, 3}})
	m = res.(Model)
	if len(evicted.kittyPNG) != 0 {
		t.Fatal("kittyReadyMsg wrote PNG into evicted mediaIdle entry")
	}

	// Stale gifSession results are dropped cleanly after reopen.
	m, _ = m.openGifSearch()
	oldSess := m.gif.session
	oldSeq := m.gif.seq
	m.closeGifSearch()
	m, _ = m.openGifSearch()
	m, _ = m.handleGifResults(gifResultsMsg{
		session: oldSess, seq: oldSeq, query: "",
		res: giphy.SearchResult{GIFs: []giphy.GIF{{ID: "stale-gif", Title: "stale"}}},
	})
	if len(m.gif.items) != 0 {
		t.Fatalf("stale gifSession response populated reopened search: %+v", m.gif.items)
	}

	// Stale videoSession messages are rejected after closing and opening a second video.
	mVid := testModel(100, 30, termimg.ModeBlocks)
	mVid.videoHooks = &videoHooks{
		probe: func(context.Context, string) (media.VideoInfo, error) {
			return media.VideoInfo{Width: 320, Height: 240, Duration: 2 * time.Second}, nil
		},
		startStream: func(context.Context, string, int, int, int, time.Duration) (videoFrameStream, error) {
			return &fakeVideoStream{}, nil
		},
	}
	mVid, _ = mVid.openVideoPlayer("vid1", "/tmp/v1.mp4")
	oldVideoSess := mVid.video.session
	mVid, _ = mVid.openVideoPlayer("vid2", "/tmp/v2.mp4")
	staleStream := &fakeVideoStream{}
	res, _ = mVid.Update(videoStartedMsg{session: oldVideoSess, gen: 1, stream: staleStream})
	mVid = res.(Model)
	if !staleStream.closed.Load() {
		t.Fatal("stale videoSession videoStartedMsg was not rejected and closed")
	}
}

func TestVoiceRecordingLockAndPerChatDrafts(t *testing.T) {
	m := testModel(100, 30, termimg.ModeOff)
	ch1 := m.chats[0]
	ch2 := m.chats[1]
	_ = m.activate(ch1)
	m.compose.SetValue("draft for chat 1")

	// Switch to chat 2 -> saves chat 1 draft, opens clean compose for chat 2.
	_ = m.activate(ch2)
	if m.compose.Value() != "" {
		t.Fatalf("chat 2 compose should be empty, got %q", m.compose.Value())
	}
	if st1 := m.states[ch1.ID]; st1 == nil || st1.draft != "draft for chat 1" {
		t.Fatalf("chat 1 draft not saved: %+v", st1)
	}
	sidebar := strings.Join(m.renderSidebar(m.sidebarWidth(), m.bodyHeight()), "\n")
	if !strings.Contains(ansi.Strip(sidebar), "Draft · draft") {
		t.Fatalf("sidebar missing Draft snippet for non-open chat:\n%s", ansi.Strip(sidebar))
	}

	// Failed text send on another chat restores onto that chat's draft safely.
	res, _ := m.update(sentMsg{chat: ch1, text: "failed reply", err: fmt.Errorf("offline")})
	m = res.(Model)
	if m.states[ch1.ID].draft != "draft for chat 1" {
		t.Fatalf("non-empty existing draft should not be overwritten: %q", m.states[ch1.ID].draft)
	}
	m.states[ch1.ID].draft = ""
	res, _ = m.update(sentMsg{chat: ch1, text: "failed reply", err: fmt.Errorf("offline")})
	m = res.(Model)
	if m.states[ch1.ID].draft != "failed reply" {
		t.Fatalf("failed send text not restored onto originating chat draft: %q", m.states[ch1.ID].draft)
	}

	// Live recRecording blocks palette, F2, Ctrl+F, Ctrl+G, and status bar shows REC.
	m.vrec = &voiceRec{state: recRecording, chat: ch2, started: time.Now().Add(-3 * time.Second)}
	for _, k := range []tea.KeyPressMsg{
		{Code: ' ', Mod: tea.ModCtrl},
		{Code: tea.KeyF2},
		{Code: 'f', Mod: tea.ModCtrl},
		{Code: 'g', Mod: tea.ModCtrl},
	} {
		res, _ = m.Update(k)
		m = res.(Model)
		if m.pal != nil || m.picker != nil || m.gif != nil {
			t.Fatalf("live recRecording failed to block key %+v", k)
		}
	}
	if !strings.Contains(ansi.Strip(m.renderStatus(100)), "REC 0:03") {
		t.Fatalf("status bar missing live REC badge: %q", ansi.Strip(m.renderStatus(100)))
	}
}

func TestTooSmallGateAndConfigHardening(t *testing.T) {
	// <60x16 blocks navigation/palette keys but allows q and Ctrl+C.
	m := testModel(50, 12, termimg.ModeOff)
	res, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyF2})
	m = res.(Model)
	if m.pal != nil {
		t.Fatal("<60x16 terminal should block F2 palette opening")
	}
	_, cmd := m.handleKey(tea.KeyPressMsg{Code: 'q', Text: "q"})
	if cmd == nil {
		t.Fatal("<60x16 terminal should still allow q to quit")
	}

	// Config hardening: BOM + inline comment + symlink + secret redaction + empty cfgPath theme toggle.
	dir := t.TempDir()
	realCfg := filepath.Join(dir, "real-config.toml")
	linkCfg := filepath.Join(dir, "config.toml")
	bom := "\xef\xbb\xbf"
	initial := bom + "theme = \"messenger\" # keep my comment\ngiphy_api_key = \"super-secret-xyz\"\n"
	if err := os.WriteFile(realCfg, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realCfg, linkCfg); err != nil {
		t.Fatal(err)
	}
	if err := saveThemeSetting(linkCfg, "dracula"); err != nil {
		t.Fatalf("saveThemeSetting: %v", err)
	}
	info, err := os.Lstat(linkCfg)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("config.toml symlink was broken on save: info=%v err=%v", info, err)
	}
	updated, err := os.ReadFile(realCfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(updated), bom) {
		t.Fatal("UTF-8 BOM was stripped on config save")
	}
	if !strings.Contains(string(updated), `theme = "dracula" # keep my comment`) {
		t.Fatalf("inline comment was not preserved:\n%s", string(updated))
	}
	if scrubbed := scrubConfigSecrets(`bad line: giphy_api_key = "topsecret-token"`, "topsecret-token"); strings.Contains(scrubbed, "topsecret-token") {
		t.Fatalf("secret leaked in scrubbed error: %q", scrubbed)
	}

	mTheme := testModel(100, 30, termimg.ModeOff)
	mTheme.cfgPath = ""
	mTheme, _ = mTheme.runCommand("theme")
	if mTheme.cfg.Theme != mTheme.st.Theme.Name || strings.Contains(mTheme.notice, "couldn't save") {
		t.Fatalf("theme switch with empty cfgPath failed: cfg.Theme=%q notice=%q", mTheme.cfg.Theme, mTheme.notice)
	}
}

func TestIMEUXPalettePickerLayoutScrollAndViewerNav(t *testing.T) {
	// Committed multi-rune IME text & Backspace search retention in palette + F2 shortcut.
	m := testModel(100, 30, termimg.ModeOff)
	ch := m.chats[0]
	ch.Name = "Very Long Encrypted Conversation Title That Usually Overflows Border"
	ch.Encrypted = true
	m.chats[0] = ch
	m.openID = ch.ID

	res, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyF2})
	m = res.(Model)
	if m.pal == nil {
		t.Fatal("F2 did not open command palette")
	}
	_, _, _, hFull := m.paletteBoxGeometry()
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	m = res.(Model)
	res, _ = m.Update(tea.KeyPressMsg{Code: 'x', Text: "a"})
	m = res.(Model)
	_, _, _, hFiltered := m.paletteBoxGeometry()
	if hFiltered != hFull {
		t.Fatalf("palette height jumped on filter: %d -> %d", hFull, hFiltered)
	}
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	m = res.(Model)
	if !m.pal.searching {
		t.Fatal("deleting last rune in palette query must keep searching=true")
	}
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	m = res.(Model)
	if m.pal.searching {
		t.Fatal("pressing Backspace on empty palette query should exit search mode")
	}
	m.pal = nil

	// Committed IME space/multi-rune text in GIF search does not trigger shortcuts.
	m, _ = m.openGifSearch()
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: "tiếng việt"})
	m = res.(Model)
	if m.gif.input.Value() != "tiếng việt" {
		t.Fatalf("GIF search dropped IME text: %q", m.gif.input.Value())
	}
	m.closeGifSearch()

	// CompletePath handles UTF-8 prefixes without corrupting runes.
	utfDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(utfDir, "tiếng_ảnh_1.png"), []byte("x"), 0o600)
	_ = os.WriteFile(filepath.Join(utfDir, "tiếng_bạn_2.png"), []byte("x"), 0o600)
	gotPrefix, names := CompletePath(filepath.Join(utfDir, "ti"))
	wantPrefix := filepath.Join(utfDir, "tiếng_")
	if gotPrefix != wantPrefix || len(names) != 2 {
		t.Fatalf("UTF-8 CompletePath = (%q, %v), want (%q, 2 items)", gotPrefix, names, wantPrefix)
	}

	// displayDir must not match sibling prefixes like /home/alice2 when HOME=/home/alice.
	if home := homeDir(); home != "" && displayDir(home+"-sibling/sub") == "~-sibling/sub" {
		t.Fatal("displayDir substituted ~ on sibling path sharing HOME string prefix")
	}

	// renderScrolledInput keeps long cursor inside visible bounds.
	vis, off := renderScrolledInput("Path: ", "/very/long/tiếng/việt/folder/photo.png", 22)
	if w := ansi.StringWidth(vis); w > 22 || off != w {
		t.Fatalf("renderScrolledInput overflowed: width=%d off=%d vis=%q", w, off, vis)
	}

	// Compact <96 layout, reserved E2EE badge under huge name, persistent attach bar during send, auto-growing composeH.
	m80 := testModel(80, 24, termimg.ModeOff)
	m80.chats[0] = ch
	m80.openID = ch.ID
	m80.sending = 1
	st := m80.state(ch.ID)
	st.loaded = true
	st.msgs = []meta.Message{{ID: "1", SenderName: "A", Text: "hi", Time: ts("2026-12-04 10:00")}}
	if sw := m80.sidebarWidth(); sw < 22 || sw > 26 {
		t.Fatalf("compact <96 sidebarWidth = %d, want [22..26]", sw)
	}
	m80.compose.SetValue("line 1\nline 2\nline 3\nline 4")
	m80.syncComposeHeight()
	if chH := m80.composeH(); chH != 4 {
		t.Fatalf("auto-growing composeH = %d, want 4", chH)
	}
	rendered80 := ansi.Strip(m80.render())
	if !strings.Contains(rendered80, Icons.Encrypted) {
		t.Fatalf("long chat title clipped E2EE badge:\n%s", rendered80)
	}
	if !strings.Contains(rendered80, "photo") || !strings.Contains(rendered80, spinnerFrames[0]) {
		t.Fatalf("attach bar disappeared while sending:\n%s", rendered80)
	}

	// Message-anchored scroll + newBelow indicator when scrolled up.
	mAnchor, anchorChat, ast := testScrollModel(20)
	mAnchor.chats[0] = anchorChat
	mAnchor.openID = anchorChat.ID
	_ = mAnchor.scroll(6)
	beforeOff := ast.offset
	_ = mAnchor.handleEvent(meta.MessageEvent{
		Message: meta.Message{ID: "new-999", ChatID: anchorChat.ID, SenderName: "Alice", Text: "latest msg", Time: mAnchor.gfx.now()},
	})
	if ast.offset <= beforeOff || ast.newBelow != 1 {
		t.Fatalf("scrolled chat did not stay anchored or count newBelow: beforeOff=%d afterOff=%d newBelow=%d", beforeOff, ast.offset, ast.newBelow)
	}
	if !strings.Contains(ansi.Strip(mAnchor.render()), "1 new message below") {
		t.Fatalf("divider missing newBelow indicator")
	}

	// Photo viewer Left/Right navigation and i/N header indicator.
	mView := testModel(100, 30, termimg.ModeBlocks)
	vc := mView.chats[0]
	mView.openID = vc.ID
	md1 := meta.Media{Kind: meta.MediaImage, FileName: "1.png"}
	md2 := meta.Media{Kind: meta.MediaImage, FileName: "2.png"}
	vst := mView.state(vc.ID)
	vst.loaded = true
	vst.msgs = []meta.Message{{ID: "m1", SenderName: "Mẹ", Media: []meta.Media{md1, md2}, Time: ts("2026-12-04 10:00")}}
	k1, k2 := mediaKey(md1), mediaKey(md2)
	mView.gfx.entries[k1] = &mediaEntry{state: mediaReady, img: testImg(20, 20)}
	mView.gfx.entries[k2] = &mediaEntry{state: mediaReady, img: testImg(20, 20)}
	mView.viewer = k1
	if !strings.Contains(ansi.Strip(mView.render()), "Photo 1/2") {
		t.Fatal("viewer header missing 1/2 index")
	}
	res, navCmd := mView.handleKey(tea.KeyPressMsg{Code: tea.KeyRight})
	mView = res.(Model)
	if navCmd != nil {
		if mr, ok := navCmd().(mediaReadyMsg); ok {
			mView, _ = mView.handleMediaReady(mr)
		}
	}
	if mView.viewer != k2 || !strings.Contains(ansi.Strip(mView.render()), "Photo 2/2") {
		t.Fatalf("viewer Right navigation failed: viewer=%q", mView.viewer)
	}

	// shift+backspace and ctrl+h work in palette search and picker, and palette/picker clicks select/execute.
	mPop := testModel(100, 30, termimg.ModeOff)
	mPop.openID = mPop.chats[0].ID
	mPop, _ = mPop.openPalette()
	res, _ = mPop.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	mPop = res.(Model)
	res, _ = mPop.Update(tea.KeyPressMsg{Code: 'a', Text: "abc"})
	mPop = res.(Model)
	res, _ = mPop.Update(tea.KeyPressMsg{Code: tea.KeyBackspace, Mod: tea.ModShift})
	mPop = res.(Model)
	res, _ = mPop.Update(tea.KeyPressMsg{Code: 'h', Mod: tea.ModCtrl})
	mPop = res.(Model)
	if mPop.pal.query != "a" {
		t.Fatalf("shift+backspace / ctrl+h in palette = %q, want %q", mPop.pal.query, "a")
	}
	px, py, _, _ := mPop.paletteBoxGeometry()
	// Click row 0 in palette (query "a" matches Send a photo / ... -> executes & closes palette).
	res, _ = mPop.handleClick(tea.MouseClickMsg{X: px + 4, Y: py + 3, Button: tea.MouseLeft})
	mPop = res.(Model)
	if mPop.pal != nil {
		t.Fatal("clicking palette row did not execute and close palette")
	}

	// Picker click selects row 1 without prematurely sending.
	pDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(pDir, "a.png"), []byte("x"), 0o600)
	_ = os.WriteFile(filepath.Join(pDir, "b.png"), []byte("x"), 0o600)
	mPop.lastDir[pickPhoto] = pDir
	mPop, _ = mPop.openPicker(pickPhoto)
	pkx, pky, _, _, _, _, _, _ := mPop.pickerBoxGeometry()
	res, _ = mPop.handleClick(tea.MouseClickMsg{X: pkx + 4, Y: pky + 5, Button: tea.MouseLeft})
	mPop = res.(Model)
	if mPop.picker == nil || mPop.picker.sel != 2 {
		t.Fatalf("clicking third picker row (after '..' and 'a.png') gave sel=%d, want 2", mPop.picker.sel)
	}

	// sixelReadyMsg prunes previous sizes for the same frame and updates byteSize.
	mSix := testModel(100, 30, termimg.ModeSixel)
	se := mSix.gfx.entry("s1")
	se.state = mediaReady
	se.img = testImg(32, 32)
	se.sixel[[3]int{0, 10, 5}] = "old-sixel"
	res, _ = mSix.update(sixelReadyMsg{key: "s1", target: se, frame: 0, size: [2]int{20, 10}, seq: "new-sixel-seq"})
	mSix = res.(Model)
	if se.sixel[[3]int{0, 10, 5}] != "" || se.sixel[[3]int{0, 20, 10}] != "new-sixel-seq" || se.byteSize == 0 {
		t.Fatalf("sixelReadyMsg failed to prune old size or recount byteSize: %+v bytes=%d", se.sixel, se.byteSize)
	}
}

func TestPostMergeLinkPreviewThumbnailDeadlockAndSanitization(t *testing.T) {
	// 1. Unloaded and evicted LinkPreview thumbnails emit a MediaSpan so visibleMedia finds them
	//    (and ModeOff suppresses thumbnail placeholders and visibleMedia entries).
	m := testModel(100, 30, termimg.ModeBlocks)
	ch := m.chats[0]
	m.openID = ch.ID
	thumb := meta.Media{Kind: meta.MediaImage, FileName: "preview-thumb.jpg", MimeType: "image/jpeg"}
	st := m.state(ch.ID)
	st.loaded = true
	st.msgs = []meta.Message{{
		ID:         "m-lp",
		SenderID:   2,
		SenderName: "Alice",
		Time:       ts("2026-12-16 10:00"),
		Media:      []meta.Media{thumb},
		Links: []meta.LinkPreview{{
			URL:        "https://example.com/post\u009d",
			Title:      "Title\x1b[31m\u009b",
			Kind:       "Shared link",
			MediaIndex: 0,
		}},
		Reactions: []meta.Reaction{{
			Emoji:      "👍\x1b[31m\x07\u009b",
			SenderID:   2,
			SenderName: "Alice\u009d",
			Time:       ts("2026-12-16 10:00"),
		}},
	}}

	layout := RenderMessagesLayout(st.msgs, 80, ts("2026-12-16 10:00"), m.st, RenderOpts{
		LinkMedia: func(_, _ int, _ meta.Media, _ int) ([]string, int, int) {
			return []string{"▣ loading preview…"}, 0, 0
		},
	})
	if len(layout.Media) != 1 || layout.Media[0].Msg != 0 || layout.Media[0].Att != 0 || layout.Media[0].Lines != 1 {
		t.Fatalf("unloaded link preview thumbnail missing from RenderMessagesLayout Media: %+v", layout.Media)
	}
	pe := m.gfx.entry(mediaKey(thumb))
	pe.state = mediaReady
	pe.img = testImg(40, 20)
	if vis := m.visibleMedia(); len(vis) != 1 || mediaKey(vis[0].md) != mediaKey(thumb) {
		t.Fatalf("loaded link preview thumbnail missing from visibleMedia(): %+v", vis)
	}
	rendered := m.render()
	if strings.ContainsAny(rendered, "\x07\u009b\u009d") || strings.Contains(rendered, "\x1b]8;;") {
		t.Fatalf("C0/C1 controls or invalid OSC-8 leaked into rendered link card or reaction pill: %q", rendered)
	}
	if cmd := m.openURL("https://:80"); cmd != nil {
		t.Fatal("openURL accepted empty-hostname URL https://:80")
	}

	// Simulate ModeOff -> thumbnail skipped from link card & visibleMedia even if cached in gfx.entries.
	mOff := testModel(100, 30, termimg.ModeOff)
	mOff.openID = ch.ID
	mOff.state(ch.ID).loaded = true
	mOff.state(ch.ID).msgs = st.msgs
	mOff.gfx.entries[mediaKey(thumb)] = pe
	if tl, tc, tr := mOff.linkPreviewMediaLines(thumb, 40); len(tl) != 0 || tc != 0 || tr != 0 {
		t.Fatalf("ModeOff linkPreviewMediaLines = (%v, %d, %d), want empty", tl, tc, tr)
	}
	if visOff := mOff.visibleMedia(); len(visOff) != 0 {
		t.Fatalf("ModeOff should suppress link preview visibleMedia, got %+v", visOff)
	}
}

func TestPostMergeIMEKeyExtendedAndOverlayStacking(t *testing.T) {
	m := testModel(100, 30, termimg.ModeOff)
	ch := m.chats[0]
	m.openID = ch.ID
	st := m.state(ch.ID)
	st.loaded = true
	st.msgs = []meta.Message{{ID: "m1", SenderID: 2, SenderName: "Lan", Text: "hi", Time: ts("2026-12-16 10:00")}}
	_ = m.setFocus(focusCompose)

	// External IME multi-rune commit matching key names ("enter", "f2", "ctrl+c", "up") must insert literals cleanly.
	for _, word := range []string{"enter", " ", "f2", " ", "ctrl+c", " ", "up"} {
		res, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyExtended, Text: word})
		m = res.(Model)
	}
	if m.pal != nil || m.compose.Value() != "enter f2 ctrl+c up" {
		t.Fatalf("external IME compose = %q (pal=%v), want literal words and nil palette", m.compose.Value(), m.pal != nil)
	}

	// Same protection in sidebar filter, picker (filter & typing), gif search, palette, and reaction custom input.
	res, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = res.(Model)
	res, _ = m.handleKey(tea.KeyPressMsg{Code: '/', Text: "/"})
	m = res.(Model)
	res, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyExtended, Text: "enter"})
	m = res.(Model)
	if !m.filtering || m.filter.Value() != "enter" {
		t.Fatalf("external IME filter = %q (filtering=%v)", m.filter.Value(), m.filtering)
	}
	m.exitFilter()

	m.lastDir[pickFile] = t.TempDir()
	m, _ = m.openPicker(pickFile)
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyExtended, Text: "esc"})
	m = res.(Model)
	if m.picker == nil || m.picker.filter != "esc" {
		t.Fatalf("external IME picker filter = %+v, want filter=%q", m.picker, "esc")
	}
	m.picker = nil

	// Also verify picker path-typing mode and palette against KeyExtended key-name strings.
	m, _ = m.openPicker(pickFile)
	m.picker.typing = true
	m.picker.input = ""
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyExtended, Text: "enter"})
	m = res.(Model)
	if m.picker == nil || m.picker.input != "enter" {
		t.Fatalf("external IME picker typing = %+v", m.picker)
	}
	m.picker = nil

	m, _ = m.openPalette()
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyExtended, Text: "esc"})
	m = res.(Model)
	if m.pal == nil || m.pal.query != "esc" {
		t.Fatalf("external IME palette = %+v, want query=%q", m.pal, "esc")
	}
	m.pal = nil

	m, _ = m.openGifSearch()
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyExtended, Text: "tab"})
	m = res.(Model)
	if m.gif == nil || m.gif.input.Value() != "tab" {
		t.Fatalf("external IME gif input = %q (gif=%v), want %q", func() string {
			if m.gif == nil {
				return "<nil>"
			}
			return m.gif.input.Value()
		}(), m.gif != nil, "tab")
	}
	m.closeGifSearch()

	// Reaction custom input: KeyExtended "enter", shift+backspace, ctrl+h, 16-rune cap, scrolled cursor, nil cursor on err, z-order.
	m, _ = m.openReactionPicker(&st.msgs[0])
	res, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	m = res.(Model)
	res, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyExtended, Text: "enter"})
	m = res.(Model)
	if m.react == nil || m.react.customInput != "enter" {
		t.Fatalf("reaction custom KeyExtended = %+v", m.react)
	}
	res, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyBackspace, Mod: tea.ModShift})
	m = res.(Model)
	res, _ = m.handleKey(tea.KeyPressMsg{Code: 'h', Mod: tea.ModCtrl})
	m = res.(Model)
	if m.react.customInput != "ent" {
		t.Fatalf("shift+backspace/ctrl+h in react custom = %q, want %q", m.react.customInput, "ent")
	}
	res, _ = m.Update(tea.PasteMsg{Content: strings.Repeat("🔥", 30)})
	m = res.(Model)
	if len([]rune(m.react.customInput)) != maxCustomEmojiRunes {
		t.Fatalf("react customInput rune len = %d, want cap %d", len([]rune(m.react.customInput)), maxCustomEmojiRunes)
	}
	if m.blocksMediaAutoAction("view") != true {
		t.Fatal("blocksMediaAutoAction should block viewer auto-open while m.react != nil")
	}
	m.react.customInput = ""
	res, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = res.(Model)
	if c := m.activeCursor(); c != nil || m.react.err == "" {
		t.Fatalf("reaction picker error should hide cursor, got cursor=%+v err=%q", c, m.react.err)
	}

	// Opening palette on top of m.react routes clicks to palette first (not hidden m.react).
	_, rects, _, _, _, _ := m.reactionPickerLayout()
	reacted := false
	m.reactFn = func(context.Context, meta.Chat, meta.Message, string) error {
		reacted = true
		return nil
	}
	m, _ = m.openPalette()
	px, py, _, _ := m.paletteBoxGeometry()
	res, _ = m.handleClick(tea.MouseClickMsg{X: px - 1, Y: py, Button: tea.MouseLeft})
	m = res.(Model)
	if m.pal == nil || m.react == nil {
		t.Fatalf("click outside palette dismissed overlay unexpectedly: pal=%v react=%v", m.pal != nil, m.react != nil)
	}
	res, reactCmd := m.handleClick(tea.MouseClickMsg{X: rects[0].col, Y: rects[0].row, Button: tea.MouseLeft})
	m = res.(Model)
	if reactCmd != nil {
		_ = reactCmd()
	}
	if reacted {
		t.Fatal("palette z-order failed to shield underlying react button click")
	}
}

func TestPostMergeKittyBudgetCacheAndAttachWidths(t *testing.T) {
	// Stale kittyEncodedMsg (not in kittyEncoding) is ignored, and payload byte budget is enforced.
	mk := testModel(100, 30, termimg.ModeKitty)
	ch := mk.chats[0]
	mk.openID = ch.ID
	gifMD := meta.Media{Kind: meta.MediaGIF, FileName: "loop.gif"}
	mst := mk.state(ch.ID)
	mst.loaded = true
	mst.msgs = []meta.Message{{ID: "mg", SenderName: "Lan", Media: []meta.Media{gifMD}, Time: ts("2026-12-16 09:00")}}
	ge := mk.gfx.entry(mediaKey(gifMD))
	ge.state = mediaReady
	ge.img = testImg(32, 32)
	ge.frames = []termimg.Frame{{Image: testImg(32, 32)}, {Image: testImg(32, 32)}}

	// Unlisted/evicted encode completion must not populate kittyPayloads.
	mk, _ = mk.handleKittyEncoded(kittyEncodedMsg{id: 999, seq: "stale-seq"})
	if mk.gfx.kittyPayloads[999] != "" {
		t.Fatal("stale kittyEncodedMsg leaked into kittyPayloads")
	}
	// Oversized unpinned payload > maxKittyPayloadBytes is dropped.
	mk.gfx.kittyEncoding[777] = true
	mk, _ = mk.handleKittyEncoded(kittyEncodedMsg{id: 777, seq: strings.Repeat("x", maxKittyPayloadBytes+1)})
	if mk.gfx.kittyPayloads[777] != "" {
		t.Fatal("oversized unpinned kitty payload should be dropped")
	}

	// Kitty chat render cache must NOT invalidate when only GIF frameIdx advances.
	_ = mk.render()
	callsBefore := mk.gfx.renderCalls
	ge.frameIdx = 1
	_ = mk.render()
	if mk.gfx.renderCalls != callsBefore {
		t.Fatalf("Kitty GIF tick invalidated chatRenderCache: renderCalls %d -> %d", callsBefore, mk.gfx.renderCalls)
	}

	// ModeBlocks DOES still advance render on GIF frameIdx.
	mb := testModel(100, 30, termimg.ModeBlocks)
	mb.openID = ch.ID
	mb.state(ch.ID).loaded = true
	mb.state(ch.ID).msgs = mst.msgs
	be := mb.gfx.entry(mediaKey(gifMD))
	be.state = mediaReady
	be.img = testImg(32, 32)
	be.frames = ge.frames
	_ = mb.render()
	bCalls := mb.gfx.renderCalls
	be.frameIdx = 1
	_ = mb.render()
	if mb.gfx.renderCalls != bCalls+1 {
		t.Fatalf("ModeBlocks GIF tick failed to update chatRenderCache: renderCalls %d -> %d", bCalls, mb.gfx.renderCalls)
	}

	// Attach bar must never overflow cw across supported widths 60..130 in off, telex, and vni modes.
	for _, mode := range []string{"off", "telex", "vni"} {
		mw := testModel(100, 30, termimg.ModeOff)
		mw.applyVietnameseConfig(mode)
		for w := 60; w <= 130; w++ {
			mw.width, mw.height = w, 24
			mw.layout()
			cw := mw.contentWidth()
			if got := ansi.StringWidth(mw.renderAttachBar(cw)); got > cw {
				t.Fatalf("attach bar overflow at width=%d cw=%d mode=%s: got %d", w, cw, mode, got)
			}
		}
	}

	// Failed multiline sentMsg restores value AND syncs compose height.
	ms := testModel(100, 30, termimg.ModeOff)
	ms.openID = ch.ID
	ms.sending = 1
	res, _ := ms.update(sentMsg{chat: ch, text: "line1\nline2\nline3", err: fmt.Errorf("net down")})
	ms = res.(Model)
	if ms.compose.Height() < 3 {
		t.Fatalf("failed multiline restore did not sync compose height: height=%d", ms.compose.Height())
	}
}
