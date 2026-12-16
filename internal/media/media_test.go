package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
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

func TestWriteFileAtomicConcurrentAndPerms(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "state.json")
	payloadA := bytes.Repeat([]byte("A"), 256)
	payloadB := bytes.Repeat([]byte("B"), 256)

	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		p := payloadA
		if i%2 == 1 {
			p = payloadB
		}
		go func(data []byte) {
			defer wg.Done()
			if err := WriteFileAtomic(dst, data); err != nil {
				errs <- err
			}
		}(p)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent WriteFileAtomic failed: %v", err)
	}

	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payloadA) && !bytes.Equal(got, payloadB) {
		t.Fatalf("file contents corrupted across concurrent writes: len=%d", len(got))
	}
	st, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %04o, want 0600", st.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("expected only target file in dir, got %d entries", len(entries))
	}
}

func TestPruneCacheOldestFirst(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	mk := func(name string, size int, age time.Duration) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := now.Add(-age)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
		return p
	}
	oldFile := mk("oldest.bin", 120, 3*time.Hour)
	midFile := mk("middle.bin", 100, 2*time.Hour)
	newFile := mk("newest.bin", 80, 1*time.Hour)
	recentTmp := mk("active.tmp", 300, 0)

	if err := PruneCache(dir, 200); err != nil {
		t.Fatalf("PruneCache: %v", err)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("oldest file should be pruned, err=%v", err)
	}
	if _, err := os.Stat(midFile); err != nil {
		t.Fatalf("middle file should survive (100+80 <= 200): %v", err)
	}
	if _, err := os.Stat(newFile); err != nil {
		t.Fatalf("newest file should survive: %v", err)
	}
	if _, err := os.Stat(recentTmp); err != nil {
		t.Fatalf("recent .tmp file should be spared: %v", err)
	}
}

func TestSafeLocalPath(t *testing.T) {
	if got := safeLocalPath("-leading.mp4"); got != "./-leading.mp4" {
		t.Fatalf("safeLocalPath(-leading.mp4) = %q", got)
	}
	if got := safeLocalPath("/tmp/-ok.mp4"); got != "/tmp/-ok.mp4" {
		t.Fatalf("safeLocalPath(/tmp/-ok.mp4) = %q", got)
	}
	if got := safeLocalPath(""); got != "" {
		t.Fatalf("safeLocalPath empty = %q", got)
	}
}

func TestSignalStopDoesNotBlock(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = cmd.Wait()
	}()

	start := time.Now()
	SignalStop(cmd, done)
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("SignalStop blocked for %v", elapsed)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("child process did not exit after SignalStop")
	}
}

func TestOpenExternalURL(t *testing.T) {
	binDir := t.TempDir()
	argFile := filepath.Join(binDir, "xdg-open.arg")
	script := filepath.Join(binDir, "xdg-open")
	body := "#!/bin/sh\nprintf '%s' \"$1\" > " + "'" + argFile + "'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	for _, bad := range []string{
		"",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"https://:80",
		"https://example.com/a\nb",
		"https://example.com/a b",
		"-flag",
	} {
		if err := OpenExternalURL(bad); err == nil {
			t.Fatalf("OpenExternalURL(%q) succeeded, want error", bad)
		}
	}

	want := "https://example.com/watch?v=123"
	if err := OpenExternalURL(want); err != nil {
		t.Fatalf("OpenExternalURL(%q): %v", want, err)
	}
	var got string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(argFile)
		if err == nil && len(b) > 0 {
			got = string(b)
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got != want {
		t.Fatalf("xdg-open received %q, want %q (must not prefix ./)", got, want)
	}
}
