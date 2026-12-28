package tui

import (
	"strings"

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
	{"w", "voice", "Record a voice message", "Ctrl+R"},
	{"g", "gif", "Send a GIF", "search GIPHY, local .gif or link"},
	{"v", "video", "Send a video", "browse video clips with a preview"},
	{"f", "file", "Send a file", "any document"},
	{"/", "search", "Search chats", "filter the chat list by name"},
	{"c", "copy", "Copy the selected message", "full text to the clipboard"},
	{"o", "open", "View / play / open link", ""},
	{"e", "react", "React to a message", "add, change or remove an emoji reaction"},
	{"r", "reply", "Reply to a message", "quote the selected message"},
	{"s", "find", "Search messages", "Ctrl+F · this conversation"},
	{"u", "unread", "Toggle unread chats only", "sidebar filter"},
	{"]", "next_unread", "Next unread chat", "Alt+Down"},
	{"[", "prev_unread", "Previous unread chat", "Alt+Up"},
	{"j", "first_unread", "Jump to first unread", "in this chat"},
	{"d", "mark_read", "Mark chat read", "send read receipt"},
	{"b", "pin", "Pin or unpin this chat", ""},
	{"z", "mute", "Mute or unmute this chat", "desktop notifications"},
	{"h", "sidebar", "Hide or show sidebar", "Ctrl+B"},
	{"k", "actions", "Message actions", "Shift+F10 · edit, unsend, forward"},
	{"y", "gallery", "Media gallery", "attachments in this chat"},
	{":", "emoji", "Insert emoji", "Ctrl+E"},
	{"A", "attach", "Attach a file", "Ctrl+U · auto-detect media"},
	{"I", "clipboard", "Paste clipboard image", "Alt+V · confirm before sending"},
	{",", "settings", "Settings", "preferences and privacy"},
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
	if k == ">" {
		k = "r"
	}
	for _, c := range Commands {
		if c.Key != "" && c.Key == k {
			return c, true
		}
	}
	return Command{}, false
}

func validShortcut(k, id string) bool {
	if !(strings.HasPrefix(k, "alt+") || strings.HasPrefix(k, "ctrl+")) ||
		k == "ctrl+c" || k == "ctrl+space" || k == "ctrl+@" || k == "ctrl+v" || k == "alt+enter" {
		return false
	}
	for _, cmd := range Commands {
		if cmd.ID == id {
			return true
		}
	}
	return false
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

// key handles a key press. It returns the command to run, if any, and
// whether the palette should close.
func (p *palette) key(k string) (cmd *Command, closePalette bool) {
	items := p.items()
	switch k {
	case "esc", "ctrl+c", "ctrl+space", "ctrl+@":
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
	case "backspace":
		if r := []rune(p.query); len(r) > 0 {
			p.query = string(r[:len(r)-1])
		}
		if p.query == "" {
			p.searching = false
		}
		p.sel, p.top = 0, 0
		return nil, false
	}
	if !p.searching && p.query == "" {
		if c, ok := CommandByKey(k); ok {
			return &c, true
		}
	}
	if k == "space" {
		k = " "
	}
	if len([]rune(k)) == 1 {
		p.searching = true
		p.query += k
		p.sel, p.top = 0, 0
	}
	return nil, false
}
