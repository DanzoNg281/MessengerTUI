package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/termimg"
)

func rawOutputs(cmd tea.Cmd) []string {
	var out []string
	for _, msg := range collectImmediateMsgs(cmd) {
		if rm, ok := msg.(tea.RawMsg); ok {
			out = append(out, fmt.Sprint(rm.Msg))
		}
	}
	return out
}

func countKittyClear(cmd tea.Cmd) int {
	n := 0
	for _, s := range rawOutputs(cmd) {
		n += strings.Count(s, termimg.KittyClear)
	}
	return n
}

func TestScrollImmediateClearThrottleSettleAndBounceBack(t *testing.T) {
	m := testModel(100, 30, termimg.ModeKitty)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	m.gfx.nowFn = func() time.Time { return now }

	ch := m.chats[0]
	m.openID = ch.ID
	md := meta.Media{FileName: "photo-scroll.png", Kind: meta.MediaImage, MimeType: "image/png", Width: 160, Height: 160}
	st := m.state(ch.ID)
	st.loaded = true
	st.msgs = []meta.Message{
		{ID: "m-img", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{md}, Time: ts("2026-12-16 10:00")},
	}
	for i := 0; i < 18; i++ {
		st.msgs = append(st.msgs, meta.Message{
			ID:         fmt.Sprintf("pad-%d", i),
			SenderID:   2,
			SenderName: "Mẹ",
			Text:       fmt.Sprintf("trailing message %d", i),
			Time:       ts("2026-12-16 10:01").Add(time.Duration(i) * time.Second),
		})
	}
	e := m.gfx.entry(mediaKey(md))
	e.state = mediaReady
	e.img = testImg(160, 160)

	// Position so the photo is completely visible above the bottom edge.
	st.offset = 6
	primeKittyEncodes(&m)
	_ = m.afterUpdate()
	initRaw := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
	if !strings.Contains(initRaw, "a=p,") || len(m.gfx.placedRects) != 1 {
		t.Fatalf("expected initial placement before scroll test, got %q (placedRects=%v)", initRaw, m.gfx.placedRects)
	}
	origRow := m.placements(m.visibleMedia())[0].row

	// 1. Adding a second unplaced image beside an unmoved existing image does NOT emit immediate KittyClear.
	md2 := meta.Media{FileName: "photo-2.png", Kind: meta.MediaImage, MimeType: "image/png", Width: 120, Height: 120}
	st.msgs = append([]meta.Message{
		{ID: "m-img2", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{md2}, Time: ts("2026-12-16 09:59")},
	}, st.msgs...)
	e2 := m.gfx.entry(mediaKey(md2))
	e2.state = mediaReady
	e2.img = testImg(120, 120)
	// Adjust offset so original photo stays at exact same screen row while photo-2 appears above.
	st.offset = 6
	if newRow := m.placements(m.visibleMedia())[1].row; newRow != origRow {
		t.Fatalf("expected orig photo at same row %d when adding above-fold photo, got %d", origRow, newRow)
	}
	primeKittyEncodes(&m)
	addCmd := m.afterUpdate()
	if clears := countKittyClear(addCmd); clears != 0 {
		t.Fatalf("adding new ready image beside unmoved placement must not blink with immediate KittyClear, got %d", clears)
	}
	// Finish syncing both images.
	now = now.Add(35 * time.Millisecond)
	res, _ := m.Update(gfxSyncMsg{seq: m.gfx.seq})
	m = res.(Model)
	if len(m.gfx.placedRects) != 2 {
		t.Fatalf("expected 2 placed rects, got %d", len(m.gfx.placedRects))
	}

	// 2. First scroll event emits KittyClear immediately (only once) and locks non-starving seq.
	scrollX := m.sidebarWidth() + 5
	res, cmd1 := m.Update(tea.MouseWheelMsg{X: scrollX, Y: 5, Button: tea.MouseWheelUp})
	m = res.(Model)
	if countKittyClear(cmd1) != 1 || !m.gfx.cleared || !m.gfx.syncPending {
		t.Fatalf("first scroll event should emit 1 KittyClear and arm pending sync: cleared=%v pending=%v raw=%v",
			m.gfx.cleared, m.gfx.syncPending, rawOutputs(cmd1))
	}
	scrollSeq := m.gfx.seq

	// 3. Subsequent scroll ticks and unrelated spinMsg within 30ms keep seq intact and do NOT re-emit KittyClear.
	now = now.Add(10 * time.Millisecond)
	res, cmd2 := m.Update(tea.MouseWheelMsg{X: scrollX, Y: 5, Button: tea.MouseWheelUp})
	m = res.(Model)
	if m.gfx.seq != scrollSeq || countKittyClear(cmd2) != 0 {
		t.Fatalf("continuous scroll must preserve throttle seq and avoid redundant KittyClear: seq %d->%d clears=%d",
			scrollSeq, m.gfx.seq, countKittyClear(cmd2))
	}
	res, cmdSpin := m.Update(spinMsg{})
	m = res.(Model)
	if m.gfx.seq != scrollSeq || countKittyClear(cmdSpin) != 0 {
		t.Fatalf("spinMsg during scroll must not starve sync seq: seq %d->%d", scrollSeq, m.gfx.seq)
	}

	// 4. Recent scroll tick (< gfxSettleDelay before gfxSyncMsg) still draws immediately AND schedules settle tick.
	now = now.Add(15 * time.Millisecond) // only 15ms since last scroll (< 25ms gfxSettleDelay)
	res, syncAndSettle := m.Update(gfxSyncMsg{seq: scrollSeq})
	m = res.(Model)
	rawList := rawOutputs(syncAndSettle)
	if len(rawList) == 0 || !strings.Contains(strings.Join(rawList, ""), "a=p,") {
		t.Fatalf("throttled gfxSyncMsg must draw latest position immediately, got %v", rawList)
	}
	if m.gfx.seq == scrollSeq || !m.gfx.syncPending || m.gfx.dirty {
		t.Fatalf("expected trailing settle tick armed without setting dirty: seq %d->%d pending=%v dirty=%v",
			scrollSeq, m.gfx.seq, m.gfx.syncPending, m.gfx.dirty)
	}
	settleSeq := m.gfx.seq

	// 5. Once >= gfxSettleDelay elapses without further scroll, settle tick finishes cleanly without rescheduling.
	now = now.Add(gfxSettleDelay)
	res, settleCmd := m.Update(gfxSyncMsg{seq: settleSeq})
	m = res.(Model)
	if m.gfx.syncPending || m.gfx.seq != settleSeq {
		t.Fatalf("settle tick after quiet period should finish cleanly: syncPending=%v seq %d->%d",
			m.gfx.syncPending, settleSeq, m.gfx.seq)
	}
	if outs := rawOutputs(settleCmd); len(outs) == 0 || !strings.Contains(outs[0], "a=p,") {
		t.Fatalf("settle tick should emit final clean placement, got %v", outs)
	}

	// 6. Scroll up then immediately back to original row while cleared -> still redraws on sync.
	res, _ = m.Update(tea.MouseWheelMsg{X: scrollX, Y: 5, Button: tea.MouseWheelUp})
	m = res.(Model)
	if !m.gfx.cleared {
		t.Fatal("scroll up should mark m.gfx.cleared=true")
	}
	res, _ = m.Update(tea.MouseWheelMsg{X: scrollX, Y: 5, Button: tea.MouseWheelDown})
	m = res.(Model)
	if !m.gfx.cleared || !m.gfx.syncPending {
		t.Fatalf("bounce-back before sync must stay pending so image redraws: cleared=%v pending=%v",
			m.gfx.cleared, m.gfx.syncPending)
	}
	now = now.Add(30 * time.Millisecond)
	res, bounceCmd := m.Update(gfxSyncMsg{seq: m.gfx.seq})
	m = res.(Model)
	if m.gfx.cleared || len(rawOutputs(bounceCmd)) == 0 {
		t.Fatalf("sync after bounce-back must redraw instead of staying blank: cleared=%v raw=%v",
			m.gfx.cleared, rawOutputs(bounceCmd))
	}
}

func TestAsyncKittyEncodeAndAtomicTransmitPlace(t *testing.T) {
	m := testModel(100, 30, termimg.ModeKitty)
	ch := m.chats[0]
	m.openID = ch.ID
	md := meta.Media{FileName: "async.png", Kind: meta.MediaImage, MimeType: "image/png", Width: 120, Height: 120}
	st := m.state(ch.ID)
	st.loaded = true
	st.msgs = []meta.Message{
		{ID: "m1", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{md}, Time: ts("2026-12-16 10:00")},
	}
	e := m.gfx.entry(mediaKey(md))
	e.state = mediaReady
	e.img = testImg(120, 120)

	// Step 1: afterUpdate queues background encode cmd without synchronous KittyTransmit.
	cmd := m.afterUpdate()
	if cmd == nil {
		t.Fatal("expected afterUpdate to schedule background kittyEncodeCmd")
	}
	// If syncGraphics fires before encoding finishes, it skips the unencoded image without blocking.
	if m.gfx.syncPending {
		if preRaw := fmt.Sprint(m.syncGraphics(m.gfx.seq)()); !strings.Contains(preRaw, termimg.KittyClear) {
			t.Fatalf("expected KittyClear before encode ready, got %q", preRaw)
		}
	}
	id := m.gfx.kittyID(e)
	if !m.gfx.kittyEncoding[id] || m.gfx.transmitted[id] {
		t.Fatalf("expected encoding in-flight and not yet transmitted: encoding=%v transmitted=%v",
			m.gfx.kittyEncoding[id], m.gfx.transmitted[id])
	}

	// Deliver kittyEncodedMsg from the background command.
	var encMsg kittyEncodedMsg
	foundEnc := false
	for _, msg := range collectImmediateMsgs(cmd) {
		if em, ok := msg.(kittyEncodedMsg); ok {
			encMsg = em
			foundEnc = true
		}
	}
	if !foundEnc {
		t.Fatal("afterUpdate should return kittyEncodedMsg command for uncached kitty image")
	}
	res, _ := m.Update(encMsg)
	m = res.(Model)
	if m.gfx.kittyEncoding[id] || m.gfx.kittyPayloads[id] == "" || !m.gfx.syncPending {
		t.Fatalf("expected cached payload and pending sync: encoding=%v payloadLen=%d syncPending=%v",
			m.gfx.kittyEncoding[id], len(m.gfx.kittyPayloads[id]), m.gfx.syncPending)
	}

	// Step 2: gfxSyncMsg consumes payload and emits a=t + a=p atomically in one tea.Raw write.
	res, drawCmd := m.Update(gfxSyncMsg{seq: m.gfx.seq})
	m = res.(Model)
	outs := rawOutputs(drawCmd)
	if len(outs) == 0 {
		t.Fatal("expected atomic transmit+place output after kittyEncodedMsg")
	}
	joined := strings.Join(outs, "")
	tIdx := strings.Index(joined, "a=t,")
	pIdx := strings.Index(joined, "a=p,")
	if tIdx < 0 || pIdx < 0 || tIdx > pIdx {
		t.Fatalf("expected a=t before a=p in single Raw output: %q", joined)
	}
	if !m.gfx.transmitted[id] || m.gfx.kittyPayloads[id] != "" {
		t.Fatalf("expected transmitted=true and kittyPayloads purged after draw: transmitted=%v payloadLen=%d",
			m.gfx.transmitted[id], len(m.gfx.kittyPayloads[id]))
	}
}

func TestEdgeCroppingKittyAndSixel(t *testing.T) {
	t.Run("kitty top bottom both edges video caption link preview and animated gif", func(t *testing.T) {
		m := testModel(100, 30, termimg.ModeKitty)
		now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
		m.gfx.nowFn = func() time.Time { return now }

		ch := m.chats[0]
		m.openID = ch.ID
		photoMD := meta.Media{FileName: "tall.png", Kind: meta.MediaImage, MimeType: "image/png", Width: 160, Height: 160}
		gifMD := meta.Media{FileName: "clip-anim.gif", Kind: meta.MediaGIF, MimeType: "image/gif", Width: 64, Height: 64}
		vidMD := meta.Media{FileName: "clip.mp4", Kind: meta.MediaVideo, MimeType: "video/mp4", Width: 160, Height: 160, Duration: 10 * time.Second}
		thumbMD := meta.Media{FileName: "thumb.png", Kind: meta.MediaImage, MimeType: "image/png", Width: 160, Height: 120}

		st := m.state(ch.ID)
		st.loaded = true
		var msgs []meta.Message
		for i := 0; i < 25; i++ {
			msgs = append(msgs, meta.Message{ID: fmt.Sprintf("top-%d", i), SenderID: 2, SenderName: "Mẹ", Text: fmt.Sprintf("top %d", i), Time: ts("2026-12-16 09:00").Add(time.Duration(i) * time.Second)})
		}
		msgs = append(msgs, meta.Message{ID: "m-photo", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{photoMD}, Time: ts("2026-12-16 09:10")})
		msgs = append(msgs, meta.Message{ID: "m-gif", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{gifMD}, Time: ts("2026-12-16 09:11")})
		msgs = append(msgs, meta.Message{ID: "m-vid", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{vidMD}, Time: ts("2026-12-16 09:12")})
		msgs = append(msgs, meta.Message{
			ID:         "m-link",
			SenderID:   2,
			SenderName: "Mẹ",
			Media:      []meta.Media{thumbMD},
			Links: []meta.LinkPreview{{
				URL:        "https://example.com/post",
				Title:      "Preview Title",
				Kind:       "Shared link",
				MediaIndex: 0,
			}},
			Time: ts("2026-12-16 09:13"),
		})
		for i := 0; i < 12; i++ {
			msgs = append(msgs, meta.Message{ID: fmt.Sprintf("bot-%d", i), SenderID: 2, SenderName: "Mẹ", Text: fmt.Sprintf("bot %d", i), Time: ts("2026-12-16 09:20").Add(time.Duration(i) * time.Second)})
		}
		st.msgs = msgs

		pe := m.gfx.entry(mediaKey(photoMD))
		pe.state = mediaReady
		pe.img = testImg(160, 160)

		frames := testAnimFrames(64, 64, 100*time.Millisecond)
		m, _ = m.handleMediaReady(mediaReadyMsg{key: mediaKey(gifMD), path: "/tmp/clip-anim.gif", img: frames[0].Image, frames: frames})

		ve := m.gfx.entry(mediaKey(vidMD))
		ve.state = mediaReady
		ve.img = testImg(160, 160)

		te := m.gfx.entry(mediaKey(thumbMD))
		te.state = mediaReady
		te.img = testImg(160, 120)

		allLines, spans, prefix := m.messageLinesEx(ch, st)
		msgH := m.msgAreaHeight()
		maxOff := max(0, len(allLines)-msgH)
		minRow := m.msgOriginRow()
		maxRow := minRow + msgH - 1

		findKey := func(k string) (placement, bool) {
			for _, p := range m.placements(m.visibleMedia()) {
				if p.key == k {
					return p, true
				}
			}
			return placement{}, false
		}
		setEnd := func(targetEnd int) {
			off := len(allLines) - targetEnd
			st.offset = min(max(off, 0), maxOff)
		}

		// Locate exact span lines in allLines.
		spanByKey := map[string]MediaSpan{}
		for _, sp := range spans {
			k := mediaKey(st.msgs[sp.Msg].Media[sp.Att])
			spanByKey[k] = sp
		}

		// A. Top-clipped photo: scroll so 4 of 8 rows of photoMD remain at top edge.
		pSp := spanByKey[mediaKey(photoMD)]
		pStart := pSp.StartLine + prefix
		setEnd(pStart + 4 + msgH)
		pTop, ok := findKey(mediaKey(photoMD))
		if !ok || !pTop.isCropped() || pTop.row != minRow || pTop.cropTop != 4 || pTop.rows != 4 || pTop.fullRows != 8 {
			t.Fatalf("top-clipped photo placement = %+v (ok=%v minRow=%d)", pTop, ok, minRow)
		}
		primeKittyEncodes(&m)
		_ = m.afterUpdate()
		rawTop := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
		if !strings.Contains(rawTop, fmt.Sprintf("y=80,w=160,h=80,c=%d,r=4,", pTop.cols)) {
			t.Fatalf("top-clipped photo KittyPlaceCrop mismatch: %q", rawTop)
		}

		// B. Bottom-clipped photo: only top 3 of 8 rows visible at bottom edge.
		setEnd(pStart + 3)
		pBot, ok := findKey(mediaKey(photoMD))
		if !ok || !pBot.isCropped() || pBot.row+pBot.rows-1 != maxRow || pBot.cropTop != 0 || pBot.rows != 3 || pBot.fullRows != 8 {
			t.Fatalf("bottom-clipped photo placement = %+v (ok=%v maxRow=%d)", pBot, ok, maxRow)
		}
		primeKittyEncodes(&m)
		_ = m.afterUpdate()
		rawBot := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
		if !strings.Contains(rawBot, fmt.Sprintf("y=0,w=160,h=60,c=%d,r=3,", pBot.cols)) {
			t.Fatalf("bottom-clipped photo KittyPlaceCrop mismatch: %q", rawBot)
		}

		// C. Video poster: when only caption line (last line of span) is visible at top edge, 0 poster placements!
		vSp := spanByKey[mediaKey(vidMD)]
		vStart := vSp.StartLine + prefix
		setEnd(vStart + 8 + msgH) // start = vStart+8 -> only caption row (line 8) is visible
		if _, vok := findKey(mediaKey(vidMD)); vok {
			t.Fatal("video poster must NOT emit placement when only caption row is visible at top edge")
		}
		// Video poster with caption clipped off bottom -> full 8-row poster fits uncropped!
		setEnd(vStart + 8)
		vFull, vok := findKey(mediaKey(vidMD))
		if !vok || vFull.isCropped() || vFull.rows != 8 {
			t.Fatalf("video poster with caption off bottom should stay full uncropped, got %+v (ok=%v)", vFull, vok)
		}

		// D. Link preview thumbnail clipped at bottom stays strictly inside [minRow, maxRow].
		tSp := spanByKey[mediaKey(thumbMD)]
		tStart := tSp.StartLine + prefix
		setEnd(tStart + 2)
		tp, tok := findKey(mediaKey(thumbMD))
		if !tok || tp.row < minRow || tp.row+tp.rows-1 > maxRow || !tp.isCropped() || tp.rows != 2 {
			t.Fatalf("bottom-clipped link preview thumbnail out of bounds: %+v [%d..%d]", tp, minRow, maxRow)
		}

		// E. Partially clipped animated GIF keeps animating across animTickMsg with same crop rect & zero KittyClear.
		gSp := spanByKey[mediaKey(gifMD)]
		gStart := gSp.StartLine + prefix
		setEnd(gStart + 3 + msgH) // top-cropped: 3 rows missing, 5 visible
		pg, gok := findKey(mediaKey(gifMD))
		if !gok || !pg.isCropped() || pg.row != minRow {
			t.Fatalf("expected top-cropped animated GIF placement, got %+v (ok=%v)", pg, gok)
		}
		primeKittyEncodes(&m)
		_ = m.afterUpdate()
		_ = m.syncGraphics(m.gfx.seq)
		now = now.Add(150 * time.Millisecond)
		res, animCmd := m.Update(animTickMsg{seq: m.gfx.animSeq, at: now})
		m = res.(Model)
		swapOut := strings.Join(rawOutputs(animCmd), "")
		if strings.Contains(swapOut, termimg.KittyClear) {
			t.Fatalf("cropped animated GIF frame tick must not emit KittyClear: %q", swapOut)
		}
		if !strings.Contains(swapOut, kittyPlaceFor(m.gfx.kittyID(m.gfx.entry(mediaKey(gifMD))), 1, pg, frames[1].Image)) {
			t.Fatalf("cropped animated GIF frame swap missing cropped KittyPlaceCrop: %q", swapOut)
		}

		// F. Both-edge-clipped placement when source fullRows exceeds msgAreaHeight().
		mShort := testModel(100, 16, termimg.ModeKitty)
		mShort.openID = mShort.chats[0].ID
		sst := mShort.state(mShort.openID)
		sst.loaded = true
		sst.msgs = []meta.Message{{ID: "only", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{photoMD}, Time: ts("2026-12-16 09:00")}}
		spe := mShort.gfx.entry(mediaKey(photoMD))
		spe.state = mediaReady
		spe.img = testImg(160, 240)
		sMin := mShort.msgOriginRow()
		sMax := sMin + mShort.msgAreaHeight() - 1
		fullRows := mShort.msgAreaHeight() + 4
		visBoth := []visibleSpan{{
			span:     MediaSpan{Msg: 0, Att: 0, Lines: fullRows, ImgCols: 16, ImgRows: fullRows},
			md:       photoMD,
			firstRow: sMin - 2,
		}}
		bothPlaces := mShort.placements(visBoth)
		if len(bothPlaces) != 1 {
			t.Fatalf("expected 1 both-edge clipped placement, got %+v", bothPlaces)
		}
		pBoth := bothPlaces[0]
		if !pBoth.isCropped() || pBoth.row != sMin || pBoth.row+pBoth.rows-1 != sMax || pBoth.cropTop != 2 || pBoth.rows != mShort.msgAreaHeight() || pBoth.fullRows != fullRows {
			t.Fatalf("both-edge cropped placement = %+v (bounds=%d..%d fullRows=%d)", pBoth, sMin, sMax, fullRows)
		}
		if seq := kittyPlaceFor(99, 1, pBoth, spe.img); !strings.Contains(seq, fmt.Sprintf("r=%d,", mShort.msgAreaHeight())) || !strings.Contains(seq, "y=40,") {
			t.Fatalf("both-edge KittyPlaceCrop mismatch: %q", seq)
		}
	})

	t.Run("sixel cropped placement caches in sixelCrop and draws at clamped row", func(t *testing.T) {
		m := testModel(100, 30, termimg.ModeSixel)
		ch := m.chats[0]
		m.openID = ch.ID
		photoMD := meta.Media{FileName: "tall-sixel.png", Kind: meta.MediaImage, MimeType: "image/png", Width: 120, Height: 160}
		st := m.state(ch.ID)
		st.loaded = true
		st.msgs = []meta.Message{
			{ID: "m-sixel", SenderID: 2, SenderName: "Mẹ", Media: []meta.Media{photoMD}, Time: ts("2026-12-16 09:00")},
		}
		for i := 0; i < 20; i++ {
			st.msgs = append(st.msgs, meta.Message{ID: fmt.Sprintf("pad-%d", i), SenderID: 2, SenderName: "Mẹ", Text: fmt.Sprintf("pad %d", i), Time: ts("2026-12-16 09:01").Add(time.Duration(i) * time.Second)})
		}
		pe := m.gfx.entry(mediaKey(photoMD))
		pe.state = mediaReady
		pe.img = testImg(120, 160)

		allLines, spans, prefix := m.messageLinesEx(ch, st)
		msgH := m.msgAreaHeight()
		targetEnd := spans[0].StartLine + prefix + 3 + msgH
		st.offset = len(allLines) - targetEnd

		places := m.placements(m.visibleMedia())
		if len(places) != 1 || !places[0].isCropped() || places[0].row != m.msgOriginRow() || places[0].cropTop != 3 || places[0].rows != 5 {
			t.Fatalf("expected top-cropped sixel placement, got %+v", places)
		}
		sc := m.sixelCmd(places[0], 0)
		if sc == nil {
			t.Fatal("sixelCmd for cropped photo returned nil")
		}
		res, _ := m.Update(sc())
		m = res.(Model)
		if pe.sixelFor(places[0], 0) == "" || len(pe.sixel) != 0 {
			t.Fatalf("expected cropped sixel cached strictly in sixelCrop: crop=%q uncropped=%d",
				pe.sixelFor(places[0], 0), len(pe.sixel))
		}
		rawSixel := fmt.Sprint(m.syncGraphics(m.gfx.seq)())
		wantPrefix := fmt.Sprintf("\x1b7\x1b[%d;%dH\x1bP0;1;0q", places[0].row, places[0].col)
		if !strings.Contains(rawSixel, wantPrefix) {
			t.Fatalf("cropped sixel missing SixelAt(%d,%d), got %q", places[0].row, places[0].col, rawSixel[:min(len(rawSixel), 80)])
		}
	})
}
