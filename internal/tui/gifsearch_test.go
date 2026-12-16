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
	"time"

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

	primeKittyEncodes(&m)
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

// cellSlice extracts width terminal display cells starting at 1-based col1 from a plain line.
func cellSlice(plainLine string, col1, width int) string {
	return ansi.Truncate(ansi.TruncateLeft(plainLine, max(col1-1, 0), ""), width, "")
}

// findPopupBlockRect locates the 1-based bounding rectangle of '▀' half-block cells
// rendered inside a popup box at 0-based (popupX, popupY) of size popupW x popupH.
func findPopupBlockRect(t *testing.T, rendered string, popupX, popupY, popupW, popupH int) (row1, col1, cols, rows int) {
	t.Helper()
	lines := strings.Split(rendered, "\n")
	minR, maxR := 1<<30, -1
	minC, maxC := 1<<30, -1
	count := 0
	for y0 := popupY + 1; y0 < popupY+popupH-1 && y0 < len(lines); y0++ {
		plain := ansi.Strip(lines[y0])
		for x0 := popupX + 1; x0 < popupX+popupW-1; x0++ {
			if cellSlice(plain, x0+1, 1) == "▀" {
				r1, c1 := y0+1, x0+1
				minR = min(minR, r1)
				maxR = max(maxR, r1)
				minC = min(minC, c1)
				maxC = max(maxC, c1)
				count++
			}
		}
	}
	if maxR < minR || maxC < minC {
		t.Fatalf("no half-block cells found inside popup (%d,%d %dx%d)", popupX, popupY, popupW, popupH)
	}
	cols = maxC - minC + 1
	rows = maxR - minR + 1
	if count != cols*rows {
		t.Fatalf("half-block cells did not form a solid rectangle: count=%d, rect=%dx%d (%d)", count, cols, rows, cols*rows)
	}
	return minR, minC, cols, rows
}

func TestGifSearchPopupKittyAndSixelPlacements(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv(giphy.EnvAPIKey, "")

	for _, sz := range [][2]int{{80, 24}, {130, 40}} {
		t.Run(fmt.Sprintf("%dx%d", sz[0], sz[1]), func(t *testing.T) {
			w, h := sz[0], sz[1]
			now := ts("2026-12-04 12:00")
			m := testModel(w, h, termimg.ModeKitty)
			m.gfx.nowFn = func() time.Time { return now }
			ch := m.chats[0]
			m.openID = ch.ID

			// Ready background chat image must be placed before popup opens and hidden while popup is open.
			bgMD := meta.Media{FileName: "bg-chat.png", Kind: meta.MediaImage, MimeType: "image/png", Width: 120, Height: 90}
			st := m.state(ch.ID)
			st.loaded = true
			st.msgs = []meta.Message{{ID: "m-bg", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{bgMD}, Time: ts("2026-12-04 10:00")}}
			bgKey := mediaKey(bgMD)
			bgEntry := m.gfx.entry(bgKey)
			bgEntry.state = mediaReady
			bgEntry.img = testImg(120, 90)

			primeKittyEncodes(&m)
			_ = m.afterUpdate()
			bgRaw := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
			if !strings.Contains(bgRaw, "a=p,") || !strings.Contains(m.gfx.sig, bgKey) {
				t.Fatalf("expected background chat placement before opening popup, sig=%q", m.gfx.sig)
			}

			// Open GIPHY search and populate items (item 0 has both still and animated previews, item 1 has none cached yet).
			m, _ = m.openGifSearch()
			m.gif.loading = false
			m.gif.missingKey = false
			g0 := giphy.GIF{
				ID:             "hd-0",
				Title:          "Crisp Cat",
				PreviewURL:     "https://media1.giphy.com/media/hd-0/200w_s.gif",
				AnimPreviewURL: "https://media1.giphy.com/media/hd-0/200w.gif",
				Width:          200,
				Height:         150,
				SendSize:       380 * 1024,
			}
			g1 := giphy.GIF{
				ID:         "hd-1",
				Title:      "Pending Dog",
				PreviewURL: "https://media1.giphy.com/media/hd-1/200w_s.gif",
			}
			m.gif.items = []giphy.GIF{g0, g1}

			// 1. Static preview arrives first.
			stillEntry := newMediaEntry()
			stillEntry.state = mediaReady
			stillEntry.img = testImg(200, 150)
			m.gfx.previews[gifPreviewKey(g0)] = stillEntry

			// Measure exact '▀' cell rectangle in ModeBlocks on identical layout.
			mBlocks := m
			mBlocksGfx := *m.gfx
			mBlocksGfx.caps.Mode = termimg.ModeBlocks
			mBlocks.gfx = &mBlocksGfx
			blocksOut := mBlocks.render()
			px, py, pw, ph, listW, paneRows, _, showPrev := m.gifBoxGeometry()
			if !showPrev {
				t.Fatal("expected showPreview=true")
			}
			wantRow, wantCol, wantCols, wantRows := findPopupBlockRect(t, blocksOut, px, py, pw, ph)

			// Verify ModeOff keeps friendly HalfBlocks in the explicit preview pane and emits zero placements.
			mOff := m
			mOffGfx := *m.gfx
			mOffGfx.caps.Mode = termimg.ModeOff
			mOff.gfx = &mOffGfx
			if len(mOff.placements(mOff.visibleMedia())) != 0 || !strings.Contains(mOff.render(), "▀") {
				t.Fatal("ModeOff should render HalfBlocks in explicit popup preview without Kitty/Sixel placements")
			}

			// Verify ModeKitty placement matches the exact 1-based cell rectangle and hides background chat placement.
			places := m.placements(m.visibleMedia())
			if len(places) != 1 {
				t.Fatalf("want 1 popup placement (background hidden), got %+v", places)
			}
			p := places[0]
			if p.key != gifPreviewKey(g0) {
				t.Fatalf("placement key = %q, want %q", p.key, gifPreviewKey(g0))
			}
			if p.row != wantRow || p.col != wantCol || p.cols != wantCols || p.rows != wantRows {
				t.Fatalf("placement (%d,%d %dx%d) != rendered HalfBlocks rect (%d,%d %dx%d)",
					p.row, p.col, p.cols, p.rows, wantRow, wantCol, wantCols, wantRows)
			}
			if p.row < py+2 || p.row+p.rows-1 > py+1+paneRows || p.col < px+listW+4 || p.col+p.cols-1 > px+pw-1 {
				t.Fatalf("placement (%d,%d %dx%d) outside preview pane bounds", p.row, p.col, p.cols, p.rows)
			}

			// Rendered ModeKitty screen must have blank spaces across the entire placement rect and uncovered metadata below.
			kittyOut := m.render()
			kittyLines := strings.Split(kittyOut, "\n")
			if len(kittyLines) != h {
				t.Fatalf("got %d lines, want %d", len(kittyLines), h)
			}
			for i, l := range kittyLines {
				if lw := ansi.StringWidth(l); lw != w {
					t.Fatalf("line %d width %d != %d", i, lw, w)
				}
			}
			for r1 := p.row; r1 < p.row+p.rows; r1++ {
				plain := ansi.Strip(kittyLines[r1-1])
				gotCells := cellSlice(plain, p.col, p.cols)
				if gotCells != strings.Repeat(" ", p.cols) {
					t.Fatalf("row %d placement cells not blank: %q", r1, gotCells)
				}
			}
			belowPlain := ansi.Strip(strings.Join(kittyLines[p.row+p.rows:], "\n"))
			for _, metaTok := range []string{"Crisp Cat", "200×150", "380 KB"} {
				if !strings.Contains(belowPlain, metaTok) {
					t.Fatalf("metadata %q missing or covered below image placement:\n%s", metaTok, belowPlain)
				}
			}

			// Sync Kitty graphics for static preview.
			primeKittyEncodes(&m)
			_ = m.afterUpdate()
			rawStill := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
			wantPlaceStill := termimg.KittyPlace(stillEntry.kitty, 1, p.row, p.col, p.cols, p.rows)
			if !strings.Contains(rawStill, termimg.KittyClear) || !strings.Contains(rawStill, wantPlaceStill) {
				t.Fatalf("expected KittyClear + KittyPlace(%d,%d,%d,%d), got %q", p.row, p.col, p.cols, p.rows, rawStill)
			}
			if strings.Contains(rawStill, fmt.Sprintf("i=%d,", bgEntry.kitty)) {
				t.Fatalf("background chat image %d leaked into popup sync", bgEntry.kitty)
			}

			// 2. Animated 3-frame preview arrives: upgrades placement key and swaps frames in place without KittyClear!
			frames := testAnimFrames(200, 150, 100_000_000) // 100ms
			animEntry := newMediaEntry()
			animEntry.state = mediaReady
			animEntry.img = frames[0].Image
			animEntry.frames = frames
			animEntry.kittyIDs = make([]uint32, len(frames))
			res, _ := m.Update(gifAnimPreviewMsg{seq: m.gif.previewSeq, key: gifAnimPreviewKey(g0), e: animEntry})
			m = res.(Model)

			primeKittyEncodes(&m)
			_ = m.afterUpdate()
			rawAnim0 := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
			id0 := animEntry.kittyIDs[0]
			if id0 == 0 || !strings.Contains(rawAnim0, termimg.KittyPlace(id0, 1, p.row, p.col, p.cols, p.rows)) {
				t.Fatalf("animated frame 0 not placed at popup rect: id0=%d raw=%q", id0, rawAnim0)
			}

			// Advance animation tick: frame 0 -> frame 1 swaps in place at p=1 without KittyClear.
			now = now.Add(150_000_000)
			res, tickCmd := m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
			m = res.(Model)
			if animEntry.frameIdx != 1 {
				t.Fatalf("animEntry.frameIdx = %d, want 1", animEntry.frameIdx)
			}
			id1 := animEntry.kittyIDs[1]
			var swapRaw strings.Builder
			for _, msg := range collectImmediateMsgs(tickCmd) {
				if rm, ok := msg.(tea.RawMsg); ok {
					if s := fmt.Sprint(rm.Msg); strings.Contains(s, "\x1b_G") {
						swapRaw.WriteString(s)
					}
				}
			}
			if strings.Contains(swapRaw.String(), termimg.KittyClear) {
				t.Fatalf("in-place popup GIF swap must not emit KittyClear: %q", swapRaw.String())
			}
			if !strings.Contains(swapRaw.String(), termimg.KittyPlace(id1, 1, p.row, p.col, p.cols, p.rows)) {
				t.Fatalf("frame 1 not placed at exact popup coordinates: %q", swapRaw.String())
			}
			if !strings.Contains(swapRaw.String(), fmt.Sprintf("a=d,d=i,i=%d,p=1,", id0)) {
				t.Fatalf("old frame 0 placement not deleted on swap: %q", swapRaw.String())
			}

			// 3. Selection change to unloaded item 1 clears popup placement immediately.
			prevSeq := m.gfx.seq
			res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
			m = res.(Model)
			if len(m.placements(m.visibleMedia())) != 0 || m.gfx.seq == prevSeq {
				t.Fatal("moving to unloaded GIF must clear popup placements and bump gfx.seq")
			}
			clearMove := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
			if !strings.Contains(clearMove, termimg.KittyClear) || strings.Contains(clearMove, "a=p,") {
				t.Fatalf("expected pure KittyClear on selection move, got %q", clearMove)
			}

			// Move back up to item 0 -> restores popup placement, then test query change clearing.
			res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
			m = res.(Model)
			_ = m.syncGraphics(m.gfx.seq)
			if len(m.placements(m.visibleMedia())) != 1 {
				t.Fatal("moving back to cached item 0 should restore popup placement")
			}

			// 4. Query change clears stale items and popup placement immediately.
			m.giphy = &giphy.Client{APIKey: "test-key"}
			prevSeq = m.gfx.seq
			res, _ = m.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
			m = res.(Model)
			if len(m.placements(m.visibleMedia())) != 0 || m.gfx.seq == prevSeq {
				t.Fatal("typing a new search query must clear old popup placement immediately")
			}
			clearQuery := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
			if !strings.Contains(clearQuery, termimg.KittyClear) || strings.Contains(clearQuery, "a=p,") {
				t.Fatalf("expected pure KittyClear on query change, got %q", clearQuery)
			}

			// Restore item 0, sync, then test Tab (gif -> picker) and Ctrl+G (picker -> gif).
			m.gif.loading = false
			m.gif.items = []giphy.GIF{g0}
			m.gif.query = "c"
			_ = m.afterUpdate()
			_ = m.syncGraphics(m.gfx.seq)
			m.lastDir[pickGIF] = t.TempDir()
			prevSeq = m.gfx.seq
			res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
			m = res.(Model)
			if m.gif != nil || m.picker == nil || m.picker.kind != pickGIF {
				t.Fatalf("Tab should switch to pickGIF: gif=%v picker=%v", m.gif, m.picker)
			}
			if len(m.placements(m.visibleMedia())) != 0 || m.gfx.seq == prevSeq {
				t.Fatal("switching Tab to empty picker must clear GIPHY placement")
			}
			clearTab := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
			if !strings.Contains(clearTab, termimg.KittyClear) || strings.Contains(clearTab, "a=p,") {
				t.Fatalf("expected pure KittyClear on Tab to empty picker, got %q", clearTab)
			}

			// Ctrl+G inside picker switches cleanly back to GIPHY search without leaving picker open.
			res, _ = m.Update(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
			m = res.(Model)
			if m.picker != nil || m.gif == nil {
				t.Fatalf("Ctrl+G in picker should switch back to gifSearch: picker=%v gif=%v", m.picker, m.gif)
			}
			m.gif.loading = false
			m.gif.items = []giphy.GIF{g0}
			_ = m.afterUpdate()
			_ = m.syncGraphics(m.gfx.seq)

			// 5. ModeSixel renders Sixel at exact 1-based popup coordinates and updates frames in place.
			m.gfx.caps.Mode = termimg.ModeSixel
			m.gfx.sig, m.gfx.layoutSig, m.gfx.placedFrames, m.gfx.dirty = "", "", nil, true
			*animEntry = mediaEntry{
				state:    mediaReady,
				img:      frames[0].Image,
				frames:   frames,
				kittyIDs: animEntry.kittyIDs,
			}
			sPlaces := m.placements(m.visibleMedia())
			if len(sPlaces) != 1 || sPlaces[0].row != wantRow || sPlaces[0].col != wantCol {
				t.Fatalf("ModeSixel placement mismatch: %+v", sPlaces)
			}
			sc0 := m.sixelCmd(sPlaces[0], 0)
			if sc0 == nil {
				t.Fatal("sixelCmd frame 0 returned nil")
			}
			res, prefetchCmd := m.Update(sc0())
			m = res.(Model)
			for _, msg := range collectImmediateMsgs(prefetchCmd) {
				if sr, ok := msg.(sixelReadyMsg); ok {
					res, _ = m.Update(sr)
					m = res.(Model)
				}
			}
			if animEntry.sixel[[3]int{0, wantCols, wantRows}] == "" || animEntry.sixel[[3]int{1, wantCols, wantRows}] == "" {
				t.Fatal("expected frame 0 and prefetched frame 1 sixels to be cached")
			}
			sixelRaw0 := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
			wantSixelPrefix := fmt.Sprintf("\x1b7\x1b[%d;%dH\x1bP0;1;0q", wantRow, wantCol)
			if !strings.Contains(sixelRaw0, wantSixelPrefix) {
				t.Fatalf("ModeSixel sync missing SixelAt(%d,%d): %q", wantRow, wantCol, sixelRaw0[:min(len(sixelRaw0), 80)])
			}
			now = now.Add(150_000_000)
			res, sixelTickCmd := m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
			m = res.(Model)
			foundSixelSwap := false
			for _, msg := range collectImmediateMsgs(sixelTickCmd) {
				if strings.Contains(fmt.Sprint(msg), wantSixelPrefix) {
					foundSixelSwap = true
				}
			}
			if !foundSixelSwap {
				t.Fatal("ModeSixel animTickMsg should draw next frame in place at popup coordinates")
			}

			// 6. Esc closes GIPHY popup in ModeKitty and restores background chat placement cleanly.
			m.gfx.caps.Mode = termimg.ModeKitty
			m.gfx.sig, m.gfx.layoutSig, m.gfx.placedIDs, m.gfx.dirty = "", "", nil, true
			_ = m.afterUpdate()
			_ = m.syncGraphics(m.gfx.seq)
			prevSeq = m.gfx.seq
			res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
			m = res.(Model)
			if m.gif != nil || m.gfx.seq == prevSeq {
				t.Fatal("Esc must close gifSearch and schedule graphics sync")
			}
			restoreRaw := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
			if !strings.Contains(restoreRaw, termimg.KittyClear) || !strings.Contains(restoreRaw, fmt.Sprintf("i=%d,", bgEntry.kitty)) {
				t.Fatalf("closing popup should clear popup placement and restore background chat image, got %q", restoreRaw)
			}
		})
	}
}

func TestPopupPreviewOverHelpManualAndRecorder(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv(giphy.EnvAPIKey, "")

	now := ts("2026-12-04 12:00")
	m := testModel(100, 30, termimg.ModeKitty)
	m.gfx.nowFn = func() time.Time { return now }
	m.openID = m.chats[0].ID

	// 1. Open ? shortcuts sheet, then open GIPHY search via Ctrl+Space -> g.
	m.showHelp = true
	res, _ := m.Update(tea.KeyPressMsg{Code: ' ', Mod: tea.ModCtrl})
	m = res.(Model)
	if m.pal == nil {
		t.Fatal("Ctrl+Space should open command palette over showHelp")
	}
	res, _ = m.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
	m = res.(Model)
	if m.pal != nil || m.gif == nil || !m.showHelp {
		t.Fatalf("Ctrl+Space g should open gifSearch over showHelp: pal=%v gif=%v showHelp=%v", m.pal, m.gif, m.showHelp)
	}

	g0 := giphy.GIF{
		ID:             "ov-0",
		Title:          "Over Help GIF",
		AnimPreviewURL: "https://media1.giphy.com/media/ov-0/200w.gif",
		Width:          200,
		Height:         150,
	}
	g1 := giphy.GIF{ID: "ov-1", Title: "Second"}
	m.gif.loading = false
	m.gif.missingKey = false
	m.gif.items = []giphy.GIF{g0, g1}

	frames := testAnimFrames(200, 150, 100*time.Millisecond)
	animEntry := newMediaEntry()
	animEntry.state = mediaReady
	animEntry.img = frames[0].Image
	animEntry.frames = frames
	animEntry.kittyIDs = make([]uint32, len(frames))
	res, _ = m.Update(gifAnimPreviewMsg{seq: m.gif.previewSeq, key: gifAnimPreviewKey(g0), e: animEntry})
	m = res.(Model)

	places := m.placements(m.visibleMedia())
	if len(places) != 1 || places[0].key != gifAnimPreviewKey(g0) {
		t.Fatalf("expected active popup placement over showHelp, got %+v", places)
	}
	if !m.gfx.animScheduled {
		t.Fatal("animated GIF preview over showHelp must schedule animation timer")
	}
	primeKittyEncodes(&m)
	_ = m.afterUpdate()
	raw0 := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
	if !strings.Contains(raw0, termimg.KittyPlace(animEntry.kittyIDs[0], 1, places[0].row, places[0].col, places[0].cols, places[0].rows)) {
		t.Fatalf("missing KittyPlace over showHelp: %q", raw0)
	}

	// Opening palette over gifSearch hides placements and blocks click-through to gifSearch.
	res, _ = m.Update(tea.KeyPressMsg{Code: ' ', Mod: tea.ModCtrl})
	m = res.(Model)
	if len(m.placements(m.visibleMedia())) != 0 {
		t.Fatal("command palette over gifSearch must hide popup placements")
	}
	px, py, _, _, _, _, _, _ := m.gifBoxGeometry()
	res, _ = m.Update(tea.MouseClickMsg{X: px + 3, Y: py + 4, Button: tea.MouseLeft})
	m = res.(Model)
	if m.gif.sel != 0 {
		t.Fatalf("click leaked through palette to gifSearch underneath: sel=%d", m.gif.sel)
	}
	// Close palette -> restores gifSearch placement.
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = res.(Model)
	if m.pal != nil || len(m.placements(m.visibleMedia())) != 1 {
		t.Fatal("closing palette should restore gifSearch placement")
	}

	// Esc closes gifSearch, clears Kitty placement, and returns cleanly to showHelp.
	_ = m.syncGraphics(m.gfx.seq)
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = res.(Model)
	if m.gif != nil || !m.showHelp || len(m.placements(m.visibleMedia())) != 0 || m.gfx.animScheduled {
		t.Fatalf("Esc should close gifSearch and return cleanly to showHelp: gif=%v showHelp=%v", m.gif, m.showHelp)
	}
	clearHelp := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
	if !strings.Contains(clearHelp, termimg.KittyClear) || strings.Contains(clearHelp, "a=p,") {
		t.Fatalf("expected pure KittyClear returning to showHelp, got %q", clearHelp)
	}

	// 2. Open photo picker via Ctrl+Space -> a while showManual and vrec are active.
	m.showHelp = false
	m.showManual = true
	m.vrec = &voiceRec{state: recReview, chat: m.chats[0], dur: 2 * time.Second}
	dir := t.TempDir()
	photoPath := filepath.Join(dir, "pic.png")
	if err := os.WriteFile(photoPath, tinyPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}
	secondPath := filepath.Join(dir, "pic2.png")
	if err := os.WriteFile(secondPath, tinyPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}
	m.lastDir[pickPhoto] = dir

	res, _ = m.Update(tea.KeyPressMsg{Code: ' ', Mod: tea.ModCtrl})
	m = res.(Model)
	res, openCmd := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	m = res.(Model)
	for _, msg := range collectImmediateMsgs(openCmd) {
		if pm, ok := msg.(previewMsg); ok {
			res, _ = m.Update(pm)
			m = res.(Model)
		}
	}
	pPlaces := m.placements(m.visibleMedia())
	if len(pPlaces) != 1 || pPlaces[0].key != photoPath {
		t.Fatalf("expected picker placement over showManual + vrec, got %+v", pPlaces)
	}

	// Wheel scrolls picker even with vrec/showManual underneath, and paste goes into picker.
	res, _ = m.Update(tea.MouseWheelMsg{X: 10, Y: 10, Button: tea.MouseWheelDown})
	m = res.(Model)
	if m.picker.sel == 0 {
		t.Fatal("wheel down should scroll picker even when vrec is underneath")
	}
	res, _ = m.Update(tea.PasteMsg{Content: "pic.png"})
	m = res.(Model)
	if m.picker.filter != "pic.png" {
		t.Fatalf("paste should filter picker even when vrec/showManual are underneath, got %q", m.picker.filter)
	}

	// Fatal error suppresses popup rendering and placements cleanly.
	mFatal := m
	mFatal.fatal = "session expired"
	if pop, _, _ := mFatal.popup(); pop != nil {
		t.Fatal("popup() must return nil when fatal error is active")
	}
	if len(mFatal.placements(mFatal.visibleMedia())) != 0 {
		t.Fatal("placements() must return nil when fatal error is active")
	}

	// Esc clears filter, second Esc closes picker, emits KittyClear, and returns cleanly to vrec/showManual.
	_ = m.syncGraphics(m.gfx.seq)
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = res.(Model)
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = res.(Model)
	if m.picker != nil || m.vrec == nil || !m.showManual || len(m.placements(m.visibleMedia())) != 0 {
		t.Fatalf("closing picker should return to vrec/showManual with zero placements: picker=%v vrec=%v", m.picker, m.vrec)
	}
	clearRec := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
	if !strings.Contains(clearRec, termimg.KittyClear) || strings.Contains(clearRec, "a=p,") {
		t.Fatalf("expected pure KittyClear returning to vrec, got %q", clearRec)
	}
}
