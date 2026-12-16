package tui

import (
	"fmt"
	"image"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/termimg"
)

func testScrollModel(n int) (Model, meta.Chat, *chatState) {
	m := testModel(110, 32, termimg.ModeBlocks)
	base := time.Date(2026, 12, 16, 9, 0, 0, 0, time.Local)
	now := base.Add(30 * time.Second)
	m.gfx.nowFn = func() time.Time { return now }

	ch := meta.Chat{ID: 7, Name: "Alice"}
	m.chats = []meta.Chat{ch}
	m.openID = ch.ID
	st := m.state(ch.ID)
	st.loaded = true
	st.msgs = make([]meta.Message, n)
	for i := 0; i < n; i++ {
		ts := base.Add(time.Duration(i) * 10 * time.Second)
		msg := meta.Message{
			ID:         fmt.Sprintf("msg-%03d", i),
			FromMe:     i%2 == 0,
			SenderID:   int64(1 + i%2),
			SenderName: []string{"Me", "Alice"}[i%2],
			Time:       ts,
			Text:       fmt.Sprintf("Message #%d with a moderately long line so wrapping creates multiple rows in the viewport.", i),
		}
		if i%12 == 0 {
			md := meta.Media{Kind: meta.MediaImage, Width: 320, Height: 240}
			msg.Media = []meta.Media{md}
		}
		st.msgs[i] = msg
	}
	return m, ch, st
}

func TestScrollHitsChatRenderCache(t *testing.T) {
	m, _, st := testScrollModel(60)
	now := m.gfx.now()
	m.gfx.nowFn = func() time.Time { return now }

	_ = m.View()
	if m.gfx.renderCalls != 1 {
		t.Fatalf("initial View renderCalls = %d, want 1", m.gfx.renderCalls)
	}

	for i := 0; i < 20; i++ {
		delta := 2
		if i%2 == 1 {
			delta = -1
		}
		_ = m.scroll(delta)
		_ = m.View()
	}
	if m.gfx.renderCalls != 1 {
		t.Fatalf("after 20 scrolls renderCalls = %d, want 1 (expected cache hits)", m.gfx.renderCalls)
	}
	if m.gfx.scrollUntil.IsZero() {
		t.Fatal("expected scroll() to set scrollUntil pause window")
	}

	// Changing selection invalidates cache.
	m.selMsg = "msg-005"
	_ = m.View()
	if m.gfx.renderCalls != 2 {
		t.Fatalf("after selection change renderCalls = %d, want 2", m.gfx.renderCalls)
	}

	// Advancing past the minute bucket invalidates cache cleanly.
	now = now.Add(65 * time.Second)
	_ = m.View()
	if m.gfx.renderCalls != 3 {
		t.Fatalf("after minute advance renderCalls = %d, want 3", m.gfx.renderCalls)
	}

	// Appending a new message invalidates cache.
	st.msgs = append(st.msgs, meta.Message{ID: "msg-new", SenderName: "Alice", Text: "ping", Time: now})
	_ = m.View()
	if m.gfx.renderCalls != 4 {
		t.Fatalf("after new message renderCalls = %d, want 4", m.gfx.renderCalls)
	}
}

func TestMediaEntryAndPreviewLRUEviction(t *testing.T) {
	g := newGfx(termimg.Caps{Mode: termimg.ModeKitty, CellW: 10, CellH: 20})

	// Populate 5 x 4 MiB decoded entries (20 MiB > 16 MiB budget).
	for i := 1; i <= 5; i++ {
		key := fmt.Sprintf("k%d", i)
		e := newMediaEntry()
		e.state = mediaReady
		e.img = image.NewRGBA(image.Rect(0, 0, 1024, 1024)) // 4 MiB pixels
		e.origW, e.origH = 1920, 1080
		e.kitty = uint32(100 + i)
		g.transmitted[e.kitty] = true
		e.lastUsed = g.nextTouch()
		e.byteSize = estimateEntryBytes(e)
		g.entries[key] = e
	}

	// Pin k1 so oldest unpinned entry k2 must be evicted.
	g.evictEntries(map[string]bool{"k1": true})
	if g.entries["k1"].state != mediaReady || g.entries["k1"].img == nil {
		t.Fatal("pinned entry k1 was evicted")
	}
	if g.entries["k2"].state != mediaIdle || g.entries["k2"].img != nil || g.entries["k2"].byteSize != 0 {
		t.Fatalf("oldest unpinned entry k2 should be evicted, got state=%v bytes=%d", g.entries["k2"].state, g.entries["k2"].byteSize)
	}
	if g.entries["k2"].origW != 1920 || g.entries["k2"].origH != 1080 {
		t.Fatalf("evicted k2 lost original dimensions: %dx%d", g.entries["k2"].origW, g.entries["k2"].origH)
	}
	if len(g.pendingFreeIDs) != 1 || g.pendingFreeIDs[0] != 102 {
		t.Fatalf("pendingFreeIDs = %v, want [102]", g.pendingFreeIDs)
	}
	var retained int64
	for _, e := range g.entries {
		retained += e.byteSize
	}
	if retained > maxMediaCacheBytes {
		t.Fatalf("retained bytes = %d > max %d", retained, maxMediaCacheBytes)
	}

	// Populate 3 x 4 MiB popup previews (12 MiB > 8 MiB budget) with p1 pinned.
	for i := 1; i <= 3; i++ {
		key := fmt.Sprintf("p%d", i)
		e := newMediaEntry()
		e.state = mediaReady
		e.img = image.NewRGBA(image.Rect(0, 0, 1024, 1024))
		e.kitty = uint32(200 + i)
		g.transmitted[e.kitty] = true
		e.lastUsed = g.nextTouch()
		e.byteSize = estimateEntryBytes(e)
		g.previews[key] = e
	}
	g.evictPreviews("p1")
	if _, ok := g.previews["p1"]; !ok {
		t.Fatal("pinned preview p1 was evicted")
	}
	if _, ok := g.previews["p2"]; ok {
		t.Fatal("oldest unpinned preview p2 should have been evicted")
	}

	g.purgePreviews()
	if len(g.previews) != 0 {
		t.Fatalf("purgePreviews left %d entries", len(g.previews))
	}
	if cmd := g.drainFreeKittyCmd(); cmd == nil {
		t.Fatal("expected KittyFreeImage raw cmd from pending frees")
	}
	if len(g.pendingFreeIDs) != 0 {
		t.Fatalf("pendingFreeIDs not drained: %v", g.pendingFreeIDs)
	}
}

func TestMouseMotionShortCircuit(t *testing.T) {
	m, _, _ := testScrollModel(10)
	res, cmd := m.Update(tea.MouseMotionMsg{X: 12, Y: 6})
	nm := res.(Model)
	if cmd != nil {
		t.Fatalf("expected nil cmd on MouseMotionMsg, got %v", cmd)
	}
	if nm.gfx.seq != m.gfx.seq || nm.gfx.renderCalls != 0 {
		t.Fatalf("MouseMotionMsg mutated seq/renderCalls (%d vs %d, calls=%d)", nm.gfx.seq, m.gfx.seq, nm.gfx.renderCalls)
	}

	res, cmd = nm.Update(tea.MouseReleaseMsg{X: 12, Y: 6})
	nm = res.(Model)
	if cmd != nil || nm.gfx.renderCalls != 0 {
		t.Fatalf("MouseReleaseMsg did unnecessary work: cmd=%v calls=%d", cmd, nm.gfx.renderCalls)
	}
}

func TestMergeMessagesDedupAndOrder(t *testing.T) {
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	existing := []meta.Message{
		{ID: "1", Text: "first", Time: base},
		{ID: "", FromMe: true, Text: "optimistic", Time: base.Add(20 * time.Second)},
	}
	incoming := []meta.Message{
		{ID: "2", FromMe: true, Text: "optimistic", Time: base.Add(25 * time.Second)},
		{ID: "1", Text: "first", Time: base},
		{ID: "0", Text: "earlier", Time: base.Add(-10 * time.Second)},
		{ID: "", FromMe: false, Text: "noid", Time: base.Add(40 * time.Second)},
		{ID: "", FromMe: false, Text: "noid", Time: base.Add(45 * time.Second)},
	}
	got := mergeMessages(existing, incoming)
	if len(got) != 4 {
		t.Fatalf("len(mergeMessages) = %d, want 4: %+v", len(got), got)
	}
	if got[0].ID != "0" || got[1].ID != "1" || got[2].ID != "2" || got[3].Text != "noid" {
		t.Fatalf("unexpected merged order/dedup: %+v", got)
	}
}

func BenchmarkScroll60Messages(b *testing.B) {
	m, _, _ := testScrollModel(60)
	_ = m.render()
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		delta := 1
		if i%2 == 1 {
			delta = -1
		}
		_ = m.scroll(delta)
		_ = m.render()
	}
}

func BenchmarkScroll1000Messages(b *testing.B) {
	m, _, _ := testScrollModel(1000)
	_ = m.render()
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		delta := 1
		if i%2 == 1 {
			delta = -1
		}
		_ = m.scroll(delta)
		_ = m.render()
	}
}

func BenchmarkRenderMessages60(b *testing.B) {
	m, _, st := testScrollModel(60)
	w := m.contentWidth()
	now := m.gfx.now()
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, _, _ = RenderMessagesEx(st.msgs, w, now, m.st, RenderOpts{
			Media: func(_, _ int, md meta.Media, width int) []string {
				return m.mediaLines(md, width)
			},
		})
	}
}

func TestHashChatMessagesZeroAllocsAndFieldSensitivity(t *testing.T) {
	base := time.Date(2026, 12, 16, 9, 0, 0, 0, time.Local)
	m, _, st := testScrollModel(30)
	st.msgs[0].Media[0].FileName = "img0.png"
	st.msgs[1].Body = "original body"
	st.msgs[1].Reactions = []meta.Reaction{{Emoji: "👍", SenderID: 2, SenderName: "Alice", Time: base}}
	st.msgs[1].Links = []meta.LinkPreview{{
		URL: "https://example.com/post", Title: "Orig", Subtitle: "Sub",
		Author: "Alice", Source: "example.com", Kind: "Shared link", MediaIndex: -1,
	}}
	st.msgs[2].Media = []meta.Media{{Kind: meta.MediaVoice, Duration: 3 * time.Second, Waveform: []byte{10, 20, 30}}}
	e := m.gfx.entry(mediaKey(st.msgs[0].Media[0]))
	e.state = mediaReady
	e.img = testImg(32, 32)
	e.imgGen = 1

	allocs := testing.AllocsPerRun(20, func() {
		_ = m.hashChatMessages(st.msgs)
	})
	if allocs != 0 {
		t.Fatalf("hashChatMessages allocated %.1f times per call, want 0", allocs)
	}

	h0 := m.hashChatMessages(st.msgs)
	st.msgs[1].Body = "edited body"
	h1 := m.hashChatMessages(st.msgs)
	if h1 == h0 {
		t.Fatal("hashChatMessages missed msg.Body mutation")
	}

	st.msgs[2].Media[0].Waveform[1] = 99
	h2 := m.hashChatMessages(st.msgs)
	if h2 == h1 {
		t.Fatal("hashChatMessages missed md.Waveform byte mutation")
	}

	e.imgGen++
	h3 := m.hashChatMessages(st.msgs)
	if h3 == h2 {
		t.Fatal("hashChatMessages missed e.imgGen mutation")
	}

	st.msgs[1].Reactions[0].Emoji = "❤️"
	h4 := m.hashChatMessages(st.msgs)
	if h4 == h3 {
		t.Fatal("hashChatMessages missed msg.Reactions mutation")
	}

	st.msgs[1].Links[0].Title = "Updated"
	h5 := m.hashChatMessages(st.msgs)
	if h5 == h4 {
		t.Fatal("hashChatMessages missed msg.Links mutation")
	}
}

func TestExactRenderExpiryTransitions(t *testing.T) {
	base := time.Date(2026, 12, 16, 10, 0, 10, 0, time.Local)
	now := base.Add(20 * time.Second) // age 20s ("now")
	msgs := []meta.Message{
		{ID: "1", SenderName: "Alice", Text: "hi", Time: base},
	}
	until := nextRenderExpiry(msgs, now)
	wantFirst := base.Add(time.Minute)
	if !until.Equal(wantFirst) {
		t.Fatalf("first validUntil = %v, want %v", until, wantFirst)
	}

	// Still cached at +39s, invalidates at exact 1m boundary (+40s).
	if !now.Add(39 * time.Second).Before(until) {
		t.Fatal("expected cache hit just before 1m transition")
	}
	if now.Add(40 * time.Second).Before(until) {
		t.Fatal("expected cache invalidation at exact 1m boundary")
	}
}
