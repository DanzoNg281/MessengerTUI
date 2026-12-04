package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func wavBytes(samples []int16, rate int, badSize bool) []byte {
	var b bytes.Buffer
	dataLen := uint32(len(samples) * 2)
	if badSize {
		dataLen = 0 // like a recorder killed before finishing the header
	}
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+len(samples)*2))
	b.WriteString("WAVEfmt ")
	_ = binary.Write(&b, binary.LittleEndian, uint32(16))
	_ = binary.Write(&b, binary.LittleEndian, uint16(1))
	_ = binary.Write(&b, binary.LittleEndian, uint16(1))
	_ = binary.Write(&b, binary.LittleEndian, uint32(rate))
	_ = binary.Write(&b, binary.LittleEndian, uint32(rate*2))
	_ = binary.Write(&b, binary.LittleEndian, uint16(2))
	_ = binary.Write(&b, binary.LittleEndian, uint16(16))
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, dataLen)
	for _, s := range samples {
		_ = binary.Write(&b, binary.LittleEndian, s)
	}
	return b.Bytes()
}

func tone(n int, amp float64) []int16 {
	out := make([]int16, n)
	for i := range out {
		out[i] = int16(amp * math.Sin(float64(i)/5))
	}
	return out
}

func TestReadWAV(t *testing.T) {
	in := tone(4800, 10000)
	for _, bad := range []bool{false, true} {
		got, rate, err := ReadWAV(bytes.NewReader(wavBytes(in, 48000, bad)))
		if err != nil || rate != 48000 || len(got) != len(in) || got[100] != in[100] {
			t.Fatalf("badSize=%v: len=%d rate=%d err=%v", bad, len(got), rate, err)
		}
	}
	if _, _, err := ReadWAV(strings.NewReader("hello")); err == nil {
		t.Fatal("garbage accepted")
	}
}

func TestWaveform(t *testing.T) {
	samples := append(tone(1000, 1000), tone(1000, 20000)...)
	w := Waveform(samples, 4)
	if len(w) != 4 || max(w[2], w[3]) != 255 || w[0] >= 64 || w[3] < 200 {
		t.Fatalf("waveform = %v", w)
	}
	if got := Waveform(nil, 8); len(got) != 8 || got[0] != 0 {
		t.Fatal("empty input")
	}
}

func TestWaveBars(t *testing.T) {
	bars := WaveBars([]byte{0, 128, 255, 255, 0, 0}, 3)
	if bars != "▄█▁" {
		t.Fatalf("bars = %q", bars)
	}
	if WaveBars(nil, 4) != "▁▁▁▁" {
		t.Fatal("empty waveform")
	}
}

func TestFormatDuration(t *testing.T) {
	cases := map[time.Duration]string{
		7 * time.Second:  "0:07",
		83 * time.Second: "1:23",
		time.Hour + 2*time.Minute + 3*time.Second: "1:02:03",
		1400 * time.Millisecond:                   "0:01",
	}
	for d, want := range cases {
		if got := FormatDuration(d); got != want {
			t.Errorf("%v -> %q, want %q", d, got, want)
		}
	}
}

func TestExtAndCachePath(t *testing.T) {
	if ExtFor("image/jpeg") != ".jpg" || ExtFor("audio/mp4; codecs=mp4a") != ".m4a" || ExtFor("x/y") != ".bin" {
		t.Fatal("ExtFor")
	}
	a, b := CachePath("/c", "fb:1", ".jpg"), CachePath("/c", "fb:2", ".jpg")
	if a == b || !strings.HasPrefix(a, "/c/") || !strings.HasSuffix(a, ".jpg") {
		t.Fatalf("paths %q %q", a, b)
	}
	if CachePath("/c", "fb:1", ".jpg") != a {
		t.Fatal("cache path must be stable")
	}
}

func TestFindPlayerPreference(t *testing.T) {
	defer func(f func(string) (string, error)) { lookPath = f }(lookPath)
	have := map[string]bool{}
	lookPath = func(name string) (string, error) {
		if have[name] {
			return "/usr/bin/" + name, nil
		}
		return "", errors.New("not found")
	}
	have["pw-play"], have["ffplay"], have["ffmpeg"] = true, true, true
	if p, _ := FindPlayer(); p.Name != "ffplay" {
		t.Fatalf("want ffplay, got %s", p.Name)
	}
	have["mpv"] = true
	if p, _ := FindPlayer(); p.Name != "mpv" {
		t.Fatalf("want mpv, got %s", p.Name)
	}
	have = map[string]bool{"pw-play": true}
	if _, err := FindPlayer(); err == nil {
		t.Fatal("pw-play without ffmpeg can't play AAC")
	}
	have = map[string]bool{"arecord": true, "pw-record": true}
	if r, _ := FindRecorder(); r.Name != "pw-record" {
		t.Fatalf("recorder = %s", r.Name)
	}
}

func TestTailLevel(t *testing.T) {
	dir := t.TempDir()
	loud := dir + "/loud.wav"
	quiet := dir + "/quiet.wav"
	if err := WriteFileAtomic(loud, wavBytes(tone(48000, 20000), 48000, true)); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(quiet, wavBytes(tone(48000, 30), 48000, true)); err != nil {
		t.Fatal(err)
	}
	l, q := TailLevel(loud), TailLevel(quiet)
	if l < 0.8 || q > 0.3 || TailLevel(dir+"/missing.wav") != 0 {
		t.Fatalf("loud=%.2f quiet=%.2f", l, q)
	}
}
