package tui

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/meta"
)

func selectAction(t *testing.T, m Model, id string) Model {
	t.Helper()
	m, _ = m.openDialog("actions")
	if m.dialog == nil {
		t.Fatal(m.errText)
	}
	for i, item := range m.dialog.visible {
		if item.id == id {
			m.dialog.sel = i
			m, _ = m.choose(false)
			return m
		}
	}
	t.Fatalf("action %s unavailable", id)
	return m
}

func TestEditUnsendAndFailedEdit(t *testing.T) {
	m := setupReplyModel(80, 24)
	m.selMsg = "m1"
	m, _ = m.openDialog("actions")
	for _, it := range m.dialog.visible {
		if it.id == "edit" || it.id == "unsend" {
			t.Fatal("received message had owner actions")
		}
	}
	m.dialog = nil
	m.selMsg = "m2"
	m.compose.SetValue("new draft")
	m = selectAction(t, m, "edit")
	if m.dialog.editor.Value() != "replying now" {
		t.Fatal("incorrect initial edit")
	}
	m.dialog.editor.SetValue("updated\ntext")
	var calls int
	m.changeFn = func(_ context.Context, ch meta.Chat, msg meta.Message, text string, unsend bool) error {
		calls++
		if ch.ID != 201 || msg.ID != "m2" || (!unsend && text != "updated\ntext") || unsend != (calls == 3) {
			t.Fatalf("wrong change: %v %v %q %v", ch.ID, msg.ID, text, unsend)
		}
		if calls == 1 {
			return errors.New("offline")
		}
		return nil
	}
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}
	for attempt := 1; attempt <= 2; attempt++ {
		var cmd tea.Cmd
		m, cmd = m.dialogKey(enter)
		if cmd == nil || !m.changing["m2"] {
			t.Fatal("change not scheduled")
		}
		if _, duplicate := m.dialogKey(enter); duplicate != nil {
			t.Fatal("duplicate edit")
		}
		res, _ := m.update(cmd())
		m = res.(Model)
		if attempt == 1 && (m.dialog == nil || m.dialog.editor.Value() != "updated\ntext" || !strings.Contains(m.errText, "offline")) {
			t.Fatal("lost edit after failure")
		}
	}
	msg, _ := m.selectedMessage()
	if m.dialog != nil || !msg.Edited || msg.Text != "updated\ntext" || m.compose.Value() != "new draft" {
		t.Fatal("incorrect edit result")
	}
	m = selectAction(t, m, "unsend")
	m, cmd := m.dialogKey(enter)
	if cmd != nil || calls != 2 || m.dialog != nil {
		t.Fatal("unsend should default to cancel")
	}
	m = selectAction(t, m, "unsend")
	m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyDown})
	m, cmd = m.dialogKey(enter)
	res, _ := m.update(cmd())
	m = res.(Model)
	msg, _ = m.selectedMessage()
	if calls != 3 || !msg.Unsent || msg.Body != "[message unsent]" || msg.ReplyTo != nil {
		t.Fatalf("unsend: %+v", msg)
	}
	m.handleEvent(meta.ChangeEvent{ChatID: 201, MessageID: "m2", Text: "stale"})
	if msg, _ = m.selectedMessage(); !msg.Unsent || msg.Text == "stale" {
		t.Fatal("stale edit restored unsent text")
	}
}

func TestForwardConfirmationAndDestination(t *testing.T) {
	m := setupReplyModel(80, 24)
	m.selMsg = "m1"
	m.compose.SetValue("stay here")
	m.sendReplyFn = func(_ context.Context, ch meta.Chat, text string, target meta.Message) (meta.Message, error) {
		if ch.ID != 500 || text != "first question" || target.ID != "" {
			t.Fatalf("wrong copy: %v %s %v", ch.ID, text, target.ID)
		}
		return meta.Message{ID: "copy", ChatID: 500, FromMe: true, Text: text}, nil
	}
	for i := 0; i < 3; i++ {
		m = selectAction(t, m, "forward")
		m = typeRunes(m, "bob")
		m, cmd := m.choose(false)
		if cmd != nil || m.dialog.kind != "sendCopy" || !strings.Contains(ansi.Strip(m.render()), "[plain] Bob") {
			t.Fatal("destination not confirmed")
		}
		if i > 0 {
			m.dialog.move(1)
		}
		if i == 1 {
			m.chats[1].Encrypted = true
		}
		m, cmd = m.choose(false)
		m.chats[1].Encrypted = false
		if i < 2 {
			if cmd != nil || m.sending != 0 {
				t.Fatal("sent without valid confirmation")
			}
			continue
		}
		m.finishSend(cmd().(sentMsg))
		if m.openID != 201 || m.compose.Value() != "stay here" || m.states[500].msgs[0].ID != "copy" {
			t.Fatal("copy affected source")
		}
	}
}

func TestDialogSearchEmojiGalleryAndLayouts(t *testing.T) {
	for _, sz := range [][2]int{{60, 16}, {80, 24}, {130, 40}} {
		m := setupReplyModel(sz[0], sz[1])
		m.states[201].msgs[0].Text = "Đường phố"
		md := meta.Media{Kind: meta.MediaImage, FileName: "test.png"}
		m.states[201].msgs[0].Media = []meta.Media{md}
		m.gfx.entry(mediaKey(md)).img = testImg(96, 54)
		m.selMsg = "m2"
		m.compose.SetValue("draft")
		for _, kind := range []string{"settings", "actions", "find", "gallery", "emoji", "edit", "forward", "unsend"} {
			var pop Model
			switch kind {
			case "edit", "forward", "unsend":
				pop = selectAction(t, m, kind)
			default:
				pop, _ = m.openDialog(kind)
			}
			lines := strings.Split(ansi.Strip(pop.render()), "\n")
			if len(lines) != m.height {
				t.Fatalf("%s %v wrong height", kind, sz)
			}
			for i, line := range lines {
				if ansi.StringWidth(line) != m.width {
					t.Fatalf("%s %v row %d width: %q", kind, sz, i, line)
				}
			}
			if pop.dialog.search != nil || pop.dialog.editor != nil {
				if c := pop.activeCursor(); c == nil || c.X >= m.width || c.Y >= m.height {
					t.Fatalf("%s cursor: %v", kind, c)
				}
			}
		}
		m = sendKeys(m, tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
		m = typeRunes(m, "duong")
		if len(m.dialog.visible) != 1 {
			t.Fatal("accent-insensitive search failed")
		}
		m, _ = m.choose(false)
		if m.selMsg != "m1" || m.focus != focusMessages {
			t.Fatal("search did not jump to message")
		}
		m, _ = m.openDialog("gallery")
		if len(m.dialog.visible) != 1 {
			t.Fatal("missing gallery entry")
		}
		m = sendKeys(m, tea.KeyPressMsg{Code: tea.KeyTab})
		if m.selMsg != "m1" || m.dialog != nil {
			t.Fatal("gallery jump failed")
		}
		m = sendKeys(m, tea.KeyPressMsg{Code: 'e', Mod: tea.ModCtrl})
		m = typeRunes(m, "rocket")
		x, y, _, _, _, _ := m.dialogGeometry()
		res, _ := m.handleClick(tea.MouseClickMsg{X: x + 3, Y: y + 2, Button: tea.MouseLeft})
		m = res.(Model)
		if m.compose.Value() != "draft🚀" || m.recentEmoji[0] != "🚀" || m.focus != focusCompose {
			t.Fatal("emoji insertion failed")
		}
	}
}

func TestClipboardAndDroppedFileConfirmation(t *testing.T) {
	m := setupReplyModel(60, 16)
	m.setFocus(focusCompose)
	path := filepath.Join(t.TempDir(), "test file.PNG")
	var data bytes.Buffer
	if err := png.Encode(&data, testImg(32, 28)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if droppedFile("file://"+strings.ReplaceAll(path, " ", "%20")) != path || droppedFile("file://remote"+path) != "" ||
		droppedFile(path+"\n"+path) != "" || autoKind(path) != pickPhoto || autoKind("x.mp4") != pickVideo || autoKind("doc.pdf") != pickFile {
		t.Fatal("drop detection")
	}
	res, cmd := m.update(tea.PasteMsg{Content: path})
	m = res.(Model)
	if cmd != nil || m.dialog.path != path || m.compose.Value() != "" {
		t.Fatal("dropped file bypassed confirmation")
	}
	m.dialog.move(2)
	m, _ = m.choose(false)
	if m.compose.Value() != path {
		t.Fatal("insert path failed")
	}
	b, img, err := decodeClipboardPNG(data.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = decodeClipboardPNG([]byte("bad image")); err == nil {
		t.Fatal("accepted invalid PNG")
	}
	m, cmd = m.clipboardResult(clipboardImageMsg{chatID: 500, data: b, img: img})
	if cmd != nil || m.dialog != nil {
		t.Fatal("clipboard result crossed chats")
	}
	m, cmd = m.clipboardResult(clipboardImageMsg{chatID: 201, data: b, img: img})
	if cmd != nil || m.dialog == nil || !strings.Contains(ansi.Strip(m.render()), "32×28 PNG") {
		t.Fatal("clipboard preview missing")
	}
	m, cmd = m.choose(false)
	if cmd != nil || m.dialog != nil || m.sending != 0 || m.compose.Value() != path {
		t.Fatal("clipboard cancel changed draft")
	}
}

func TestNavigationPreferences(t *testing.T) {
	m := setupReplyModel(80, 24)
	m.cfgPath = filepath.Join(t.TempDir(), "config.toml")
	cfg, _, err := LoadConfig(m.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	m.cfg = cfg
	m.navigate("pin")
	m.navigate("mute")
	m, _ = m.openDialog("settings")
	for i := 0; i < 3; i++ {
		m.dialog.sel = i
		m, _ = m.choose(false)
	}
	cfg, _, err = LoadConfig(m.cfgPath)
	if err != nil || !cfg.Compact || !cfg.ManualRead || cfg.Notifications != "private" || !slices.Equal(cfg.Pinned, []int64{201}) || !slices.Equal(cfg.Muted, cfg.Pinned) {
		t.Fatalf("preferences: %+v %v", cfg, err)
	}
	sections := BuildSections(m.chats, cfg)
	if len(sections) != 2 || sections[0].Key != "pinned" || len(sections[1].Chats) != 1 {
		t.Fatalf("compact sections: %+v", sections)
	}
	m.dialog = nil
	m.navigate("sidebar")
	if m.sidebarWidth() != 0 || ansi.StringWidth(strings.Split(m.render(), "\n")[3]) != 80 {
		t.Fatal("sidebar did not hide")
	}
	m = sendKeys(m, tea.KeyPressMsg{Code: 'k', Mod: tea.ModCtrl})
	if m.sidebarHidden || !m.filtering {
		t.Fatal("chat search did not restore sidebar")
	}
	cfg, err = ParseConfig([]byte(`shortcuts = {"alt+s" = "settings"}`))
	if err != nil {
		t.Fatal(err)
	}
	m.exitFilter()
	m.cfg = cfg
	m = sendKeys(m, tea.KeyPressMsg{Code: 's', Mod: tea.ModAlt})
	if m.dialog == nil || m.dialog.kind != "settings" {
		t.Fatal("custom shortcut failed")
	}
	for _, bad := range []string{`notifications = "public"`, `shortcuts = {"ctrl+c" = "emoji"}`, `shortcuts = {"alt+s" = "wrong"}`} {
		if _, err = ParseConfig([]byte(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestUnreadNavigationAndPrivacy(t *testing.T) {
	m := setupReplyModel(80, 24)
	msg := meta.Message{ID: "a", ChatID: 500, SenderName: "Bob", Text: "private text", Time: time.Now()}
	if m.notify(msg) != nil {
		t.Fatal("notifications enabled by default")
	}
	m.cfg.Notifications = "private"
	if a, b := m.notificationText(msg); a != "Messenger" || b != "New message" {
		t.Fatal("private notification revealed content")
	}
	m.cfg.Notifications = "sender"
	if a, b := m.notificationText(msg); a != "Bob" || b != "New message" {
		t.Fatal("sender notification revealed content")
	}
	m.cfg.Notifications = "preview"
	m.cfg.Muted = []int64{500}
	if m.notify(msg) != nil {
		t.Fatal("muted notification")
	}
	m.cfg.ManualRead = true
	m.states[500] = &chatState{loaded: true}
	m.markReadFn = func(context.Context, meta.Chat) error { return nil }
	m.handleEvent(meta.MessageEvent{Message: msg})
	m.navigate("unread")
	if len(m.rows) != 2 || m.rows[1].chat.ID != 500 {
		t.Fatal("unread filter")
	}
	m.navigate("next_unread")
	if m.openID != 500 || m.markingRead[500] || m.unread[500] != 1 {
		t.Fatal("manual receipt sent on activation")
	}
	m.navigate("first_unread")
	if m.selMsg != "a" || !strings.Contains(ansi.Strip(m.render()), "New messages") {
		t.Fatal("unread marker missing")
	}
	cmd := m.navigate("mark_read")
	if cmd == nil || len(m.rows) != 0 {
		t.Fatal("explicit read failed")
	}
	res, _ := m.update(cmd())
	m = res.(Model)
	m.cfg.ManualRead = false
	res, _ = m.update(tea.BlurMsg{})
	m = res.(Model)
	msg.ID = "b"
	if m.handleEvent(meta.MessageEvent{Message: msg}) != nil || m.unread[500] != 1 {
		t.Fatal("blur triggered a receipt")
	}
	res, cmd = m.update(tea.FocusMsg{})
	if cmd == nil || res.(Model).unread[500] != 0 {
		t.Fatal("focus did not restore automatic read receipts")
	}
}
