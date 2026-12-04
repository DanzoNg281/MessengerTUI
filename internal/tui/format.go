package tui

import (
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/meta"
)

// groupGap is how long a pause starts a new sender header.
const groupGap = 5 * time.Minute

// Styles holds all colors. Basic ANSI colors follow the terminal theme, so
// they work on dark and light backgrounds.
type Styles struct {
	SectionHeader lipgloss.Style
	Selected      lipgloss.Style
	SelectedDim   lipgloss.Style
	Unread        lipgloss.Style
	Badge         lipgloss.Style
	Dim           lipgloss.Style
	Title         lipgloss.Style
	Sender        lipgloss.Style
	Me            lipgloss.Style
	MyText        lipgloss.Style
	Time          lipgloss.Style
	DateSep       lipgloss.Style
	Placeholder   lipgloss.Style
	OK            lipgloss.Style
	Warn          lipgloss.Style
	Err           lipgloss.Style
	Border        lipgloss.Style
	FocusBorder   lipgloss.Style
}

func DefaultStyles() Styles {
	return Styles{
		SectionHeader: lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("5")),
		Selected:      lipgloss.NewStyle().Reverse(true),
		SelectedDim:   lipgloss.NewStyle().Underline(true),
		Unread:        lipgloss.NewStyle().Bold(true),
		Badge:         lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("1")),
		Dim:           lipgloss.NewStyle().Faint(true),
		Title:         lipgloss.NewStyle().Bold(true),
		Sender:        lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("4")),
		Me:            lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("2")),
		MyText:        lipgloss.NewStyle().Foreground(lipgloss.Color("2")),
		Time:          lipgloss.NewStyle().Faint(true),
		DateSep:       lipgloss.NewStyle().Faint(true),
		Placeholder:   lipgloss.NewStyle().Italic(true).Faint(true),
		OK:            lipgloss.NewStyle().Foreground(lipgloss.Color("2")),
		Warn:          lipgloss.NewStyle().Foreground(lipgloss.Color("3")),
		Err:           lipgloss.NewStyle().Foreground(lipgloss.Color("1")),
		Border:        lipgloss.NewStyle().Faint(true),
		FocusBorder:   lipgloss.NewStyle().Foreground(lipgloss.Color("6")),
	}
}

// DayLabel names the day of t relative to now: Today, Yesterday, a weekday
// within the last week, or a full date.
func DayLabel(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	y1, m1, d1 := t.Date()
	y2, m2, d2 := now.Date()
	day := time.Date(y1, m1, d1, 0, 0, 0, 0, time.Local)
	today := time.Date(y2, m2, d2, 0, 0, 0, 0, time.Local)
	switch days := int(today.Sub(day).Hours() / 24); {
	case days == 0:
		return "Today"
	case days == 1:
		return "Yesterday"
	case days > 1 && days < 7:
		return t.Format("Monday")
	case y1 == y2:
		return t.Format("Mon, 2 Jan")
	}
	return t.Format("Mon, 2 Jan 2006")
}

func sameDay(a, b time.Time) bool {
	y1, m1, d1 := a.Local().Date()
	y2, m2, d2 := b.Local().Date()
	return y1 == y2 && m1 == m2 && d1 == d2
}

// isPlaceholder reports whether a message is only a bracketed placeholder
// such as "[photo]", which is styled differently from real text.
func isPlaceholder(s string) bool {
	return strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") && !strings.Contains(s, "\n")
}

// MediaSpan records where an attachment was drawn in RenderMessagesEx output.
type MediaSpan struct {
	Msg, Att  int // indexes into msgs and msgs[Msg].Media
	StartLine int // first output line of the attachment
	Lines     int
}

// MediaFunc renders one attachment as display lines (already indented and no
// wider than width).
type MediaFunc func(msg, att int, md meta.Media, width int) []string

// RenderMessages lays out messages (oldest first) as display lines no wider
// than width cells: date separators, a sender header when the sender
// changes or after a pause, and word-wrapped text indented by two cells.
// Attachments are shown as their placeholder text.
func RenderMessages(msgs []meta.Message, width int, now time.Time, st Styles) []string {
	lines, _ := RenderMessagesEx(msgs, width, now, st, nil)
	return lines
}

// RenderMessagesEx is RenderMessages with attachments drawn by mediaFn
// (nil shows placeholders). It also returns where each attachment landed.
func RenderMessagesEx(msgs []meta.Message, width int, now time.Time, st Styles, mediaFn MediaFunc) ([]string, []MediaSpan) {
	if width < 8 {
		width = 8
	}
	var lines []string
	var spans []MediaSpan
	var prev *meta.Message
	for i := range msgs {
		m := &msgs[i]
		newDay := prev == nil || !sameDay(prev.Time, m.Time)
		if newDay {
			if prev != nil {
				lines = append(lines, "")
			}
			lines = append(lines, dateSeparator(DayLabel(m.Time, now), width, st))
		}
		if newDay || prev.SenderID != m.SenderID || prev.FromMe != m.FromMe || m.Time.Sub(prev.Time) > groupGap {
			if !newDay {
				lines = append(lines, "")
			}
			lines = append(lines, header(m, width, st))
		}
		text := m.Text
		if mediaFn != nil && len(m.Media) > 0 {
			text = m.Body
		}
		textStyle := lipgloss.NewStyle()
		if m.FromMe {
			textStyle = st.MyText
		}
		if isPlaceholder(text) {
			textStyle = st.Placeholder
		}
		if mediaFn != nil {
			for a, md := range m.Media {
				ml := mediaFn(i, a, md, width)
				spans = append(spans, MediaSpan{Msg: i, Att: a, StartLine: len(lines), Lines: len(ml)})
				lines = append(lines, ml...)
			}
		}
		if text != "" {
			for _, para := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
				wrapped := ansi.Wrap(sanitize(para), width-2, "")
				for _, l := range strings.Split(wrapped, "\n") {
					lines = append(lines, "  "+textStyle.Render(l))
				}
			}
		}
		prev = m
	}
	return lines, spans
}

func header(m *meta.Message, width int, st Styles) string {
	name, style := m.SenderName, st.Sender
	if m.FromMe {
		name, style = "You", st.Me
	}
	if name == "" {
		name = "Unknown"
	}
	ts := m.Time.Local().Format("15:04")
	name = ansi.Truncate(name, max(1, width-len(ts)-2), "…")
	return style.Render(name) + "  " + st.Time.Render(ts)
}

func dateSeparator(label string, width int, st Styles) string {
	label = " " + label + " "
	lw := ansi.StringWidth(label)
	if lw >= width {
		return st.DateSep.Render(ansi.Truncate(label, width, "…"))
	}
	left := (width - lw) / 2
	right := width - lw - left
	return st.DateSep.Render(strings.Repeat("─", left) + label + strings.Repeat("─", right))
}

// sanitize drops control characters and tabs that would break the layout.
func sanitize(s string) string {
	s = strings.ReplaceAll(s, "\t", "    ")
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

// fit truncates or pads s (which may contain ANSI styles) to exactly w cells.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if sw := ansi.StringWidth(s); sw > w {
		s = ansi.Truncate(s, w, "…")
	}
	if pad := w - ansi.StringWidth(s); pad > 0 {
		s += strings.Repeat(" ", pad)
	}
	return s
}
