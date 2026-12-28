package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/truong/messenger-tui/internal/meta"
)

func autoKind(path string) pickKind {
	if u, err := url.Parse(path); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		path = u.Path
	}
	switch ext := strings.ToLower(filepath.Ext(path)); {
	case ext == ".gif":
		return pickGIF
	case photoExts[ext]:
		return pickPhoto
	case videoExts[ext]:
		return pickVideo
	default:
		return pickFile
	}
}

// Only recognize a single local path. Never evaluate shell syntax.
func droppedFile(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 1 && (s[0] == '\'' || s[0] == '"') && s[0] == s[len(s)-1] {
		s = s[1 : len(s)-1]
	}
	if strings.HasPrefix(s, "file://") {
		u, err := url.Parse(s)
		if err != nil || (u.Host != "" && u.Host != "localhost") {
			return ""
		}
		s = u.Path
	}
	if !filepath.IsAbs(s) || strings.ContainsAny(s, "\n\r\x00") {
		return ""
	}
	if info, err := os.Stat(s); err == nil && info.Mode().IsRegular() {
		return s
	}
	return ""
}

type clipboardImageMsg struct {
	chatID int64
	data   []byte
	img    image.Image
	err    error
}

func readClipboardPNG(ctx context.Context) ([]byte, image.Image, error) {
	cmd := exec.CommandContext(ctx, "wl-paste", "--no-newline", "--type", "image/png")
	if _, err := exec.LookPath("wl-paste"); err != nil || os.Getenv("WAYLAND_DISPLAY") == "" {
		cmd = exec.CommandContext(ctx, "xclip", "-selection", "clipboard", "-t", "image/png", "-o")
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, nil, errors.New("install wl-paste (Wayland) or xclip (X11) for image paste")
	}
	const maxSize = 24 << 20
	data, readErr := io.ReadAll(io.LimitReader(out, maxSize+1))
	out.Close()
	err = cmd.Wait()
	if len(data) > maxSize {
		return nil, nil, errors.New("clipboard image exceeds 24 MiB")
	}
	if readErr != nil || err != nil {
		return nil, nil, errors.New("no PNG image available on the clipboard")
	}
	return decodeClipboardPNG(data)
}

func decodeClipboardPNG(data []byte) ([]byte, image.Image, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || int64(cfg.Width)*int64(cfg.Height) > 24000000 {
		return nil, nil, errors.New("invalid PNG or image larger than 24 megapixels")
	}
	img, err := png.Decode(bytes.NewReader(data))
	return data, img, err
}

func (m Model) pasteImage() (Model, tea.Cmd) {
	ch, ok := m.openChat()
	if !ok {
		m.errText = "Open a chat first"
		return m, nil
	}
	if m.clipboardBusy {
		return m, nil
	}
	m.clipboardBusy = true
	m.notice, m.errText = "Reading clipboard image…", ""
	parent := m.ctx
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(parent, 5*time.Second)
		defer cancel()
		data, img, err := readClipboardPNG(ctx)
		return clipboardImageMsg{ch.ID, data, img, err}
	}
}

func (m Model) clipboardResult(msg clipboardImageMsg) (Model, tea.Cmd) {
	m.clipboardBusy = false
	if m.notice == "Reading clipboard image…" {
		m.notice = ""
	}
	if m.openID != msg.chatID || m.overlayOpen() || m.filtering {
		return m, nil
	}
	if msg.err != nil {
		m.errText = msg.err.Error()
		return m, nil
	}
	b := msg.img.Bounds()
	e := newMediaEntry()
	e.img = msg.img
	return m.confirmFile(&dialog{image: msg.data, preview: e, prompt: fmt.Sprintf("Clipboard image · %d×%d PNG", b.Dx(), b.Dy())})
}

func (m Model) confirmFile(d *dialog) (Model, tea.Cmd) {
	ch, ok := m.openChat()
	if !ok {
		m.errText = "Open a chat first"
		return m, nil
	}
	d.kind, d.chat, d.title = "sendFile", ch, "Send to "+destinationLabel(ch)+"?"
	d.add("cancel", "Cancel")
	d.add("confirm", "Send attachment")
	if d.path != "" {
		d.prompt = d.path
		d.add("paste", "Insert path as text")
	}
	return m.showDialog(d)
}

func (m Model) sendConfirmedFile() (Model, tea.Cmd) {
	d := m.dialog
	ch, ok := m.openChat()
	if !ok || ch.ID != d.chat.ID || ch.Encrypted != d.chat.Encrypted {
		m.dialog = nil
		m.errText = "Chat changed. Please paste again."
		return m, nil
	}
	if d.visible[d.sel].id == "paste" {
		m.dialog = nil
		m.compose.InsertString(d.path)
		return m, nil
	}
	if m.client == nil || (ch.Encrypted && m.enc != connUp) {
		m.errText = "Chat isn't connected yet"
		return m, nil
	}
	m.dialog = nil
	if d.path != "" {
		cmd := m.sendFileCmd(pickAuto, d.path)
		return m, cmd
	}
	c, ctx, data := m.client, m.ctx, d.image
	cmd := m.submit(outgoing{chat: ch, preview: "Clipboard image", send: func() (meta.Message, error) {
		return c.SendImageBytes(ctx, ch, data, "clipboard.png")
	}})
	return m, cmd
}
