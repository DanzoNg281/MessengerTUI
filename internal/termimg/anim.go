package termimg

import (
	"errors"
	"fmt"
	"image"
	"image/gif"
	"io"
	"os"
	"time"

	"golang.org/x/image/draw"
)

const (
	// MaxGIFFrames caps the number of decoded frames kept for an animated GIF.
	// Longer animations are subsampled evenly while preserving total duration.
	MaxGIFFrames = 120

	// MinGIFDelay is the shortest frame delay kept as-is. Delays below this
	// threshold (including 0) are normalized to DefaultGIFDelay, matching
	// browser GIF playback.
	MinGIFDelay = 20 * time.Millisecond

	// DefaultGIFDelay is used when a GIF frame specifies a delay below MinGIFDelay.
	DefaultGIFDelay = 100 * time.Millisecond

	// MaxDecodeDimension caps image width and height before allocating pixel buffers.
	MaxDecodeDimension = 16384

	// MaxDecodePixels caps total pixels (W * H) per image before allocating buffers.
	MaxDecodePixels = 32_000_000
)

// CheckImageConfig rejects invalid or excessively large image dimensions before
// allocating decoded pixel buffers (decompression-bomb defense).
func CheckImageConfig(w, h int) error {
	if w <= 0 || h <= 0 {
		return fmt.Errorf("invalid image dimensions %dx%d", w, h)
	}
	if w > MaxDecodeDimension || h > MaxDecodeDimension || int64(w)*int64(h) > MaxDecodePixels {
		return fmt.Errorf("image dimensions %dx%d exceed safe decode limit (%d px max, %d px per side)", w, h, MaxDecodePixels, MaxDecodeDimension)
	}
	return nil
}

// Frame is one fully composited frame of an animated image.
type Frame struct {
	Image image.Image
	Delay time.Duration
}

// AnimatedImage holds the composited frames and pixel dimensions of a decoded GIF.
type AnimatedImage struct {
	Frames     []Frame
	Width      int
	Height     int
	OrigWidth  int
	OrigHeight int
}

// DecodeGIF opens path and decodes up to MaxGIFFrames frames of a GIF image,
// compositing disposal methods onto a full RGBA canvas and optionally
// shrinking frames so neither side exceeds maxSide (when maxSide > 0).
func DecodeGIF(path string, maxSide int) (*AnimatedImage, error) {
	return DecodeGIFWithLimit(path, maxSide, MaxGIFFrames)
}

// DecodeGIFWithLimit opens path and decodes up to maxFrames frames (or
// MaxGIFFrames when maxFrames <= 0), shrinking frames when maxSide > 0.
func DecodeGIFWithLimit(path string, maxSide, maxFrames int) (*AnimatedImage, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cfg, err := gif.DecodeConfig(f)
	if err != nil {
		return nil, fmt.Errorf("decode gif: %w", err)
	}
	if err := CheckImageConfig(cfg.Width, cfg.Height); err != nil {
		return nil, fmt.Errorf("decode gif: %w", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return DecodeGIFReaderWithLimit(f, maxSide, maxFrames)
}

// DecodeGIFReader decodes a GIF stream from r up to MaxGIFFrames frames.
func DecodeGIFReader(r io.Reader, maxSide int) (*AnimatedImage, error) {
	return DecodeGIFReaderWithLimit(r, maxSide, MaxGIFFrames)
}

// DecodeGIFReaderWithLimit decodes a GIF stream from r, compositing all
// disposal methods onto a full RGBA canvas, normalizing frame delays,
// subsampling frames above maxFrames while preserving total duration, and
// shrinking frames when maxSide > 0.
func DecodeGIFReaderWithLimit(r io.Reader, maxSide, maxFrames int) (*AnimatedImage, error) {
	if r == nil {
		return nil, errors.New("decode gif: nil reader")
	}
	if maxFrames <= 0 {
		maxFrames = MaxGIFFrames
	}
	if rs, ok := r.(io.ReadSeeker); ok {
		cfg, err := gif.DecodeConfig(r)
		if err != nil {
			return nil, fmt.Errorf("decode gif: %w", err)
		}
		if err := CheckImageConfig(cfg.Width, cfg.Height); err != nil {
			return nil, fmt.Errorf("decode gif: %w", err)
		}
		if _, err := rs.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
	}
	g, err := gif.DecodeAll(r)
	if err != nil {
		return nil, fmt.Errorf("decode gif: %w", err)
	}
	if len(g.Image) == 0 {
		return nil, errors.New("decode gif: image has no frames")
	}

	w, h := g.Config.Width, g.Config.Height
	if w <= 0 || h <= 0 {
		for _, img := range g.Image {
			b := img.Bounds()
			if b.Max.X > w {
				w = b.Max.X
			}
			if b.Max.Y > h {
				h = b.Max.Y
			}
		}
	}
	if err := CheckImageConfig(w, h); err != nil {
		return nil, fmt.Errorf("decode gif: %w", err)
	}

	n := len(g.Image)
	delays := make([]time.Duration, n)
	for i := 0; i < n; i++ {
		var d time.Duration
		if i < len(g.Delay) {
			d = time.Duration(g.Delay[i]) * 10 * time.Millisecond
		}
		if d < MinGIFDelay {
			d = DefaultGIFDelay
		}
		delays[i] = d
	}

	// Build the list of kept source frame indices and their merged durations.
	keepCount := n
	if keepCount > maxFrames {
		keepCount = maxFrames
	}
	keepIdx := make([]int, keepCount)
	keepDelay := make([]time.Duration, keepCount)
	if keepCount == n {
		for i := 0; i < n; i++ {
			keepIdx[i] = i
			keepDelay[i] = delays[i]
		}
	} else {
		for j := 0; j < keepCount; j++ {
			start := j * n / keepCount
			end := (j + 1) * n / keepCount
			keepIdx[j] = start
			var sum time.Duration
			for k := start; k < end; k++ {
				sum += delays[k]
			}
			keepDelay[j] = sum
		}
	}
	lastKept := keepIdx[keepCount-1]

	canvasRect := image.Rect(0, 0, w, h)
	canvas := image.NewRGBA(canvasRect)
	var prevPix []byte

	frames := make([]Frame, 0, keepCount)
	nextKeep := 0
	for i := 0; i <= lastKept; i++ {
		src := g.Image[i]
		var disp byte
		if i < len(g.Disposal) {
			disp = g.Disposal[i]
		}
		if disp == gif.DisposalPrevious {
			if prevPix == nil {
				prevPix = make([]byte, len(canvas.Pix))
			}
			copy(prevPix, canvas.Pix)
		}

		draw.Draw(canvas, src.Bounds(), src, src.Bounds().Min, draw.Over)

		if nextKeep < keepCount && i == keepIdx[nextKeep] {
			var snap image.Image
			if maxSide > 0 && (w > maxSide || h > maxSide) {
				snap = Shrink(canvas, maxSide)
			} else {
				cp := image.NewRGBA(canvasRect)
				copy(cp.Pix, canvas.Pix)
				snap = cp
			}
			frames = append(frames, Frame{
				Image: snap,
				Delay: keepDelay[nextKeep],
			})
			nextKeep++
		}

		switch disp {
		case gif.DisposalBackground:
			draw.Draw(canvas, src.Bounds(), image.Transparent, image.Point{}, draw.Src)
		case gif.DisposalPrevious:
			copy(canvas.Pix, prevPix)
		}
	}

	outBounds := frames[0].Image.Bounds()
	return &AnimatedImage{
		Frames:     frames,
		Width:      outBounds.Dx(),
		Height:     outBounds.Dy(),
		OrigWidth:  w,
		OrigHeight: h,
	}, nil
}
