// Package termimg draws images in a terminal with the kitty graphics
// protocol, sixel, or Unicode half blocks, and detects which one the
// terminal supports.
package termimg

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/image/draw"
	"golang.org/x/term"
)

// Mode is how images are drawn.
type Mode int

const (
	ModeBlocks Mode = iota // Unicode ▀ half blocks with truecolor (works everywhere)
	ModeKitty              // kitty graphics protocol (kitty, Konsole, WezTerm, Ghostty)
	ModeSixel              // sixel (foot, xterm -ti 340, VS Code, Windows Terminal)
	ModeOff                // text placeholders only
)

func (m Mode) String() string {
	return [...]string{"half-blocks", "kitty", "sixel", "off"}[m]
}

// ParseMode parses "kitty", "sixel", "blocks" or "off".
func ParseMode(s string) (Mode, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "kitty":
		return ModeKitty, true
	case "sixel":
		return ModeSixel, true
	case "blocks", "halfblocks", "half-blocks", "text":
		return ModeBlocks, true
	case "off", "none":
		return ModeOff, true
	}
	return ModeBlocks, false
}

// Caps is what Detect found.
type Caps struct {
	Mode  Mode
	CellW int // pixels per cell, when the terminal reports it
	CellH int
}

// Detect queries the terminal on /dev/tty. override ("kitty", "sixel",
// "blocks", "off") skips detection. Inside tmux/screen, which don't pass
// graphics through reliably, it falls back to half blocks.
func Detect(override string) Caps {
	caps := Caps{Mode: ModeBlocks, CellW: 8, CellH: 16}
	if m, ok := ParseMode(override); ok && override != "" {
		caps.Mode = m
		if m == ModeBlocks || m == ModeOff {
			return caps
		}
	}
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return caps
	}
	defer tty.Close()
	old, err := term.MakeRaw(int(tty.Fd()))
	if err != nil {
		return caps
	}
	defer term.Restore(int(tty.Fd()), old)

	// kitty query, cell size in pixels, then primary device attributes
	// (every terminal answers DA1, so it marks the end of the replies).
	_, _ = tty.WriteString("\x1b_Gi=31,s=1,v=1,a=q,t=d,f=24;AAAA\x1b\\\x1b[16t\x1b[c")
	resp := readUntilDA1(tty, 400*time.Millisecond)
	kitty, sixel, cw, ch := ParseReplies(resp)
	if cw > 0 && ch > 0 {
		caps.CellW, caps.CellH = cw, ch
	}
	if override != "" {
		return caps
	}
	if os.Getenv("TMUX") != "" || strings.HasPrefix(os.Getenv("TERM"), "screen") {
		return caps
	}
	switch {
	case kitty:
		caps.Mode = ModeKitty
	case sixel:
		caps.Mode = ModeSixel
	}
	return caps
}

func readUntilDA1(f *os.File, timeout time.Duration) string {
	type chunk struct {
		b   []byte
		err error
	}
	ch := make(chan chunk, 16)
	go func() {
		buf := make([]byte, 256)
		for {
			n, err := f.Read(buf)
			ch <- chunk{append([]byte(nil), buf[:n]...), err}
			if err != nil {
				return
			}
		}
	}()
	var out bytes.Buffer
	deadline := time.After(timeout)
	for {
		select {
		case c := <-ch:
			out.Write(c.b)
			if c.err != nil || hasDA1(out.String()) {
				return out.String()
			}
		case <-deadline:
			return out.String()
		}
	}
}

func hasDA1(s string) bool {
	i := strings.Index(s, "\x1b[?")
	return i >= 0 && strings.IndexByte(s[i:], 'c') > 0
}

// ParseReplies reads terminal replies to Detect's queries.
func ParseReplies(s string) (kitty, sixel bool, cellW, cellH int) {
	kitty = strings.Contains(s, "\x1b_Gi=31;OK")
	if i := strings.Index(s, "\x1b[?"); i >= 0 {
		if j := strings.IndexByte(s[i:], 'c'); j > 0 {
			for _, attr := range strings.Split(s[i+3:i+j], ";") {
				if attr == "4" {
					sixel = true
				}
			}
		}
	}
	if i := strings.Index(s, "\x1b[6;"); i >= 0 {
		if j := strings.IndexByte(s[i:], 't'); j > 0 {
			parts := strings.Split(s[i+4:i+j], ";")
			if len(parts) == 2 {
				cellH, _ = strconv.Atoi(parts[0])
				cellW, _ = strconv.Atoi(parts[1])
			}
		}
	}
	return
}

// Fit returns the cell size (cols x rows) for an image of w x h pixels that
// fits in maxCols x maxRows, keeping the aspect ratio for cells of
// cellW x cellH pixels. Unknown sizes are treated as square.
func Fit(w, h, maxCols, maxRows, cellW, cellH int) (cols, rows int) {
	if w <= 0 || h <= 0 {
		w, h = 1, 1
	}
	if cellW <= 0 || cellH <= 0 {
		cellW, cellH = 8, 16
	}
	rows = maxRows
	cols = int(float64(rows*cellH) * float64(w) / float64(h) / float64(cellW))
	if cols > maxCols {
		cols = maxCols
		rows = int(float64(cols*cellW) * float64(h) / float64(w) / float64(cellH))
	}
	return max(cols, 1), max(rows, 1)
}

// Scale resizes img to exactly w x h pixels.
func Scale(img image.Image, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, max(w, 1), max(h, 1)))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, img.Bounds(), draw.Over, nil)
	return dst
}

// ScaleRect crops img to sr (intersected with img.Bounds()) and resizes it to
// exactly w x h pixels.
func ScaleRect(img image.Image, sr image.Rectangle, w, h int) *image.RGBA {
	b := img.Bounds()
	src := sr.Intersect(b)
	if src.Empty() {
		src = b
	}
	dst := image.NewRGBA(image.Rect(0, 0, max(w, 1), max(h, 1)))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, src, draw.Over, nil)
	return dst
}

// CropRect computes the pixel source rectangle (x, y, w, h) relative to a
// zero-origin imgW x imgH image when showing visRows rows starting at cropTop
// out of fullRows total cell rows.
func CropRect(imgW, imgH, cropTop, visRows, fullRows int) (x, y, w, h int) {
	if imgW <= 0 || imgH <= 0 || visRows <= 0 || fullRows <= 0 {
		return 0, 0, 0, 0
	}
	if cropTop <= 0 && visRows >= fullRows {
		return 0, 0, imgW, imgH
	}
	cropTop = min(max(cropTop, 0), fullRows-1)
	visRows = min(visRows, fullRows-cropTop)
	y0 := (cropTop*imgH + fullRows/2) / fullRows
	y1 := ((cropTop+visRows)*imgH + fullRows/2) / fullRows
	y0 = min(max(y0, 0), imgH-1)
	y1 = min(max(y1, y0+1), imgH)
	return 0, y0, imgW, y1 - y0
}

// Shrink scales img down so neither side exceeds maxSide.
func Shrink(img image.Image, maxSide int) image.Image {
	b := img.Bounds()
	if b.Dx() <= maxSide && b.Dy() <= maxSide {
		return img
	}
	w, h := maxSide, b.Dy()*maxSide/b.Dx()
	if b.Dy() > b.Dx() {
		w, h = b.Dx()*maxSide/b.Dy(), maxSide
	}
	return Scale(img, w, h)
}

// HalfBlocks renders img into rows lines of cols cells using "▀" with the
// top pixel as foreground and the bottom pixel as background.
func HalfBlocks(img image.Image, cols, rows int) []string {
	if cols <= 0 || rows <= 0 {
		return nil
	}
	small := Scale(img, cols, rows*2)
	lines := make([]string, rows)
	buf := make([]byte, 0, cols*41+4)
	for y := 0; y < rows; y++ {
		buf = buf[:0]
		for x := 0; x < cols; x++ {
			t := over(small.RGBAAt(x, 2*y))
			u := over(small.RGBAAt(x, 2*y+1))
			buf = append(buf, "\x1b[38;2;"...)
			buf = strconv.AppendUint(buf, uint64(t.R), 10)
			buf = append(buf, ';')
			buf = strconv.AppendUint(buf, uint64(t.G), 10)
			buf = append(buf, ';')
			buf = strconv.AppendUint(buf, uint64(t.B), 10)
			buf = append(buf, "m\x1b[48;2;"...)
			buf = strconv.AppendUint(buf, uint64(u.R), 10)
			buf = append(buf, ';')
			buf = strconv.AppendUint(buf, uint64(u.G), 10)
			buf = append(buf, ';')
			buf = strconv.AppendUint(buf, uint64(u.B), 10)
			buf = append(buf, "m▀"...)
		}
		buf = append(buf, "\x1b[0m"...)
		lines[y] = string(buf)
	}
	return lines
}

// HalfBlocksRGB renders a raw RGB24 buffer (w x h, 3 bytes per pixel) directly
// into rows lines of cols ANSI half-block cells without allocating an
// intermediate image.RGBA. Downscaling uses box averaging and upscaling uses
// nearest sampling. Returns nil if the dimensions are non-positive or rgb is
// shorter than w*h*3 bytes.
func HalfBlocksRGB(rgb []byte, w, h, cols, rows int) []string {
	if cols <= 0 || rows <= 0 || rows > math.MaxInt/2 || w <= 0 || h <= 0 {
		return nil
	}
	if int64(w) > math.MaxInt64/3/int64(h) || int64(len(rgb)) < int64(w)*int64(h)*3 {
		return nil
	}
	dstH := rows * 2
	lines := make([]string, rows)
	// Each cell is at most "\x1b[38;2;255;255;255m\x1b[48;2;255;255;255m▀" (41 bytes) plus "\x1b[0m".
	buf := make([]byte, 0, cols*41+4)
	for y := 0; y < rows; y++ {
		buf = buf[:0]
		topY := 2 * y
		botY := topY + 1
		for x := 0; x < cols; x++ {
			tr, tg, tb := sampleRGB(rgb, w, h, x, topY, cols, dstH)
			ur, ug, ub := sampleRGB(rgb, w, h, x, botY, cols, dstH)
			buf = append(buf, "\x1b[38;2;"...)
			buf = strconv.AppendUint(buf, uint64(tr), 10)
			buf = append(buf, ';')
			buf = strconv.AppendUint(buf, uint64(tg), 10)
			buf = append(buf, ';')
			buf = strconv.AppendUint(buf, uint64(tb), 10)
			buf = append(buf, "m\x1b[48;2;"...)
			buf = strconv.AppendUint(buf, uint64(ur), 10)
			buf = append(buf, ';')
			buf = strconv.AppendUint(buf, uint64(ug), 10)
			buf = append(buf, ';')
			buf = strconv.AppendUint(buf, uint64(ub), 10)
			buf = append(buf, "m▀"...)
		}
		buf = append(buf, "\x1b[0m"...)
		lines[y] = string(buf)
	}
	return lines
}

func sampleRGB(rgb []byte, srcW, srcH, dx, dy, dstW, dstH int) (r, g, b uint8) {
	if srcW == dstW && srcH == dstH {
		off := (dy*srcW + dx) * 3
		return rgb[off], rgb[off+1], rgb[off+2]
	}
	x0 := int(int64(dx) * int64(srcW) / int64(dstW))
	x1 := int(int64(dx+1) * int64(srcW) / int64(dstW))
	if x1 <= x0 {
		x1 = x0 + 1
	}
	if x1 > srcW {
		x1 = srcW
	}
	y0 := int(int64(dy) * int64(srcH) / int64(dstH))
	y1 := int(int64(dy+1) * int64(srcH) / int64(dstH))
	if y1 <= y0 {
		y1 = y0 + 1
	}
	if y1 > srcH {
		y1 = srcH
	}
	if x1-x0 == 1 && y1-y0 == 1 {
		off := (y0*srcW + x0) * 3
		return rgb[off], rgb[off+1], rgb[off+2]
	}
	var sr, sg, sb uint64
	count := uint64((x1 - x0) * (y1 - y0))
	for sy := y0; sy < y1; sy++ {
		rowOff := sy * srcW * 3
		for sx := x0; sx < x1; sx++ {
			off := rowOff + sx*3
			sr += uint64(rgb[off])
			sg += uint64(rgb[off+1])
			sb += uint64(rgb[off+2])
		}
	}
	half := count / 2
	return uint8((sr + half) / count), uint8((sg + half) / count), uint8((sb + half) / count)
}

// RGBToImage converts a raw RGB24 buffer (w x h, 3 bytes per pixel) into an
// opaque *image.RGBA. Returns nil if w/h are non-positive or rgb is shorter
// than w*h*3 bytes.
func RGBToImage(rgb []byte, w, h int) *image.RGBA {
	if w <= 0 || h <= 0 || int64(w) > math.MaxInt64/4/int64(h) || int64(len(rgb)) < int64(w)*int64(h)*3 {
		return nil
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	pix := img.Pix
	for si, di := 0, 0; di < len(pix); si, di = si+3, di+4 {
		pix[di] = rgb[si]
		pix[di+1] = rgb[si+1]
		pix[di+2] = rgb[si+2]
		pix[di+3] = 255
	}
	return img
}

// over flattens transparency onto a neutral grey so stickers look right on
// dark and light terminals.
func over(c color.RGBA) color.RGBA {
	if c.A == 255 {
		return c
	}
	const bg = 128
	a := int(c.A)
	return color.RGBA{
		R: uint8((int(c.R)*255 + bg*(255-a)) / 255),
		G: uint8((int(c.G)*255 + bg*(255-a)) / 255),
		B: uint8((int(c.B)*255 + bg*(255-a)) / 255),
		A: 255,
	}
}

// --- kitty graphics protocol ---

// KittyTransmitPNG uploads already-encoded PNG bytes under id without displaying it.
func KittyTransmitPNG(id uint32, pngData []byte) string {
	data := base64.StdEncoding.EncodeToString(pngData)
	var b strings.Builder
	const chunk = 4096
	b.Grow(len(data) + (len(data)/chunk+1)*24 + 32)
	for i := 0; i < len(data); i += chunk {
		end := min(i+chunk, len(data))
		more := 1
		if end == len(data) {
			more = 0
		}
		if i == 0 {
			fmt.Fprintf(&b, "\x1b_Ga=t,f=100,t=d,i=%d,q=2,m=%d;%s\x1b\\", id, more, data[i:end])
		} else {
			fmt.Fprintf(&b, "\x1b_Gm=%d,q=2;%s\x1b\\", more, data[i:end])
		}
	}
	return b.String()
}

// KittyTransmit uploads img as PNG under id without displaying it.
func KittyTransmit(id uint32, img image.Image) (string, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return "", err
	}
	return KittyTransmitPNG(id, buf.Bytes()), nil
}

// KittyTransmitRGB transmits a raw RGB24 frame (w x h, 3 bytes per pixel) and
// displays it atomically at 1-based screen row/col scaled to cols x rows cells
// without moving the cursor. Reusing id and placementID updates the displayed
// frame in place without flicker or PNG encoding overhead.
func KittyTransmitRGB(id, placementID uint32, w, h int, rgb []byte, row, col, cols, rows int) (string, error) {
	if w <= 0 || h <= 0 {
		return "", fmt.Errorf("kitty rgb: invalid dimensions %dx%d", w, h)
	}
	if int64(w) > math.MaxInt64/3/int64(h) {
		return "", fmt.Errorf("kitty rgb: dimensions %dx%d overflow", w, h)
	}
	want := int64(w) * int64(h) * 3
	if int64(len(rgb)) != want {
		return "", fmt.Errorf("kitty rgb: invalid buffer size %d for %dx%d (want %d)", len(rgb), w, h, want)
	}
	if row <= 0 || col <= 0 || cols <= 0 || rows <= 0 {
		return "", fmt.Errorf("kitty rgb: invalid placement row=%d col=%d cols=%d rows=%d", row, col, cols, rows)
	}

	data := base64.StdEncoding.EncodeToString(rgb)
	const chunk = 4096
	var b strings.Builder
	b.Grow(len(data) + (len(data)/chunk+1)*24 + 96)
	fmt.Fprintf(&b, "\x1b7\x1b[%d;%dH", row, col)
	for i := 0; i < len(data); i += chunk {
		end := min(i+chunk, len(data))
		more := 1
		if end == len(data) {
			more = 0
		}
		if i == 0 {
			if placementID > 0 {
				fmt.Fprintf(&b, "\x1b_Ga=T,f=24,s=%d,v=%d,t=d,i=%d,p=%d,c=%d,r=%d,C=1,q=2,m=%d;%s\x1b\\",
					w, h, id, placementID, cols, rows, more, data[i:end])
			} else {
				fmt.Fprintf(&b, "\x1b_Ga=T,f=24,s=%d,v=%d,t=d,i=%d,c=%d,r=%d,C=1,q=2,m=%d;%s\x1b\\",
					w, h, id, cols, rows, more, data[i:end])
			}
		} else {
			fmt.Fprintf(&b, "\x1b_Gm=%d,q=2;%s\x1b\\", more, data[i:end])
		}
	}
	b.WriteString("\x1b8")
	return b.String(), nil
}

// KittyPlace shows image id at 1-based screen row/col scaled to cols x rows
// cells, without moving the cursor. placementID distinguishes multiple
// placements of the same image on screen (0 omits p= for an anonymous placement).
func KittyPlace(id, placementID uint32, row, col, cols, rows int) string {
	if placementID > 0 {
		return fmt.Sprintf("\x1b7\x1b[%d;%dH\x1b_Ga=p,i=%d,p=%d,c=%d,r=%d,C=1,q=2\x1b\\\x1b8", row, col, id, placementID, cols, rows)
	}
	return fmt.Sprintf("\x1b7\x1b[%d;%dH\x1b_Ga=p,i=%d,c=%d,r=%d,C=1,q=2\x1b\\\x1b8", row, col, id, cols, rows)
}

// KittyPlaceCrop shows the source pixel rectangle (srcX, srcY, srcW, srcH) of
// image id at 1-based screen row/col scaled to cols x rows cells, without moving
// the cursor. When all source rectangle parameters are non-positive, it delegates
// to KittyPlace.
func KittyPlaceCrop(id, placementID uint32, row, col, cols, rows, srcX, srcY, srcW, srcH int) string {
	if srcX <= 0 && srcY <= 0 && srcW <= 0 && srcH <= 0 {
		return KittyPlace(id, placementID, row, col, cols, rows)
	}
	if placementID > 0 {
		return fmt.Sprintf("\x1b7\x1b[%d;%dH\x1b_Ga=p,i=%d,p=%d,x=%d,y=%d,w=%d,h=%d,c=%d,r=%d,C=1,q=2\x1b\\\x1b8",
			row, col, id, placementID, srcX, srcY, srcW, srcH, cols, rows)
	}
	return fmt.Sprintf("\x1b7\x1b[%d;%dH\x1b_Ga=p,i=%d,x=%d,y=%d,w=%d,h=%d,c=%d,r=%d,C=1,q=2\x1b\\\x1b8",
		row, col, id, srcX, srcY, srcW, srcH, cols, rows)
}

// KittyClear removes all placements but keeps uploaded images.
const KittyClear = "\x1b_Ga=d,d=a,q=2\x1b\\"

// KittyFreeImage removes placements and frees uploaded image data for id.
func KittyFreeImage(id uint32) string {
	if id == 0 {
		return ""
	}
	return fmt.Sprintf("\x1b_Ga=d,d=I,i=%d,q=2\x1b\\", id)
}

// KittyFreeAll removes all placements and frees all uploaded image data.
const KittyFreeAll = "\x1b_Ga=d,d=A,q=2\x1b\\"

// --- sixel ---

// Sixel encodes img (already at the target pixel size) as a sixel sequence
// using a 6x7x6 colour cube.
func Sixel(img image.Image) string {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	idx := make([]uint8, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := over(color.RGBAModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.RGBA))
			r, g, bl := int(c.R)*5/255, int(c.G)*6/256, int(c.B)*5/255
			idx[y*w+x] = uint8(r*42 + g*6 + bl)
		}
	}
	return encodeSixel(idx, w, h)
}

// SixelRGB encodes a raw RGB24 buffer (w x h, 3 bytes per pixel) directly as a
// sixel sequence using the same 6x7x6 colour cube as Sixel. Returns "" if w/h
// are non-positive or rgb is shorter than w*h*3 bytes.
func SixelRGB(rgb []byte, w, h int) string {
	if w <= 0 || h <= 0 || int64(w) > math.MaxInt64/3/int64(h) || int64(len(rgb)) < int64(w)*int64(h)*3 {
		return ""
	}
	idx := make([]uint8, w*h)
	for i, p := 0, 0; i < len(idx); i, p = i+1, p+3 {
		r, g, bl := int(rgb[p])*5/255, int(rgb[p+1])*6/256, int(rgb[p+2])*5/255
		idx[i] = uint8(r*42 + g*6 + bl)
	}
	return encodeSixel(idx, w, h)
}

func encodeSixel(idx []uint8, w, h int) string {
	var s strings.Builder
	s.WriteString("\x1bP0;1;0q\"1;1;")
	s.WriteString(strconv.Itoa(w) + ";" + strconv.Itoa(h))
	for i := 0; i < 252; i++ {
		r, g, bl := i/42, (i/6)%7, i%6
		fmt.Fprintf(&s, "#%d;2;%d;%d;%d", i, r*100/5, g*100/6, bl*100/5)
	}
	used := make([]bool, 252)
	row := make([]byte, w)
	for band := 0; band < h; band += 6 {
		for i := range used {
			used[i] = false
		}
		for y := band; y < min(band+6, h); y++ {
			for x := 0; x < w; x++ {
				used[idx[y*w+x]] = true
			}
		}
		first := true
		for c := 0; c < 252; c++ {
			if !used[c] {
				continue
			}
			for x := 0; x < w; x++ {
				var bits byte
				for k := 0; k < 6 && band+k < h; k++ {
					if idx[(band+k)*w+x] == uint8(c) {
						bits |= 1 << k
					}
				}
				row[x] = 63 + bits
			}
			if !first {
				s.WriteByte('$')
			}
			first = false
			fmt.Fprintf(&s, "#%d", c)
			writeRLE(&s, row)
		}
		s.WriteByte('-')
	}
	s.WriteString("\x1b\\")
	return s.String()
}

func writeRLE(s *strings.Builder, row []byte) {
	for i := 0; i < len(row); {
		j := i
		for j < len(row) && row[j] == row[i] {
			j++
		}
		if n := j - i; n > 3 {
			fmt.Fprintf(s, "!%d%c", n, row[i])
		} else {
			for k := 0; k < n; k++ {
				s.WriteByte(row[i])
			}
		}
		i = j
	}
}

// SixelAt draws a sixel image with its top-left at 1-based row/col.
func SixelAt(seq string, row, col int) string {
	return fmt.Sprintf("\x1b7\x1b[%d;%dH%s\x1b8", row, col, seq)
}
