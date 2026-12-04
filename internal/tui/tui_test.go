package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/meta"
)

func ts(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
	if err != nil {
		panic(err)
	}
	return t
}

func sampleChats() []meta.Chat {
	return []meta.Chat{
		{ID: 1, Name: "Mẹ", LastActivity: ts("2026-12-04 09:00"), Encrypted: true},
		{ID: 2, Name: "Book club", Group: true, LastActivity: ts("2026-12-04 08:00")},
		{ID: 3, Name: "Nguyễn Văn Tuấn", LastActivity: ts("2026-12-03 20:00"), Encrypted: true},
		{ID: 4, Name: "Work team", Group: true, LastActivity: ts("2026-12-01 10:00")},
		{ID: 5, Name: "Shop", LastActivity: ts("2026-11-20 10:00")},
	}
}

func names(cs []meta.Chat) string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return strings.Join(out, ",")
}

func TestParseConfig(t *testing.T) {
	cfg, err := ParseConfig([]byte(`
recent_count = 3
[[category]]
name = " Family "
chats = ["Mẹ", " 3 ", ""]
[[category]]
name = "Work"
chats = ["work TEAM"]
`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RecentCount != 3 || len(cfg.Categories) != 2 {
		t.Fatalf("got %+v", cfg)
	}
	if cfg.Categories[0].Name != "Family" || strings.Join(cfg.Categories[0].Chats, "|") != "Mẹ|3" {
		t.Fatalf("category not normalized: %+v", cfg.Categories[0])
	}
}

func TestParseConfigDefaultsAndErrors(t *testing.T) {
	cfg, err := ParseConfig([]byte(exampleConfig))
	if err != nil {
		t.Fatalf("example config must parse: %v", err)
	}
	if cfg.RecentCount != 10 || len(cfg.Categories) != 0 {
		t.Fatalf("example should give defaults, got %+v", cfg)
	}
	if _, err := ParseConfig([]byte("recnt_count = 3")); err == nil || !strings.Contains(err.Error(), "recnt_count") {
		t.Fatalf("want unknown-key error, got %v", err)
	}
	if _, err := ParseConfig([]byte("[[category]]\nchats=[\"x\"]")); err == nil {
		t.Fatal("want error for nameless category")
	}
	if cfg, _ := ParseConfig([]byte("recent_count = -4")); cfg.RecentCount != 0 {
		t.Fatalf("negative recent_count should clamp to 0, got %d", cfg.RecentCount)
	}
}

func TestLoadConfigCreatesExample(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.toml")
	cfg, created, err := LoadConfig(path)
	if err != nil || !created || cfg.RecentCount != 10 {
		t.Fatalf("first load: cfg=%+v created=%v err=%v", cfg, created, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("config perms = %o, want 600", perm)
	}
	if _, created, err = LoadConfig(path); err != nil || created {
		t.Fatalf("second load: created=%v err=%v", created, err)
	}
}

func TestBuildSections(t *testing.T) {
	cfg := Config{RecentCount: 2, Categories: []Category{
		{Name: "Family", Chats: []string{"me", "3"}}, // "me" matches "Mẹ" ignoring accents
	}}
	secs := BuildSections(sampleChats(), cfg)
	got := map[string]string{}
	var order []string
	for _, s := range secs {
		got[s.Name] = names(s.Chats)
		order = append(order, s.Name)
	}
	if strings.Join(order, ",") != "Recent,Family,People,Groups" {
		t.Fatalf("section order = %v", order)
	}
	want := map[string]string{
		"Recent": "Mẹ,Book club",
		"Family": "Mẹ,Nguyễn Văn Tuấn",
		"People": "Shop",
		"Groups": "Book club,Work team",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestBuildSectionsNoRecent(t *testing.T) {
	secs := BuildSections(sampleChats(), Config{RecentCount: 0})
	if secs[0].Name != "People" || len(secs) != 2 {
		t.Fatalf("got %v", secs)
	}
}

func TestFilterChatsIgnoresAccents(t *testing.T) {
	got := FilterChats(sampleChats(), "tuan")
	if len(got) == 0 || got[0].Name != "Nguyễn Văn Tuấn" {
		t.Fatalf("tuan -> %q", names(got))
	}
	if got := FilterChats(sampleChats(), "BOOK"); len(got) != 1 || got[0].ID != 2 {
		t.Fatalf("BOOK -> %q", names(got))
	}
	if got := FilterChats(sampleChats(), "  "); len(got) != 5 {
		t.Fatal("empty filter should return everything")
	}
}

func TestDayLabel(t *testing.T) {
	now := ts("2026-12-04 12:00")
	cases := map[string]string{
		"2026-12-04 00:01": "Today",
		"2026-12-03 23:59": "Yesterday",
		"2026-12-01 10:00": "Tuesday",
		"2026-11-20 10:00": "Fri, 20 Nov",
		"2025-11-20 10:00": "Thu, 20 Nov 2025",
	}
	for in, want := range cases {
		if got := DayLabel(ts(in), now); got != want {
			t.Errorf("DayLabel(%s) = %q, want %q", in, got, want)
		}
	}
}

func TestRenderMessages(t *testing.T) {
	now := ts("2026-12-04 12:00")
	msgs := []meta.Message{
		{SenderID: 7, SenderName: "Trần Thị Bích Ngọc", Text: "Chào bạn 👋 hôm nay thế nào? Mình vừa đi chợ về, mua được nhiều rau củ ngon lắm 🥬🥕", Time: ts("2026-12-03 20:00")},
		{SenderID: 7, SenderName: "Trần Thị Bích Ngọc", Text: "line one\nline two", Time: ts("2026-12-03 20:01")},
		{SenderID: 1, FromMe: true, SenderName: "Me", Text: "[photo]", Time: ts("2026-12-04 09:00")},
		{SenderID: 1, FromMe: true, SenderName: "Me", Text: "later", Time: ts("2026-12-04 09:30")},
	}
	const width = 40
	lines := RenderMessages(msgs, width, now, DefaultStyles())
	plain := make([]string, len(lines))
	for i, l := range lines {
		if w := ansi.StringWidth(l); w > width {
			t.Errorf("line %d is %d cells wide (> %d): %q", i, w, width, ansi.Strip(l))
		}
		plain[i] = ansi.Strip(l)
	}
	text := strings.Join(plain, "\n")
	for _, want := range []string{"Yesterday", "Today", "Trần Thị Bích Ngọc · 20:00", "[photo]", "line one", "line two", "later", "09:00", "09:30"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	// Same sender within 5 minutes shares one header.
	if n := strings.Count(text, "· 20:0"); n != 1 {
		t.Errorf("want 1 header for the grouped messages, got %d:\n%s", n, text)
	}
	// Own messages are right-aligned bubbles: they end at the right edge.
	for _, l := range plain {
		if strings.Contains(l, "later") {
			if !strings.HasPrefix(l, "   ") || ansi.StringWidth(l) < width-2 {
				t.Errorf("own message not right-aligned: %q", l)
			}
		}
		if strings.Contains(l, "line one") && !strings.HasPrefix(l, "   line one") {
			t.Errorf("others' bubble should be on the left: %q", l)
		}
	}
	// The long Vietnamese message wraps within 3/4 of the width.
	wrapped := 0
	for _, l := range plain {
		if strings.HasPrefix(l, "  ") && ansi.StringWidth(strings.TrimSpace(l)) > 0 && !strings.Contains(l, "·") {
			wrapped++
		}
	}
	if wrapped < 5 {
		t.Errorf("expected the long message to wrap, got:\n%s", text)
	}
}

func TestRelTime(t *testing.T) {
	now := ts("2026-12-04 12:00")
	cases := map[string]string{
		"2026-12-04 11:59": "1m",
		"2026-12-04 11:15": "45m",
		"2026-12-04 08:05": "08:05",
		"2026-12-03 23:00": "Yesterday",
		"2026-12-01 10:00": "Tue",
		"2026-10-01 10:00": "1 Oct",
		"2025-10-01 10:00": "1 Oct 25",
	}
	for in, want := range cases {
		if got := RelTime(ts(in), now); got != want {
			t.Errorf("RelTime(%s) = %q, want %q", in, got, want)
		}
	}
	if RelTime(now.Add(10*time.Second), now) != "now" {
		t.Error("future within a minute should be now")
	}
}

func TestRenderMessagesStripsControlChars(t *testing.T) {
	lines := RenderMessages([]meta.Message{{SenderName: "x", Text: "a\x1b[31mb\tc", Time: ts("2026-12-04 10:00")}}, 40, ts("2026-12-04 12:00"), DefaultStyles())
	last := ansi.Strip(lines[len(lines)-1])
	if strings.ContainsRune(last, 0x1b) || !strings.Contains(last, "a[31mb    c") {
		t.Fatalf("got %q", last)
	}
}

func TestFit(t *testing.T) {
	for _, s := range []string{"abc", "Nguyễn Văn Tuấn 🔒", "👨‍👩‍👧 family chat with a very long name"} {
		for _, w := range []int{1, 5, 12, 40} {
			if got := ansi.StringWidth(fit(s, w)); got != w {
				t.Errorf("fit(%q, %d) has width %d", s, w, got)
			}
		}
	}
}

func TestMergeMessages(t *testing.T) {
	a := []meta.Message{{ID: "1", Text: "x", Time: ts("2026-12-04 10:00")}}
	b := []meta.Message{
		{ID: "1", Text: "x", Time: ts("2026-12-04 10:00")},
		{ID: "0", Text: "older", Time: ts("2026-12-04 09:00")},
		{ID: "", FromMe: true, Text: "sent", Time: ts("2026-12-04 10:05")},
	}
	got := mergeMessages(a, b)
	got = mergeMessages(got, []meta.Message{{ID: "9", FromMe: true, Text: "sent", Time: ts("2026-12-04 10:05").Add(2 * time.Second)}})
	if len(got) != 3 || got[0].Text != "older" || got[2].ID != "9" {
		t.Fatalf("got %+v", got)
	}
}

func TestRenderMessagesExMediaSpans(t *testing.T) {
	msgs := []meta.Message{
		{SenderID: 2, SenderName: "An", Text: "[photo] look", Body: "look", Media: []meta.Media{{Kind: meta.MediaImage}}, Time: ts("2026-12-04 10:00")},
		{SenderID: 1, FromMe: true, Text: "[voice message]", Media: []meta.Media{{Kind: meta.MediaVoice}}, Time: ts("2026-12-04 10:01")},
	}
	fn := func(msg, att int, md meta.Media, width int) []string {
		if md.Kind == meta.MediaImage {
			return []string{"  IMG1", "  IMG2", "  IMG3"}
		}
		return []string{"  VOICE"}
	}
	lines, spans, starts := RenderMessagesEx(msgs, 30, ts("2026-12-04 12:00"), DefaultStyles(), RenderOpts{Media: fn, Selected: 1})
	if len(spans) != 2 || len(starts) != 2 {
		t.Fatalf("spans = %+v starts=%v", spans, starts)
	}
	if got := ansi.Strip(lines[spans[0].StartLine]); got != "  IMG1" || spans[0].Lines != 3 || spans[0].Col != 0 {
		t.Fatalf("image span at %d col %d: %q", spans[0].StartLine, spans[0].Col, got)
	}
	if got := ansi.Strip(lines[spans[0].StartLine+3]); !strings.Contains(got, " look ") {
		t.Fatalf("caption bubble should follow the image, got %q", got)
	}
	// Own voice message is right-aligned: its span starts at width-7.
	if spans[1].Col != 30-7 || strings.TrimSpace(ansi.Strip(lines[spans[1].StartLine])) != "VOICE" {
		t.Fatalf("voice span col %d: %q", spans[1].Col, ansi.Strip(lines[spans[1].StartLine]))
	}
	for _, l := range lines {
		if strings.Contains(ansi.Strip(l), "[voice message]") || strings.Contains(ansi.Strip(l), "[photo]") {
			t.Fatalf("placeholder text should be replaced by media lines: %q", l)
		}
	}
}

func TestPaletteKeys(t *testing.T) {
	p := &palette{}
	if c, closed := p.key("m"); c == nil || c.ID != "manual" || !closed {
		t.Fatalf("m should run manual, got %v %v", c, closed)
	}
	p = &palette{}
	if c, _ := p.key("x"); c != nil || p.query != "x" || !p.searching {
		t.Fatalf("x is not a shortcut, should start a search: %+v", p)
	}
	p = &palette{}
	p.key("tab")
	for _, k := range []string{"t", "h", "e", "m", "e"} {
		if c, _ := p.key(k); c != nil {
			t.Fatalf("in search mode %q must not run a command", k)
		}
	}
	if items := p.items(); len(items) == 0 || items[0].ID != "theme" {
		t.Fatalf("search theme -> %+v", items)
	}
	if c, closed := p.key("enter"); c == nil || c.ID != "theme" || !closed {
		t.Fatalf("enter should run the top match")
	}
	p = &palette{}
	p.key("down")
	p.key("down")
	if c, _ := p.key("enter"); c == nil || c.ID != Commands[2].ID {
		t.Fatalf("arrow selection: %+v", c)
	}
	if _, closed := (&palette{}).key("esc"); !closed {
		t.Fatal("esc closes")
	}
	seen := map[string]bool{}
	for _, c := range Commands {
		if c.Key != "" && seen[c.Key] {
			t.Errorf("duplicate palette key %q", c.Key)
		}
		seen[c.Key] = true
	}
}

func TestInitialsAndAvatar(t *testing.T) {
	cases := map[string]string{"Nguyễn Thị Tuyết Mỹ": "NM", "Zalopay": "ZA", "haloshop.vn": "HV", "": "?", "Đức": "ĐỨ"}
	for in, want := range cases {
		if got := Initials(in); got != want {
			t.Errorf("Initials(%q) = %q, want %q", in, got, want)
		}
	}
	st := DefaultStyles()
	if w := ansi.StringWidth(st.Avatar(1, "Nguyễn Sơn", false)); w != 4 {
		t.Errorf("avatar width %d", w)
	}
	if w := ansi.StringWidth(st.Avatar(2, "Book club", true)); w != 4 {
		t.Errorf("group avatar width %d", w)
	}
	if personIndex(42, "x", 8) != personIndex(42, "y", 8) {
		t.Error("person color must depend on the ID")
	}
}

func TestThemes(t *testing.T) {
	if ThemeByName("LIGHT").Name != "light" || ThemeByName("nope").Name != "messenger" {
		t.Fatal("ThemeByName")
	}
	if NextTheme("dracula").Name != "messenger" || NextTheme("messenger").Name != "light" {
		t.Fatal("NextTheme should cycle")
	}
	t.Setenv("NO_COLOR", "1")
	if st := DefaultStyles(); !st.mono || strings.Contains(st.MyBubble.Render("x"), "38;2") {
		t.Fatal("NO_COLOR must disable colors")
	}
}

func TestSaveThemeSetting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(exampleConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := saveThemeSetting(path, "dracula"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	cfg, err := ParseConfig(data)
	if err != nil || cfg.Theme != "dracula" {
		t.Fatalf("theme=%q err=%v\n%s", cfg.Theme, err, data)
	}
	if strings.Count(string(data), "theme =") != 1 {
		t.Fatalf("theme line duplicated:\n%s", data)
	}
}

func TestOverlayAndBox(t *testing.T) {
	st := DefaultStyles()
	b := box("Title", []string{"hello"}, 20, 4, st, true)
	if len(b) != 4 {
		t.Fatalf("box has %d lines", len(b))
	}
	for _, l := range b {
		if ansi.StringWidth(l) != 20 {
			t.Fatalf("box line width %d: %q", ansi.StringWidth(l), ansi.Strip(l))
		}
	}
	base := []string{strings.Repeat("a", 30), strings.Repeat("b", 30), strings.Repeat("c", 30), strings.Repeat("d", 30), strings.Repeat("e", 30)}
	out := overlay(base, b, 5, 1)
	for i, l := range out {
		if ansi.StringWidth(l) != 30 {
			t.Errorf("line %d width %d: %q", i, ansi.StringWidth(l), ansi.Strip(l))
		}
	}
	if got := ansi.Strip(out[2]); !strings.HasPrefix(got, "bbbbb│hello") && !strings.HasPrefix(got, "ccccc│hello") {
		t.Errorf("overlay row: %q", got)
	}
}

func TestPickerBrowse(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"b.png", "a.JPG", "notes.txt", "anim.gif", ".hidden.png"} {
		_ = os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600)
	}
	_ = os.Mkdir(filepath.Join(dir, "Album"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "Album", "c.jpg"), []byte("x"), 0o600)
	p := newPicker(pickPhoto, dir)
	var names []string
	for _, e := range p.visible() {
		names = append(names, e.name)
	}
	if strings.Join(names, ",") != "..,Album,a.JPG,anim.gif,b.png" {
		t.Fatalf("photo listing = %v", names)
	}
	if p.visible()[p.sel].name != "Album" {
		t.Fatal("selection should skip ..")
	}
	p.key("enter", 5) // into Album
	if filepath.Base(p.dir) != "Album" {
		t.Fatalf("dir = %s", p.dir)
	}
	if path, _ := p.key("enter", 5); filepath.Base(path) != "c.jpg" {
		t.Fatalf("chose %q", path)
	}
	p.key("backspace", 5) // up
	p.key("b", 5)         // filter
	p.key(".", 5)
	if v := p.visible(); len(v) != 1 || v[0].name != "b.png" {
		t.Fatalf("filtered = %+v", v)
	}
	if _, cancel := p.key("esc", 5); cancel || p.filter != "" {
		t.Fatal("first Esc clears the filter")
	}
	if _, cancel := p.key("esc", 5); !cancel {
		t.Fatal("second Esc cancels")
	}
	g := newPicker(pickGIF, dir)
	if v := g.visible(); len(v) != 3 || v[2].name != "anim.gif" {
		t.Fatalf("gif listing = %+v", v)
	}
	g.key("tab", 5)
	for _, r := range "https://x/y.gif" {
		g.key(string(r), 5)
	}
	if url, _ := g.key("enter", 5); url != "https://x/y.gif" {
		t.Fatalf("link = %q", url)
	}
}

func TestCompletePath(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"holiday-1.jpg", "holiday-2.jpg", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "pics"), 0o700); err != nil {
		t.Fatal(err)
	}
	got, names := CompletePath(filepath.Join(dir, "hol"))
	if got != filepath.Join(dir, "holiday-") || len(names) != 2 {
		t.Fatalf("got %q %v", got, names)
	}
	if got, _ := CompletePath(filepath.Join(dir, "pi")); got != filepath.Join(dir, "pics")+"/" {
		t.Fatalf("dir completion: %q", got)
	}
	if got, names := CompletePath(filepath.Join(dir, "zzz")); got != filepath.Join(dir, "zzz") || names != nil {
		t.Fatalf("no match: %q %v", got, names)
	}
}
