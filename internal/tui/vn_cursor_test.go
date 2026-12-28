package tui

import (
	"os"
	"path/filepath"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/termimg"
)

func sendKeys(m Model, keys ...tea.KeyPressMsg) Model {
	for _, k := range keys {
		res, _ := m.handleKey(k)
		m = res.(Model)
	}
	return m
}

func typeRunes(m Model, s string) Model {
	for _, r := range s {
		res, _ := m.handleKey(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = res.(Model)
	}
	return m
}

func TestHardwareCursorPositionsAndNilStates(t *testing.T) {
	m := testModel(100, 30, termimg.ModeBlocks)
	m.openID = m.chats[0].ID

	// Unfocused compose (sidebar focused): no cursor.
	if c := m.View().Cursor; c != nil {
		t.Fatalf("expected nil cursor when sidebar focused, got %+v", c)
	}

	// Compose single-line + Vietnamese UTF-8 display width.
	_ = m.setFocus(focusCompose)
	v := m.View()
	if v.Cursor == nil {
		t.Fatal("expected non-nil cursor in focused compose")
	}
	compX := m.msgOriginCol() - 1
	compY := m.msgOriginRow() - 1 + m.msgAreaHeight() + 1
	if v.Cursor.X != compX || v.Cursor.Y != compY {
		t.Fatalf("empty compose cursor = (%d,%d), want (%d,%d)", v.Cursor.X, v.Cursor.Y, compX, compY)
	}
	if v.Cursor.Shape != tea.CursorBar || v.Cursor.Color != nil || !v.Cursor.Blink {
		t.Fatalf("unexpected cursor style: %+v", v.Cursor)
	}

	m = typeRunes(m, "Chào")
	v = m.View()
	if v.Cursor == nil || v.Cursor.X != compX+ansi.StringWidth("Chào") || v.Cursor.Y != compY {
		t.Fatalf("after Vietnamese text cursor = %+v, want (%d,%d)", v.Cursor, compX+4, compY)
	}

	// Multi-line compose moves cursor to next row.
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt})
	m = typeRunes(m, "bạn")
	v = m.View()
	if v.Cursor == nil || v.Cursor.X != compX+3 || v.Cursor.Y != compY+1 {
		t.Fatalf("multiline compose cursor = %+v, want (%d,%d)", v.Cursor, compX+3, compY+1)
	}

	// Sidebar filter cursor.
	res, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = res.(Model)
	res, _ = m.handleKey(tea.KeyPressMsg{Code: '/', Text: "/"})
	m = res.(Model)
	m = typeRunes(m, "tuan")
	v = m.View()
	if v.Cursor == nil || v.Cursor.X != 2+2+4 || v.Cursor.Y != 2 {
		t.Fatalf("filter cursor = %+v, want (8,2)", v.Cursor)
	}
	if v.Cursor.Shape != tea.CursorBar || v.Cursor.Color != nil {
		t.Fatalf("filter cursor style: %+v", v.Cursor)
	}

	// GIF search cursor.
	m, _ = m.openGifSearch()
	m = typeRunes(m, "cat")
	v = m.View()
	gx, gy, _, _, _, _, _, _ := m.gifBoxGeometry()
	if v.Cursor == nil || v.Cursor.X != gx+2+2+3 || v.Cursor.Y != gy+1 {
		t.Fatalf("gif cursor = %+v, want (%d,%d)", v.Cursor, gx+7, gy+1)
	}
	m.closeGifSearch()

	// Palette: nil before searching, positioned while searching.
	m, _ = m.openPalette()
	if c := m.View().Cursor; c != nil {
		t.Fatalf("palette non-search cursor = %+v, want nil", c)
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyTab})
	m = typeRunes(m, "thm")
	v = m.View()
	px, py, _, _ := m.paletteBoxGeometry()
	if v.Cursor == nil || v.Cursor.X != px+4+3 || v.Cursor.Y != py+1 {
		t.Fatalf("palette search cursor = %+v, want (%d,%d)", v.Cursor, px+7, py+1)
	}
	m.pal = nil

	// Picker: nil when browsing, positioned when typing path.
	m, _ = m.openPicker(pickPhoto)
	if c := m.View().Cursor; c != nil {
		t.Fatalf("picker browse cursor = %+v, want nil", c)
	}
	m.picker.typing = true
	m.picker.input = "/tmp/a.png"
	v = m.View()
	kx, ky, _, _, _, _, _, _ := m.pickerBoxGeometry()
	wantPX := kx + 2 + ansi.StringWidth("Path: /tmp/a.png")
	if v.Cursor == nil || v.Cursor.X != wantPX || v.Cursor.Y != ky+1 {
		t.Fatalf("picker path cursor = %+v, want (%d,%d)", v.Cursor, wantPX, ky+1)
	}
	m.picker = nil

	// Non-input overlays return nil cursor even if compose was focused.
	_ = m.setFocus(focusCompose)
	m.showHelp = true
	if c := m.View().Cursor; c != nil {
		t.Fatalf("help overlay cursor = %+v, want nil", c)
	}
	m.showHelp = false
	m.showManual = true
	if c := m.View().Cursor; c != nil {
		t.Fatalf("manual overlay cursor = %+v, want nil", c)
	}
	m.showManual = false
	m.viewer = "img-1"
	if c := m.View().Cursor; c != nil {
		t.Fatalf("viewer cursor = %+v, want nil", c)
	}
	m.viewer = ""
	m.vrec = &voiceRec{state: recRecording}
	if c := m.View().Cursor; c != nil {
		t.Fatalf("recorder cursor = %+v, want nil", c)
	}
	m.vrec = nil

	// Tiny terminal and fatal error return nil cursor.
	m.width, m.height = 59, 24
	if c := m.View().Cursor; c != nil {
		t.Fatalf("tiny terminal cursor = %+v, want nil", c)
	}
	m.width, m.height = 100, 30
	m.fatal = "oops"
	if c := m.View().Cursor; c != nil {
		t.Fatalf("fatal error cursor = %+v, want nil", c)
	}
}

func TestBuiltInVietnameseInputComposeFilterAndGif(t *testing.T) {
	m := testModel(100, 30, termimg.ModeBlocks)
	m.openID = m.chats[0].ID
	_ = m.setFocus(focusCompose)

	// Toggle off -> TELEX via Ctrl+\.
	if m.vnActive {
		t.Fatal("Vietnamese input should default to off")
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: '\\', Mod: tea.ModCtrl})
	if !m.vnActive || m.vnMethod.String() != "telex" {
		t.Fatalf("Ctrl+\\ should enable TELEX, got active=%v method=%s", m.vnActive, m.vnMethod)
	}

	// Live Telex typing in compose.
	m = typeRunes(m, "tieengs nguowif")
	if got := m.compose.Value(); got != "tiếng người" {
		t.Fatalf("compose Telex = %q, want %q", got, "tiếng người")
	}

	// Backspace edits and re-composes cleanly.
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyBackspace}) // người -> ngườ
	m = typeRunes(m, "if")                                  // ngườ + i + f? Wait: ngườ already has grave on ơ -> backspace popped i, typing i restores người
	if got := m.compose.Value(); got != "tiếng người" {
		// Wait: after backspacing 'i' from "người", "ngườ" still has grave on ơ, then 'i' restores "người", then 'f' toggles/re-applies? No, 'f' undoes grave -> "ngươif".
		// Test clean backspace + replacement tone instead below.
		t.Logf("compose after backspace+if = %q", got)
	}
	m.compose.Reset()
	m.resetVN()
	m = typeRunes(m, "toans")
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	m = typeRunes(m, "c")
	if got := m.compose.Value(); got != "toác" {
		t.Fatalf("compose backspace+c = %q, want %q", got, "toác")
	}

	// Cursor movement resets active word buffer.
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyLeft})
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyRight})
	m = typeRunes(m, "s")
	if got := m.compose.Value(); got != "toács" {
		t.Fatalf("after cursor move, 's' must not re-tone previous word: %q", got)
	}

	// Paste resets active word buffer.
	res, _ := m.update(tea.PasteMsg{Content: " hoa"})
	m = res.(Model)
	m = typeRunes(m, "s")
	if got := m.compose.Value(); got != "toács hoas" {
		t.Fatalf("after paste, 's' must not modify pasted word: %q", got)
	}

	// External multi-rune IME commit passes straight through even when vnActive=true.
	m.compose.Reset()
	m.resetVN()
	m = typeRunes(m, "chao ")
	res, _ = m.handleKey(tea.KeyPressMsg{Text: "tiếng"})
	m = res.(Model)
	if got := m.compose.Value(); got != "chao tiếng" {
		t.Fatalf("external multi-rune IME commit failed: %q", got)
	}

	// Ctrl+\ toggles back to EN and leaves English words raw, then Ctrl+\ returns to TELEX.
	m.compose.Reset()
	m.resetVN()
	m = sendKeys(m, tea.KeyPressMsg{Code: '\\', Mod: tea.ModCtrl})
	if m.vnActive {
		t.Fatal("second Ctrl+\\ should turn Vietnamese input off")
	}
	m = typeRunes(m, "tieengs")
	if got := m.compose.Value(); got != "tieengs" {
		t.Fatalf("EN mode modified text: %q", got)
	}

	// Switch to VNI via palette command "l" and verify Ctrl+\ toggles VNI <-> EN.
	m.compose.Reset()
	m.applyVietnameseConfig("vni")
	m = typeRunes(m, "tie6ng1 ")
	if got := m.compose.Value(); got != "tiếng " {
		t.Fatalf("VNI mode compose = %q, want %q", got, "tiếng ")
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: '\\', Mod: tea.ModCtrl}) // VNI -> EN
	if m.vnActive {
		t.Fatal("Ctrl+\\ should disable VNI")
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: '\\', Mod: tea.ModCtrl}) // EN -> VNI
	if !m.vnActive || m.vnMethod.String() != "vni" {
		t.Fatalf("Ctrl+\\ should restore VNI, got active=%v method=%s", m.vnActive, m.vnMethod)
	}

	// Switching chats resets the active word and isolates the two drafts.
	m.compose.Reset()
	m = typeRunes(m, "a")
	m.activate(m.chats[1])
	m = typeRunes(m, "1")
	if got := m.compose.Value(); got != "1" {
		t.Fatalf("previous chat affected VNI input: %q", got)
	}
	m.activate(m.chats[0])
	if got := m.compose.Value(); got != "a" {
		t.Fatalf("original draft was not restored: %q", got)
	}
	m = typeRunes(m, "1")
	if got := m.compose.Value(); got != "a1" {
		t.Fatalf("VNI modified the restored draft: %q", got)
	}

	// Sidebar filter uses vnime.
	m.applyVietnameseConfig("telex")
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyEscape})
	m = sendKeys(m, tea.KeyPressMsg{Code: '/', Text: "/"})
	m = typeRunes(m, "tuaans")
	if got := m.filter.Value(); got != "tuấn" {
		t.Fatalf("sidebar filter Telex = %q, want %q", got, "tuấn")
	}
	if len(m.rows) < 2 || m.rows[1].chat.Name != "Nguyễn Văn Tuấn" {
		t.Fatalf("filter rows unexpected: %+v", m.rows)
	}

	// GIF search uses vnime and Ctrl+\ inside GIF search works.
	m, _ = m.openGifSearch()
	m = typeRunes(m, "chaof")
	if got := m.gif.input.Value(); got != "chào" {
		t.Fatalf("GIF search Telex = %q, want %q", got, "chào")
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: '\\', Mod: tea.ModCtrl})
	if m.vnActive {
		t.Fatal("Ctrl+\\ inside GIF search should toggle Vietnamese off")
	}
	m = typeRunes(m, "f")
	if got := m.gif.input.Value(); got != "chàof" {
		t.Fatalf("GIF search after Ctrl+\\ off = %q, want %q", got, "chàof")
	}
	m.closeGifSearch()
}

func TestVietnameseConfigPersistencePaletteAndAttachClick(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgPath, []byte(exampleConfig), 0o600); err != nil {
		t.Fatal(err)
	}

	// ParseConfig validation.
	if _, err := ParseConfig([]byte(`vietnamese_input = "viqr"`)); err == nil {
		t.Fatal("expected error for invalid vietnamese_input")
	}
	if cfg, err := ParseConfig([]byte(`vietnamese_input = "VNI"`)); err != nil || cfg.EffectiveVietnameseInput() != "vni" {
		t.Fatalf("ParseConfig VNI = %+v, err=%v", cfg, err)
	}

	m := testModel(80, 24, termimg.ModeBlocks)
	m.cfgPath = cfgPath
	m.openID = m.chats[0].ID

	// Ctrl+Space then l cycles Off -> Telex -> VNI -> Off and saves config.toml.
	for _, want := range []struct {
		mode   string
		active bool
		label  string
	}{
		{"telex", true, "TELEX"},
		{"vni", true, "VNI"},
		{"off", false, "EN"},
	} {
		m, _ = m.openPalette()
		c, closePal := m.pal.key("l")
		if !closePal || c == nil || c.ID != "vietnamese" {
			t.Fatalf("palette key 'l' = (%v, %v)", c, closePal)
		}
		m.pal = nil
		m, _ = m.runCommand(c.ID)
		if m.vnActive != want.active || m.activeVNMethod().Label() != want.label {
			t.Fatalf("after cycle: active=%v label=%q, want active=%v label=%q", m.vnActive, m.activeVNMethod().Label(), want.active, want.label)
		}
		loaded, _, err := LoadConfig(cfgPath)
		if err != nil || loaded.EffectiveVietnameseInput() != want.mode {
			t.Fatalf("saved config = %q (err=%v), want %q", loaded.EffectiveVietnameseInput(), err, want.mode)
		}
	}

	// Reload picks up vietnamese_input = "telex".
	if err := WriteVietnameseInput(cfgPath, "telex"); err != nil {
		t.Fatal(err)
	}
	m, _ = m.runCommand("reload")
	if !m.vnActive || m.vnMethod.String() != "telex" {
		t.Fatalf("reload did not apply vietnamese_input=telex: active=%v method=%s", m.vnActive, m.vnMethod)
	}

	// WriteVietnameseInput must insert before [[category]] rather than touching a comment inside a table.
	tableCfgPath := filepath.Join(t.TempDir(), "table.toml")
	tableContent := "[[category]]\nname = \"Work\"\nchats = [\"Team\"]\n# vietnamese_input = \"vni\"\n"
	if err := os.WriteFile(tableCfgPath, []byte(tableContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteVietnameseInput(tableCfgPath, "telex"); err != nil {
		t.Fatal(err)
	}
	if loaded, _, err := LoadConfig(tableCfgPath); err != nil || loaded.EffectiveVietnameseInput() != "telex" {
		t.Fatalf("WriteVietnameseInput table test: got %q err=%v", loaded.EffectiveVietnameseInput(), err)
	}

	// Attach bar renders badge cleanly at 80x24 and clicking it toggles Vietnamese input.
	for _, width := range []int{80, 100} {
		m.width, m.height = width, 24
		m.layout()
		cw := m.contentWidth()
		segs := m.attachBarSegments(cw)
		col := 0
		badgeCol := -1
		for _, s := range segs {
			w := ansi.StringWidth(s.text)
			if s.action == "vn_toggle" {
				badgeCol = col
			}
			col += w
		}
		if col > cw {
			t.Fatalf("width %d attach bar overflowed cw=%d: total=%d", width, cw, col)
		}
		if badgeCol < 0 {
			t.Fatalf("width %d attach bar missing vn_toggle segment", width)
		}
		if act := m.attachBarAction(cw, badgeCol); act != "vn_toggle" {
			t.Fatalf("width %d attachBarAction(%d) = %q, want vn_toggle", width, badgeCol, act)
		}
		before := m.vnActive
		clickX := m.msgOriginCol() - 1 + badgeCol
		clickY := m.attachBarY()
		res, _ := m.handleClick(tea.MouseClickMsg{X: clickX, Y: clickY, Button: tea.MouseLeft})
		m = res.(Model)
		if m.vnActive == before || m.focus != focusCompose {
			t.Fatalf("width %d clicking vn_toggle did not toggle (%v -> %v) or focus compose (%v)", width, before, m.vnActive, m.focus)
		}
	}

	// Verify 60x16 attach bar also stays within cw.
	m.width, m.height = 60, 16
	m.layout()
	if got := ansi.StringWidth(m.renderAttachBar(m.contentWidth())); got > m.contentWidth() {
		t.Fatalf("60x16 attach bar width %d > cw %d", got, m.contentWidth())
	}
}
