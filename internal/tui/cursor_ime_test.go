package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/giphy"
	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/termimg"
)

func TestHardwareCursorPlacement(t *testing.T) {
	m := testModel(100, 30, termimg.ModeOff)
	ch := meta.Chat{ID: 1, Name: "Lan"}
	m.chats = []meta.Chat{ch}
	m.rebuildRows()
	st := m.state(1)
	st.loaded = true
	st.msgs = []meta.Message{{ID: "m1", SenderName: "Lan", Text: "chào bạn", Time: time.Now()}}
	_ = m.activate(ch)

	// No input active: Cursor must be nil in sidebar and messages focus.
	m.focus = focusSidebar
	m.filtering = false
	if c := m.View().Cursor; c != nil {
		t.Fatalf("expected nil cursor on unfocused sidebar, got %+v", c)
	}
	m.focus = focusMessages
	if c := m.View().Cursor; c != nil {
		t.Fatalf("expected nil cursor in message pane, got %+v", c)
	}

	// Compose box with single-line and multi-line Vietnamese UTF-8 text.
	m.focus = focusCompose
	_ = m.compose.Focus()
	m.layout()
	m.compose.SetValue("tiếng việt")
	v := m.View()
	if v.Cursor == nil {
		t.Fatal("expected non-nil hardware cursor in compose box")
	}
	sideW := m.sidebarWidth()
	if v.Cursor.X <= sideW+1 || v.Cursor.X >= m.width-2 || v.Cursor.Y < m.height-m.composeH()-4 || v.Cursor.Y >= m.height-2 {
		t.Fatalf("compose cursor out of compose box bounds: %+v (width=%d height=%d sideW=%d)", v.Cursor, m.width, m.height, sideW)
	}
	singleY := v.Cursor.Y
	m.compose.SetValue("dòng 1\ndòng 2 tiếng việt")
	v2 := m.View()
	if v2.Cursor == nil || v2.Cursor.Y <= singleY {
		t.Fatalf("expected second-line compose cursor below row %d, got %+v", singleY, v2.Cursor)
	}

	// Sidebar filter cursor stays inside sidebar filter row.
	m.focus = focusSidebar
	m.compose.Blur()
	m.filtering = true
	_ = m.filter.Focus()
	m.filter.SetValue("anh")
	fv := m.View()
	if fv.Cursor == nil || fv.Cursor.X < 2 || fv.Cursor.X >= sideW-1 || fv.Cursor.Y != 2 {
		t.Fatalf("filter cursor out of sidebar filter row bounds: %+v (sideW=%d)", fv.Cursor, sideW)
	}
	m.filtering = false

	// Palette search cursor sits inside palette input line and renders no fake caret.
	m, _ = m.openPalette()
	m.pal.searching = true
	m.pal.query = "tiếng"
	pv := m.View()
	px, py, pw, _ := m.paletteBoxGeometry()
	if pv.Cursor == nil || pv.Cursor.X <= px || pv.Cursor.X >= px+pw-1 || pv.Cursor.Y != py+1 {
		t.Fatalf("palette cursor out of bounds: %+v box=(%d,%d w=%d)", pv.Cursor, px, py, pw)
	}
	if strings.Contains(ansi.Strip(m.render()), "▏") {
		t.Fatal("palette rendered fake virtual caret")
	}
	m.pal = nil

	// File picker filter & typing cursor stay inside picker input line.
	m.lastDir[pickPhoto] = t.TempDir()
	m, _ = m.openPicker(pickPhoto)
	m.picker.filter = "ảnh"
	pkv := m.View()
	pkx, pky, _, _, pkListW, _, _, _ := m.pickerBoxGeometry()
	if pkv.Cursor == nil || pkv.Cursor.Y != pky+2 || pkv.Cursor.X <= pkx || pkv.Cursor.X > pkx+pkListW {
		t.Fatalf("picker filter cursor out of bounds: %+v box=(%d,%d listW=%d)", pkv.Cursor, pkx, pky, pkListW)
	}
	m.picker.typing = true
	m.picker.input = "~/"
	pkvTypingShort := m.View()
	m.picker.input = "~/ảnh/hình.png"
	pkv2 := m.View()
	if pkv2.Cursor == nil || pkv2.Cursor.Y != pky+1 || pkv2.Cursor.X <= pkvTypingShort.Cursor.X || pkv2.Cursor.X > pkx+pkListW {
		t.Fatalf("picker typing cursor didn't advance cleanly: %+v vs %+v (listW=%d)", pkv2.Cursor, pkvTypingShort.Cursor, pkListW)
	}
	m.picker = nil

	// GIPHY search cursor sits inside GIPHY search input line.
	m, _ = m.openGifSearch()
	m.gif.input.SetValue("cười")
	gv := m.View()
	gx, gy, _, _, _, _, _, _ := m.gifBoxGeometry()
	if gv.Cursor == nil || gv.Cursor.Y != gy+1 || gv.Cursor.X <= gx {
		t.Fatalf("gif search cursor out of bounds: %+v box=(%d,%d)", gv.Cursor, gx, gy)
	}
	m.closeGifSearch()

	// Viewer, help, and manual hide the hardware cursor.
	m.viewer = "k1"
	if c := m.View().Cursor; c != nil {
		t.Fatalf("viewer should hide cursor, got %+v", c)
	}
	m.viewer = ""
	m.showHelp = true
	if c := m.View().Cursor; c != nil {
		t.Fatalf("help should hide cursor, got %+v", c)
	}
	m.showHelp = false
	m.showManual = true
	if c := m.View().Cursor; c != nil {
		t.Fatalf("manual should hide cursor, got %+v", c)
	}
	_ = giphy.GIF{}
}

func TestIMEMultiRuneCommitPaletteAndPicker(t *testing.T) {
	m := testModel(100, 30, termimg.ModeOff)
	ch := meta.Chat{ID: 1, Name: "Lan"}
	m.chats = []meta.Chat{ch}
	m.openID = 1

	// Multi-rune IME commits into palette search (without dropping multi-rune Text).
	m, _ = m.openPalette()
	res, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	m = res.(Model)
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyExtended, Text: "tiếng"})
	m = res.(Model)
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyExtended, Text: " việt"})
	m = res.(Model)
	if m.pal == nil || m.pal.query != "tiếng việt" {
		t.Fatalf("palette IME query = %q, want %q", func() string {
			if m.pal == nil {
				return "<nil>"
			}
			return m.pal.query
		}(), "tiếng việt")
	}
	if strings.Contains(ansi.Strip(m.render()), "▏") {
		t.Fatal("palette should not render fake caret during IME search")
	}
	m.pal = nil

	// Multi-rune IME commits into picker filter mode.
	m.lastDir[pickFile] = t.TempDir()
	m, _ = m.openPicker(pickFile)
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyExtended, Text: "tiếng"})
	m = res.(Model)
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyExtended, Text: " việt"})
	m = res.(Model)
	if m.picker == nil || m.picker.filter != "tiếng việt" {
		t.Fatalf("picker IME filter = %q, want %q", m.picker.filter, "tiếng việt")
	}
	if strings.Contains(ansi.Strip(m.render()), "▏") {
		t.Fatal("picker should not render fake caret during IME filter")
	}

	// Switch picker to path/URL typing mode with ':' then send multi-rune IME commit.
	res, _ = m.Update(tea.KeyPressMsg{Code: ':', Text: ":"})
	m = res.(Model)
	res, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyExtended, Text: "hình"})
	m = res.(Model)
	if !m.picker.typing || !strings.HasSuffix(m.picker.input, "hình") {
		t.Fatalf("picker typing IME input = %q (typing=%v)", m.picker.input, m.picker.typing)
	}
}
