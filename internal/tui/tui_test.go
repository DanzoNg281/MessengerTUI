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
	const width = 24
	lines := RenderMessages(msgs, width, now, DefaultStyles())
	plain := make([]string, len(lines))
	for i, l := range lines {
		if w := ansi.StringWidth(l); w > width {
			t.Errorf("line %d is %d cells wide (> %d): %q", i, w, width, ansi.Strip(l))
		}
		plain[i] = ansi.Strip(l)
	}
	text := strings.Join(plain, "\n")
	for _, want := range []string{"Yesterday", "Today", "You  09:00", "  [photo]", "  line one", "  line two", "  later"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	// Same sender within 5 minutes shares one header.
	if n := strings.Count(text, "20:0"); n != 1 {
		t.Errorf("want 1 header for the grouped messages, got %d:\n%s", n, text)
	}
	// A 30-minute pause starts a new header for the same sender.
	if !strings.Contains(text, "You  09:30") {
		t.Errorf("want a new header after a pause:\n%s", text)
	}
	// Long Vietnamese text wrapped onto several indented lines.
	wrapped := 0
	for _, l := range plain {
		if strings.HasPrefix(l, "  ") && !strings.HasPrefix(l, "  [") {
			wrapped++
		}
	}
	if wrapped < 5 {
		t.Errorf("expected the long message to wrap, got:\n%s", text)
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
		{SenderID: 2, SenderName: "An", Text: "[voice message]", Media: []meta.Media{{Kind: meta.MediaVoice}}, Time: ts("2026-12-04 10:01")},
	}
	fn := func(msg, att int, md meta.Media, width int) []string {
		if md.Kind == meta.MediaImage {
			return []string{"  IMG1", "  IMG2", "  IMG3"}
		}
		return []string{"  VOICE"}
	}
	lines, spans := RenderMessagesEx(msgs, 30, ts("2026-12-04 12:00"), DefaultStyles(), fn)
	if len(spans) != 2 {
		t.Fatalf("spans = %+v", spans)
	}
	if got := ansi.Strip(lines[spans[0].StartLine]); got != "  IMG1" || spans[0].Lines != 3 {
		t.Fatalf("image span at %d: %q", spans[0].StartLine, got)
	}
	if got := ansi.Strip(lines[spans[0].StartLine+3]); got != "  look" {
		t.Fatalf("caption should follow the image, got %q", got)
	}
	if got := ansi.Strip(lines[spans[1].StartLine]); got != "  VOICE" {
		t.Fatalf("voice span: %q", got)
	}
	for _, l := range lines {
		if strings.Contains(ansi.Strip(l), "[voice message]") || strings.Contains(ansi.Strip(l), "[photo]") {
			t.Fatalf("placeholder text should be replaced by media lines: %q", l)
		}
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
