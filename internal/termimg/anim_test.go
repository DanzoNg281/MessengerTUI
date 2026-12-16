package termimg

import (
	"bytes"
	"image/color"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckImageConfigAndPixelBombGuard(t *testing.T) {
	if err := CheckImageConfig(800, 600); err != nil {
		t.Fatalf("valid dimensions rejected: %v", err)
	}
	if err := CheckImageConfig(0, 100); err == nil {
		t.Fatal("zero width should be rejected")
	}
	if err := CheckImageConfig(MaxDecodeDimension+1, 1); err == nil {
		t.Fatal("oversized dimension should be rejected")
	}
	if err := CheckImageConfig(6000, 6000); err == nil {
		t.Fatal("36M pixels exceeding MaxDecodePixels should be rejected")
	}

	// Minimal GIF89a header with 6000x6000 logical screen size must fail before pixel decode.
	dir := t.TempDir()
	bomb := filepath.Join(dir, "bomb.gif")
	hdr := []byte{
		'G', 'I', 'F', '8', '9', 'a',
		0x70, 0x17, // width = 6000
		0x70, 0x17, // height = 6000
		0x00, 0x00, 0x00,
		0x3B,
	}
	if err := os.WriteFile(bomb, hdr, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeGIFWithLimit(bomb, 200, 40); err == nil {
		t.Fatal("DecodeGIFWithLimit should reject huge pixel-count GIF header before decode")
	}
}

func TestWebPPixelBombAndFrameLimit(t *testing.T) {
	// VP8X canvas 6000x6000 (>32M pixels) must fail before allocating frame canvases.
	bomb := buildTestAnimWebP(6000, 6000, color.NRGBA{}, []testWebPFrame{
		{vp8lChunk: staticRedWebP4x4[12:], fw: 4, fh: 4, delayMs: 100},
	})
	if _, err := DecodeWebPReaderWithLimit(bytes.NewReader(bomb), 200, 40); err == nil {
		t.Fatal("DecodeWebPReaderWithLimit should reject 6000x6000 VP8X canvas before decode")
	}

	// Valid 4-frame animated WebP capped to 2 frames and OrigWidth/OrigHeight populated.
	anim := buildTestAnimWebP(4, 4, color.NRGBA{}, []testWebPFrame{
		{vp8lChunk: staticRedWebP4x4[12:], fw: 4, fh: 4, delayMs: 60},
		{vp8lChunk: staticBlueWebP4x4[12:], fw: 4, fh: 4, delayMs: 60},
		{vp8lChunk: staticRedWebP4x4[12:], fw: 4, fh: 4, delayMs: 60},
		{vp8lChunk: staticBlueWebP4x4[12:], fw: 4, fh: 4, delayMs: 60},
	})
	dec, err := DecodeWebPReaderWithLimit(bytes.NewReader(anim), 200, 2)
	if err != nil {
		t.Fatalf("DecodeWebPReaderWithLimit valid anim: %v", err)
	}
	if len(dec.Frames) != 2 || dec.OrigWidth != 4 || dec.OrigHeight != 4 {
		t.Fatalf("decoded webp = frames=%d orig=%dx%d, want 2 frames 4x4", len(dec.Frames), dec.OrigWidth, dec.OrigHeight)
	}

	// Huge chunkLen (0xFFFFFFF0) in ANIM or ANMF must fail cleanly without large allocation.
	for _, chunkID := range []string{"ANIM", "ANMF"} {
		bad := append([]byte(nil), []byte("RIFF\xff\xff\xff\xffWEBP")...)
		bad = append(bad, []byte(chunkID)...)
		bad = append(bad, 0xf0, 0xff, 0xff, 0xff, 0, 0, 0, 0, 0, 0)
		if _, err := DecodeWebPReaderWithLimits(bytes.NewReader(bad), 320, 200, 40); err == nil {
			t.Fatalf("%s chunk with 0xFFFFFFF0 length should fail before allocating", chunkID)
		}
	}

	// ANMF header claiming 1x1 while embedded VP8L is 4x4 must be rejected before pixel decode.
	mismatch := buildTestAnimWebP(4, 4, color.NRGBA{}, []testWebPFrame{
		{vp8lChunk: staticRedWebP4x4[12:], fw: 1, fh: 1, delayMs: 60},
	})
	if _, err := DecodeWebPReaderWithLimits(bytes.NewReader(mismatch), 320, 200, 40); err == nil {
		t.Fatal("DecodeWebPReaderWithLimits should reject ANMF frame dimensions smaller than VP8L bitstream")
	}

	// Static WebP uses maxStaticSide while animated WebP uses maxAnimSide.
	staticDec, err := DecodeWebPReaderWithLimits(bytes.NewReader(staticRedWebP4x4), 3, 2, 10)
	if err != nil {
		t.Fatalf("DecodeWebPReaderWithLimits static: %v", err)
	}
	if staticDec.Width != 3 || staticDec.OrigWidth != 4 {
		t.Fatalf("static WebP side=%d orig=%d, want 3 / 4", staticDec.Width, staticDec.OrigWidth)
	}
}
