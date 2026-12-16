package termimg

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"os"
	"time"

	"golang.org/x/image/draw"
	"golang.org/x/image/riff"
	"golang.org/x/image/webp"
)

const (
	maxWebPSize        = 100 << 20
	maxWebPInputFrames = 2000
)

var (
	fccVP8X = riff.FourCC{'V', 'P', '8', 'X'}
	fccANIM = riff.FourCC{'A', 'N', 'I', 'M'}
	fccANMF = riff.FourCC{'A', 'N', 'M', 'F'}
	fccALPH = riff.FourCC{'A', 'L', 'P', 'H'}
	fccVP8  = riff.FourCC{'V', 'P', '8', ' '}
	fccVP8L = riff.FourCC{'V', 'P', '8', 'L'}
	fccWEBP = riff.FourCC{'W', 'E', 'B', 'P'}
)

// IsWebP reports whether header starts with a RIFF WEBP container signature.
func IsWebP(header []byte) bool {
	return len(header) >= 12 && string(header[:4]) == "RIFF" && string(header[8:12]) == "WEBP"
}

func uint24le(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16
}

func putUint24le(b []byte, v uint32) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
}

// DecodeWebP opens path and decodes static or animated WebP images. Animated
// frames are composited onto a full RGBA canvas, subsampled above MaxGIFFrames
// while preserving total duration, and shrunk if maxSide > 0.
func DecodeWebP(path string, maxSide int) (*AnimatedImage, error) {
	return DecodeWebPWithLimits(path, maxSide, maxSide, MaxGIFFrames)
}

// DecodeWebPWithLimit opens path and decodes static or animated WebP images
// capped to maxSide and maxFrames frames.
func DecodeWebPWithLimit(path string, maxSide, maxFrames int) (*AnimatedImage, error) {
	return DecodeWebPWithLimits(path, maxSide, maxSide, maxFrames)
}

// DecodeWebPWithLimits opens path and decodes static WebPs capped to
// maxStaticSide or animated WebPs capped to maxAnimSide and maxFrames frames.
func DecodeWebPWithLimits(path string, maxStaticSide, maxAnimSide, maxFrames int) (*AnimatedImage, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return DecodeWebPReaderWithLimits(f, maxStaticSide, maxAnimSide, maxFrames)
}

// DecodeWebPReader decodes a static or animated WebP stream from r.
func DecodeWebPReader(r io.Reader, maxSide int) (*AnimatedImage, error) {
	return DecodeWebPReaderWithLimits(r, maxSide, maxSide, MaxGIFFrames)
}

// DecodeWebPReaderWithLimit decodes a static or animated WebP stream from r,
// validating dimensions before canvas allocation and subsampling frames.
func DecodeWebPReaderWithLimit(r io.Reader, maxSide, maxFrames int) (*AnimatedImage, error) {
	return DecodeWebPReaderWithLimits(r, maxSide, maxSide, maxFrames)
}

// DecodeWebPReaderWithLimits streams animated WebP frames in two passes so only
// one full-size frame and the compositing canvas live in memory at a time.
func DecodeWebPReaderWithLimits(r io.Reader, maxStaticSide, maxAnimSide, maxFrames int) (*AnimatedImage, error) {
	if r == nil {
		return nil, errors.New("decode webp: nil reader")
	}
	data, err := io.ReadAll(io.LimitReader(r, maxWebPSize+1))
	if err != nil {
		return nil, fmt.Errorf("decode webp: %w", err)
	}
	if len(data) > maxWebPSize {
		return nil, errors.New("decode webp: image too large")
	}
	if !IsWebP(data) {
		return nil, errors.New("decode webp: invalid RIFF WEBP header")
	}
	if maxFrames <= 0 {
		maxFrames = MaxGIFFrames
	}

	formType, rr, err := riff.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode webp: %w", err)
	}
	if formType != fccWEBP {
		return nil, errors.New("decode webp: not a WEBP form")
	}

	type rawFrame struct {
		rect        image.Rectangle
		fw, fh      int
		sub         []byte
		delay       time.Duration
		disposeToBg bool
		noBlend     bool
	}

	var (
		canvasW, canvasH int
		bgColor          color.Color = color.RGBA{}
		rawFrames        []rawFrame
	)

	for {
		chunkID, chunkLen, chunkData, err := rr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("decode webp: %w", err)
		}
		if uint64(chunkLen) > uint64(len(data)) {
			return nil, errors.New("decode webp: invalid chunk length")
		}
		switch chunkID {
		case fccVP8X:
			if chunkLen >= 10 {
				var buf [10]byte
				if _, err := io.ReadFull(chunkData, buf[:]); err != nil {
					return nil, fmt.Errorf("decode webp vp8x: %w", err)
				}
				canvasW = int(uint24le(buf[4:7])) + 1
				canvasH = int(uint24le(buf[7:10])) + 1
				if err := CheckImageConfig(canvasW, canvasH); err != nil {
					return nil, fmt.Errorf("decode webp: %w", err)
				}
			}
		case fccANIM:
			if chunkLen >= 6 {
				var buf [6]byte
				if _, err := io.ReadFull(chunkData, buf[:]); err != nil {
					return nil, fmt.Errorf("decode webp anim: %w", err)
				}
				if buf[3] == 0 {
					bgColor = color.RGBA{}
				} else {
					bgColor = color.NRGBA{B: buf[0], G: buf[1], R: buf[2], A: buf[3]}
				}
			}
		case fccANMF:
			if chunkLen < 16 {
				return nil, errors.New("decode webp: truncated ANMF chunk")
			}
			if len(rawFrames) >= maxWebPInputFrames {
				return nil, errors.New("decode webp: too many frames")
			}
			payload := make([]byte, chunkLen)
			if _, err := io.ReadFull(chunkData, payload); err != nil {
				return nil, fmt.Errorf("decode webp anmf: %w", err)
			}
			fx := int(uint24le(payload[0:3])) * 2
			fy := int(uint24le(payload[3:6])) * 2
			fw := int(uint24le(payload[6:9])) + 1
			fh := int(uint24le(payload[9:12])) + 1
			if err := CheckImageConfig(fw, fh); err != nil {
				return nil, fmt.Errorf("decode webp frame: %w", err)
			}
			dur := time.Duration(uint24le(payload[12:15])) * time.Millisecond
			flags := payload[15]
			disposeToBg := (flags & 0x01) != 0
			noBlend := (flags & 0x02) != 0

			if fx+fw > canvasW {
				canvasW = fx + fw
			}
			if fy+fh > canvasH {
				canvasH = fy + fh
			}
			if err := CheckImageConfig(canvasW, canvasH); err != nil {
				return nil, fmt.Errorf("decode webp: %w", err)
			}
			rawFrames = append(rawFrames, rawFrame{
				rect:        image.Rect(fx, fy, fx+fw, fy+fh),
				fw:          fw,
				fh:          fh,
				sub:         payload[16:],
				delay:       dur,
				disposeToBg: disposeToBg,
				noBlend:     noBlend,
			})
		}
	}

	// Static WebP (no animation frames).
	if len(rawFrames) == 0 {
		cfg, err := webp.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("decode webp: %w", err)
		}
		if err := CheckImageConfig(cfg.Width, cfg.Height); err != nil {
			return nil, fmt.Errorf("decode webp: %w", err)
		}
		img, err := webp.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("decode webp: %w", err)
		}
		origW, origH := cfg.Width, cfg.Height
		if origW <= 0 || origH <= 0 {
			ob := img.Bounds()
			origW, origH = ob.Dx(), ob.Dy()
		}
		if maxStaticSide > 0 {
			img = Shrink(img, maxStaticSide)
		}
		b := img.Bounds()
		return &AnimatedImage{
			Frames:     []Frame{{Image: img, Delay: DefaultGIFDelay}},
			Width:      b.Dx(),
			Height:     b.Dy(),
			OrigWidth:  origW,
			OrigHeight: origH,
		}, nil
	}

	if err := CheckImageConfig(canvasW, canvasH); err != nil {
		return nil, fmt.Errorf("decode webp: %w", err)
	}

	n := len(rawFrames)
	delays := make([]time.Duration, n)
	for i, rf := range rawFrames {
		d := rf.delay
		if d < MinGIFDelay {
			d = DefaultGIFDelay
		}
		delays[i] = d
	}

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

	canvasRect := image.Rect(0, 0, canvasW, canvasH)
	canvas := image.NewRGBA(canvasRect)
	frames := make([]Frame, 0, keepCount)
	nextKeep := 0

	for i := 0; i <= lastKept; i++ {
		rf := rawFrames[i]
		frameImg, err := decodeANMFFrame(rf.sub, rf.fw, rf.fh)
		rawFrames[i].sub = nil
		if err != nil {
			return nil, err
		}
		op := draw.Over
		if rf.noBlend {
			op = draw.Src
		}
		draw.Draw(canvas, rf.rect, frameImg, frameImg.Bounds().Min, op)

		if nextKeep < keepCount && i == keepIdx[nextKeep] {
			var snap image.Image
			if maxAnimSide > 0 && (canvasW > maxAnimSide || canvasH > maxAnimSide) {
				snap = Shrink(canvas, maxAnimSide)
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

		if rf.disposeToBg {
			draw.Draw(canvas, rf.rect, &image.Uniform{C: bgColor}, image.Point{}, draw.Src)
		}
	}

	outW, outH := canvasW, canvasH
	if len(frames) > 0 {
		b := frames[0].Image.Bounds()
		outW, outH = b.Dx(), b.Dy()
	}
	return &AnimatedImage{
		Frames:     frames,
		Width:      outW,
		Height:     outH,
		OrigWidth:  canvasW,
		OrigHeight: canvasH,
	}, nil
}

func decodeANMFFrame(sub []byte, fw, fh int) (image.Image, error) {
	var (
		alphData []byte
		imgID    riff.FourCC
		imgData  []byte
	)
	off := 0
	for off+8 <= len(sub) {
		id := riff.FourCC{sub[off], sub[off+1], sub[off+2], sub[off+3]}
		sz := int(binary.LittleEndian.Uint32(sub[off+4 : off+8]))
		off += 8
		if sz < 0 || sz > len(sub)-off {
			return nil, errors.New("decode webp: invalid ANMF sub-chunk length")
		}
		chunk := sub[off : off+sz]
		off += sz
		if sz&1 == 1 && off < len(sub) {
			off++
		}
		switch id {
		case fccALPH:
			alphData = chunk
		case fccVP8, fccVP8L:
			imgID = id
			imgData = chunk
		}
	}
	if len(imgData) == 0 {
		return nil, errors.New("decode webp: ANMF frame missing VP8/VP8L bitstream")
	}

	var body bytes.Buffer
	writeChunk := func(id riff.FourCC, data []byte) {
		body.Write(id[:])
		var sz [4]byte
		binary.LittleEndian.PutUint32(sz[:], uint32(len(data)))
		body.Write(sz[:])
		body.Write(data)
		if len(data)&1 == 1 {
			body.WriteByte(0)
		}
	}

	if len(alphData) > 0 && imgID == fccVP8 {
		var vp8x [10]byte
		vp8x[0] = 0x10 // alpha bit
		putUint24le(vp8x[4:7], uint32(max(fw-1, 0)))
		putUint24le(vp8x[7:10], uint32(max(fh-1, 0)))
		writeChunk(fccVP8X, vp8x[:])
		writeChunk(fccALPH, alphData)
		writeChunk(fccVP8, imgData)
	} else {
		writeChunk(imgID, imgData)
	}

	var doc bytes.Buffer
	doc.WriteString("RIFF")
	var riffSize [4]byte
	binary.LittleEndian.PutUint32(riffSize[:], uint32(4+body.Len()))
	doc.Write(riffSize[:])
	doc.WriteString("WEBP")
	doc.Write(body.Bytes())

	rawDoc := doc.Bytes()
	cfg, err := webp.DecodeConfig(bytes.NewReader(rawDoc))
	if err != nil {
		return nil, fmt.Errorf("decode webp frame config: %w", err)
	}
	if err := CheckImageConfig(cfg.Width, cfg.Height); err != nil {
		return nil, fmt.Errorf("decode webp frame: %w", err)
	}
	if cfg.Width > fw || cfg.Height > fh {
		return nil, fmt.Errorf("decode webp frame: bitstream %dx%d exceeds ANMF %dx%d", cfg.Width, cfg.Height, fw, fh)
	}

	img, err := webp.Decode(bytes.NewReader(rawDoc))
	if err != nil {
		return nil, fmt.Errorf("decode webp frame: %w", err)
	}
	return img, nil
}
