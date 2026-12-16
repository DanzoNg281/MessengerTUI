package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/meta"
)

// groupGap is how long a pause starts a new sender header.
const groupGap = 5 * time.Minute

// Styles holds every style the UI uses, built from a Theme.
type Styles struct {
	Theme Theme
	mono  bool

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
	TitleBar      lipgloss.Style
	MyBubble      lipgloss.Style
	TheirBubble   lipgloss.Style
	Accent        lipgloss.Style
	Key           lipgloss.Style
}

// DefaultStyles is the default theme (or monochrome under NO_COLOR).
func DefaultStyles() Styles { return stylesFor(Themes[0]) }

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

// RelTime is a short timestamp: "now", "12m", "14:03" (today) or the day.
func RelTime(t, now time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute && d > -time.Minute:
		return "now"
	case d < time.Hour && d > 0:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case sameDay(t, now):
		return t.Local().Format("15:04")
	}
	switch l := DayLabel(t, now); l {
	case "Yesterday":
		return "Yesterday"
	default:
		if d < 7*24*time.Hour {
			return t.Local().Format("Mon")
		}
	}
	if t.Year() == now.Year() {
		return t.Local().Format("2 Jan")
	}
	return t.Local().Format("2 Jan 06")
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
	Col       int // cells from the left edge where its lines start
	Width     int // display width of the attachment lines
}

// MediaFunc renders one attachment as display lines (no wider than width).
type MediaFunc func(msg, att int, md meta.Media, width int) []string

// RenderOpts customizes RenderMessagesEx.
type RenderOpts struct {
	Media    MediaFunc // nil shows placeholders
	Selected int       // index of the selected message, -1 for none
}

// RenderMessages lays out messages (oldest first) as chat bubbles no wider
// than width cells, with date separators and sender headers.
func RenderMessages(msgs []meta.Message, width int, now time.Time, st Styles) []string {
	lines, _, _ := RenderMessagesEx(msgs, width, now, st, RenderOpts{Selected: -1})
	return lines
}

// RenderMessagesEx is RenderMessages with attachments drawn by opts.Media.
// It also returns where each attachment landed and the first line of each
// message (for scrolling to a selection).
func RenderMessagesEx(msgs []meta.Message, width int, now time.Time, st Styles, opts RenderOpts) ([]string, []MediaSpan, []int) {
	if width < 12 {
		width = 12
	}
	maxBubble := max(16, width*3/4)
	if width < 64 {
		maxBubble = max(16, width*84/100)
	}
	var lines []string
	var spans []MediaSpan
	starts := make([]int, len(msgs))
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
		newGroup := newDay || prev.SenderID != m.SenderID || prev.FromMe != m.FromMe || m.Time.Sub(prev.Time) > groupGap
		if newGroup {
			if !newDay {
				lines = append(lines, "")
			}
			lines = append(lines, header(m, width, now, st))
		}
		starts[i] = len(lines)
		selected := opts.Selected == i

		text := m.Text
		if opts.Media != nil && len(m.Media) > 0 {
			text = m.Body
		}
		if opts.Media != nil {
			for a, md := range m.Media {
				ml := opts.Media(i, a, md, width)
				w := 0
				for _, l := range ml {
					w = max(w, ansi.StringWidth(l))
				}
				col := 0
				if m.FromMe {
					col = max(0, width-w)
				}
				spans = append(spans, MediaSpan{Msg: i, Att: a, StartLine: len(lines), Lines: len(ml), Col: col, Width: w})
				for _, l := range ml {
					lines = append(lines, strings.Repeat(" ", col)+l)
				}
			}
		}
		if text != "" {
			lines = append(lines, bubble(text, m.FromMe, selected, width, maxBubble, st)...)
		} else if selected && (opts.Media == nil || len(m.Media) == 0) {
			lines = append(lines, bubble(" ", m.FromMe, selected, width, maxBubble, st)...)
		}
		prev = m
	}
	return lines, spans, starts
}

// bubble wraps text into a padded, colored block: own messages on the
// right, others on the left. A selected bubble gets an accent marker.
func bubble(text string, mine, selected bool, width, maxW int, st Styles) []string {
	style := st.TheirBubble
	if mine {
		style = st.MyBubble
	}
	if isPlaceholder(text) {
		style = style.Italic(true)
	}
	limit := max(min(maxW-2, width-4), 4)
	var body []string
	for _, para := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		wrapped := ansi.Wrap(sanitize(para), limit, "")
		for _, line := range strings.Split(wrapped, "\n") {
			if ansi.StringWidth(line) > limit {
				body = append(body, strings.Split(ansi.Hardwrap(line, limit, false), "\n")...)
			} else {
				body = append(body, line)
			}
		}
	}
	widths := make([]int, len(body))
	inner := 0
	for i, l := range body {
		w := ansi.StringWidth(l)
		widths[i] = w
		inner = max(inner, w)
	}
	marker := "  "
	if selected {
		marker = st.FocusBorder.Render("▌ ")
		if mine {
			marker = st.FocusBorder.Render(" ▐")
		}
	}
	out := make([]string, len(body))
	for i, l := range body {
		cell := style.Render(" " + l + strings.Repeat(" ", inner-widths[i]) + " ")
		if mine {
			pad := max(0, width-(inner+2)-2)
			out[i] = strings.Repeat(" ", pad) + cell + marker
		} else {
			out[i] = marker + cell
		}
	}
	return out
}

// headerTime is "now"/"12m" within the last hour, else the clock time (the
// date separator above already names the day).
func headerTime(t, now time.Time) string {
	if d := now.Sub(t); d < time.Hour && d > -time.Minute {
		return RelTime(t, now)
	}
	return t.Local().Format("15:04")
}

func header(m *meta.Message, width int, now time.Time, st Styles) string {
	ts := headerTime(m.Time, now)
	if m.FromMe {
		label := st.Time.Render(ts)
		return strings.Repeat(" ", max(0, width-ansi.StringWidth(ts)-2)) + label
	}
	name := sanitize(m.SenderName)
	if name == "" {
		name = "Unknown"
	}
	name = ansi.Truncate(name, max(1, width-len(ts)-5), "…")
	return "  " + st.PersonStyle(m.SenderID, m.SenderName).Render(name) + st.Time.Render(" · "+ts)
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

// fitRight pads s on the left to exactly w cells.
func fitRight(s string, w int) string {
	if sw := ansi.StringWidth(s); sw > w {
		return ansi.Truncate(s, w, "…")
	} else if sw < w {
		return strings.Repeat(" ", w-sw) + s
	}
	return s
}
