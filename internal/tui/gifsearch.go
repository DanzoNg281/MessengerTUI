package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/giphy"
	"github.com/truong/messenger-tui/internal/media"
	"github.com/truong/messenger-tui/internal/meta"
)

const (
	gifDebounceDelay = 300 * time.Millisecond
	gifPageSize      = 20
)

// gifSearch is the live GIPHY search popup.
type gifSearch struct {
	input       textinput.Model
	query       string // query whose results are currently displayed ("" = Trending)
	lastQuery   string // last trimmed input value processed
	resolvedURL string // set when input was resolved via keyless oEmbed
	items       []giphy.GIF
	sel         int
	top         int
	hasMore     bool
	nextOffset  int
	loading     bool
	loadingMore bool
	missingKey  bool
	err         string
	seq         int                // increments on each query change to discard stale responses
	previewSeq  int                // increments on selection/query/close to discard stale animated previews
	animKey     string             // cache key of the active/in-flight animated preview
	animLoading bool               // true while DownloadAnimPreview is in flight for previewSeq
	animCancel  context.CancelFunc // cancels any in-flight animated preview download
}

type gifDebounceMsg struct {
	seq   int
	query string
}

type gifResultsMsg struct {
	seq    int
	query  string
	append bool
	res    giphy.SearchResult
	err    error
}

type gifPreviewMsg struct {
	key string
	e   *mediaEntry
}

type gifAnimPreviewMsg struct {
	seq      int
	key      string
	e        *mediaEntry
	canceled bool
}

func (g *gifSearch) current() (giphy.GIF, bool) {
	if g == nil || g.sel < 0 || g.sel >= len(g.items) {
		return giphy.GIF{}, false
	}
	return g.items[g.sel], true
}

func (g *gifSearch) cancelAnim() {
	if g == nil {
		return
	}
	g.previewSeq++
	g.animKey = ""
	g.animLoading = false
	if g.animCancel != nil {
		g.animCancel()
		g.animCancel = nil
	}
}

func (m *Model) closeGifSearch() {
	m.resetVN()
	if m.gif != nil {
		m.gif.cancelAnim()
		m.gif = nil
	}
}

func gifPreviewKey(g giphy.GIF) string {
	return "giphy:" + g.ID + ":" + g.PreviewURL
}

func gifAnimPreviewKey(g giphy.GIF) string {
	return "giphy:anim:" + g.ID + ":" + g.AnimPreviewURL
}

func (m Model) gifActivePreviewEntry(g giphy.GIF) (string, *mediaEntry) {
	if strings.TrimSpace(g.AnimPreviewURL) != "" {
		k := gifAnimPreviewKey(g)
		if ae := m.gfx.previews[k]; ae != nil && ae.img != nil && ae.err == nil {
			return k, ae
		}
	}
	if strings.TrimSpace(g.PreviewURL) != "" {
		k := gifPreviewKey(g)
		return k, m.gfx.previews[k]
	}
	if strings.TrimSpace(g.AnimPreviewURL) != "" {
		k := gifAnimPreviewKey(g)
		return k, m.gfx.previews[k]
	}
	return "", nil
}

func (m Model) gifActivePreview(g giphy.GIF) *mediaEntry {
	_, e := m.gifActivePreviewEntry(g)
	return e
}

func (m *Model) giphyClient() *giphy.Client {
	if m.giphy == nil {
		m.giphy = giphy.New(giphy.ResolveAPIKey(m.cfg.GiphyAPIKey))
	}
	return m.giphy
}

func (m Model) openGifSearch() (Model, tea.Cmd) {
	if _, ok := m.openChat(); !ok {
		m.errText = "Open a chat first"
		return m, nil
	}
	ti := textinput.New()
	ti.Prompt = Icons.Search + " "
	ti.Placeholder = "Search GIPHY or paste a giphy.com link…"
	ti.SetVirtualCursor(false)
	tiStyles := ti.Styles()
	tiStyles.Cursor.Color = nil
	tiStyles.Cursor.Shape = tea.CursorBar
	tiStyles.Cursor.Blink = true
	ti.SetStyles(tiStyles)
	focusCmd := ti.Focus()

	cleanup := m.closeVideo()
	m.closeGifSearch()
	m.picker = nil
	gc := m.giphyClient()
	gs := &gifSearch{input: ti}
	if m.width > 0 {
		_, _, _, _, listW, _, _, _ := m.gifBoxGeometry()
		gs.input.SetWidth(max(listW-4, 8))
	}
	m.gif = gs
	m.errText = ""
	if !gc.HasAPIKey() {
		gs.missingKey = true
		return m, tea.Batch(cleanup, focusCmd)
	}
	gs.loading = true
	gs.seq = 1
	return m, tea.Batch(cleanup, focusCmd, m.gifTrendingCmd(1, 0, false))
}

func (m Model) gifDebounceCmd(seq int, query string) tea.Cmd {
	return tea.Tick(gifDebounceDelay, func(time.Time) tea.Msg {
		return gifDebounceMsg{seq: seq, query: query}
	})
}

func (m Model) gifTrendingCmd(seq, offset int, appendPage bool) tea.Cmd {
	gc, ctx := m.giphyClient(), m.ctx
	return func() tea.Msg {
		res, err := gc.Trending(ctx, gifPageSize, offset)
		return gifResultsMsg{seq: seq, query: "", append: appendPage, res: res, err: err}
	}
}

func (m Model) gifSearchCmd(seq int, query string, offset int, appendPage bool) tea.Cmd {
	gc, ctx := m.giphyClient(), m.ctx
	return func() tea.Msg {
		res, err := gc.Search(ctx, query, gifPageSize, offset)
		return gifResultsMsg{seq: seq, query: query, append: appendPage, res: res, err: err}
	}
}

func (m Model) gifResolveOEmbedCmd(seq int, pageURL string) tea.Cmd {
	gc, ctx := m.giphyClient(), m.ctx
	return func() tea.Msg {
		g, err := gc.ResolveOEmbed(ctx, pageURL)
		if err != nil {
			return gifResultsMsg{seq: seq, query: pageURL, err: err}
		}
		return gifResultsMsg{
			seq:   seq,
			query: pageURL,
			res:   giphy.SearchResult{GIFs: []giphy.GIF{g}, TotalCount: 1, Count: 1},
		}
	}
}

func (m Model) gifPreviewCmd() tea.Cmd {
	gs := m.gif
	if gs == nil {
		return nil
	}
	g, ok := gs.current()
	if !ok {
		gs.cancelAnim()
		return nil
	}
	var cmds []tea.Cmd
	prevURL := strings.TrimSpace(g.PreviewURL)
	animURL := strings.TrimSpace(g.AnimPreviewURL)

	if prevURL != "" {
		key := gifPreviewKey(g)
		if _, exists := m.gfx.previews[key]; !exists {
			m.gfx.previews[key] = newMediaEntry()
			gc, ctx := m.giphyClient(), m.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			cmds = append(cmds, func() tea.Msg {
				dir, err := media.CacheDir()
				if err != nil {
					return gifPreviewMsg{key: key, e: &mediaEntry{state: mediaFailed, err: err}}
				}
				path, err := gc.DownloadPreview(ctx, g, dir)
				if err != nil {
					return gifPreviewMsg{key: key, e: &mediaEntry{state: mediaFailed, err: err}}
				}
				img, frames, err := decodeImage(path)
				e := newMediaEntry()
				e.state = mediaReady
				e.path = path
				e.img = img
				e.err = err
				if err != nil {
					e.state = mediaFailed
				} else if len(frames) > 1 {
					e.frames = frames
					e.kittyIDs = make([]uint32, len(frames))
				}
				return gifPreviewMsg{key: key, e: e}
			})
		}
	}

	// If no distinct animated preview URL exists (e.g. keyless oEmbed uses the GIF directly
	// as PreviewURL), stop any previous anim download and rely on the preview entry above.
	if animURL == "" || animURL == prevURL {
		if gs.animKey != "" || gs.animLoading {
			gs.cancelAnim()
		}
		if prevURL != "" {
			if se := m.gfx.previews[gifPreviewKey(g)]; se != nil && se.animated() {
				se.nextFrame = time.Time{}
			}
		}
		return tea.Batch(cmds...)
	}

	animKey := gifAnimPreviewKey(g)
	if gs.animKey == animKey && gs.animLoading {
		return tea.Batch(cmds...)
	}
	if ae := m.gfx.previews[animKey]; ae != nil {
		if gs.animKey != animKey {
			gs.cancelAnim()
			gs.animKey = animKey
			if ae.animated() {
				ae.nextFrame = time.Time{}
			}
		}
		return tea.Batch(cmds...)
	}

	gs.cancelAnim()
	gs.animKey = animKey
	gs.animLoading = true
	pseq := gs.previewSeq
	parentCtx := m.ctx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	dlCtx, cancel := context.WithCancel(parentCtx)
	gs.animCancel = cancel
	cmds = append(cmds, m.gifAnimPreviewCmd(g, pseq, animKey, dlCtx))
	return tea.Batch(cmds...)
}

func (m Model) gifAnimPreviewCmd(g giphy.GIF, seq int, key string, dlCtx context.Context) tea.Cmd {
	gc := m.giphyClient()
	return func() tea.Msg {
		dir, err := media.CacheDir()
		if err != nil {
			return gifAnimPreviewMsg{seq: seq, key: key, e: &mediaEntry{state: mediaFailed, err: err}}
		}
		path, err := gc.DownloadAnimPreview(dlCtx, g, dir)
		if err != nil {
			if errors.Is(err, context.Canceled) || dlCtx.Err() != nil {
				return gifAnimPreviewMsg{seq: seq, key: key, canceled: true}
			}
			return gifAnimPreviewMsg{seq: seq, key: key, e: &mediaEntry{state: mediaFailed, err: err}}
		}
		if dlCtx.Err() != nil {
			return gifAnimPreviewMsg{seq: seq, key: key, canceled: true}
		}
		img, frames, err := decodeImage(path)
		if err != nil {
			return gifAnimPreviewMsg{seq: seq, key: key, e: &mediaEntry{state: mediaFailed, err: err}}
		}
		e := newMediaEntry()
		e.state = mediaReady
		e.path = path
		e.img = img
		if len(frames) > 1 {
			e.frames = frames
			e.kittyIDs = make([]uint32, len(frames))
		}
		return gifAnimPreviewMsg{seq: seq, key: key, e: e}
	}
}

func (m Model) handleGifAnimPreview(msg gifAnimPreviewMsg) (Model, tea.Cmd) {
	if m.gif == nil || msg.seq != m.gif.previewSeq {
		return m, nil
	}
	m.gif.animLoading = false
	if m.gif.animCancel != nil {
		m.gif.animCancel()
		m.gif.animCancel = nil
	}
	if msg.canceled {
		return m, nil
	}
	g, ok := m.gif.current()
	if !ok || gifAnimPreviewKey(g) != msg.key {
		return m, nil
	}
	if msg.e != nil {
		m.gfx.previews[msg.key] = msg.e
	}
	return m, nil
}

func (m *Model) sendGiphyCmd(g giphy.GIF) tea.Cmd {
	ch, ok := m.openChat()
	if !ok || m.client == nil {
		return nil
	}
	if ch.Encrypted && m.enc != connUp {
		m.errText = "Encrypted chats aren't connected yet"
		return nil
	}
	c, gc, ctx := m.client, m.giphyClient(), m.ctx
	return m.submit(outgoing{chat: ch, preview: "GIF: " + g.Title, send: func() (meta.Message, error) {
		dir, err := media.CacheDir()
		if err != nil {
			return meta.Message{}, err
		}
		local, err := gc.DownloadGIF(ctx, g, dir)
		if err != nil {
			return meta.Message{}, fmt.Errorf("downloading GIF: %w", err)
		}
		return c.SendGIF(ctx, ch, local)
	}})
}

func (m Model) handleGifDebounce(msg gifDebounceMsg) (Model, tea.Cmd) {
	if m.gif == nil || msg.seq != m.gif.seq {
		return m, nil
	}
	m.gif.loading = true
	m.gif.loadingMore = false
	m.gif.err = ""
	if msg.query == "" {
		return m, m.gifTrendingCmd(msg.seq, 0, false)
	}
	return m, m.gifSearchCmd(msg.seq, msg.query, 0, false)
}

func (m Model) handleGifResults(msg gifResultsMsg) (Model, tea.Cmd) {
	if m.gif == nil || msg.seq != m.gif.seq {
		return m, nil
	}
	m.gif.loading = false
	m.gif.loadingMore = false
	if msg.err != nil {
		if !msg.append {
			m.gif.cancelAnim()
			m.gif.items = nil
			m.gif.sel, m.gif.top = 0, 0
			m.gif.hasMore = false
		}
		if errors.Is(msg.err, giphy.ErrMissingAPIKey) {
			m.gif.missingKey = true
			m.gif.err = ""
		} else {
			m.gif.err = msg.err.Error()
		}
		return m, nil
	}
	m.gif.err = ""
	m.gif.missingKey = false
	m.gif.query = msg.query
	if msg.append {
		seen := make(map[string]bool, len(m.gif.items))
		for _, it := range m.gif.items {
			seen[it.ID] = true
		}
		for _, it := range msg.res.GIFs {
			if it.ID == "" || !seen[it.ID] {
				m.gif.items = append(m.gif.items, it)
				if it.ID != "" {
					seen[it.ID] = true
				}
			}
		}
	} else {
		m.gif.items = msg.res.GIFs
		m.gif.sel = 0
		m.gif.top = 0
	}
	m.gif.hasMore = msg.res.HasMore()
	m.gif.nextOffset = msg.res.NextOffset()
	return m, m.gifPreviewCmd()
}

func (m Model) onGifInputChanged() (Model, tea.Cmd) {
	gs := m.gif
	q := strings.TrimSpace(gs.input.Value())
	if q == gs.lastQuery {
		return m, nil
	}
	gs.lastQuery = q
	gs.err = ""
	if giphy.IsPageURL(q) {
		gs.cancelAnim()
		gs.seq++
		gs.loading = true
		gs.loadingMore = false
		gs.missingKey = false
		gs.resolvedURL = q
		gs.items = nil
		gs.sel, gs.top = 0, 0
		gs.hasMore = false
		return m, m.gifResolveOEmbedCmd(gs.seq, q)
	}
	gs.resolvedURL = ""
	if !m.giphyClient().HasAPIKey() {
		gs.cancelAnim()
		gs.seq++
		gs.missingKey = true
		gs.loading = false
		gs.loadingMore = false
		gs.items = nil
		gs.sel, gs.top = 0, 0
		gs.hasMore = false
		return m, nil
	}
	gs.cancelAnim()
	gs.missingKey = false
	gs.loading = true
	gs.loadingMore = false
	gs.items = nil
	gs.sel, gs.top = 0, 0
	gs.hasMore = false
	gs.seq++
	return m, m.gifDebounceCmd(gs.seq, q)
}

func (m Model) gifMove(d int) (Model, tea.Cmd) {
	gs := m.gif
	if gs == nil || len(gs.items) == 0 {
		return m, nil
	}
	gs.sel = min(max(gs.sel+d, 0), len(gs.items)-1)
	var cmds []tea.Cmd
	if cmd := m.gifPreviewCmd(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	if d > 0 && gs.hasMore && !gs.loading && !gs.loadingMore && gs.sel >= len(gs.items)-4 {
		gs.loadingMore = true
		if gs.query == "" {
			cmds = append(cmds, m.gifTrendingCmd(gs.seq, gs.nextOffset, true))
		} else {
			cmds = append(cmds, m.gifSearchCmd(gs.seq, gs.query, gs.nextOffset, true))
		}
	}
	return m, tea.Batch(cmds...)
}

func (m Model) handleGifKey(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	gs := m.gif
	k := msg.String()
	page := max(min(26, m.height-2)-8, 1)
	switch k {
	case "ctrl+\\":
		m.toggleVietnamese()
		return m, nil
	case "esc":
		m.closeGifSearch()
		return m, nil
	case "tab":
		m.closeGifSearch()
		return m.openPicker(pickGIF)
	case "up", "ctrl+p":
		return m.gifMove(-1)
	case "down", "ctrl+n":
		return m.gifMove(1)
	case "pgup":
		return m.gifMove(-page)
	case "pgdown":
		return m.gifMove(page)
	case "enter":
		in := strings.TrimSpace(gs.input.Value())
		if giphy.IsPageURL(in) && (len(gs.items) == 0 || gs.resolvedURL != in) {
			gs.lastQuery = ""
			return m.onGifInputChanged()
		}
		if !giphy.IsPageURL(in) && (strings.HasPrefix(in, "http://") || strings.HasPrefix(in, "https://")) {
			m.closeGifSearch()
			cmd := m.sendFileCmd(pickGIF, in)
			return m, cmd
		}
		if !giphy.IsPageURL(in) && (in != gs.query || (gs.loading && len(gs.items) == 0)) && m.giphyClient().HasAPIKey() {
			gs.cancelAnim()
			gs.lastQuery = in
			gs.seq++
			gs.loading = true
			gs.loadingMore = false
			gs.err = ""
			if in == "" {
				return m, m.gifTrendingCmd(gs.seq, 0, false)
			}
			return m, m.gifSearchCmd(gs.seq, in, 0, false)
		}
		if !gs.loading {
			if g, ok := gs.current(); ok {
				m.closeGifSearch()
				return m, m.sendGiphyCmd(g)
			}
		}
		return m, nil
	}
	var inputCmd tea.Cmd
	gs.input, inputCmd = m.updateGifInputKey(gs.input, msg)
	m, changeCmd := m.onGifInputChanged()
	return m, tea.Batch(inputCmd, changeCmd)
}

func (m Model) handleGifPaste(msg tea.PasteMsg) (Model, tea.Cmd) {
	m.resetVN()
	gs := m.gif
	text := strings.TrimSpace(sanitize(strings.ReplaceAll(strings.ReplaceAll(msg.Content, "\r\n", " "), "\n", " ")))
	if text == "" {
		return m, nil
	}
	var inputCmd tea.Cmd
	gs.input, inputCmd = gs.input.Update(tea.PasteMsg{Content: text})
	m, changeCmd := m.onGifInputChanged()
	return m, tea.Batch(inputCmd, changeCmd)
}

func (m Model) gifBoxGeometry() (x, y, w, h, listW, rows, listLimit int, showPreview bool) {
	w = min(96, m.width-4)
	h = min(26, m.height-2)
	x = max((m.width-w)/2, 0)
	y = max((m.height-h)/2, 1)
	listW = w - 2
	showPreview = w >= 68
	if showPreview {
		listW = (w - 2) * 5 / 9
	}
	rows = max(h-4, 3)
	listLimit = rows
	if m.gif != nil && m.gif.err != "" {
		listLimit = max(rows-1, 2)
	}
	return
}

func (m Model) handleGifClick(msg tea.MouseClickMsg) (Model, tea.Cmd) {
	gs := m.gif
	if gs == nil || msg.Button != tea.MouseLeft {
		return m, nil
	}
	x, y, _, _, listW, _, listLimit, _ := m.gifBoxGeometry()
	// Inside the box: row y is top border, y+1 is search input, y+2 is subtitle,
	// y+3..y+listLimit are the list items.
	avail := max(listLimit-2, 1)
	if msg.X >= x+1 && msg.X < x+1+listW && msg.Y >= y+3 && msg.Y < y+3+avail {
		idx := gs.top + (msg.Y - (y + 3))
		if idx >= 0 && idx < len(gs.items) {
			if idx == gs.sel {
				g := gs.items[idx]
				m.closeGifSearch()
				return m, m.sendGiphyCmd(g)
			}
			return m.gifMove(idx - gs.sel)
		}
	}
	return m, nil
}

func (m Model) renderGifSearch() ([]string, int, int) {
	gs := m.gif
	_, _, w, h, listW, rows, listLimit, showPreview := m.gifBoxGeometry()
	gs.input.SetWidth(max(listW-4, 8))

	var left []string
	left = append(left, " "+gs.input.View())

	// Subtitle line
	displayQuery := gs.query
	if gs.loading && len(gs.items) == 0 {
		displayQuery = gs.lastQuery
	}
	switch {
	case gs.missingKey && len(gs.items) == 0 && !gs.loading:
		left = append(left, " "+m.st.Accent.Render(Icons.GIF+" GIPHY API key needed"))
	case gs.resolvedURL != "":
		sub := "GIPHY link"
		if gs.loading {
			sub = spinnerFrames[m.spin%len(spinnerFrames)] + " Resolving GIPHY link…"
		}
		left = append(left, " "+m.st.Dim.Render(sub))
	case displayQuery == "":
		sub := "Trending"
		if gs.loading {
			sub = spinnerFrames[m.spin%len(spinnerFrames)] + " Loading trending…"
		} else if len(gs.items) > 0 {
			sub = fmt.Sprintf("Trending · %d", len(gs.items))
		}
		left = append(left, " "+m.st.Dim.Render(sub))
	default:
		sub := fmt.Sprintf("Results for %q", sanitize(displayQuery))
		if gs.loading {
			sub = spinnerFrames[m.spin%len(spinnerFrames)] + " Searching…"
		} else if len(gs.items) > 0 {
			sub = fmt.Sprintf("Results · %d", len(gs.items))
		}
		left = append(left, " "+m.st.Dim.Render(sub))
	}

	avail := max(listLimit-2, 1)
	switch {
	case gs.missingKey && len(gs.items) == 0 && !gs.loading:
		hintLines := []string{
			"",
			"Live search needs a free GIPHY API key from developers.giphy.com.",
			"",
			"Set GIPHY_API_KEY in your shell, or add giphy_api_key = \"your-key\" to ~/.config/messenger-tui/config.toml.",
			"",
			"Paste any giphy.com link above to send without a key, or press Tab for local .gif files and direct links.",
		}
		for _, p := range hintLines {
			if len(left) >= listLimit {
				break
			}
			if p == "" {
				left = append(left, "")
				continue
			}
			for _, wl := range strings.Split(ansi.Wrap(p, max(listW-3, 10), ""), "\n") {
				if len(left) >= listLimit {
					break
				}
				left = append(left, " "+m.st.Dim.Render(wl))
			}
		}
	case gs.loading && len(gs.items) == 0:
		left = append(left, "", " "+m.st.Dim.Render(spinnerFrames[m.spin%len(spinnerFrames)]+" Fetching GIFs…"))
	case len(gs.items) == 0:
		left = append(left, "", " "+m.st.Dim.Render("(no GIFs found)"))
	default:
		gs.sel = min(max(gs.sel, 0), len(gs.items)-1)
		top := gs.top
		if gs.sel < top {
			top = gs.sel
		}
		if gs.sel >= top+avail {
			top = gs.sel - avail + 1
		}
		top = min(max(top, 0), max(len(gs.items)-avail, 0))
		gs.top = top
		itemSlots := avail
		if gs.loadingMore && itemSlots > 1 {
			itemSlots--
		}
		for i := top; i < len(gs.items) && len(left) < 2+itemSlots; i++ {
			g := gs.items[i]
			sizeCol := ""
			if g.SendSize > 0 {
				sizeCol = " " + humanSize(g.SendSize)
			}
			titleW := max(listW-4-len(sizeCol), 1)
			title := fit(ansi.Truncate(sanitize(g.DisplayTitle()), titleW, "…"), titleW)
			line := " " + m.st.Accent.Render(Icons.GIF) + " " + title + m.st.Dim.Render(sizeCol) + " "
			if i == gs.sel {
				line = m.st.Selected.Render(fit(ansi.Strip(line), listW))
			}
			left = append(left, line)
		}
		if gs.loadingMore && len(left) < listLimit {
			left = append(left, " "+m.st.Dim.Render(spinnerFrames[m.spin%len(spinnerFrames)]+" loading more…"))
		}
	}

	for len(left) < listLimit {
		left = append(left, "")
	}
	if gs.err != "" {
		left = append(left, m.st.Err.Render(" "+sanitize(gs.err)))
	}
	for len(left) < rows {
		left = append(left, "")
	}

	body := make([]string, 0, rows+2)
	var right []string
	if showPreview {
		right = m.gifPreviewPane(w-2-listW-2, rows)
	}
	for i := 0; i < rows; i++ {
		l := fit(left[i], listW)
		if showPreview {
			r := ""
			if i < len(right) {
				r = right[i]
			}
			l += m.st.Border.Render("│") + " " + r
		}
		body = append(body, l)
	}

	attr := m.st.Dim.Render("Powered by GIPHY ")
	helpText := " ↑↓ select · Enter send · Tab local/URL · Esc close"
	if ansi.StringWidth(helpText)+ansi.StringWidth(attr)+2 > w-2 {
		helpText = " ↑↓ · Enter send · Tab local · Esc"
	}
	gap := max(w-2-ansi.StringWidth(helpText)-ansi.StringWidth(attr), 1)
	footer := m.st.Dim.Render(helpText) + strings.Repeat(" ", gap) + attr

	body = append(body, m.st.Border.Render(" "+strings.Repeat("─", w-4)), footer)
	return box(m.st.Accent.Render(Icons.GIF+" Send a GIF")+m.st.Dim.Render(" · Ctrl+G"), body, w, h, m.st, true), w, h
}

func (m Model) gifPopupPreview() (popupPreview, bool) {
	gs := m.gif
	if gs == nil {
		return popupPreview{}, false
	}
	x, y, w, _, listW, rows, _, showPreview := m.gifBoxGeometry()
	if !showPreview || (gs.missingKey && len(gs.items) == 0 && !gs.loading) {
		return popupPreview{}, false
	}
	g, ok := gs.current()
	if !ok {
		return popupPreview{}, false
	}
	if strings.TrimSpace(g.PreviewURL) == "" && strings.TrimSpace(g.AnimPreviewURL) == "" {
		return popupPreview{}, false
	}
	key, e := m.gifActivePreviewEntry(g)
	if key == "" || e == nil || e.img == nil {
		return popupPreview{}, false
	}
	paneRow, paneCol, paneW := popupPaneOrigin(x, y, w, listW)
	b := e.img.Bounds()
	var meta []string
	meta = append(meta, m.st.Title.Render(ansi.Truncate(sanitize(g.DisplayTitle()), max(paneW-1, 1), "…")))
	dims := fmt.Sprintf("%d×%d", b.Dx(), b.Dy())
	if g.Width > 0 && g.Height > 0 {
		dims = fmt.Sprintf("%d×%d", g.Width, g.Height)
	}
	if g.SendSize > 0 {
		dims += " · " + humanSize(g.SendSize)
	}
	meta = append(meta, m.st.Dim.Render(ansi.Truncate(dims, max(paneW-1, 1), "…")))
	return m.layoutPopupPreview(key, e, paneRow, paneCol, paneW, rows, meta), true
}

func (m Model) gifPreviewPane(w, h int) []string {
	gs := m.gif
	if gs.missingKey && len(gs.items) == 0 && !gs.loading {
		return centerLines([]string{
			m.st.Accent.Render(Icons.GIF + " GIPHY"),
			"",
			m.st.Dim.Render("Tab -> local .gif"),
		}, w, h)
	}
	g, ok := gs.current()
	if !ok {
		return centerLines([]string{m.st.Dim.Render("no preview")}, w, h)
	}
	if strings.TrimSpace(g.PreviewURL) == "" && strings.TrimSpace(g.AnimPreviewURL) == "" {
		return centerLines([]string{m.st.Dim.Render("no preview")}, w, h)
	}
	_, e := m.gifActivePreviewEntry(g)
	if e == nil || e.img == nil {
		if e != nil && e.err != nil {
			return centerLines([]string{m.st.Err.Render("can't preview")}, w, h)
		}
		return centerLines([]string{m.st.Dim.Render(spinnerFrames[m.spin%len(spinnerFrames)] + " preview…")}, w, h)
	}
	if pp, ok := m.gifPopupPreview(); ok {
		return m.renderPopupPreview(pp)
	}
	return nil
}
