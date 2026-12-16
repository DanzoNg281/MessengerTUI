package tui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/sahilm/fuzzy"
)

// Command is one entry in the Ctrl+Space command palette.
type Command struct {
	Key   string // single key after Ctrl+Space ("" for none)
	ID    string
	Title string
	Hint  string
}

// Commands lists everything the palette offers, in display order.
var Commands = []Command{
	{"a", "photo", "Send a photo", "browse files with a preview"},
	{"r", "voice", "Record a voice message", "live level meter, listen before sending"},
	{"g", "gif", "Send a GIF", "search GIPHY, local .gif or link"},
	{"v", "video", "Send a video", "browse video clips with a preview"},
	{"f", "file", "Send a file", "any document"},
	{"/", "search", "Search chats", "filter the chat list by name"},
	{"c", "copy", "Copy the selected message", "full text to the clipboard"},
	{"o", "open", "View / play / open link", ""},
	{"e", "react", "React to a message", "add, change or remove an emoji reaction"},
	{"n", "more", "Load more chats", "older conversations"},
	{"t", "theme", "Switch color theme", "messenger, light, dracula"},
	{"i", "images", "Change how images are drawn", "kitty, sixel, half-blocks, off"},
	{"p", "video_player", "Switch video playback mode", "in-terminal or ffplay pop-out"},
	{"l", "vietnamese", "Switch Vietnamese input", "off, telex, vni (Ctrl+\\ toggles)"},
	{"?", "keys", "Keyboard shortcuts", ""},
	{"m", "manual", "Manual", "features, config, troubleshooting"},
	{"R", "reload", "Reload config.toml", "categories and theme"},
	{"q", "quit", "Quit", ""},
}

// CommandByKey finds the command bound to a key after the leader.
func CommandByKey(k string) (Command, bool) {
	for _, c := range Commands {
		if c.Key != "" && c.Key == k {
			return c, true
		}
	}
	return Command{}, false
}

// FilterCommands fuzzy-matches titles and hints, best first.
func FilterCommands(query string) []Command {
	q := strings.TrimSpace(strings.ToLower(query))
	if q == "" {
		return Commands
	}
	// Titles containing the query come first, then fuzzy matches.
	var out []Command
	seen := map[string]bool{}
	for _, c := range Commands {
		if strings.Contains(strings.ToLower(c.Title+" "+c.ID), q) {
			out = append(out, c)
			seen[c.ID] = true
		}
	}
	hay := make([]string, len(Commands))
	for i, c := range Commands {
		hay[i] = strings.ToLower(c.Title + " " + c.Hint + " " + c.ID)
	}
	for _, m := range fuzzy.Find(q, hay) {
		if c := Commands[m.Index]; !seen[c.ID] {
			out = append(out, c)
		}
	}
	return out
}

// palette is the open command palette.
type palette struct {
	query     string
	searching bool // letters edit the query instead of running shortcuts
	sel       int
	top       int
}

func (p *palette) items() []Command { return FilterCommands(p.query) }

// key handles a key press by name. It returns the command to run, if any, and
// whether the palette should close.
func (p *palette) key(k string) (cmd *Command, closePalette bool) {
	return p.keyWithText(k, "", 0)
}

func isCommittedTextKey(msg tea.KeyPressMsg) bool {
	if msg.Text == "" || msg.Mod&(tea.ModCtrl|tea.ModAlt) != 0 {
		return false
	}
	switch msg.Code {
	case tea.KeyEnter, tea.KeyTab, tea.KeyEscape, tea.KeyBackspace:
		return false
	}
	return true
}

func isExternalTextCommit(msg tea.KeyPressMsg) bool {
	return msg.Code == tea.KeyExtended && msg.Text != "" && msg.Mod&(tea.ModCtrl|tea.ModAlt) == 0
}

// handleKey handles a Bubble Tea KeyPressMsg, including multi-rune IME commits.
func (p *palette) handleKey(msg tea.KeyPressMsg) (cmd *Command, closePalette bool) {
	extCommit := isExternalTextCommit(msg)
	if (p.searching || p.query != "" || extCommit) && isCommittedTextKey(msg) {
		if ins := sanitize(strings.ReplaceAll(strings.ReplaceAll(msg.Text, "\r\n", " "), "\n", " ")); ins != "" {
			p.searching = true
			p.query += ins
			p.sel, p.top = 0, 0
			return nil, false
		}
	}
	return p.keyWithText(msg.String(), msg.Text, msg.Mod)
}

func (p *palette) keyWithText(k, text string, mod tea.KeyMod) (cmd *Command, closePalette bool) {
	items := p.items()
	switch k {
	case "esc", "ctrl+c", "ctrl+space", "ctrl+@", "f2":
		return nil, true
	case "enter":
		if p.sel < len(items) {
			c := items[p.sel]
			return &c, true
		}
		return nil, true
	case "up", "ctrl+p", "ctrl+k":
		if p.sel > 0 {
			p.sel--
		}
		return nil, false
	case "down", "ctrl+n", "ctrl+j":
		if p.sel < len(items)-1 {
			p.sel++
		}
		return nil, false
	case "tab":
		p.searching = !p.searching
		return nil, false
	case "backspace", "shift+backspace", "ctrl+h":
		if r := []rune(p.query); len(r) > 0 {
			p.query = string(r[:len(r)-1])
			p.sel, p.top = 0, 0
		} else {
			p.searching = false
		}
		return nil, false
	}
	if !p.searching && p.query == "" && mod&(tea.ModCtrl|tea.ModAlt) == 0 && len([]rune(text)) <= 1 {
		if c, ok := CommandByKey(k); ok {
			return &c, true
		}
	}
	if ins := printableKeyText(k, text, mod); ins != "" {
		p.searching = true
		p.query += ins
		p.sel, p.top = 0, 0
	}
	return nil, false
}

func printableKeyText(k, text string, mod tea.KeyMod) string {
	if mod&(tea.ModCtrl|tea.ModAlt) != 0 {
		return ""
	}
	if text != "" {
		return sanitize(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", " "), "\n", " "))
	}
	if k == "space" {
		return " "
	}
	if len([]rune(k)) == 1 {
		return k
	}
	return ""
}
