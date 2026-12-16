package termimg

import (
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
