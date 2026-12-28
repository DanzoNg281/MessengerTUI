package tui

import (
	"hash/fnv"
	"os"
	"strings"
	"unicode"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// IconSet holds every UI glyph. Every icon is strictly 1 display cell wide so
// alignment stays consistent across Konsole, kitty, tmux, and NO_COLOR.
type IconSet struct {
	Brand     string
	Search    string
	Encrypted string
	Group     string
	Plus      string
	Photo     string
	Voice     string
	GIF       string
	File      string
	Video     string
	Folder    string
	Item      string
	Command   string
	Play      string
	Stop      string
	Dot       string
	DotHollow string
	Expanded  string
	Collapsed string
	Close     string
	Link      string
	Reply     string
}

// Icons is the cohesive 1-cell monochrome glyph set used throughout the TUI.
var Icons = IconSet{
	Brand:     "✦",
	Search:    "⌕",
	Encrypted: "◈",
	Group:     "≡",
	Plus:      "+",
	Photo:     "▣",
	Voice:     "♪",
	GIF:       "✦",
	File:      "▤",
	Video:     "▶",
	Folder:    "▸",
	Item:      "▫",
	Command:   "⌘",
	Play:      "▶",
	Stop:      "■",
	Dot:       "●",
	DotHollow: "○",
	Expanded:  "▾",
	Collapsed: "▸",
	Close:     "✕",
	Link:      "↗",
	Reply:     "↩",
}

// All returns every named icon in the set (used by width tests).
func (i IconSet) All() map[string]string {
	return map[string]string{
		"Brand":     i.Brand,
		"Search":    i.Search,
		"Encrypted": i.Encrypted,
		"Group":     i.Group,
		"Plus":      i.Plus,
		"Photo":     i.Photo,
		"Voice":     i.Voice,
		"GIF":       i.GIF,
		"File":      i.File,
		"Video":     i.Video,
		"Folder":    i.Folder,
		"Item":      i.Item,
		"Command":   i.Command,
		"Play":      i.Play,
		"Stop":      i.Stop,
		"Dot":       i.Dot,
		"DotHollow": i.DotHollow,
		"Expanded":  i.Expanded,
		"Collapsed": i.Collapsed,
		"Close":     i.Close,
		"Link":      i.Link,
		"Reply":     i.Reply,
	}
}

// Theme is a named color scheme.
type Theme struct {
	Name          string
	Accent        string // borders of the focused pane, badges, highlights
	Accent2       string // secondary accent (purple)
	OnAccent      string // text on accent backgrounds
	Text          string
	Muted         string
	Border        string
	Selection     string // background of the selected row
	OnSelection   string
	MyBubble      string
	OnMyBubble    string
	TheirBubble   string
	OnTheirBubble string
	OK, Warn, Err string
	People        []string // per-person name/avatar colors
}

// Themes are the built-in color schemes, selectable with `theme = "..."`.
var Themes = []Theme{
	{
		Name: "messenger", Accent: "#0A7CFF", Accent2: "#A334FA", OnAccent: "#FFFFFF",
		Text: "#E4E6EB", Muted: "#8A8D91", Border: "#3E4042",
		Selection: "#1F3A5F", OnSelection: "#FFFFFF",
		MyBubble: "#0A7CFF", OnMyBubble: "#FFFFFF", TheirBubble: "#303235", OnTheirBubble: "#E4E6EB",
		OK: "#31A24C", Warn: "#F7B928", Err: "#F3425F",
		People: []string{"#FF6B6B", "#F7B928", "#31A24C", "#2ABBA7", "#45BDFF", "#A334FA", "#FF66BF", "#FF8A3D"},
	},
	{
		Name: "light", Accent: "#0866FF", Accent2: "#8A3FFC", OnAccent: "#FFFFFF",
		Text: "#050505", Muted: "#65676B", Border: "#CED0D4",
		Selection: "#DCEBFF", OnSelection: "#050505",
		MyBubble: "#0866FF", OnMyBubble: "#FFFFFF", TheirBubble: "#E4E6EB", OnTheirBubble: "#050505",
		OK: "#1E8E3E", Warn: "#B26B00", Err: "#D93025",
		People: []string{"#C62828", "#AD6800", "#1E8E3E", "#00796B", "#0B57D0", "#7B1FA2", "#C2185B", "#E65100"},
	},
	{
		Name: "dracula", Accent: "#BD93F9", Accent2: "#FF79C6", OnAccent: "#282A36",
		Text: "#F8F8F2", Muted: "#8B93B8", Border: "#44475A",
		Selection: "#44475A", OnSelection: "#F8F8F2",
		MyBubble: "#6D5BBA", OnMyBubble: "#F8F8F2", TheirBubble: "#383A4A", OnTheirBubble: "#F8F8F2",
		OK: "#50FA7B", Warn: "#F1FA8C", Err: "#FF5555",
		People: []string{"#FF5555", "#FFB86C", "#F1FA8C", "#50FA7B", "#8BE9FD", "#BD93F9", "#FF79C6", "#6272A4"},
	},
}

// ThemeByName returns the named theme, or the default.
func ThemeByName(name string) Theme {
	for _, t := range Themes {
		if strings.EqualFold(t.Name, strings.TrimSpace(name)) {
			return t
		}
	}
	return Themes[0]
}

// NextTheme cycles through Themes.
func NextTheme(name string) Theme {
	for i, t := range Themes {
		if strings.EqualFold(t.Name, name) {
			return Themes[(i+1)%len(Themes)]
		}
	}
	return Themes[0]
}

// noColor follows https://no-color.org.
func noColor() bool { return os.Getenv("NO_COLOR") != "" }

// personIndex picks a stable color slot for a person.
func personIndex(id int64, name string, n int) int {
	if n <= 0 {
		return 0
	}
	h := fnv.New32a()
	if id != 0 {
		var b [8]byte
		for i := range b {
			b[i] = byte(id >> (8 * i))
		}
		h.Write(b[:])
	} else {
		h.Write([]byte(name))
	}
	return int(h.Sum32() % uint32(n))
}

// Initials returns up to two display cells of letters for an avatar: first
// letters of the first and last words ("Nguyễn Thị Mỹ" -> "NM"). Wide CJK
// characters are clamped to a single rune so the badge stays 2 cells wide.
func Initials(name string) string {
	words := strings.FieldsFunc(name, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	switch len(words) {
	case 0:
		return "?"
	case 1:
		r := []rune(words[0])
		a := strings.ToUpper(string(r[0]))
		if len(r) >= 2 && ansi.StringWidth(a) == 1 {
			b := strings.ToUpper(string(r[1]))
			if ansi.StringWidth(b) == 1 {
				return a + b
			}
		}
		return a
	}
	first, last := []rune(words[0]), []rune(words[len(words)-1])
	a, b := strings.ToUpper(string(first[0])), strings.ToUpper(string(last[0]))
	if ansi.StringWidth(a)+ansi.StringWidth(b) <= 2 {
		return a + b
	}
	return a
}

// styles builds Styles for a theme (or monochrome under NO_COLOR).
func stylesFor(t Theme) Styles {
	if noColor() {
		plain := lipgloss.NewStyle()
		return Styles{
			Theme:         t,
			mono:          true,
			SectionHeader: plain.Bold(true),
			Selected:      plain.Reverse(true),
			SelectedDim:   plain.Underline(true),
			Unread:        plain.Bold(true),
			Badge:         plain.Reverse(true).Bold(true),
			Dim:           plain.Faint(true),
			Title:         plain.Bold(true),
			Sender:        plain.Bold(true),
			Me:            plain.Bold(true),
			MyText:        plain,
			Time:          plain.Faint(true),
			DateSep:       plain.Faint(true),
			Placeholder:   plain.Italic(true),
			OK:            plain,
			Warn:          plain.Bold(true),
			Err:           plain.Bold(true),
			Border:        plain.Faint(true),
			FocusBorder:   plain.Bold(true),
			TitleBar:      plain.Reverse(true),
			MyBubble:      plain.Reverse(true),
			TheirBubble:   plain,
			Accent:        plain.Bold(true),
			Key:           plain.Reverse(true),
			Link:          plain.Underline(true),
			ReactPill:     plain,
			ReactPillMine: plain.Reverse(true).Bold(true),
		}
	}
	c := lipgloss.Color
	return Styles{
		Theme:         t,
		SectionHeader: lipgloss.NewStyle().Bold(true).Foreground(c(t.Muted)),
		Selected:      lipgloss.NewStyle().Background(c(t.Selection)).Foreground(c(t.OnSelection)),
		SelectedDim:   lipgloss.NewStyle().Background(c(t.Border)),
		Unread:        lipgloss.NewStyle().Bold(true).Foreground(c(t.Text)),
		Badge:         lipgloss.NewStyle().Bold(true).Background(c(t.Accent)).Foreground(c(t.OnAccent)),
		Dim:           lipgloss.NewStyle().Foreground(c(t.Muted)),
		Title:         lipgloss.NewStyle().Bold(true).Foreground(c(t.Text)),
		Sender:        lipgloss.NewStyle().Bold(true).Foreground(c(t.Accent)),
		Me:            lipgloss.NewStyle().Bold(true).Foreground(c(t.Accent)),
		MyText:        lipgloss.NewStyle().Foreground(c(t.OnMyBubble)),
		Time:          lipgloss.NewStyle().Foreground(c(t.Muted)),
		DateSep:       lipgloss.NewStyle().Foreground(c(t.Muted)),
		Placeholder:   lipgloss.NewStyle().Italic(true).Foreground(c(t.Muted)),
		OK:            lipgloss.NewStyle().Foreground(c(t.OK)),
		Warn:          lipgloss.NewStyle().Foreground(c(t.Warn)),
		Err:           lipgloss.NewStyle().Foreground(c(t.Err)),
		Border:        lipgloss.NewStyle().Foreground(c(t.Border)),
		FocusBorder:   lipgloss.NewStyle().Foreground(c(t.Accent)),
		TitleBar:      lipgloss.NewStyle().Background(c(t.Accent)).Foreground(c(t.OnAccent)),
		MyBubble:      lipgloss.NewStyle().Background(c(t.MyBubble)).Foreground(c(t.OnMyBubble)),
		TheirBubble:   lipgloss.NewStyle().Background(c(t.TheirBubble)).Foreground(c(t.OnTheirBubble)),
		Accent:        lipgloss.NewStyle().Bold(true).Foreground(c(t.Accent2)),
		Key:           lipgloss.NewStyle().Bold(true).Background(c(t.Border)).Foreground(c(t.Text)),
		Link:          lipgloss.NewStyle().Foreground(c(t.Accent)).Underline(true),
		ReactPill:     lipgloss.NewStyle().Background(c(t.TheirBubble)).Foreground(c(t.OnTheirBubble)),
		ReactPillMine: lipgloss.NewStyle().Bold(true).Background(c(t.Selection)).Foreground(c(t.OnSelection)),
	}
}

// PersonStyle colors a person's name.
func (s Styles) PersonStyle(id int64, name string) lipgloss.Style {
	if s.mono || len(s.Theme.People) == 0 {
		return s.Sender
	}
	col := s.Theme.People[personIndex(id, name, len(s.Theme.People))]
	return lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color(col))
}

// Avatar draws a pill-shaped initials badge, 4 cells wide.
func (s Styles) Avatar(id int64, name string, group bool) string {
	return s.AvatarOn(id, name, group, lipgloss.Style{}, false)
}

// AvatarOn draws Avatar with its outer half-block edges blended onto rowBg
// when selected so selected sidebar rows have no dark background gaps.
func (s Styles) AvatarOn(id int64, name string, group bool, rowBg lipgloss.Style, selected bool) string {
	ini := Initials(name)
	if w := ansi.StringWidth(ini); w < 2 {
		ini += strings.Repeat(" ", 2-w)
	}
	if s.mono {
		pill := "[" + ini + "]"
		if selected {
			return lipgloss.NewStyle().Reverse(true).Render(pill)
		}
		return pill
	}
	col := lipgloss.Color(s.Theme.People[personIndex(id, name, len(s.Theme.People))])
	edge := lipgloss.NewStyle().Foreground(col)
	if selected {
		edge = edge.Background(rowBg.GetBackground())
	}
	mid := lipgloss.NewStyle().Background(col).Foreground(lipgloss.Color("#FFFFFF")).Bold(true)
	return edge.Render("▐") + mid.Render(ini) + edge.Render("▌")
}
