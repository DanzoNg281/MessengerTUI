package tui

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/session"
	"github.com/truong/messenger-tui/internal/termimg"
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

func testModel(w, h int, mode termimg.Mode) Model {
	m := New(context.Background(), session.Paths{}, DefaultConfig(), "", meta.Options{}, termimg.Caps{Mode: mode, CellW: 8, CellH: 16})
	m.width, m.height = w, h
	m.plain, m.enc = connUp, connUp
	m.phase = ""
	m.chats = sampleChats()
	m.rebuildRows()
	m.layout()
	return m
}

func testImg(w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 40, G: 120, B: 220, A: 255})
		}
	}
	return img
}

func TestIconsAllWidthOne(t *testing.T) {
	all := Icons.All()
	if len(all) == 0 {
		t.Fatal("Icons.All() is empty")
	}
	for name, icon := range all {
		if icon == "" {
			t.Errorf("icon %s is empty", name)
			continue
		}
		if w := ansi.StringWidth(icon); w != 1 {
			t.Errorf("icon %s (%q) has width %d, want 1", name, icon, w)
		}
	}
}

func TestInitialsCJKSafeAndGroupAvatar(t *testing.T) {
	t.Setenv("NO_COLOR", "") // This test checks the selected avatar's RGB background.
	for _, name := range []string{"日本語 グループ", "中文", "한국어 팀", "Book club", "A"} {
		ini := Initials(name)
		if w := ansi.StringWidth(ini); w < 1 || w > 2 {
			t.Errorf("Initials(%q) = %q has width %d, want 1..2", name, ini, w)
		}
	}
	st := DefaultStyles()
	groupAv := st.Avatar(2, "Book club", true)
	if strings.Contains(groupAv, "👥") {
		t.Fatalf("group avatar should use initials instead of emoji: %q", ansi.Strip(groupAv))
	}
	if !strings.Contains(ansi.Strip(groupAv), "BC") {
		t.Fatalf("group avatar should contain initials BC, got %q", ansi.Strip(groupAv))
	}
	for _, name := range []string{"日本語 グループ", "中文", "Book club"} {
		if w := ansi.StringWidth(st.Avatar(2, name, true)); w != 4 {
			t.Errorf("Avatar(%q) width = %d, want 4", name, w)
		}
		selAv := st.AvatarOn(2, name, true, st.Selected, true)
		if w := ansi.StringWidth(selAv); w != 4 {
			t.Errorf("AvatarOn(%q) width = %d, want 4", name, w)
		}
		if !strings.Contains(selAv, "48;2;") {
			t.Errorf("selected AvatarOn(%q) missing background escape on edges: %q", name, selAv)
		}
	}
}

func TestBubbleHardwrapLongURL(t *testing.T) {
	url := "https://example.com/very/long/path/without/any/spaces/at/all/1234567890abcdef"
	now := ts("2026-12-04 12:00")
	msgs := []meta.Message{
		{ID: "1", SenderID: 2, SenderName: "An", Text: url, Time: ts("2026-12-04 10:00")},
		{ID: "2", SenderID: 1, FromMe: true, Text: url, Time: ts("2026-12-04 10:01")},
	}
	const width = 36
	lines, _, _ := RenderMessagesEx(msgs, width, now, DefaultStyles(), RenderOpts{Selected: 1})
	var mineJoined strings.Builder
	hasRightMarker := false
	for i, l := range lines {
		if w := ansi.StringWidth(l); w > width {
			t.Errorf("line %d exceeds width %d: got %d (%q)", i, width, w, ansi.Strip(l))
		}
		plain := ansi.Strip(l)
		if strings.Contains(plain, "…") {
			t.Errorf("URL should wrap instead of truncating with ellipsis: %q", plain)
		}
		if strings.HasSuffix(plain, "▐") {
			hasRightMarker = true
			mineJoined.WriteString(strings.TrimSpace(strings.TrimSuffix(plain, "▐")))
		}
	}
	if !hasRightMarker {
		t.Fatal("selected own bubble missing right-side marker ▐")
	}
	if mineJoined.String() != url {
		t.Fatalf("wrapped URL lost content:\ngot:  %q\nwant: %q", mineJoined.String(), url)
	}
}

func primeKittyEncodes(m *Model) {
	if m == nil || m.gfx == nil || m.gfx.caps.Mode != termimg.ModeKitty {
		return
	}
	primeFrame := func(p placement, frame int) {
		e := m.lookupPlacementEntry(p.key)
		if e == nil || e.frameImage(frame) == nil {
			return
		}
		id := m.gfx.kittyIDForFrame(e, frame)
		if m.gfx.transmitted[id] || m.gfx.kittyPayloads[id] != "" {
			return
		}
		delete(m.gfx.kittyEncoding, id)
		if c := m.kittyEncodeCmd(p, frame); c != nil {
			res, _ := m.update(c())
			*m = res.(Model)
		}
	}
	for _, p := range m.placements(m.visibleMedia()) {
		primeFrame(p, p.frame)
		if e := m.lookupPlacementEntry(p.key); e != nil && e.animated() && len(e.frames) > 0 {
			primeFrame(p, (p.frame+1)%len(e.frames))
		}
	}
}

func TestKittyPopupClearingAndDuplicatePlacements(t *testing.T) {
	m := testModel(100, 30, termimg.ModeKitty)
	ch := m.chats[0]
	m.openID = ch.ID
	md := meta.Media{FileName: "stk-1.png", Kind: meta.MediaSticker, MimeType: "image/png", Width: 120, Height: 120}
	st := m.state(ch.ID)
	st.loaded = true
	st.msgs = []meta.Message{
		{ID: "m1", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{md}, Time: ts("2026-12-04 10:00")},
		{ID: "m2", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{md}, Time: ts("2026-12-04 10:01")},
	}
	e := m.gfx.entry(mediaKey(md))
	e.state = mediaReady
	e.img = testImg(120, 120)

	vis := m.visibleMedia()
	if len(vis) != 2 {
		t.Fatalf("want 2 visible media spans, got %d", len(vis))
	}
	if vis[0].firstRow < m.msgOriginRow() {
		t.Fatalf("visibleMedia row %d < msgOriginRow %d", vis[0].firstRow, m.msgOriginRow())
	}

	// Initial render schedules graphics sync.
	primeKittyEncodes(&m)
	if cmd := m.afterUpdate(); cmd == nil {
		t.Fatal("expected initial afterUpdate to schedule graphics sync")
	}
	syncCmd := m.syncGraphics(m.gfx.seq)
	if syncCmd == nil {
		t.Fatal("expected syncGraphics to emit kitty commands")
	}
	raw := fmt.Sprint(syncCmd())
	if !strings.Contains(raw, termimg.KittyClear) {
		t.Fatalf("sync output missing KittyClear: %q", raw)
	}
	if !strings.Contains(raw, "p=1,") || !strings.Contains(raw, "p=2,") {
		t.Fatalf("duplicate image placements must use distinct placement IDs p=1 and p=2, got: %q", raw)
	}
	if m.gfx.sig == "" {
		t.Fatal("m.gfx.sig should record active placements")
	}

	// Opening palette must NOT clear m.gfx.sig prematurely, so afterUpdate detects the change and clears Kitty!
	prevSeq := m.gfx.seq
	m, _ = m.openPalette()
	if m.gfx.sig == "" {
		t.Fatal("openPalette must not wipe m.gfx.sig before afterUpdate runs")
	}
	if cmd := m.afterUpdate(); cmd == nil || m.gfx.seq == prevSeq {
		t.Fatal("afterUpdate must schedule KittyClear when palette opens")
	}
	clearCmd := m.syncGraphics(m.gfx.seq)
	if clearCmd == nil {
		t.Fatal("syncGraphics on popup open must emit KittyClear")
	}
	clearRaw := fmt.Sprint(clearCmd())
	if !strings.Contains(clearRaw, termimg.KittyClear) || strings.Contains(clearRaw, "a=p,") {
		t.Fatalf("popup sync should only clear kitty placements, got: %q", clearRaw)
	}
	if m.gfx.sig != "" {
		t.Fatalf("m.gfx.sig should be empty after clearing, got %q", m.gfx.sig)
	}

	// Closing palette restores placements.
	m.pal = nil
	prevSeq = m.gfx.seq
	if cmd := m.afterUpdate(); cmd == nil || m.gfx.seq == prevSeq {
		t.Fatal("afterUpdate must redraw placements when palette closes")
	}
	_ = m.syncGraphics(m.gfx.seq)
	if m.gfx.sig == "" {
		t.Fatal("placements should be restored after palette closes")
	}

	// Resize sets dirty=true even if no images remain visible, forcing a clear/redraw.
	m.pal = &palette{}
	_ = m.afterUpdate()
	_ = m.syncGraphics(m.gfx.seq)
	prevSeq = m.gfx.seq
	res, _ := m.Update(tea.WindowSizeMsg{Width: 90, Height: 26})
	m = res.(Model)
	if m.gfx.seq == prevSeq {
		t.Fatal("resize must schedule graphics sync via dirty flag")
	}
}

func TestMouseClickHitTestingAndWheel(t *testing.T) {
	m := testModel(100, 30, termimg.ModeBlocks)
	ch := m.chats[0]
	m.openID = ch.ID
	md := meta.Media{FileName: "photo-1.png", Kind: meta.MediaImage, MimeType: "image/png", Width: 200, Height: 100}
	st := m.state(ch.ID)
	st.loaded = true
	st.msgs = []meta.Message{
		{ID: "m1", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{md}, Time: ts("2026-12-04 10:00")},
	}
	e := m.gfx.entry(mediaKey(md))
	e.state = mediaReady
	e.img = testImg(200, 100)
	e.path = "/tmp/fake.png"

	// 1. Click the photo attachment in the message area -> selects and opens full-size viewer.
	vis := m.visibleMedia()
	if len(vis) != 1 {
		t.Fatalf("want 1 visible attachment, got %d", len(vis))
	}
	clickX := m.msgOriginCol() + vis[0].span.Col + 2 - 1 // 0-based X inside image
	clickY := vis[0].firstRow - 1                        // 0-based Y of first image row
	res, cmd := m.handleClick(tea.MouseClickMsg{X: clickX, Y: clickY, Button: tea.MouseLeft})
	m = res.(Model)
	if m.focus != focusMessages || m.selAtt != mediaKey(md) || m.selMsg != "m1" {
		t.Fatalf("click attachment state: focus=%v selAtt=%q selMsg=%q", m.focus, m.selAtt, m.selMsg)
	}
	if cmd == nil {
		t.Fatal("clicking ready photo should return command to open viewer")
	}
	// Run returned cmd (single or batch) to deliver mediaReadyMsg{then:"view"}.
	switch msg := cmd().(type) {
	case mediaReadyMsg:
		m, _ = m.handleMediaReady(msg)
	case tea.BatchMsg:
		for _, c := range msg {
			if c == nil {
				continue
			}
			if mr, ok := c().(mediaReadyMsg); ok {
				m, _ = m.handleMediaReady(mr)
			}
		}
	}
	if m.viewer != mediaKey(md) {
		t.Fatalf("expected viewer=%q, got %q", mediaKey(md), m.viewer)
	}
	// Close viewer.
	m.viewer = ""

	// 2. Click compose area -> switches focus to focusCompose.
	compY := m.msgOriginRow() - 1 + m.msgAreaHeight() + 1
	res, _ = m.handleClick(tea.MouseClickMsg{X: m.sidebarWidth() + 5, Y: compY, Button: tea.MouseLeft})
	m = res.(Model)
	if m.focus != focusCompose {
		t.Fatalf("clicking compose pane gave focus=%v, want focusCompose", m.focus)
	}

	// 3. Click sidebar section header (row 0 at Y=3) -> collapses Recent section.
	firstKey := m.rows[0].section.Key
	res, _ = m.handleClick(tea.MouseClickMsg{X: 3, Y: 3, Button: tea.MouseLeft})
	m = res.(Model)
	if !m.collapsed[firstKey] || m.focus != focusSidebar {
		t.Fatalf("clicking section header should collapse %q and focus sidebar", firstKey)
	}
	// Click again to expand.
	res, _ = m.handleClick(tea.MouseClickMsg{X: 3, Y: 3, Button: tea.MouseLeft})
	m = res.(Model)
	if m.collapsed[firstKey] {
		t.Fatalf("second click should expand %q", firstKey)
	}

	// 4. Click second chat in sidebar (row 1 is at Y=4..5, row 2 is at Y=6..7) -> opens that chat.
	targetChat := m.rows[2].chat
	res, _ = m.handleClick(tea.MouseClickMsg{X: 5, Y: 6, Button: tea.MouseLeft})
	m = res.(Model)
	if m.openID != targetChat.ID {
		t.Fatalf("clicking sidebar chat opened %d, want %d", m.openID, targetChat.ID)
	}

	// 5. Mouse wheel inside palette scrolls palette and does NOT scroll sidebar behind it.
	m.pal = &palette{}
	beforeSel := m.sel
	res, _ = m.handleWheel(tea.MouseWheelMsg{X: 5, Y: 5, Button: tea.MouseWheelDown})
	m = res.(Model)
	if m.sel != beforeSel {
		t.Fatalf("wheel leaked to sidebar behind palette: sel %d -> %d", beforeSel, m.sel)
	}
	if m.pal.sel != 1 {
		t.Fatalf("wheel down should move palette selection to 1, got %d", m.pal.sel)
	}
	m.pal = nil

	// 6. Mouse wheel inside manual scrolls docTop and clamps cleanly.
	m.showManual, m.docTop = true, 0
	res, _ = m.handleWheel(tea.MouseWheelMsg{X: 50, Y: 10, Button: tea.MouseWheelDown})
	m = res.(Model)
	if m.docTop != 3 {
		t.Fatalf("wheel down in manual: docTop=%d, want 3", m.docTop)
	}
}

func TestPasteInPopups(t *testing.T) {
	m := testModel(90, 26, termimg.ModeBlocks)
	m.openID = m.chats[0].ID
	_ = m.setFocus(focusCompose)
	m.picker = newPicker(pickGIF, t.TempDir())

	// Pasting a URL while picker is open must go into picker, not compose behind it.
	res, _ := m.update(tea.PasteMsg{Content: "https://media.giphy.com/cat.gif\n"})
	m = res.(Model)
	if m.compose.Value() != "" {
		t.Fatalf("paste leaked into compose box: %q", m.compose.Value())
	}
	if !m.picker.typing || m.picker.input != "https://media.giphy.com/cat.gif" {
		t.Fatalf("picker paste failed: typing=%v input=%q", m.picker.typing, m.picker.input)
	}

	// Pasting in palette enters search mode and does not leak to compose.
	m.picker = nil
	m.pal = &palette{}
	res, _ = m.update(tea.PasteMsg{Content: "theme"})
	m = res.(Model)
	if m.compose.Value() != "" {
		t.Fatalf("palette paste leaked into compose: %q", m.compose.Value())
	}
	if !m.pal.searching || m.pal.query != "theme" {
		t.Fatalf("palette paste state: searching=%v query=%q", m.pal.searching, m.pal.query)
	}
}

func TestPaletteScrollingShortTerminal(t *testing.T) {
	m := testModel(60, 16, termimg.ModeBlocks)
	m.pal = &palette{}
	for i := 0; i < len(Commands)-1; i++ {
		m.pal.key("down")
	}
	lines, w, h := m.renderPalette()
	if len(lines) != h {
		t.Fatalf("palette height %d != %d", len(lines), h)
	}
	joined := make([]string, len(lines))
	for i, l := range lines {
		if got := ansi.StringWidth(l); got != w {
			t.Errorf("palette line %d width %d != %d", i, got, w)
		}
		joined[i] = ansi.Strip(l)
	}
	if !strings.Contains(strings.Join(joined, "\n"), "Quit") {
		t.Fatalf("scrolled palette on 60x16 should show last command Quit:\n%s", strings.Join(joined, "\n"))
	}
}

func TestPickerErrorVisibleAndCleared(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 25; i++ {
		_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("img-%02d.png", i)), []byte("x"), 0o600)
	}
	m := testModel(80, 24, termimg.ModeBlocks)
	m.picker = newPicker(pickPhoto, dir)
	m.picker.err = "no such file: /nope.png"

	lines, w, h := m.renderPicker()
	if len(lines) != h {
		t.Fatalf("picker height %d != %d", len(lines), h)
	}
	plain := make([]string, len(lines))
	for i, l := range lines {
		if got := ansi.StringWidth(l); got != w {
			t.Errorf("picker line %d width %d != %d", i, got, w)
		}
		plain[i] = ansi.Strip(l)
	}
	if !strings.Contains(strings.Join(plain, "\n"), "no such file") {
		t.Fatalf("picker error line was clipped:\n%s", strings.Join(plain, "\n"))
	}

	// Exiting typing mode clears p.err.
	m.picker.typing = true
	m.picker.key("esc", 10)
	if m.picker.err != "" {
		t.Fatalf("leaving typing mode must clear p.err, got %q", m.picker.err)
	}
}

func TestLayout80x24And60x16(t *testing.T) {
	for _, sz := range [][2]int{{80, 24}, {60, 16}} {
		w, h := sz[0], sz[1]
		m := testModel(w, h, termimg.ModeBlocks)
		m.me = meta.Me{Name: "A Very Long Display Name That Should Truncate\x1b[31m"}
		ch := m.chats[0]
		m.openID = ch.ID
		st := m.state(ch.ID)
		st.loaded = true
		st.msgs = []meta.Message{
			{ID: "1", SenderID: 2, SenderName: "Mẹ\x1b[31m", Text: "hello there", Time: ts("2026-12-04 10:00")},
		}
		m.typing[ch.ID] = typingInfo{name: "Mẹ\x1b[31m", until: time.Now().Add(5 * time.Second)}

		out := m.render()
		lines := strings.Split(out, "\n")
		if len(lines) != h {
			t.Fatalf("%dx%d: got %d lines, want %d", w, h, len(lines), h)
		}
		for i, l := range lines {
			if lw := ansi.StringWidth(l); lw != w {
				t.Errorf("%dx%d line %d width %d != %d: %q", w, h, i, lw, w, ansi.Strip(l))
			}
		}
		titlePlain := ansi.Strip(lines[0])
		if !strings.Contains(titlePlain, "Messenger") && !strings.Contains(titlePlain, "Msg") {
			t.Errorf("%dx%d title bar dropped connection dots: %q", w, h, titlePlain)
		}
		if !strings.Contains(titlePlain, "Encrypted") && !strings.Contains(titlePlain, "Enc") {
			t.Errorf("%dx%d title bar dropped encrypted dot: %q", w, h, titlePlain)
		}
		if strings.Contains(out, "\x1b[31m") {
			t.Errorf("%dx%d raw control sequence leaked into output", w, h)
		}
		if w == 80 {
			attachPlain := ansi.Strip(lines[h-3])
			for _, tok := range []string{"photo", "voice", "GIF", "file"} {
				if !strings.Contains(attachPlain, tok) {
					t.Errorf("80x24 attach bar truncated %q: %q", tok, attachPlain)
				}
			}
		}

		// Focus distinction between focusMessages and focusCompose.
		m.focus = focusMessages
		msgView := m.render()
		m.focus = focusCompose
		compView := m.render()
		if msgView == compView {
			t.Errorf("%dx%d focusMessages and focusCompose rendered identically", w, h)
		}
	}
}

func TestBusyAndMinorFixes(t *testing.T) {
	m := testModel(80, 24, termimg.ModeBlocks)
	m.client = &meta.Client{}
	m.plain = connDown
	m.enc = connPending
	if m.busy() {
		t.Fatal("busy() must be false when plain failed and enc is pending")
	}
	m.plain, m.enc = connUp, connUp
	m.vrec = &voiceRec{state: recReview}
	if m.busy() {
		t.Fatal("busy() must be false during recReview")
	}
	m.vrec.state = recRecording
	if !m.busy() {
		t.Fatal("busy() must be true during recRecording")
	}
	m.vrec = nil
	m.picker = newPicker(pickFile, t.TempDir())
	if m.busy() {
		t.Fatal("busy() must be false for pickFile")
	}
	m.picker = nil

	// activate resets selMsg/selAtt when switching chats.
	m.openID = m.chats[0].ID
	m.selMsg, m.selAtt = "m1", "a1"
	m.activate(m.chats[1])
	if m.selMsg != "" || m.selAtt != "" {
		t.Fatalf("chat switch must reset selection, got selMsg=%q selAtt=%q", m.selMsg, m.selAtt)
	}

	// docTop is clamped in help/manual.
	m.showManual, m.docTop = true, 0
	for i := 0; i < 200; i++ {
		res, _ := m.handleKey(tea.KeyPressMsg{Code: 'j', Text: "j"})
		m = res.(Model)
	}
	maxTop := m.maxDocTop()
	if m.docTop != maxTop {
		t.Fatalf("docTop=%d, want clamped %d", m.docTop, maxTop)
	}
	res, _ := m.handleKey(tea.KeyPressMsg{Code: 'k', Text: "k"})
	m = res.(Model)
	if maxTop > 0 && m.docTop != maxTop-1 {
		t.Fatalf("single k after bottom should move to %d, got %d", maxTop-1, m.docTop)
	}
	m.showManual = false

	// /attach checks E2EE readiness before clearing compose.
	m.openID = m.chats[0].ID // Encrypted: true
	m.enc = connPending
	m.focus = focusCompose
	m.compose.SetValue("/attach /tmp/x.png")
	res, _ = m.handleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = res.(Model)
	if !strings.Contains(m.errText, "Encrypted") {
		t.Fatalf("expected E2EE error for /attach, got %q", m.errText)
	}
	if m.compose.Value() != "/attach /tmp/x.png" {
		t.Fatalf("compose value should be preserved when E2EE not ready, got %q", m.compose.Value())
	}
}
