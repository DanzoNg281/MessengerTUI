package tui

import (
	"bytes"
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
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/giphy"
	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/termimg"
)

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, testImg(24, 16)); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func tinyGIF(t *testing.T) []byte {
	t.Helper()
	pal := color.Palette{color.RGBA{R: 10, G: 120, B: 255, A: 255}, color.White}
	img := image.NewPaletted(image.Rect(0, 0, 16, 16), pal)
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func mockGiphyServer(t *testing.T) *httptest.Server {
	t.Helper()
	pngBytes := tinyPNG(t)
	gifBytes := tinyGIF(t)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/media/prev.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case "/media/anim.gif":
			w.Header().Set("Content-Type", "image/gif")
			_, _ = w.Write(gifBytes)
		case "/v1/gifs/trending":
			offset := 0
			_, _ = fmt.Sscanf(r.URL.Query().Get("offset"), "%d", &offset)
			var data []map[string]any
			if offset == 0 {
				for i := 0; i < 6; i++ {
					data = append(data, map[string]any{
						"id":    fmt.Sprintf("tr-%d", i),
						"title": fmt.Sprintf("Trending GIF %d", i),
						"url":   fmt.Sprintf("https://giphy.com/gifs/tr-%d", i),
						"images": map[string]any{
							"fixed_width_still": map[string]any{"url": srv.URL + "/media/prev.png", "width": "200", "height": "150"},
							"original":          map[string]any{"url": srv.URL + "/media/anim.gif", "width": "320", "height": "240", "size": "120000"},
						},
					})
				}
			} else {
				for i := 6; i < 9; i++ {
					data = append(data, map[string]any{
						"id":    fmt.Sprintf("tr-%d", i),
						"title": fmt.Sprintf("Trending GIF %d", i),
						"url":   fmt.Sprintf("https://giphy.com/gifs/tr-%d", i),
						"images": map[string]any{
							"fixed_width_still": map[string]any{"url": srv.URL + "/media/prev.png", "width": "200", "height": "150"},
							"original":          map[string]any{"url": srv.URL + "/media/anim.gif", "width": "320", "height": "240", "size": "120000"},
						},
					})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data":       data,
				"pagination": map[string]any{"total_count": 9, "count": len(data), "offset": offset},
				"meta":       map[string]any{"status": 200, "msg": "OK"},
			})
		case "/v1/gifs/search":
			q := r.URL.Query().Get("q")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{
						"id":    "srch-1",
						"title": "Search " + q + " Result",
						"url":   "https://giphy.com/gifs/srch-1",
						"images": map[string]any{
							"fixed_width_still": map[string]any{"url": srv.URL + "/media/prev.png", "width": "200", "height": "150"},
							"original":          map[string]any{"url": srv.URL + "/media/anim.gif", "width": "400", "height": "300", "size": "250000"},
						},
					},
				},
				"pagination": map[string]any{"total_count": 1, "count": 1, "offset": 0},
				"meta":       map[string]any{"status": 200, "msg": "OK"},
			})
		case "/services/oembed":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"title":  "Funny Cat oEmbed",
				"url":    srv.URL + "/media/anim.gif",
				"width":  300,
				"height": 200,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runCmdMsgs(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, c := range batch {
			if c != nil {
				out = append(out, c())
			}
		}
		return out
	}
	if msg == nil {
		return nil
	}
	return []tea.Msg{msg}
}

func TestGiphyConfigAndReload(t *testing.T) {
	t.Setenv(giphy.EnvAPIKey, "")
	cfg, err := ParseConfig([]byte(`giphy_api_key = "secret-cfg-key"`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GiphyAPIKey != "secret-cfg-key" {
		t.Fatalf("got %q", cfg.GiphyAPIKey)
	}

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte("giphy_api_key = \"reloaded-secret-key\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := testModel(90, 26, termimg.ModeBlocks)
	m.cfgPath = cfgPath
	m.openID = m.chats[0].ID

	m, _ = m.runCommand("reload")
	if !m.giphy.HasAPIKey() || m.giphy.APIKey != "reloaded-secret-key" {
		t.Fatalf("reload did not update giphy API key: %+v", m.giphy)
	}

	// Rendered screen must never display the raw API key.
	m, _ = m.openGifSearch()
	if strings.Contains(m.render(), "reloaded-secret-key") {
		t.Fatal("rendered output leaked raw GIPHY API key")
	}

	// Environment variable overrides config file key.
	t.Setenv(giphy.EnvAPIKey, "env-override-key")
	m, _ = m.runCommand("reload")
	if m.giphy.APIKey != "env-override-key" {
		t.Fatalf("env var did not override config key, got %q", m.giphy.APIKey)
	}
}

func TestGifSearchTrendingDebouncePaginationAndPreview(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv(giphy.EnvAPIKey, "")
	srv := mockGiphyServer(t)

	m := testModel(80, 24, termimg.ModeBlocks)
	m.openID = m.chats[0].ID
	m.giphy = &giphy.Client{
		APIKey:         "test-key",
		BaseURL:        srv.URL + "/v1",
		OEmbedURL:      srv.URL + "/services/oembed",
		HTTPClient:     srv.Client(),
		DownloadClient: srv.Client(),
	}

	// 1. Open with Ctrl+G -> loads trending page 1.
	res, cmd := m.handleKey(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	m = res.(Model)
	if m.gif == nil || !m.gif.loading {
		t.Fatalf("Ctrl+G should open gifSearch in loading state: %+v", m.gif)
	}
	for _, msg := range runCmdMsgs(cmd) {
		if gr, ok := msg.(gifResultsMsg); ok {
			var pCmd tea.Cmd
			m, pCmd = m.handleGifResults(gr)
			for _, pm := range runCmdMsgs(pCmd) {
				if gp, ok := pm.(gifPreviewMsg); ok {
					m.gfx.previews[gp.key] = gp.e
				}
			}
		}
	}
	if len(m.gif.items) != 6 || !m.gif.hasMore || m.gif.nextOffset != 6 {
		t.Fatalf("trending page 1: len=%d hasMore=%v nextOffset=%d", len(m.gif.items), m.gif.hasMore, m.gif.nextOffset)
	}
	if e := m.gfx.previews[gifPreviewKey(m.gif.items[0])]; e == nil || e.img == nil {
		t.Fatalf("preview image should be decoded and cached: %+v", e)
	}

	// Render at 80x24 and 130x40 and verify exact dimensions and attribution.
	for _, sz := range [][2]int{{80, 24}, {130, 40}} {
		m.width, m.height = sz[0], sz[1]
		m.layout()
		out := m.render()
		lines := strings.Split(out, "\n")
		if len(lines) != sz[1] {
			t.Fatalf("%dx%d: got %d lines, want %d", sz[0], sz[1], len(lines), sz[1])
		}
		for i, l := range lines {
			if lw := ansi.StringWidth(l); lw != sz[0] {
				t.Errorf("%dx%d line %d width %d != %d: %q", sz[0], sz[1], i, lw, sz[0], ansi.Strip(l))
			}
		}
		plain := ansi.Strip(out)
		if !strings.Contains(plain, "Powered by GIPHY") {
			t.Errorf("%dx%d missing GIPHY attribution", sz[0], sz[1])
		}
		if !strings.Contains(plain, "Trending GIF 0") {
			t.Errorf("%dx%d missing trending item", sz[0], sz[1])
		}
		if !strings.Contains(plain, "▀") {
			t.Errorf("%dx%d missing half-block preview", sz[0], sz[1])
		}
	}

	// 2. Move down near the bottom to trigger pagination.
	var pageCmd tea.Cmd
	for i := 0; i < 3; i++ {
		wasLoadingMore := m.gif.loadingMore
		res, cmd = m.handleKey(tea.KeyPressMsg{Code: tea.KeyDown})
		m = res.(Model)
		if !wasLoadingMore && m.gif.loadingMore && cmd != nil {
			pageCmd = cmd
		}
	}
	if !m.gif.loadingMore || pageCmd == nil {
		t.Fatalf("moving near bottom should trigger pagination: sel=%d loadingMore=%v", m.gif.sel, m.gif.loadingMore)
	}
	for _, msg := range runCmdMsgs(pageCmd) {
		if gr, ok := msg.(gifResultsMsg); ok {
			m, _ = m.handleGifResults(gr)
		}
	}
	if len(m.gif.items) != 9 || m.gif.hasMore {
		t.Fatalf("after page 2: len=%d hasMore=%v", len(m.gif.items), m.gif.hasMore)
	}

	// 3. Type "cat" -> increments seq, stale results ignored, debounce triggers search.
	oldSeq := m.gif.seq
	for _, r := range "cat" {
		res, _ = m.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = res.(Model)
	}
	if m.gif.seq <= oldSeq {
		t.Fatalf("typing query should bump seq: old=%d new=%d", oldSeq, m.gif.seq)
	}
	// Deliver a stale response from oldSeq -> must be ignored.
	m, _ = m.handleGifResults(gifResultsMsg{seq: oldSeq, query: "stale", res: giphy.SearchResult{GIFs: []giphy.GIF{{ID: "stale"}}}})
	if m.gif.query == "stale" {
		t.Fatal("stale gifResultsMsg was not discarded")
	}
	// Deliver debounce for current seq -> runs Search("cat").
	m, cmd = m.handleGifDebounce(gifDebounceMsg{seq: m.gif.seq, query: "cat"})
	for _, msg := range runCmdMsgs(cmd) {
		if gr, ok := msg.(gifResultsMsg); ok {
			m, _ = m.handleGifResults(gr)
		}
	}
	if len(m.gif.items) != 1 || !strings.Contains(m.gif.items[0].Title, "cat") {
		t.Fatalf("search results = %+v", m.gif.items)
	}

	// 4. Tab switches smoothly to pickGIF local/URL picker.
	res, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	m = res.(Model)
	if m.gif != nil || m.picker == nil || m.picker.kind != pickGIF {
		t.Fatalf("Tab should switch to pickGIF: gif=%v picker=%+v", m.gif, m.picker)
	}
}

func TestGifSearchEnterBeforeDebounceAndDirectURL(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv(giphy.EnvAPIKey, "")
	srv := mockGiphyServer(t)

	m := testModel(90, 26, termimg.ModeBlocks)
	m.openID = m.chats[0].ID
	m.giphy = &giphy.Client{
		APIKey:         "test-key",
		BaseURL:        srv.URL + "/v1",
		OEmbedURL:      srv.URL + "/services/oembed",
		HTTPClient:     srv.Client(),
		DownloadClient: srv.Client(),
	}

	// Open and load trending items.
	m, cmd := m.openGifSearch()
	for _, msg := range runCmdMsgs(cmd) {
		if gr, ok := msg.(gifResultsMsg); ok {
			m, _ = m.handleGifResults(gr)
		}
	}
	if len(m.gif.items) == 0 || m.gif.query != "" {
		t.Fatalf("expected loaded trending items, got len=%d query=%q", len(m.gif.items), m.gif.query)
	}

	// Type "dog" and press Enter IMMEDIATELY before the 300ms debounce fires.
	// Must run Search("dog") instead of closing and sending a stale Trending GIF.
	for _, r := range "dog" {
		res, _ := m.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = res.(Model)
	}
	res, cmd := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = res.(Model)
	if m.gif == nil || !m.gif.loading || m.sending != 0 {
		t.Fatalf("Enter before debounce should search instead of sending stale GIF: gif=%v sending=%d", m.gif, m.sending)
	}
	for _, msg := range runCmdMsgs(cmd) {
		if gr, ok := msg.(gifResultsMsg); ok {
			m, _ = m.handleGifResults(gr)
		}
	}
	if m.gif.query != "dog" || len(m.gif.items) != 1 || !strings.Contains(m.gif.items[0].Title, "dog") {
		t.Fatalf("expected immediate search results for dog, got query=%q items=%+v", m.gif.query, m.gif.items)
	}

	// Pasting a direct .gif URL while results are loaded and pressing Enter
	// must send the direct URL (via sendFileCmd), not the stale selected item.
	m.client = &meta.Client{}
	m.enc = connPending // encrypted chat guard proves sendFileCmd path ran
	m.gif.input.SetValue("")
	m.gif.lastQuery = ""
	res, _ = m.update(tea.PasteMsg{Content: "https://example.com/direct.gif"})
	m = res.(Model)
	res, cmd = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = res.(Model)
	if m.gif != nil {
		t.Fatal("Enter on direct URL should close gifSearch and hand off to sendFileCmd")
	}
	if cmd != nil || !strings.Contains(m.errText, "Encrypted") {
		t.Fatalf("expected sendFileCmd E2EE check to run for direct URL, got err=%q cmd=%v", m.errText, cmd)
	}
}

func TestGifSearchMissingKeyAndKeylessOEmbed(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv(giphy.EnvAPIKey, "")
	srv := mockGiphyServer(t)

	m := testModel(90, 26, termimg.ModeBlocks)
	m.openID = m.chats[0].ID
	_ = m.setFocus(focusCompose)
	m.giphy = &giphy.Client{
		APIKey:         "",
		BaseURL:        srv.URL + "/v1",
		OEmbedURL:      srv.URL + "/services/oembed",
		HTTPClient:     srv.Client(),
		DownloadClient: srv.Client(),
	}

	m, _ = m.openGifSearch()
	if m.gif == nil || !m.gif.missingKey {
		t.Fatalf("expected missingKey state without API key: %+v", m.gif)
	}
	m.client = &meta.Client{}
	if m.busy() {
		t.Fatal("busy() should be false on missing-key setup card")
	}
	rendered := ansi.Strip(m.render())
	for _, want := range []string{"developers.giphy.com", "GIPHY_API_KEY", "giphy_api_key", "Powered by GIPHY"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("missing-key screen should mention %q", want)
		}
	}

	// Pasting a giphy.com page URL works keyless via oEmbed and never leaks to compose!
	res, cmd := m.update(tea.PasteMsg{Content: "https://giphy.com/gifs/funny-cat-abc123\n"})
	m = res.(Model)
	if m.compose.Value() != "" {
		t.Fatalf("paste leaked into compose behind gif popup: %q", m.compose.Value())
	}
	if !m.gif.loading || m.gif.resolvedURL != "https://giphy.com/gifs/funny-cat-abc123" {
		t.Fatalf("pasted giphy URL did not trigger oEmbed resolve: %+v", m.gif)
	}
	for _, msg := range runCmdMsgs(cmd) {
		if gr, ok := msg.(gifResultsMsg); ok {
			var pCmd tea.Cmd
			m, pCmd = m.handleGifResults(gr)
			for _, pm := range runCmdMsgs(pCmd) {
				if gp, ok := pm.(gifPreviewMsg); ok {
					m.gfx.previews[gp.key] = gp.e
				}
			}
		}
	}
	if len(m.gif.items) != 1 || m.gif.items[0].Title != "Funny Cat oEmbed" {
		t.Fatalf("oEmbed result = %+v", m.gif.items)
	}
	if e := m.gfx.previews[gifPreviewKey(m.gif.items[0])]; e == nil || e.img == nil {
		t.Fatalf("oEmbed preview image was not decoded: %+v", e)
	}

	// E2EE readiness check prevents sending when encrypted chat is not connected.
	m.enc = connPending
	res, cmd = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = res.(Model)
	if cmd != nil || !strings.Contains(m.errText, "Encrypted") {
		t.Fatalf("expected E2EE guard on sendGiphyCmd, got err=%q cmd=%v", m.errText, cmd)
	}
}

func TestGifSearchOverlayIsolationAndKittyClear(t *testing.T) {
	m := testModel(100, 30, termimg.ModeKitty)
	ch := m.chats[0]
	m.openID = ch.ID
	md := meta.Media{FileName: "pic.png", Kind: meta.MediaImage, MimeType: "image/png", Width: 100, Height: 100}
	st := m.state(ch.ID)
	st.loaded = true
	st.msgs = []meta.Message{{ID: "m1", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{md}, Time: ts("2026-12-04 10:00")}}
	e := m.gfx.entry(mediaKey(md))
	e.state = mediaReady
	e.img = testImg(100, 100)

	_ = m.afterUpdate()
	_ = m.syncGraphics(m.gfx.seq)
	if m.gfx.sig == "" {
		t.Fatal("expected kitty placement before opening gif popup")
	}

	// Open GIF search -> placements() returns nil so afterUpdate schedules KittyClear.
	prevSeq := m.gfx.seq
	m, _ = m.openGifSearch()
	m.gif.items = []giphy.GIF{{ID: "1", Title: "One"}, {ID: "2", Title: "Two"}, {ID: "3", Title: "Three"}, {ID: "4", Title: "Four"}}
	m.gif.missingKey = false
	if len(m.placements(m.visibleMedia())) != 0 {
		t.Fatal("placements must be empty while gif popup is open")
	}
	if cmd := m.afterUpdate(); cmd == nil || m.gfx.seq == prevSeq {
		t.Fatal("afterUpdate must schedule KittyClear when gif popup opens")
	}
	raw := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
	if !strings.Contains(raw, termimg.KittyClear) || strings.Contains(raw, "a=p,") {
		t.Fatalf("expected pure KittyClear on gif popup open, got %q", raw)
	}

	// Wheel scrolls gif list and does NOT scroll sidebar behind it.
	beforeSideSel := m.sel
	res, _ := m.handleWheel(tea.MouseWheelMsg{X: 3, Y: 5, Button: tea.MouseWheelDown})
	m = res.(Model)
	if m.sel != beforeSideSel {
		t.Fatalf("wheel leaked to sidebar: %d -> %d", beforeSideSel, m.sel)
	}
	if m.gif.sel != 3 {
		t.Fatalf("wheel down in gif popup: sel=%d, want 3", m.gif.sel)
	}

	// Clicking item 1 in the GIF list selects it without leaking to background.
	x, y, _, _, _, _, _, _ := m.gifBoxGeometry()
	res, _ = m.handleClick(tea.MouseClickMsg{X: x + 3, Y: y + 4, Button: tea.MouseLeft})
	m = res.(Model)
	if m.gif.sel != 1 {
		t.Fatalf("click on second gif row gave sel=%d, want 1", m.gif.sel)
	}
}

func TestAttachBarClicksAndFilterExit(t *testing.T) {
	for _, sz := range [][2]int{{80, 24}, {130, 40}} {
		m := testModel(sz[0], sz[1], termimg.ModeBlocks)
		m.openID = m.chats[0].ID

		// Enter sidebar filter mode, then click compose pane -> must exit filter mode!
		m.filtering = true
		m.focus = focusSidebar
		m.filter.SetValue("me")
		m.filter.Focus()

		compY := m.msgOriginRow() - 1 + m.msgAreaHeight() + 1
		res, _ := m.handleClick(tea.MouseClickMsg{X: m.sidebarWidth() + 5, Y: compY, Button: tea.MouseLeft})
		m = res.(Model)
		if m.filtering {
			t.Fatalf("%dx%d: clicking compose pane must exit filter mode", sz[0], sz[1])
		}
		if m.focus != focusCompose {
			t.Fatalf("%dx%d: expected focusCompose, got %v", sz[0], sz[1], m.focus)
		}
		res, _ = m.handleKey(tea.KeyPressMsg{Code: 'h', Text: "h"})
		m = res.(Model)
		if m.compose.Value() != "h" {
			t.Fatalf("%dx%d: typing after clicking compose should enter compose, got %q", sz[0], sz[1], m.compose.Value())
		}

		// Find the actual rendered screen row and column of "GIF" in the attach bar!
		lines := strings.Split(m.render(), "\n")
		attachY := -1
		clickX := -1
		for y, l := range lines {
			plain := ansi.Strip(l)
			if idx := strings.Index(plain, "GIF"); idx >= 0 {
				attachY = y
				clickX = ansi.StringWidth(plain[:idx])
				break
			}
		}
		if attachY < 0 || clickX < 0 {
			t.Fatalf("%dx%d: could not locate GIF button in rendered screen", sz[0], sz[1])
		}
		m.filtering = true
		m.filter.SetValue("x")
		res, _ = m.handleClick(tea.MouseClickMsg{X: clickX, Y: attachY, Button: tea.MouseLeft})
		m = res.(Model)
		if m.filtering {
			t.Fatalf("%dx%d: clicking attach bar must exit filter mode", sz[0], sz[1])
		}
		if m.gif == nil {
			t.Fatalf("%dx%d: clicking GIF at (%d,%d) in attach bar should open gifSearch", sz[0], sz[1], clickX, attachY)
		}
	}
}
