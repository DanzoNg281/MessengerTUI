package tui

import (
	"fmt"
	"regexp"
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
	Link          lipgloss.Style
	ReactPill     lipgloss.Style
	ReactPillMine lipgloss.Style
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
	ImgCol    int // optional 0-based col where image cells start (0 uses Col+2)
	ImgCols   int // optional exact image width in cells
	ImgRows   int // optional exact image height in cells
}

// LinkSpan records a clickable URL region in the rendered message lines.
type LinkSpan struct {
	Msg       int    // index into msgs
	LinkIdx   int    // index into msgs[Msg].Links, or -1 for an inline text URL
	URL       string // full destination URL
	StartLine int    // first output line
	Lines     int    // height in lines
	Col       int    // 0-based column in message area
	Width     int    // width in cells
}

// ReactionSpan records a clickable reaction pill in the rendered message lines.
type ReactionSpan struct {
	Msg   int
	Emoji string
	Line  int
	Col   int
	Width int
}

// ReplySpan records a clickable quoted reply header above a message.
type ReplySpan struct {
	Msg       int
	TargetID  string
	StartLine int
	Lines     int
	Col       int
	Width     int
}

// RenderLayout holds rendered message lines together with hit-testing geometry.
type RenderLayout struct {
	Lines     []string
	Media     []MediaSpan
	Links     []LinkSpan
	Reactions []ReactionSpan
	Replies   []ReplySpan
	Starts    []int
}

// MediaFunc renders one attachment as display lines (no wider than width).
type MediaFunc func(msg, att int, md meta.Media, width int) []string

// LinkMediaFunc renders a compact preview thumbnail inside a link card.
type LinkMediaFunc func(msg, att int, md meta.Media, width int) (lines []string, imgCols, imgRows int)

// RenderOpts customizes RenderMessagesEx and RenderMessagesLayout.
type RenderOpts struct {
	Media       MediaFunc     // nil shows placeholders
	LinkMedia   LinkMediaFunc // nil omits inline link preview thumbnails
	Selected    int           // index of the selected message, -1 for none
	FirstUnread string
}

// RenderMessages lays out messages (oldest first) as chat bubbles no wider
// than width cells, with date separators and sender headers.
func RenderMessages(msgs []meta.Message, width int, now time.Time, st Styles) []string {
	return RenderMessagesLayout(msgs, width, now, st, RenderOpts{Selected: -1}).Lines
}

// RenderMessagesEx is RenderMessages with attachments drawn by opts.Media.
// It also returns where each attachment landed and the first line of each
// message (for scrolling to a selection).
func RenderMessagesEx(msgs []meta.Message, width int, now time.Time, st Styles, opts RenderOpts) ([]string, []MediaSpan, []int) {
	layout := RenderMessagesLayout(msgs, width, now, st, opts)
	return layout.Lines, layout.Media, layout.Starts
}

// RenderMessagesLayout lays out messages along with media, link, and reaction spans.
func RenderMessagesLayout(msgs []meta.Message, width int, now time.Time, st Styles, opts RenderOpts) RenderLayout {
	if width < 12 {
		width = 12
	}
	maxBubble := max(16, width*3/4)
	var lines []string
	var mediaSpans []MediaSpan
	var linkSpans []LinkSpan
	var reactionSpans []ReactionSpan
	var replySpans []ReplySpan
	msgByID := make(map[string]*meta.Message, len(msgs))
	for i := range msgs {
		if msgs[i].ID != "" {
			msgByID[msgs[i].ID] = &msgs[i]
		}
	}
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
		unread := opts.FirstUnread != "" && opts.FirstUnread == messageKey(*m)
		if unread {
			lines = append(lines, st.Accent.Render("  ── New messages ──"))
		}
		newGroup := unread || newDay || prev.SenderID != m.SenderID || prev.FromMe != m.FromMe || m.Time.Sub(prev.Time) > groupGap
		if newGroup {
			if !newDay {
				lines = append(lines, "")
			}
			lines = append(lines, header(m, width, now, st))
		}
		starts[i] = len(lines)
		selected := opts.Selected == i

		if m.ReplyTo != nil {
			qFromMe := m.ReplyTo.FromMe
			qName := m.ReplyTo.SenderName
			qText := m.ReplyTo.Text
			if orig := msgByID[m.ReplyTo.MessageID]; orig != nil {
				if qName == "" && !qFromMe {
					qFromMe = orig.FromMe
					qName = orig.SenderName
				}
				if strings.TrimSpace(qText) == "" {
					qText = firstNonEmptyStr(orig.Body, orig.Text)
				}
			}
			qLine, qSpan := renderReplyQuote(i, m.ReplyTo.MessageID, replySenderLabel(qFromMe, qName), replySnippetText(qText), m.FromMe, selected, width, maxBubble, st, len(lines))
			lines = append(lines, qLine)
			if qSpan != nil {
				replySpans = append(replySpans, *qSpan)
			}
		}

		usedMedia := map[int]bool{}
		for _, lp := range m.Links {
			if lp.MediaIndex >= 0 && lp.MediaIndex < len(m.Media) {
				usedMedia[lp.MediaIndex] = true
			}
		}

		text := m.Text
		if m.Edited {
			lines = append(lines, st.Dim.Render("  Edited"))
		}
		if (opts.Media != nil && len(m.Media) > 0) || len(m.Links) > 0 {
			text = m.Body
		}
		if len(m.Links) == 1 && m.Links[0].URL != "" && strings.TrimSpace(text) == strings.TrimSpace(m.Links[0].URL) {
			text = ""
		}

		standaloneCount := 0
		if opts.Media != nil {
			for a, md := range m.Media {
				if usedMedia[a] {
					continue
				}
				standaloneCount++
				ml := opts.Media(i, a, md, width)
				w := 0
				for _, l := range ml {
					w = max(w, ansi.StringWidth(l))
				}
				col := 0
				if m.FromMe {
					col = max(0, width-w)
				}
				mediaSpans = append(mediaSpans, MediaSpan{Msg: i, Att: a, StartLine: len(lines), Lines: len(ml), Col: col, Width: w})
				for _, l := range ml {
					lines = append(lines, strings.Repeat(" ", col)+l)
				}
			}
		}
		if text != "" {
			bLines, bLinks := bubbleWithLinks(text, m.FromMe, selected && len(m.Links) == 0, width, maxBubble, st)
			base := len(lines)
			lines = append(lines, bLines...)
			for _, ls := range bLinks {
				ls.Msg = i
				ls.StartLine += base
				linkSpans = append(linkSpans, ls)
			}
		} else if selected && standaloneCount == 0 && len(m.Links) == 0 {
			lines = append(lines, bubble(" ", m.FromMe, selected, width, maxBubble, st)...)
		}

		for li, lp := range m.Links {
			var att *meta.Media
			if lp.MediaIndex >= 0 && lp.MediaIndex < len(m.Media) {
				att = &m.Media[lp.MediaIndex]
			}
			cLines, cLink, cMedia := renderLinkCard(i, li, lp, att, selected, m.FromMe, width, maxBubble, st, opts.LinkMedia, len(lines))
			lines = append(lines, cLines...)
			if cLink != nil {
				linkSpans = append(linkSpans, *cLink)
			}
			if cMedia != nil {
				mediaSpans = append(mediaSpans, *cMedia)
			}
		}

		if len(m.Reactions) > 0 {
			rLines, rSpans := renderReactionRows(i, m.Reactions, m.FromMe, selected, width, st, len(lines))
			lines = append(lines, rLines...)
			reactionSpans = append(reactionSpans, rSpans...)
		}
		prev = m
	}
	return RenderLayout{
		Lines:     lines,
		Media:     mediaSpans,
		Links:     linkSpans,
		Reactions: reactionSpans,
		Replies:   replySpans,
		Starts:    starts,
	}
}

var inlineURLRe = regexp.MustCompile(`(?i)https?://[^\s<>"'\x60\]]+`)

type textURLRange struct {
	start int
	end   int
	url   string
}

func findInlineURLs(s string) []textURLRange {
	matches := inlineURLRe.FindAllStringIndex(s, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make([]textURLRange, 0, len(matches))
	for _, idx := range matches {
		raw := strings.TrimRight(s[idx[0]:idx[1]], ".,;:!?)>\"'")
		if raw == "" {
			continue
		}
		end := idx[0] + len(raw)
		out = append(out, textURLRange{start: idx[0], end: end, url: raw})
	}
	return out
}

// bubble wraps text into a padded, colored block: own messages on the
// right, others on the left. A selected bubble gets an accent marker.
func bubble(text string, mine, selected bool, width, maxW int, st Styles) []string {
	lines, _ := bubbleWithLinks(text, mine, selected, width, maxW, st)
	return lines
}

func bubbleWithLinks(text string, mine, selected bool, width, maxW int, st Styles) ([]string, []LinkSpan) {
	style := st.TheirBubble
	if mine {
		style = st.MyBubble
	}
	if isPlaceholder(text) {
		style = style.Italic(true)
	}
	limit := max(min(maxW-2, width-4), 4)
	type wrappedPiece struct {
		text string
		urls []textURLRange // offsets relative to wrappedPiece.text
	}
	var body []wrappedPiece
	for _, para := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		clean := sanitize(para)
		paraURLs := findInlineURLs(clean)
		wrapped := ansi.Wrap(clean, limit, "")
		var rawLines []string
		for _, line := range strings.Split(wrapped, "\n") {
			if ansi.StringWidth(line) > limit {
				rawLines = append(rawLines, strings.Split(ansi.Hardwrap(line, limit, false), "\n")...)
			} else {
				rawLines = append(rawLines, line)
			}
		}
		pos := 0
		for _, line := range rawLines {
			var lineURLs []textURLRange
			if len(paraURLs) > 0 && line != "" && pos <= len(clean) {
				if idx := strings.Index(clean[pos:], line); idx >= 0 {
					lineStart := pos + idx
					lineEnd := lineStart + len(line)
					pos = lineEnd
					for _, ur := range paraURLs {
						ovStart := max(ur.start, lineStart)
						ovEnd := min(ur.end, lineEnd)
						if ovStart < ovEnd {
							lineURLs = append(lineURLs, textURLRange{
								start: ovStart - lineStart,
								end:   ovEnd - lineStart,
								url:   ur.url,
							})
						}
					}
				}
			}
			body = append(body, wrappedPiece{text: line, urls: lineURLs})
		}
	}
	inner := 0
	for _, l := range body {
		inner = max(inner, ansi.StringWidth(l.text))
	}
	marker := "  "
	if selected {
		marker = st.FocusBorder.Render("▌ ")
		if mine {
			marker = st.FocusBorder.Render(" ▐")
		}
	}
	out := make([]string, len(body))
	var spans []LinkSpan
	linkStyle := style.Underline(true)
	for i, l := range body {
		startCol := 2
		if mine {
			startCol = max(0, width-(inner+2)-2)
		}
		padRight := strings.Repeat(" ", inner-ansi.StringWidth(l.text))
		var cell string
		if len(l.urls) == 0 {
			cell = style.Render(" " + l.text + padRight + " ")
		} else {
			var b strings.Builder
			b.WriteString(style.Render(" "))
			cur := 0
			for _, u := range l.urls {
				if u.start > cur {
					b.WriteString(style.Render(l.text[cur:u.start]))
				}
				seg := l.text[u.start:u.end]
				segCol := startCol + 1 + ansi.StringWidth(l.text[:u.start])
				segW := ansi.StringWidth(seg)
				if segW > 0 {
					spans = append(spans, LinkSpan{
						LinkIdx:   -1,
						URL:       u.url,
						StartLine: i,
						Lines:     1,
						Col:       segCol,
						Width:     segW,
					})
				}
				b.WriteString(ansi.SetHyperlink(u.url))
				b.WriteString(linkStyle.Render(seg))
				b.WriteString(ansi.ResetHyperlink())
				cur = u.end
			}
			if cur < len(l.text) {
				b.WriteString(style.Render(l.text[cur:]))
			}
			b.WriteString(style.Render(padRight + " "))
			cell = b.String()
		}
		if mine {
			out[i] = strings.Repeat(" ", startCol) + cell + marker
		} else {
			out[i] = marker + cell
		}
	}
	return out, spans
}

func renderReplyQuote(
	msgIdx int,
	targetID, who, snippet string,
	fromMe, selected bool,
	width, maxW int,
	st Styles,
	startLine int,
) (string, *ReplySpan) {
	innerLimit := max(min(maxW-4, width-6), 6)
	label := fmt.Sprintf("%s %s: %s", Icons.Reply, who, snippet)
	label = ansi.Truncate(label, innerLimit, "…")
	bar := st.Accent.Render("▎ ")
	content := bar + st.Dim.Render(label)
	cw := ansi.StringWidth(content)
	marker := "  "
	if selected {
		marker = st.FocusBorder.Render("▌ ")
		if fromMe {
			marker = st.FocusBorder.Render(" ▐")
		}
	}
	col := 2
	var line string
	if fromMe {
		col = max(0, width-cw-2)
		line = strings.Repeat(" ", col) + content + marker
	} else {
		line = marker + content
	}
	var span *ReplySpan
	if targetID != "" {
		span = &ReplySpan{
			Msg:       msgIdx,
			TargetID:  targetID,
			StartLine: startLine,
			Lines:     1,
			Col:       col,
			Width:     cw,
		}
	}
	return line, span
}

func wrapLimitedLines(text string, limit, maxLines int) []string {
	clean := sanitize(strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", " "), "\n", " ")))
	if clean == "" || limit < 4 {
		return nil
	}
	wrapped := ansi.Wrap(clean, limit, "")
	var out []string
	for _, line := range strings.Split(wrapped, "\n") {
		if ansi.StringWidth(line) > limit {
			out = append(out, strings.Split(ansi.Hardwrap(line, limit, false), "\n")...)
		} else {
			out = append(out, line)
		}
	}
	if maxLines > 0 && len(out) > maxLines {
		out = out[:maxLines]
		out[maxLines-1] = ansi.Truncate(out[maxLines-1], limit, "…")
	}
	return out
}

func renderLinkCard(
	msgIdx, linkIdx int,
	lp meta.LinkPreview,
	att *meta.Media,
	selected, fromMe bool,
	width, maxW int,
	st Styles,
	linkMediaFn LinkMediaFunc,
	startLine int,
) ([]string, *LinkSpan, *MediaSpan) {
	cardMax := max(min(maxW, width-2), 12)
	innerLimit := min(max(cardMax-4, 6), max(width-4, 6))

	var innerLines []string
	thumbStart := -1
	imgCols, imgRows := 0, 0
	if att != nil && linkMediaFn != nil {
		var tl []string
		tl, imgCols, imgRows = linkMediaFn(msgIdx, lp.MediaIndex, *att, innerLimit)
		if len(tl) > 0 {
			thumbStart = len(innerLines)
			for _, l := range tl {
				if ansi.StringWidth(l) > innerLimit {
					l = ansi.Truncate(l, innerLimit, "")
				}
				innerLines = append(innerLines, l)
			}
		}
	}

	kind := sanitize(lp.Kind)
	if kind == "" {
		kind = "Shared link"
	}
	author := sanitize(lp.Author)
	source := sanitize(lp.Source)
	var headParts []string
	headParts = append(headParts, kind)
	if author != "" && !strings.EqualFold(author, kind) {
		headParts = append(headParts, author)
	} else if source != "" && !(strings.HasPrefix(kind, "Facebook") && strings.EqualFold(source, "facebook.com")) {
		headParts = append(headParts, source)
	}
	headerText := ansi.Truncate(strings.Join(headParts, " · "), innerLimit, "…")
	if headerText != "" {
		innerLines = append(innerLines, st.Accent.Render(headerText))
	}

	for _, tl := range wrapLimitedLines(lp.Title, innerLimit, 2) {
		innerLines = append(innerLines, st.Title.Render(tl))
	}
	for _, sl := range wrapLimitedLines(lp.Subtitle, innerLimit, 2) {
		innerLines = append(innerLines, st.Dim.Render(sl))
	}

	if lp.URL != "" {
		urlText := sanitize(lp.URL)
		firstW := max(innerLimit-2, 4)
		var urlParts []string
		rest := urlText
		for len(urlParts) < 2 && rest != "" {
			chunkLimit := innerLimit
			if len(urlParts) == 0 {
				chunkLimit = firstW
			}
			hw := strings.Split(ansi.Hardwrap(rest, chunkLimit, false), "\n")
			if len(hw) == 0 {
				break
			}
			urlParts = append(urlParts, hw[0])
			if len(hw) == 1 {
				rest = ""
			} else {
				rest = strings.Join(hw[1:], "")
			}
		}
		if rest != "" && len(urlParts) > 0 {
			last := len(urlParts) - 1
			lastLimit := innerLimit
			if last == 0 {
				lastLimit = firstW
			}
			urlParts[last] = ansi.Truncate(urlParts[last]+rest, lastLimit, "…")
		}
		for idx, chunk := range urlParts {
			prefix := "  "
			if idx == 0 {
				prefix = st.Accent.Render(Icons.Link) + " "
			}
			linkRendered := ansi.SetHyperlink(lp.URL) + st.Link.Render(chunk) + ansi.ResetHyperlink()
			innerLines = append(innerLines, prefix+linkRendered)
		}
	}

	if len(innerLines) == 0 {
		innerLines = []string{st.Dim.Render("[shared link or post]")}
	}
	innerW := 0
	for _, l := range innerLines {
		innerW = max(innerW, ansi.StringWidth(l))
	}
	innerW = min(innerW, innerLimit)

	bar := st.Accent.Render("▎ ")
	marker := "  "
	if selected {
		marker = st.FocusBorder.Render("▌ ")
		if fromMe {
			marker = st.FocusBorder.Render(" ▐")
		}
	}
	cardW := 2 + innerW
	cardCol := 2
	if fromMe {
		cardCol = max(0, width-cardW-2)
	}
	leftPad := strings.Repeat(" ", cardCol)

	out := make([]string, len(innerLines))
	for i, l := range innerLines {
		if fromMe {
			padRight := strings.Repeat(" ", max(0, innerW-ansi.StringWidth(l)))
			out[i] = leftPad + bar + l + padRight + marker
		} else {
			out[i] = marker + bar + l
		}
	}

	var lSpan *LinkSpan
	if lp.URL != "" {
		lSpan = &LinkSpan{
			Msg:       msgIdx,
			LinkIdx:   linkIdx,
			URL:       lp.URL,
			StartLine: startLine,
			Lines:     len(out),
			Col:       cardCol,
			Width:     cardW,
		}
	}
	var mSpan *MediaSpan
	if thumbStart >= 0 && imgCols > 0 && imgRows > 0 {
		mSpan = &MediaSpan{
			Msg:       msgIdx,
			Att:       lp.MediaIndex,
			StartLine: startLine + thumbStart,
			Lines:     imgRows,
			Col:       cardCol,
			Width:     2 + imgCols,
			ImgCol:    cardCol + 2,
			ImgCols:   imgCols,
			ImgRows:   imgRows,
		}
	}
	return out, lSpan, mSpan
}

type reactionGroup struct {
	emoji  string
	count  int
	fromMe bool
	names  []string
}

func aggregateReactions(raw []meta.Reaction) []reactionGroup {
	if len(raw) == 0 {
		return nil
	}
	var groups []reactionGroup
	normKey := func(s string) string {
		return strings.ReplaceAll(strings.TrimSpace(s), "\uFE0F", "")
	}
	indexByKey := map[string]int{}
	for _, r := range raw {
		e := strings.TrimSpace(r.Emoji)
		if e == "" {
			continue
		}
		k := normKey(e)
		idx, ok := indexByKey[k]
		if !ok {
			idx = len(groups)
			indexByKey[k] = idx
			groups = append(groups, reactionGroup{emoji: e})
		}
		g := &groups[idx]
		g.count++
		if r.FromMe {
			g.fromMe = true
			g.names = append(g.names, "You")
		} else if name := sanitize(strings.TrimSpace(r.SenderName)); name != "" {
			g.names = append(g.names, name)
		} else {
			g.names = append(g.names, "Someone")
		}
	}
	return groups
}

func renderReactionRows(
	msgIdx int,
	reactions []meta.Reaction,
	fromMe, selected bool,
	width int,
	st Styles,
	startLine int,
) ([]string, []ReactionSpan) {
	groups := aggregateReactions(reactions)
	if len(groups) == 0 {
		return nil, nil
	}
	maxRowW := max(width-4, 8)
	type renderedPill struct {
		emoji string
		text  string
		w     int
	}
	var rows [][]renderedPill
	var curRow []renderedPill
	curW := 0
	for _, g := range groups {
		lbl := g.emoji
		if g.count > 1 {
			lbl = fmt.Sprintf("%s %d", g.emoji, g.count)
		}
		var pill string
		if st.mono {
			pill = "[" + lbl + "]"
		} else {
			pill = " " + lbl + " "
		}
		style := st.ReactPill
		if g.fromMe {
			style = st.ReactPillMine
		}
		styled := style.Render(pill)
		pw := ansi.StringWidth(styled)
		need := pw
		if len(curRow) > 0 {
			need++
		}
		if len(curRow) > 0 && curW+need > maxRowW {
			rows = append(rows, curRow)
			curRow = []renderedPill{{emoji: g.emoji, text: styled, w: pw}}
			curW = pw
		} else {
			curRow = append(curRow, renderedPill{emoji: g.emoji, text: styled, w: pw})
			curW += need
		}
	}
	if len(curRow) > 0 {
		rows = append(rows, curRow)
	}

	var out []string
	var spans []ReactionSpan
	for rIdx, r := range rows {
		rowW := 0
		var b strings.Builder
		for j, p := range r {
			if j > 0 {
				b.WriteByte(' ')
				rowW++
			}
			b.WriteString(p.text)
			rowW += p.w
		}
		colStart := 2
		if fromMe {
			colStart = max(0, width-rowW-2)
		}
		out = append(out, strings.Repeat(" ", colStart)+b.String())
		col := colStart
		for j, p := range r {
			if j > 0 {
				col++
			}
			spans = append(spans, ReactionSpan{
				Msg:   msgIdx,
				Emoji: p.emoji,
				Line:  startLine + rIdx,
				Col:   col,
				Width: p.w,
			})
			col += p.w
		}
	}

	if selected {
		var details []string
		for _, g := range groups {
			details = append(details, g.emoji+" "+strings.Join(g.names, ", "))
		}
		detailLine := ansi.Truncate(strings.Join(details, " · "), maxRowW, "…")
		dw := ansi.StringWidth(detailLine)
		colStart := 2
		if fromMe {
			colStart = max(0, width-dw-2)
		}
		out = append(out, strings.Repeat(" ", colStart)+st.Dim.Render(detailLine))
	}
	return out, spans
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
