package termimg

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/gif"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
)

func testImage(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x * 255 / w), uint8(y * 255 / h), 100, 255})
		}
	}
	return img
}

func TestParseReplies(t *testing.T) {
	kitty, sixel, cw, ch := ParseReplies("\x1b_Gi=31;OK\x1b\\\x1b[6;20;10t\x1b[?62;4;22c")
	if !kitty || !sixel || cw != 10 || ch != 20 {
		t.Fatalf("got kitty=%v sixel=%v cell=%dx%d", kitty, sixel, cw, ch)
	}
	kitty, sixel, _, _ = ParseReplies("\x1b[?65;1;9c")
	if kitty || sixel {
		t.Fatal("plain terminal detected as graphics-capable")
	}
	if _, sixel, _, _ = ParseReplies("\x1b[?64;14c"); sixel {
		t.Fatal("attribute 14 is not sixel")
	}
}

func TestParseMode(t *testing.T) {
	for in, want := range map[string]Mode{"kitty": ModeKitty, "SIXEL": ModeSixel, "blocks": ModeBlocks, "off": ModeOff} {
		if got, ok := ParseMode(in); !ok || got != want {
			t.Errorf("ParseMode(%q) = %v,%v", in, got, ok)
		}
	}
	if _, ok := ParseMode("bogus"); ok {
		t.Error("bogus mode accepted")
	}
}

func TestFit(t *testing.T) {
	// 2:1 landscape photo in at most 40x8 cells of 8x16 px.
	if c, r := Fit(1600, 800, 40, 8, 8, 16); c != 32 || r != 8 {
		t.Errorf("landscape: %dx%d", c, r)
	}
	// Very wide image limited by columns.
	if c, r := Fit(4000, 500, 30, 8, 8, 16); c != 30 || r < 1 || r > 8 {
		t.Errorf("wide: %dx%d", c, r)
	}
	// Unknown size is square in pixels: 8 rows of 16px = 16 cols of 8px.
	if c, r := Fit(0, 0, 80, 8, 8, 16); c != 16 || r != 8 {
		t.Errorf("unknown: %dx%d", c, r)
	}
}

func TestHalfBlocksSize(t *testing.T) {
	lines := HalfBlocks(testImage(100, 60), 20, 5)
	if len(lines) != 5 {
		t.Fatalf("%d lines", len(lines))
	}
	for i, l := range lines {
		if w := ansi.StringWidth(l); w != 20 {
			t.Errorf("line %d width %d", i, w)
		}
	}
}

func TestKittyTransmitChunks(t *testing.T) {
	noisy := image.NewRGBA(image.Rect(0, 0, 120, 120))
	seed := uint32(1)
	for i := range noisy.Pix {
		seed = seed*1664525 + 1013904223
		noisy.Pix[i] = uint8(seed >> 24)
	}
	s, err := KittyTransmit(7, noisy)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(s, "\x1b_Ga=t,f=100,t=d,i=7,q=2,m=1;") {
		t.Fatalf("bad header %q", s[:40])
	}
	if !strings.HasSuffix(s, "\x1b\\") || !strings.Contains(s, "\x1b_Gm=0,q=2;") {
		t.Fatal("last chunk must have m=0")
	}
	if p := KittyPlace(7, 1, 3, 5, 10, 4); p != "\x1b7\x1b[3;5H\x1b_Ga=p,i=7,p=1,c=10,r=4,C=1,q=2\x1b\\\x1b8" {
		t.Fatalf("place = %q", p)
	}
	if p := KittyPlace(7, 2, 10, 5, 10, 4); p != "\x1b7\x1b[10;5H\x1b_Ga=p,i=7,p=2,c=10,r=4,C=1,q=2\x1b\\\x1b8" {
		t.Fatalf("second place = %q", p)
	}
	if p := KittyPlace(7, 0, 3, 5, 10, 4); p != "\x1b7\x1b[3;5H\x1b_Ga=p,i=7,c=10,r=4,C=1,q=2\x1b\\\x1b8" {
		t.Fatalf("anonymous place = %q", p)
	}
	if p := KittyPlaceCrop(7, 1, 3, 5, 10, 4, 0, 0, 0, 0); p != KittyPlace(7, 1, 3, 5, 10, 4) {
		t.Fatalf("uncropped KittyPlaceCrop = %q", p)
	}
	if p := KittyPlaceCrop(7, 1, 3, 5, 10, 2, 0, 60, 120, 60); p != "\x1b7\x1b[3;5H\x1b_Ga=p,i=7,p=1,x=0,y=60,w=120,h=60,c=10,r=2,C=1,q=2\x1b\\\x1b8" {
		t.Fatalf("cropped place = %q", p)
	}
	if p := KittyPlaceCrop(7, 0, 3, 5, 10, 2, 10, 20, 80, 40); p != "\x1b7\x1b[3;5H\x1b_Ga=p,i=7,x=10,y=20,w=80,h=40,c=10,r=2,C=1,q=2\x1b\\\x1b8" {
		t.Fatalf("cropped anonymous place = %q", p)
	}
}

func TestCropRectAndScaleRect(t *testing.T) {
	if x, y, w, h := CropRect(0, 100, 1, 2, 4); w != 0 || h != 0 || x != 0 || y != 0 {
		t.Fatalf("invalid dims CropRect = (%d,%d,%d,%d)", x, y, w, h)
	}
	if x, y, w, h := CropRect(120, 160, 0, 8, 8); x != 0 || y != 0 || w != 120 || h != 160 {
		t.Fatalf("uncropped CropRect = (%d,%d,%d,%d)", x, y, w, h)
	}
	// Top-cropped 4 of 8 rows from 160px tall -> second half [80..160].
	if x, y, w, h := CropRect(120, 160, 4, 4, 8); x != 0 || y != 80 || w != 120 || h != 80 {
		t.Fatalf("top-cropped CropRect = (%d,%d,%d,%d)", x, y, w, h)
	}
	// Bottom-cropped 3 of 8 rows from 160px tall -> [0..60].
	if x, y, w, h := CropRect(120, 160, 0, 3, 8); x != 0 || y != 0 || w != 120 || h != 60 {
		t.Fatalf("bottom-cropped CropRect = (%d,%d,%d,%d)", x, y, w, h)
	}
	// Clamps out-of-range cropTop/visRows and always returns at least 1px height.
	if x, y, w, h := CropRect(50, 2, 99, 99, 8); x != 0 || y != 1 || w != 50 || h != 1 {
		t.Fatalf("clamped CropRect = (%d,%d,%d,%d)", x, y, w, h)
	}

	// ScaleRect respects non-zero Bounds().Min when sampling the crop region.
	src := image.NewRGBA(image.Rect(10, 20, 50, 60))
	for y := 20; y < 60; y++ {
		c := color.RGBA{R: 255, A: 255}
		if y >= 40 {
			c = color.RGBA{G: 255, A: 255}
		}
		for x := 10; x < 50; x++ {
			src.SetRGBA(x, y, c)
		}
	}
	sx, sy, sw, sh := CropRect(40, 40, 4, 4, 8)
	sr := image.Rect(src.Bounds().Min.X+sx, src.Bounds().Min.Y+sy, src.Bounds().Min.X+sx+sw, src.Bounds().Min.Y+sy+sh)
	scaled := ScaleRect(src, sr, 8, 4)
	if got := scaled.RGBAAt(4, 2); got.G < 240 || got.R > 15 {
		t.Fatalf("ScaleRect should sample lower green half, got %+v", got)
	}
	// Empty intersection falls back safely to full bounds.
	fallback := ScaleRect(src, image.Rect(0, 0, 5, 5), 4, 4)
	if b := fallback.Bounds(); b.Dx() != 4 || b.Dy() != 4 {
		t.Fatalf("ScaleRect fallback bounds = %v", b)
	}
}

func TestSixel(t *testing.T) {
	s := Sixel(testImage(13, 13))
	if !strings.HasPrefix(s, "\x1bP0;1;0q\"1;1;13;13") || !strings.HasSuffix(s, "-\x1b\\") {
		t.Fatalf("bad sixel framing: %q…%q", s[:20], s[len(s)-5:])
	}
	if n := strings.Count(s, "-"); n != 3 { // ceil(13/6) bands
		t.Fatalf("want 3 bands, got %d", n)
	}
}

func TestShrink(t *testing.T) {
	if b := Shrink(testImage(2000, 1000), 500).Bounds(); b.Dx() != 500 || b.Dy() != 250 {
		t.Fatalf("got %v", b)
	}
	small := testImage(10, 10)
	if Shrink(small, 500) != image.Image(small) {
		t.Fatal("small image should be returned as is")
	}
}

func makePaletted(rect image.Rectangle, pal color.Palette, fill uint8) *image.Paletted {
	img := image.NewPaletted(rect, pal)
	for i := range img.Pix {
		img.Pix[i] = fill
	}
	return img
}

func encodeTestGIF(t *testing.T, g *gif.GIF) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		t.Fatalf("gif.EncodeAll: %v", err)
	}
	return buf.Bytes()
}

func rgbaAt(t *testing.T, img image.Image, x, y int) color.RGBA {
	t.Helper()
	return color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
}

func TestDecodeGIFDisposalModes(t *testing.T) {
	transparent := color.RGBA{0, 0, 0, 0}
	red := color.RGBA{255, 0, 0, 255}
	green := color.RGBA{0, 255, 0, 255}
	blue := color.RGBA{0, 0, 255, 255}
	yellow := color.RGBA{255, 255, 0, 255}
	pal := color.Palette{transparent, red, green, blue, yellow}

	t.Run("DisposalNone with partial delta and transparency", func(t *testing.T) {
		f0 := makePaletted(image.Rect(0, 0, 8, 8), pal, 1) // full red
		f1 := makePaletted(image.Rect(2, 2, 6, 6), pal, 3) // partial blue
		f1.SetColorIndex(2, 2, 0)                          // transparent corner preserves red
		f2 := makePaletted(image.Rect(5, 5, 7, 7), pal, 2) // partial green

		raw := encodeTestGIF(t, &gif.GIF{
			Image:    []*image.Paletted{f0, f1, f2},
			Delay:    []int{5, 5, 5},
			Disposal: []byte{gif.DisposalNone, 0, gif.DisposalNone},
			Config:   image.Config{ColorModel: pal, Width: 8, Height: 8},
		})

		anim, err := DecodeGIFReader(bytes.NewReader(raw), 0)
		if err != nil {
			t.Fatalf("DecodeGIFReader: %v", err)
		}
		if anim.Width != 8 || anim.Height != 8 || len(anim.Frames) != 3 {
			t.Fatalf("got %dx%d with %d frames", anim.Width, anim.Height, len(anim.Frames))
		}
		// Frame 0 must remain unmodified after later frames are composited.
		if got := rgbaAt(t, anim.Frames[0].Image, 3, 3); got != red {
			t.Errorf("frame 0 (3,3) = %v, want red", got)
		}
		// Frame 1: (0,0) red, (2,2) still red via transparency, (3,3) blue.
		if got := rgbaAt(t, anim.Frames[1].Image, 0, 0); got != red {
			t.Errorf("frame 1 (0,0) = %v, want red", got)
		}
		if got := rgbaAt(t, anim.Frames[1].Image, 2, 2); got != red {
			t.Errorf("frame 1 (2,2) = %v, want red (transparent pixel)", got)
		}
		if got := rgbaAt(t, anim.Frames[1].Image, 3, 3); got != blue {
			t.Errorf("frame 1 (3,3) = %v, want blue", got)
		}
		// Frame 2: preserves frame 1 blue at (3,3), adds green at (5,5) and (6,6).
		if got := rgbaAt(t, anim.Frames[2].Image, 3, 3); got != blue {
			t.Errorf("frame 2 (3,3) = %v, want blue", got)
		}
		if got := rgbaAt(t, anim.Frames[2].Image, 5, 5); got != green {
			t.Errorf("frame 2 (5,5) = %v, want green", got)
		}
		if got := rgbaAt(t, anim.Frames[2].Image, 6, 6); got != green {
			t.Errorf("frame 2 (6,6) = %v, want green", got)
		}
	})

	t.Run("DisposalBackground clears only frame rect", func(t *testing.T) {
		f0 := makePaletted(image.Rect(0, 0, 8, 8), pal, 1) // full red
		f1 := makePaletted(image.Rect(2, 2, 6, 6), pal, 2) // green box, cleared after display
		f2 := makePaletted(image.Rect(4, 4, 6, 6), pal, 3) // blue box inside cleared area

		raw := encodeTestGIF(t, &gif.GIF{
			Image:    []*image.Paletted{f0, f1, f2},
			Delay:    []int{5, 5, 5},
			Disposal: []byte{gif.DisposalNone, gif.DisposalBackground, gif.DisposalNone},
			Config:   image.Config{ColorModel: pal, Width: 8, Height: 8},
		})

		anim, err := DecodeGIFReader(bytes.NewReader(raw), 0)
		if err != nil {
			t.Fatalf("DecodeGIFReader: %v", err)
		}
		if got := rgbaAt(t, anim.Frames[1].Image, 2, 2); got != green {
			t.Errorf("frame 1 (2,2) = %v, want green", got)
		}
		// Frame 2: outside f1 stays red, uncovered part of f1 is transparent, f2 is blue.
		if got := rgbaAt(t, anim.Frames[2].Image, 0, 0); got != red {
			t.Errorf("frame 2 (0,0) = %v, want red", got)
		}
		if got := rgbaAt(t, anim.Frames[2].Image, 2, 2); got != transparent {
			t.Errorf("frame 2 (2,2) = %v, want transparent", got)
		}
		if got := rgbaAt(t, anim.Frames[2].Image, 4, 4); got != blue {
			t.Errorf("frame 2 (4,4) = %v, want blue", got)
		}
	})

	t.Run("DisposalPrevious reverts consecutive overlays", func(t *testing.T) {
		f0 := makePaletted(image.Rect(0, 0, 8, 8), pal, 1) // full red base
		f1 := makePaletted(image.Rect(1, 1, 5, 5), pal, 2) // green overlay, reverted
		f2 := makePaletted(image.Rect(2, 2, 6, 6), pal, 4) // yellow overlay, reverted
		f3 := makePaletted(image.Rect(6, 6, 8, 8), pal, 3) // blue corner on clean red base

		raw := encodeTestGIF(t, &gif.GIF{
			Image:    []*image.Paletted{f0, f1, f2, f3},
			Delay:    []int{5, 5, 5, 5},
			Disposal: []byte{gif.DisposalNone, gif.DisposalPrevious, gif.DisposalPrevious, gif.DisposalNone},
			Config:   image.Config{ColorModel: pal, Width: 8, Height: 8},
		})

		anim, err := DecodeGIFReader(bytes.NewReader(raw), 0)
		if err != nil {
			t.Fatalf("DecodeGIFReader: %v", err)
		}
		if got := rgbaAt(t, anim.Frames[1].Image, 1, 1); got != green {
			t.Errorf("frame 1 (1,1) = %v, want green", got)
		}
		// Frame 2 must have reverted f1 green back to red at (1,1), while showing yellow at (2,2).
		if got := rgbaAt(t, anim.Frames[2].Image, 1, 1); got != red {
			t.Errorf("frame 2 (1,1) = %v, want red", got)
		}
		if got := rgbaAt(t, anim.Frames[2].Image, 2, 2); got != yellow {
			t.Errorf("frame 2 (2,2) = %v, want yellow", got)
		}
		// Frame 3 must have reverted f2 yellow back to red at (2,2), with blue at (6,6).
		if got := rgbaAt(t, anim.Frames[3].Image, 2, 2); got != red {
			t.Errorf("frame 3 (2,2) = %v, want red", got)
		}
		if got := rgbaAt(t, anim.Frames[3].Image, 6, 6); got != blue {
			t.Errorf("frame 3 (6,6) = %v, want blue", got)
		}
	})

	t.Run("DisposalPrevious on first frame reverts to transparent", func(t *testing.T) {
		f0 := makePaletted(image.Rect(0, 0, 4, 4), pal, 1)
		f1 := makePaletted(image.Rect(2, 2, 4, 4), pal, 3)

		raw := encodeTestGIF(t, &gif.GIF{
			Image:    []*image.Paletted{f0, f1},
			Delay:    []int{5, 5},
			Disposal: []byte{gif.DisposalPrevious, gif.DisposalNone},
			Config:   image.Config{ColorModel: pal, Width: 4, Height: 4},
		})

		anim, err := DecodeGIFReader(bytes.NewReader(raw), 0)
		if err != nil {
			t.Fatalf("DecodeGIFReader: %v", err)
		}
		if got := rgbaAt(t, anim.Frames[0].Image, 0, 0); got != red {
			t.Errorf("frame 0 (0,0) = %v, want red", got)
		}
		if got := rgbaAt(t, anim.Frames[1].Image, 0, 0); got != transparent {
			t.Errorf("frame 1 (0,0) = %v, want transparent", got)
		}
		if got := rgbaAt(t, anim.Frames[1].Image, 2, 2); got != blue {
			t.Errorf("frame 1 (2,2) = %v, want blue", got)
		}
	})
}

func TestDecodeGIFDelayClamping(t *testing.T) {
	pal := color.Palette{color.RGBA{0, 0, 0, 255}, color.RGBA{255, 255, 255, 255}}
	rawDelays := []int{0, 1, 2, 5, 15}
	wantDelays := []time.Duration{
		100 * time.Millisecond,
		100 * time.Millisecond,
		20 * time.Millisecond,
		50 * time.Millisecond,
		150 * time.Millisecond,
	}
	imgs := make([]*image.Paletted, len(rawDelays))
	for i := range imgs {
		imgs[i] = makePaletted(image.Rect(0, 0, 4, 4), pal, uint8(i%2))
	}
	raw := encodeTestGIF(t, &gif.GIF{
		Image:  imgs,
		Delay:  rawDelays,
		Config: image.Config{ColorModel: pal, Width: 4, Height: 4},
	})

	anim, err := DecodeGIFReader(bytes.NewReader(raw), 0)
	if err != nil {
		t.Fatalf("DecodeGIFReader: %v", err)
	}
	if len(anim.Frames) != len(wantDelays) {
		t.Fatalf("got %d frames, want %d", len(anim.Frames), len(wantDelays))
	}
	for i, want := range wantDelays {
		if anim.Frames[i].Delay != want {
			t.Errorf("frame %d delay = %v, want %v", i, anim.Frames[i].Delay, want)
		}
	}
}

func TestDecodeGIFFrameSubsamplingPreservesDurationAndDeltas(t *testing.T) {
	transparent := color.RGBA{0, 0, 0, 0}
	red := color.RGBA{255, 0, 0, 255}
	green := color.RGBA{0, 255, 0, 255}
	pal := color.Palette{transparent, red, green}

	const totalFrames = 250
	imgs := make([]*image.Paletted, totalFrames)
	delays := make([]int, totalFrames)
	disposals := make([]byte, totalFrames)

	var wantTotal time.Duration
	for i := 0; i < totalFrames; i++ {
		if i == 0 {
			imgs[i] = makePaletted(image.Rect(0, 0, 10, 10), pal, 1) // full red base
		} else if i == 1 {
			// Dropped frame draws a green pixel at (5,5), and later kept frames must still show it.
			imgs[i] = makePaletted(image.Rect(5, 5, 6, 6), pal, 2)
		} else {
			imgs[i] = makePaletted(image.Rect(0, 0, 1, 1), pal, 0) // transparent no-op delta
		}
		disposals[i] = gif.DisposalNone
		switch i % 3 {
		case 0:
			delays[i] = 0 // clamped to 100ms
			wantTotal += 100 * time.Millisecond
		case 1:
			delays[i] = 4 // 40ms
			wantTotal += 40 * time.Millisecond
		default:
			delays[i] = 6 // 60ms
			wantTotal += 60 * time.Millisecond
		}
	}

	raw := encodeTestGIF(t, &gif.GIF{
		Image:    imgs,
		Delay:    delays,
		Disposal: disposals,
		Config:   image.Config{ColorModel: pal, Width: 10, Height: 10},
	})

	anim, err := DecodeGIFReader(bytes.NewReader(raw), 0)
	if err != nil {
		t.Fatalf("DecodeGIFReader: %v", err)
	}
	if len(anim.Frames) != MaxGIFFrames {
		t.Fatalf("len(Frames) = %d, want %d", len(anim.Frames), MaxGIFFrames)
	}
	var gotTotal time.Duration
	for _, f := range anim.Frames {
		gotTotal += f.Delay
	}
	if gotTotal != wantTotal {
		t.Fatalf("total duration = %v, want %v", gotTotal, wantTotal)
	}
	// Frame 1 was subsampled out (keepIdx[1] = 250/120 = 2), yet its green pixel must persist on kept frame 1.
	if got := rgbaAt(t, anim.Frames[1].Image, 5, 5); got != green {
		t.Errorf("kept frame 1 (5,5) = %v, want green from composited dropped frame", got)
	}
}

func TestDecodeGIFSingleFrameShrinkAndErrors(t *testing.T) {
	pal := color.Palette{color.RGBA{10, 20, 30, 255}}
	f0 := makePaletted(image.Rect(0, 0, 120, 60), pal, 0)
	raw := encodeTestGIF(t, &gif.GIF{
		Image:  []*image.Paletted{f0},
		Delay:  []int{0},
		Config: image.Config{ColorModel: pal, Width: 120, Height: 60},
	})

	p := filepath.Join(t.TempDir(), "single.gif")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	anim, err := DecodeGIF(p, 40)
	if err != nil {
		t.Fatalf("DecodeGIF(shrink): %v", err)
	}
	if len(anim.Frames) != 1 || anim.Width != 40 || anim.Height != 20 {
		t.Fatalf("got %d frames %dx%d, want 1 frame 40x20", len(anim.Frames), anim.Width, anim.Height)
	}
	if anim.Frames[0].Delay != DefaultGIFDelay {
		t.Errorf("delay = %v, want %v", anim.Frames[0].Delay, DefaultGIFDelay)
	}
	if b := anim.Frames[0].Image.Bounds(); b.Dx() != 40 || b.Dy() != 20 {
		t.Errorf("frame bounds = %v, want 40x20", b)
	}

	full, err := DecodeGIF(p, 0)
	if err != nil {
		t.Fatalf("DecodeGIF(no shrink): %v", err)
	}
	if full.Width != 120 || full.Height != 60 {
		t.Fatalf("got %dx%d, want 120x60", full.Width, full.Height)
	}

	if _, err := DecodeGIFReader(nil, 0); err == nil {
		t.Error("expected error for nil reader")
	}
	if _, err := DecodeGIFReader(strings.NewReader("not a gif"), 0); err == nil {
		t.Error("expected error for invalid GIF data")
	}
	if _, err := DecodeGIF(filepath.Join(t.TempDir(), "missing.gif"), 0); err == nil {
		t.Error("expected error for missing file")
	}
}

func TestKittyTransmitRGB(t *testing.T) {
	t.Run("single chunk with placementID", func(t *testing.T) {
		rgb := []byte{
			255, 0, 0, 0, 255, 0,
			0, 0, 255, 12, 34, 56,
		}
		seq, err := KittyTransmitRGB(9, 4, 2, 2, rgb, 3, 7, 12, 6)
		if err != nil {
			t.Fatalf("KittyTransmitRGB: %v", err)
		}
		wantPrefix := "\x1b7\x1b[3;7H\x1b_Ga=T,f=24,s=2,v=2,t=d,i=9,p=4,c=12,r=6,C=1,q=2,m=0;"
		if !strings.HasPrefix(seq, wantPrefix) {
			t.Fatalf("prefix mismatch:\ngot:  %q\nwant: %q", seq, wantPrefix)
		}
		if !strings.HasSuffix(seq, "\x1b\\\x1b8") {
			t.Fatalf("bad suffix: %q", seq[len(seq)-8:])
		}
		b64 := strings.TrimSuffix(strings.TrimPrefix(seq, wantPrefix), "\x1b\\\x1b8")
		decoded, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			t.Fatalf("base64 decode: %v", err)
		}
		if !bytes.Equal(decoded, rgb) {
			t.Fatalf("decoded payload mismatch")
		}
	})

	t.Run("anonymous placement omits p=", func(t *testing.T) {
		rgb := []byte{1, 2, 3}
		seq, err := KittyTransmitRGB(5, 0, 1, 1, rgb, 1, 2, 4, 2)
		if err != nil {
			t.Fatalf("KittyTransmitRGB: %v", err)
		}
		wantPrefix := "\x1b7\x1b[1;2H\x1b_Ga=T,f=24,s=1,v=1,t=d,i=5,c=4,r=2,C=1,q=2,m=0;"
		if !strings.HasPrefix(seq, wantPrefix) || strings.Contains(seq, ",p=") {
			t.Fatalf("unexpected anonymous sequence: %q", seq)
		}
	})

	t.Run("multi-chunk round trip", func(t *testing.T) {
		const w, h = 64, 48 // 9216 RGB bytes -> 12288 base64 bytes -> 3 chunks of 4096
		rgb := make([]byte, w*h*3)
		for i := range rgb {
			rgb[i] = byte((i*37 + 11) & 0xff)
		}
		seq, err := KittyTransmitRGB(11, 2, w, h, rgb, 5, 10, 32, 12)
		if err != nil {
			t.Fatalf("KittyTransmitRGB: %v", err)
		}
		const saveMove = "\x1b7\x1b[5;10H"
		if !strings.HasPrefix(seq, saveMove) || !strings.HasSuffix(seq, "\x1b8") {
			t.Fatal("missing cursor save/move/restore framing")
		}
		inner := strings.TrimSuffix(strings.TrimPrefix(seq, saveMove), "\x1b8")
		parts := strings.Split(inner, "\x1b\\")
		if len(parts) == 0 || parts[len(parts)-1] != "" {
			t.Fatalf("expected clean ST termination, got trailing %q", parts[len(parts)-1])
		}
		chunks := parts[:len(parts)-1]
		if len(chunks) != 3 {
			t.Fatalf("got %d chunks, want 3", len(chunks))
		}
		var b64All strings.Builder
		for idx, ch := range chunks {
			hdr, payload, ok := strings.Cut(ch, ";")
			if !ok {
				t.Fatalf("chunk %d missing payload separator", idx)
			}
			if len(payload) > 4096 {
				t.Errorf("chunk %d payload len %d > 4096", idx, len(payload))
			}
			if idx < len(chunks)-1 && len(payload) != 4096 {
				t.Errorf("non-final chunk %d payload len %d != 4096", idx, len(payload))
			}
			switch {
			case idx == 0:
				wantHdr := "\x1b_Ga=T,f=24,s=64,v=48,t=d,i=11,p=2,c=32,r=12,C=1,q=2,m=1"
				if hdr != wantHdr {
					t.Errorf("chunk 0 header = %q, want %q", hdr, wantHdr)
				}
			case idx < len(chunks)-1:
				if hdr != "\x1b_Gm=1,q=2" {
					t.Errorf("chunk %d header = %q", idx, hdr)
				}
			default:
				if hdr != "\x1b_Gm=0,q=2" {
					t.Errorf("final chunk header = %q", hdr)
				}
			}
			b64All.WriteString(payload)
		}
		decoded, err := base64.StdEncoding.DecodeString(b64All.String())
		if err != nil {
			t.Fatalf("base64 decode: %v", err)
		}
		if !bytes.Equal(decoded, rgb) {
			t.Fatal("reassembled RGB bytes do not match input")
		}
	})

	t.Run("validation errors", func(t *testing.T) {
		valid := make([]byte, 2*2*3)
		cases := []struct {
			name                 string
			w, h                 int
			rgb                  []byte
			row, col, cols, rows int
		}{
			{"short buffer", 2, 2, valid[:len(valid)-1], 1, 1, 2, 2},
			{"oversized buffer", 2, 2, append(append([]byte(nil), valid...), 0), 1, 1, 2, 2},
			{"zero width", 0, 2, nil, 1, 1, 2, 2},
			{"negative height", 2, -1, nil, 1, 1, 2, 2},
			{"overflow dims", 1 << 31, 1 << 31, nil, 1, 1, 2, 2},
			{"zero row", 2, 2, valid, 0, 1, 2, 2},
			{"zero col", 2, 2, valid, 1, 0, 2, 2},
			{"zero cols", 2, 2, valid, 1, 1, 0, 2},
			{"zero rows", 2, 2, valid, 1, 1, 2, 0},
		}
		for _, tc := range cases {
			if _, err := KittyTransmitRGB(1, 1, tc.w, tc.h, tc.rgb, tc.row, tc.col, tc.cols, tc.rows); err == nil {
				t.Errorf("%s: expected error, got nil", tc.name)
			}
		}
	})
}

func TestHalfBlocksRGB(t *testing.T) {
	// Exact 1:1 size (2 cols x 1 row = 2x2 pixels): top row red, bottom row blue.
	rgb := []byte{
		255, 0, 0, 10, 20, 30,
		0, 0, 255, 40, 50, 60,
	}
	got := HalfBlocksRGB(rgb, 2, 2, 2, 1)
	want := HalfBlocks(RGBToImage(rgb, 2, 2), 2, 1)
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("1:1 mismatch:\ngot:  %q\nwant: %q", got, want)
	}

	// Downscale 4x4 into 1x1 cell (top 4x2 = 100/200 average = 150, bottom 4x2 = 20/60 average = 40).
	down := make([]byte, 4*4*3)
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			off := (y*4 + x) * 3
			if y < 2 {
				if x < 2 {
					down[off], down[off+1], down[off+2] = 100, 0, 0
				} else {
					down[off], down[off+1], down[off+2] = 200, 0, 0
				}
			} else {
				if x < 2 {
					down[off], down[off+1], down[off+2] = 0, 20, 0
				} else {
					down[off], down[off+1], down[off+2] = 0, 60, 0
				}
			}
		}
	}
	downLines := HalfBlocksRGB(down, 4, 4, 1, 1)
	if len(downLines) != 1 {
		t.Fatalf("downscale lines = %d, want 1", len(downLines))
	}
	wantDown := "\x1b[38;2;150;0;0m\x1b[48;2;0;40;0m▀\x1b[0m"
	if downLines[0] != wantDown {
		t.Fatalf("downscale = %q, want %q", downLines[0], wantDown)
	}

	// Upscale 2x2 into 6x4 cells: verify dimensions and visual widths.
	upLines := HalfBlocksRGB(rgb, 2, 2, 6, 4)
	if len(upLines) != 4 {
		t.Fatalf("upscale lines = %d, want 4", len(upLines))
	}
	for i, l := range upLines {
		if w := ansi.StringWidth(l); w != 6 {
			t.Errorf("upscale line %d width = %d, want 6", i, w)
		}
	}

	// Invalid / truncated inputs return nil cleanly without panicking.
	if HalfBlocksRGB(rgb[:5], 2, 2, 2, 1) != nil {
		t.Error("expected nil for short RGB buffer")
	}
	if HalfBlocksRGB(rgb, 0, 2, 2, 1) != nil || HalfBlocksRGB(rgb, 2, 2, 0, 1) != nil || HalfBlocksRGB(rgb, 2, 2, 2, 0) != nil {
		t.Error("expected nil for zero dimensions")
	}
	if HalfBlocksRGB(rgb, 1<<31, 1<<31, 2, 1) != nil {
		t.Error("expected nil for overflowing dimensions")
	}
}

func TestRGBToImageAndSixelRGB(t *testing.T) {
	const w, h = 13, 13
	rgb := make([]byte, w*h*3)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			off := (y*w + x) * 3
			rgb[off] = uint8(x * 255 / w)
			rgb[off+1] = uint8(y * 255 / h)
			rgb[off+2] = 100
		}
	}

	img := RGBToImage(rgb, w, h)
	if img == nil || img.Bounds().Dx() != w || img.Bounds().Dy() != h {
		t.Fatalf("unexpected RGBToImage result: %v", img)
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			off := (y*w + x) * 3
			want := color.RGBA{rgb[off], rgb[off+1], rgb[off+2], 255}
			if got := img.RGBAAt(x, y); got != want {
				t.Fatalf("pixel (%d,%d) = %v, want %v", x, y, got, want)
			}
		}
	}

	gotSixel := SixelRGB(rgb, w, h)
	wantSixel := Sixel(img)
	if gotSixel != wantSixel {
		t.Fatalf("SixelRGB does not match Sixel(RGBToImage)")
	}

	if RGBToImage(rgb[:10], w, h) != nil || RGBToImage(rgb, 0, h) != nil || RGBToImage(rgb, 1<<31, 1<<31) != nil {
		t.Error("RGBToImage should return nil on invalid input")
	}
	if SixelRGB(rgb[:10], w, h) != "" || SixelRGB(rgb, w, 0) != "" || SixelRGB(rgb, 1<<31, 1<<31) != "" {
		t.Error("SixelRGB should return empty string on invalid input")
	}
}

func TestDecodeGIFWithLimit(t *testing.T) {
	pal := color.Palette{color.Black, color.White, color.RGBA{255, 0, 0, 255}}
	g := &gif.GIF{}
	for i := 0; i < 5; i++ {
		fr := image.NewPaletted(image.Rect(0, 0, 200, 100), pal)
		fr.SetColorIndex(i*10, 10, uint8(1+i%2))
		g.Image = append(g.Image, fr)
		g.Delay = append(g.Delay, 5)
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, g); err != nil {
		t.Fatalf("gif.EncodeAll: %v", err)
	}
	path := filepath.Join(t.TempDir(), "sample.gif")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	anim, err := DecodeGIFWithLimit(path, 80, 3)
	if err != nil {
		t.Fatalf("DecodeGIFWithLimit: %v", err)
	}
	if anim.OrigWidth != 200 || anim.OrigHeight != 100 {
		t.Fatalf("OrigWidthxOrigHeight = %dx%d, want 200x100", anim.OrigWidth, anim.OrigHeight)
	}
	if len(anim.Frames) != 3 {
		t.Fatalf("len(Frames) = %d, want 3 (capped)", len(anim.Frames))
	}
	b := anim.Frames[0].Image.Bounds()
	if b.Dx() > 80 || b.Dy() > 80 {
		t.Fatalf("decoded frame %dx%d exceeds maxSide 80", b.Dx(), b.Dy())
	}
}

func TestKittyTransmitPNGAndFree(t *testing.T) {
	img := testImage(8, 8)
	rawTX, err := KittyTransmit(42, img)
	if err != nil {
		t.Fatalf("KittyTransmit: %v", err)
	}
	pngTX := KittyTransmitPNG(42, []byte("pngdata"))
	wantEnc := base64.StdEncoding.EncodeToString([]byte("pngdata"))
	if !strings.Contains(pngTX, "i=42") || !strings.Contains(pngTX, wantEnc) || !strings.Contains(rawTX, "i=42") {
		t.Fatalf("unexpected kitty transmit output: png=%q raw=%q", pngTX, rawTX)
	}
	if got := KittyFreeImage(42); got != "\x1b_Ga=d,d=I,i=42,q=2\x1b\\" {
		t.Fatalf("KittyFreeImage(42) = %q", got)
	}
	if got := KittyFreeImage(0); got != "" {
		t.Fatalf("KittyFreeImage(0) = %q, want empty", got)
	}
}

func BenchmarkHalfBlocks(b *testing.B) {
	img := testImage(200, 150)
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = HalfBlocks(img, 30, 8)
	}
}
