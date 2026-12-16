package tui

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// pickKind is what the file picker is choosing.
type pickKind int

const (
	pickPhoto pickKind = iota
	pickGIF
	pickVideo
	pickFile
)

func (k pickKind) title() string {
	return [...]string{"Send a photo", "Send a GIF", "Send a video", "Send a file"}[k]
}

var photoExts = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".gif": true}

var videoExts = map[string]bool{
	".mp4": true, ".m4v": true, ".mov": true, ".webm": true,
	".mkv": true, ".avi": true, ".3gp": true, ".ogv": true, ".mpg": true,
}

func (k pickKind) accepts(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	switch k {
	case pickPhoto:
		return photoExts[ext]
	case pickGIF:
		return ext == ".gif"
	case pickVideo:
		return videoExts[ext]
	}
	return true
}

type pickEntry struct {
	name  string
	dir   bool
	size  int64
	isImg bool
	isVid bool
}

// picker is a small file browser with type-to-filter and a path/URL prompt.
type picker struct {
	kind     pickKind
	dir      string
	all      []pickEntry
	filter   string
	sel      int
	top      int
	typing   bool   // path/URL prompt instead of the list
	input    string // prompt contents
	err      string
	complete []string
}

func newPicker(kind pickKind, start string) *picker {
	p := &picker{kind: kind, dir: start}
	p.load()
	return p
}

// defaultPickDir picks ~/Pictures for images, ~/Videos for videos, ~/Downloads for files, else home.
func defaultPickDir(kind pickKind) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "/"
	}
	switch kind {
	case pickPhoto, pickGIF:
		if st, err := os.Stat(filepath.Join(home, "Pictures")); err == nil && st.IsDir() {
			return filepath.Join(home, "Pictures")
		}
	case pickVideo:
		if st, err := os.Stat(filepath.Join(home, "Videos")); err == nil && st.IsDir() {
			return filepath.Join(home, "Videos")
		}
		if st, err := os.Stat(filepath.Join(home, "Downloads")); err == nil && st.IsDir() {
			return filepath.Join(home, "Downloads")
		}
	case pickFile:
		if st, err := os.Stat(filepath.Join(home, "Downloads")); err == nil && st.IsDir() {
			return filepath.Join(home, "Downloads")
		}
	}
	return home
}

func (p *picker) load() {
	p.err = ""
	entries, err := os.ReadDir(p.dir)
	if err != nil {
		p.err = err.Error()
	}
	p.all = p.all[:0]
	if p.dir != "/" {
		p.all = append(p.all, pickEntry{name: "..", dir: true})
	}
	var dirs, files []pickEntry
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		isDir := e.IsDir()
		if e.Type()&fs.ModeSymlink != 0 {
			if st, err := os.Stat(filepath.Join(p.dir, name)); err == nil {
				isDir = st.IsDir()
			}
		}
		if isDir {
			dirs = append(dirs, pickEntry{name: name, dir: true})
			continue
		}
		if !p.kind.accepts(name) {
			continue
		}
		var size int64
		if info, err := e.Info(); err == nil {
			size = info.Size()
		}
		ext := strings.ToLower(filepath.Ext(name))
		files = append(files, pickEntry{name: name, size: size, isImg: photoExts[ext], isVid: videoExts[ext]})
	}
	byName := func(s []pickEntry) {
		sort.Slice(s, func(i, j int) bool { return strings.ToLower(s[i].name) < strings.ToLower(s[j].name) })
	}
	byName(dirs)
	byName(files)
	p.all = append(append(p.all, dirs...), files...)
	p.sel, p.top, p.filter = 0, 0, ""
	if len(p.all) > 1 && p.all[0].name == ".." {
		p.sel = 1
	}
}

// visible returns entries matching the typed filter.
func (p *picker) visible() []pickEntry {
	if p.filter == "" {
		return p.all
	}
	q := foldName(p.filter)
	var out []pickEntry
	for _, e := range p.all {
		if strings.Contains(foldName(e.name), q) {
			out = append(out, e)
		}
	}
	return out
}

func (p *picker) current() (pickEntry, bool) {
	v := p.visible()
	if p.sel >= 0 && p.sel < len(v) {
		return v[p.sel], true
	}
	return pickEntry{}, false
}

// currentPath is the full path of the highlighted entry.
func (p *picker) currentPath() string {
	if e, ok := p.current(); ok && e.name != ".." {
		return filepath.Join(p.dir, e.name)
	}
	return ""
}

func (p *picker) cd(dir string) {
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		p.err = "not a folder: " + dir
		return
	}
	p.dir = filepath.Clean(dir)
	p.load()
}

// key handles a key by name. It returns a chosen file path or URL, or cancel=true.
func (p *picker) key(k string, page int) (chosen string, cancel bool) {
	return p.keyWithText(k, "", 0, page)
}

// handleKey handles a Bubble Tea KeyPressMsg, including multi-rune IME commits.
func (p *picker) handleKey(msg tea.KeyPressMsg, page int) (chosen string, cancel bool) {
	if isCommittedTextKey(msg) {
		ins := sanitize(strings.ReplaceAll(strings.ReplaceAll(msg.Text, "\r\n", " "), "\n", " "))
		if ins != "" {
			if p.typing {
				p.err = ""
				p.input += ins
				p.complete = nil
				return "", false
			}
			if isExternalTextCommit(msg) || len([]rune(msg.Text)) > 1 || (msg.Text != ":" && msg.Text != "~") {
				p.err = ""
				p.filter += ins
				p.sel = 0
				return "", false
			}
		}
	}
	return p.keyWithText(msg.String(), msg.Text, msg.Mod, page)
}

func (p *picker) keyWithText(k, text string, mod tea.KeyMod, page int) (chosen string, cancel bool) {
	if p.typing {
		switch k {
		case "esc":
			p.typing, p.input, p.complete, p.err = false, "", nil, ""
		case "enter":
			in := strings.TrimSpace(p.input)
			if strings.HasPrefix(in, "http://") || strings.HasPrefix(in, "https://") {
				return in, false
			}
			in = expandHome(in)
			if st, err := os.Stat(in); err == nil {
				if st.IsDir() {
					p.typing, p.input, p.complete, p.err = false, "", nil, ""
					p.cd(in)
					return "", false
				}
				return in, false
			}
			p.err = "no such file: " + in
		case "tab":
			p.err = ""
			p.input, p.complete = CompletePath(p.input)
		case "backspace", "shift+backspace", "ctrl+h":
			p.err = ""
			p.complete = nil
			if r := []rune(p.input); len(r) > 0 {
				p.input = string(r[:len(r)-1])
			}
		default:
			if ins := printableKeyText(k, text, mod); ins != "" {
				p.err = ""
				p.input += ins
				p.complete = nil
			}
		}
		return "", false
	}
	p.err = ""
	v := p.visible()
	switch k {
	case "esc":
		if p.filter != "" {
			p.filter, p.sel = "", 0
			return "", false
		}
		return "", true
	case "up", "ctrl+p":
		p.sel = max(p.sel-1, 0)
	case "down", "ctrl+n":
		p.sel = min(p.sel+1, max(len(v)-1, 0))
	case "pgup":
		p.sel = max(p.sel-page, 0)
	case "pgdown":
		p.sel = min(p.sel+page, max(len(v)-1, 0))
	case "home":
		p.sel = 0
	case "end":
		p.sel = max(len(v)-1, 0)
	case "left":
		p.cd(filepath.Dir(p.dir))
	case "~":
		if home, err := os.UserHomeDir(); err == nil {
			p.cd(home)
		}
	case "ctrl+l", ":", "tab":
		p.typing, p.input, p.complete, p.err = true, p.dir+"/", nil, ""
		if p.kind == pickGIF {
			p.input = ""
		}
	case "backspace", "shift+backspace", "ctrl+h":
		if r := []rune(p.filter); len(r) > 0 {
			p.filter = string(r[:len(r)-1])
			p.sel = 0
		} else {
			p.cd(filepath.Dir(p.dir))
		}
	case "enter", "right":
		e, ok := p.current()
		if !ok {
			return "", false
		}
		if e.name == ".." {
			p.cd(filepath.Dir(p.dir))
		} else if e.dir {
			p.cd(filepath.Join(p.dir, e.name))
		} else if k == "enter" {
			return filepath.Join(p.dir, e.name), false
		}
	default:
		if ins := printableKeyText(k, text, mod); ins != "" {
			p.filter += ins
			p.sel = 0
		}
	}
	return "", false
}

func (m Model) pickerBoxGeometry() (x, y, w, h, listW, rows, listLimit int, showPreview bool) {
	w = min(96, m.width-4)
	h = min(26, m.height-2)
	x = max((m.width-w)/2, 0)
	y = max((m.height-h)/2, 1)
	listW = w - 2
	showPreview = m.picker != nil && m.picker.kind != pickFile && w >= 70
	if showPreview {
		listW = (w - 2) * 5 / 9
	}
	rows = max(h-4, 2)
	listLimit = rows
	if m.picker != nil && m.picker.err != "" {
		listLimit = max(rows-1, 1)
	}
	return
}

// popupPaneOrigin returns the 1-based screen (row, col) and cell width of the
// right-hand preview pane inside a split-pane box overlaid at 0-based (popupX, popupY).
//
// Inside overlay(base, box(..., popupW, popupH), popupX, popupY):
//   - Row popupY is the top border, so body row 0 is at 0-based popupY+1 -> 1-based popupY+2.
//   - Col popupX is the left border "│" (1 cell), followed by left[i] (listW cells),
//     divider "│" (1 cell), and " " (1 cell) -> 0-based popupX+listW+3 -> 1-based popupX+listW+4.
func popupPaneOrigin(popupX, popupY, popupW, listW int) (paneRow, paneCol, paneW int) {
	return popupY + 2, popupX + listW + 4, popupW - 2 - listW - 2
}

// --- overlay drawing helpers ---

// box draws a rounded box of exactly w x h cells around content lines.
func box(title string, content []string, w, h int, st Styles, focused bool) []string {
	bs := st.Border
	if focused {
		bs = st.FocusBorder
	}
	inner := w - 2
	top := bs.Render("╭" + strings.Repeat("─", inner) + "╮")
	if title != "" {
		t := ansi.Truncate(" "+title+" ", max(inner-2, 1), "…")
		top = bs.Render("╭─") + st.Title.Render(t) + bs.Render(strings.Repeat("─", max(0, inner-1-ansi.StringWidth(t)))+"╮")
	}
	out := []string{top}
	for i := 0; i < h-2; i++ {
		l := ""
		if i < len(content) {
			l = content[i]
		}
		out = append(out, bs.Render("│")+fit(l, inner)+bs.Render("│"))
	}
	out = append(out, bs.Render("╰"+strings.Repeat("─", inner)+"╯"))
	return out
}

// overlay draws pop over base (both lists of full-width lines) at x,y.
func overlay(base, pop []string, x, y int) []string {
	out := append([]string(nil), base...)
	for i, pl := range pop {
		row := y + i
		if row < 0 || row >= len(out) {
			continue
		}
		line := out[row]
		pw := ansi.StringWidth(pl)
		left := ansi.Truncate(line, x, "")
		if lw := ansi.StringWidth(left); lw < x {
			left += strings.Repeat(" ", x-lw)
		}
		right := ansi.TruncateLeft(line, x+pw, "")
		if strings.Contains(line, "\x1b]8;") {
			out[row] = left + ansi.ResetHyperlink() + "\x1b[0m" + pl + ansi.ResetHyperlink() + "\x1b[0m" + right
		} else {
			out[row] = left + "\x1b[0m" + pl + "\x1b[0m" + right
		}
	}
	return out
}

// --- clipboard ---

// copyToClipboard tries Wayland, X11 and KDE's Klipper tools. The caller
// also sends OSC 52, which most terminals (Konsole included) accept.
func copyToClipboard(text string) error {
	try := [][]string{
		{"wl-copy"},
		{"xclip", "-selection", "clipboard"},
		{"xsel", "--clipboard", "--input"},
	}
	for _, args := range try {
		if _, err := exec.LookPath(args[0]); err != nil {
			continue
		}
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Stdin = strings.NewReader(text)
		if err := cmd.Run(); err == nil {
			return nil
		}
	}
	for _, q := range []string{"qdbus6", "qdbus"} {
		if _, err := exec.LookPath(q); err != nil {
			continue
		}
		if err := exec.Command(q, "org.kde.klipper", "/klipper", "setClipboardContents", text).Run(); err == nil {
			return nil
		}
	}
	return os.ErrNotExist
}
