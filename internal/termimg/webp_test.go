package termimg

import (
	"bytes"
	"encoding/binary"
	"image/color"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Valid static lossless 4x4 red WebP, 4x4 blue WebP, and 2x2 50%-alpha green WebP.
var (
	staticRedWebP4x4 = []byte{
		82, 73, 70, 70, 28, 0, 0, 0, 87, 69, 66, 80,
		86, 80, 56, 76, 15, 0, 0, 0, 47, 3, 192, 0, 0, 7, 16, 245, 143, 254, 7, 34, 162, 255, 1, 0,
	}
	staticBlueWebP4x4 = []byte{
		82, 73, 70, 70, 28, 0, 0, 0, 87, 69, 66, 80,
		86, 80, 56, 76, 15, 0, 0, 0, 47, 3, 192, 0, 0, 7, 16, 209, 255, 254, 7, 34, 162, 255, 1, 0,
	}
	staticTransGreenWebP2x2 = []byte{
		82, 73, 70, 70, 28, 0, 0, 0, 87, 69, 66, 80,
		86, 80, 56, 76, 15, 0, 0, 0, 47, 1, 64, 0, 16, 7, 208, 255, 136, 254, 5, 34, 162, 255, 1, 0,
	}
)

type testWebPFrame struct {
	vp8lChunk   []byte // "VP8L" + size + data (+ pad)
	fx, fy      int
	fw, fh      int
	delayMs     uint32
	disposeToBg bool
	noBlend     bool
}

func buildTestAnimWebP(cw, ch int, bg color.NRGBA, frames []testWebPFrame) []byte {
	var body bytes.Buffer
	writeChunk := func(id string, data []byte) {
		body.WriteString(id)
		var sz [4]byte
		binary.LittleEndian.PutUint32(sz[:], uint32(len(data)))
		body.Write(sz[:])
		body.Write(data)
		if len(data)&1 == 1 {
			body.WriteByte(0)
		}
	}

	var vp8x [10]byte
	vp8x[0] = 0x12 // alpha + animation bits
	putUint24le(vp8x[4:7], uint32(cw-1))
	putUint24le(vp8x[7:10], uint32(ch-1))
	writeChunk("VP8X", vp8x[:])

	var anim [6]byte
	anim[0], anim[1], anim[2], anim[3] = bg.B, bg.G, bg.R, bg.A
	writeChunk("ANIM", anim[:])

	for _, f := range frames {
		var hdr [16]byte
		putUint24le(hdr[0:3], uint32(f.fx/2))
		putUint24le(hdr[3:6], uint32(f.fy/2))
		putUint24le(hdr[6:9], uint32(f.fw-1))
		putUint24le(hdr[9:12], uint32(f.fh-1))
		putUint24le(hdr[12:15], f.delayMs)
		var flags byte
		if f.disposeToBg {
			flags |= 0x01
		}
		if f.noBlend {
			flags |= 0x02
		}
		hdr[15] = flags

		var framePayload bytes.Buffer
		framePayload.Write(hdr[:])
		framePayload.Write(f.vp8lChunk)
		writeChunk("ANMF", framePayload.Bytes())
	}

	var out bytes.Buffer
	out.WriteString("RIFF")
	var riffSize [4]byte
	binary.LittleEndian.PutUint32(riffSize[:], uint32(4+body.Len()))
	out.Write(riffSize[:])
	out.WriteString("WEBP")
	out.Write(body.Bytes())
	return out.Bytes()
}

func TestIsWebPAndDecodeStatic(t *testing.T) {
	if !IsWebP(staticRedWebP4x4) {
		t.Fatal("IsWebP returned false for valid RIFF WEBP")
	}
	if IsWebP([]byte("GIF89a123456")) {
		t.Fatal("IsWebP returned true for GIF")
	}

	anim, err := DecodeWebPReader(bytes.NewReader(staticRedWebP4x4), 0)
	if err != nil {
		t.Fatalf("DecodeWebPReader(static): %v", err)
	}
	if len(anim.Frames) != 1 || anim.Width != 4 || anim.Height != 4 {
		t.Fatalf("static anim = %dx%d frames=%d", anim.Width, anim.Height, len(anim.Frames))
	}
	r, g, b, a := anim.Frames[0].Image.At(1, 1).RGBA()
	if r>>8 < 200 || g>>8 > 30 || b>>8 > 30 || a>>8 < 250 {
		t.Fatalf("unexpected red pixel: %d %d %d %d", r>>8, g>>8, b>>8, a>>8)
	}
}

func TestDecodeAnimatedWebPCompositingAndSubsampling(t *testing.T) {
	// Frames:
	// 0: 4x4 solid red (delay 5ms -> normalized to DefaultGIFDelay = 100ms), keep on canvas
	// 1: 2x2 50%-alpha green at (0,0) with Over blend (delay 120ms), then disposeToBg=true (transparent)
	// 2: 2x2 50%-alpha green at (2,2) with noBlend=true (Src overwrite), delay 80ms
	// 3: 4x4 solid blue (delay 90ms)
	raw := buildTestAnimWebP(4, 4, color.NRGBA{A: 0}, []testWebPFrame{
		{vp8lChunk: staticRedWebP4x4[12:], fx: 0, fy: 0, fw: 4, fh: 4, delayMs: 5},
		{vp8lChunk: staticTransGreenWebP2x2[12:], fx: 0, fy: 0, fw: 2, fh: 2, delayMs: 120, disposeToBg: true},
		{vp8lChunk: staticTransGreenWebP2x2[12:], fx: 2, fy: 2, fw: 2, fh: 2, delayMs: 80, noBlend: true},
		{vp8lChunk: staticBlueWebP4x4[12:], fx: 0, fy: 0, fw: 4, fh: 4, delayMs: 90},
	})

	p := filepath.Join(t.TempDir(), "sticker.webp")
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	anim, err := DecodeWebP(p, 0)
	if err != nil {
		t.Fatalf("DecodeWebP(animated): %v", err)
	}
	if len(anim.Frames) != 4 || anim.Width != 4 || anim.Height != 4 {
		t.Fatalf("got frames=%d dims=%dx%d", len(anim.Frames), anim.Width, anim.Height)
	}
	if anim.Frames[0].Delay != DefaultGIFDelay || anim.Frames[1].Delay != 120*time.Millisecond || anim.Frames[2].Delay != 80*time.Millisecond {
		t.Fatalf("unexpected delays: %v %v %v", anim.Frames[0].Delay, anim.Frames[1].Delay, anim.Frames[2].Delay)
	}

	// Frame 1 blended 50% green over red -> pixel (0,0) has both R and G > 0.
	r1, g1, _, a1 := anim.Frames[1].Image.At(0, 0).RGBA()
	if r1>>8 < 60 || g1>>8 < 60 || a1>>8 < 200 {
		t.Fatalf("Over blend failed at (0,0): R=%d G=%d A=%d", r1>>8, g1>>8, a1>>8)
	}
	// Frame 1 disposed (0,0) back to transparent; Frame 2 wrote semi-transparent green at (2,2) with Src.
	_, _, _, a2Cleared := anim.Frames[2].Image.At(0, 0).RGBA()
	r2Over, g2Over, _, a2Src := anim.Frames[2].Image.At(2, 2).RGBA()
	if a2Cleared != 0 {
		t.Fatalf("disposeToBg didn't clear (0,0): A=%d", a2Cleared>>8)
	}
	if r2Over != 0 || g2Over == 0 || a2Src>>8 > 160 {
		t.Fatalf("noBlend Src failed at (2,2): R=%d G=%d A=%d", r2Over>>8, g2Over>>8, a2Src>>8)
	}
	// Frame 3 full blue overwrite.
	_, _, b3, _ := anim.Frames[3].Image.At(0, 0).RGBA()
	if b3>>8 < 200 {
		t.Fatalf("frame 3 expected blue at (0,0), got B=%d", b3>>8)
	}

	// Shrink maxSide=2 scales down canvas.
	shrunk, err := DecodeWebPReader(bytes.NewReader(raw), 2)
	if err != nil {
		t.Fatalf("DecodeWebPReader shrink: %v", err)
	}
	if shrunk.Width != 2 || shrunk.Height != 2 {
		t.Fatalf("shrunk dims = %dx%d, want 2x2", shrunk.Width, shrunk.Height)
	}

	// Subsampling caps > MaxGIFFrames cleanly.
	many := make([]testWebPFrame, MaxGIFFrames+30)
	for i := range many {
		many[i] = testWebPFrame{vp8lChunk: staticRedWebP4x4[12:], fw: 4, fh: 4, delayMs: 25}
	}
	sub, err := DecodeWebPReader(bytes.NewReader(buildTestAnimWebP(4, 4, color.NRGBA{}, many)), 0)
	if err != nil {
		t.Fatalf("DecodeWebPReader subsample: %v", err)
	}
	if len(sub.Frames) != MaxGIFFrames {
		t.Fatalf("subsampled frames = %d, want %d", len(sub.Frames), MaxGIFFrames)
	}
}
