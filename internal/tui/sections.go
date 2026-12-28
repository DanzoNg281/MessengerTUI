package tui

import (
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sahilm/fuzzy"
	"golang.org/x/text/unicode/norm"

	"github.com/truong/messenger-tui/internal/meta"
)

// Section is one collapsible group in the sidebar.
type Section struct {
	Key   string // stable ID for remembering the collapsed state
	Name  string
	Chats []meta.Chat
}

// BuildSections groups chats for the sidebar: Recent, the custom
// categories from the config, then People (1:1) and Groups. A chat assigned
// to a custom category is left out of People/Groups but can still appear in
// Recent. Chats keep their activity order inside each section.
func BuildSections(chats []meta.Chat, cfg Config) []Section {
	chats = slices.Clone(chats)
	slices.SortStableFunc(chats, func(a, b meta.Chat) int { return b.LastActivity.Compare(a.LastActivity) })

	var out []Section
	var pinned, rest []meta.Chat
	for _, ch := range chats {
		if slices.Contains(cfg.Pinned, ch.ID) {
			pinned = append(pinned, ch)
		} else {
			rest = append(rest, ch)
		}
	}
	if len(pinned) > 0 {
		out = append(out, Section{Key: "pinned", Name: "Pinned", Chats: pinned})
		chats = rest
	}
	if n := min(cfg.RecentCount, len(chats)); n > 0 {
		out = append(out, Section{Key: "recent", Name: "Recent", Chats: chats[:n]})
		if cfg.Compact {
			chats = chats[n:]
		}
	}
	assigned := map[int64]bool{}
	for _, cat := range cfg.Categories {
		sec := Section{Key: "cat:" + cat.Name, Name: cat.Name}
		for _, ch := range chats {
			if (!cfg.Compact || !assigned[ch.ID]) && categoryMatches(cat, ch) {
				sec.Chats = append(sec.Chats, ch)
				assigned[ch.ID] = true
			}
		}
		out = append(out, sec)
	}
	people := Section{Key: "people", Name: "People"}
	groups := Section{Key: "groups", Name: "Groups"}
	for _, ch := range chats {
		if assigned[ch.ID] {
			continue
		}
		if ch.Group {
			groups.Chats = append(groups.Chats, ch)
		} else {
			people.Chats = append(people.Chats, ch)
		}
	}
	out = append(out, people, groups)
	if cfg.Compact {
		out = slices.DeleteFunc(out, func(s Section) bool { return len(s.Chats) == 0 })
	}
	return out
}

func categoryMatches(cat Category, ch meta.Chat) bool {
	for _, ref := range cat.Chats {
		if id, err := strconv.ParseInt(ref, 10, 64); err == nil {
			if id == ch.ID {
				return true
			}
			continue
		}
		if strings.EqualFold(ref, ch.Name) || foldName(ref) == foldName(ch.Name) {
			return true
		}
	}
	return false
}

// foldName lowercases and strips accents so "tuan" finds "Tuấn" and
// "dung" finds "Dũng"/"Đức"-style names.
func foldName(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(strings.ToLower(s)) {
		switch {
		case unicode.Is(unicode.Mn, r):
			continue
		case r == 'đ':
			r = 'd'
		}
		b.WriteRune(r)
	}
	return b.String()
}

// FilterChats fuzzy-matches chat names against query, best matches first.
// Matching ignores case and Vietnamese accents.
func FilterChats(chats []meta.Chat, query string) []meta.Chat {
	q := foldName(strings.TrimSpace(query))
	if q == "" {
		return chats
	}
	names := make([]string, len(chats))
	for i, ch := range chats {
		names[i] = foldName(ch.Name)
	}
	matches := fuzzy.Find(q, names)
	out := make([]meta.Chat, 0, len(matches))
	for _, m := range matches {
		out = append(out, chats[m.Index])
	}
	return out
}
