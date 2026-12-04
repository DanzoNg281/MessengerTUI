package termimg

import (
	"image"
	"image/color"
	"strings"
	"testing"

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
