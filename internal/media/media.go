// Package media holds local helpers for attachments: the download cache,
// audio playback and recording through system tools, and voice-clip
// conversion. Nothing here talks to Messenger.
package media

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// CacheDir returns ~/.cache/messenger-tui/media, created with 0700.
func CacheDir() (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "messenger-tui", "media")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	_ = os.Chmod(filepath.Dir(dir), 0o700)
	return dir, os.Chmod(dir, 0o700)
}

// CachePath maps a media key to a file name in dir. ext should include the
// dot (".jpg").
func CachePath(dir, key, ext string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(dir, hex.EncodeToString(sum[:16])+ext)
}

// ExtFor picks a file extension for a MIME type.
func ExtFor(mime string) string {
	switch strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0])) {
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "audio/mp4", "audio/aac", "audio/x-m4a":
		return ".m4a"
	case "audio/mpeg", "audio/mp3":
		return ".mp3"
	case "audio/ogg", "audio/opus":
		return ".ogg"
	case "audio/wav", "audio/x-wav":
		return ".wav"
	case "video/mp4":
		return ".mp4"
	case "video/webm":
		return ".webm"
	case "video/quicktime":
		return ".mov"
	case "video/x-matroska":
		return ".mkv"
	case "video/x-msvideo", "video/avi":
		return ".avi"
	case "video/ogg":
		return ".ogv"
	case "video/3gpp":
		return ".3gp"
	case "video/mpeg":
		return ".mpg"
	case "video/x-flv":
		return ".flv"
	case "video/x-m4v":
		return ".m4v"
	}
	return ".bin"
}

// safeLocalPath shields local file arguments from tools that interpret a
// leading '-' as an option flag or a leading colon segment as a URL/protocol.
func safeLocalPath(path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	firstSeg := path
	if idx := strings.IndexRune(path, '/'); idx >= 0 {
		firstSeg = path[:idx]
	}
	if strings.HasPrefix(path, "-") || strings.ContainsRune(firstSeg, ':') {
		return "./" + path
	}
	return path
}

// WriteFileAtomic writes data with 0600 permissions using a short unique temp file and fsync.
func WriteFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// PruneCache trims dir to at most maxBytes by removing the oldest regular
// files first while ignoring active temp/recording/playback files.
func PruneCache(dir string, maxBytes int64) error {
	if dir == "" || maxBytes <= 0 {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	type cacheFile struct {
		path    string
		size    int64
		modTime time.Time
	}
	var files []cacheFile
	var total int64
	now := time.Now()
	activeCutoff := now.Add(-1 * time.Hour)
	recentCutoff := now.Add(-5 * time.Minute)
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		info, err := de.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		name := de.Name()
		isActiveName := strings.HasSuffix(name, ".tmp") ||
			strings.HasPrefix(name, ".dl-") ||
			strings.HasPrefix(name, ".e2ee-") ||
			strings.HasPrefix(name, "recording-") ||
			strings.HasSuffix(name, ".play.wav")
		if isActiveName && info.ModTime().After(activeCutoff) {
			continue
		}
		total += info.Size()
		if maxBytes >= 1<<20 && info.ModTime().After(recentCutoff) {
			continue
		}
		files = append(files, cacheFile{
			path:    filepath.Join(dir, name),
			size:    info.Size(),
			modTime: info.ModTime(),
		})
	}
	if total <= maxBytes {
		return nil
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].modTime.Equal(files[j].modTime) {
			return files[i].modTime.Before(files[j].modTime)
		}
		return files[i].path < files[j].path
	})
	for _, f := range files {
		if total <= maxBytes {
			break
		}
		if err := os.Remove(f.path); err == nil || os.IsNotExist(err) {
			total -= f.size
		}
	}
	return nil
}

// --- playback ---

// Player describes how to play an audio file.
type Player struct {
	Name string
	Args func(path string) []string
	// NeedsWAV means the file must be converted to WAV first (pw-play/paplay
	// can't decode AAC/MP3).
	NeedsWAV bool
}

var players = []Player{
	{Name: "mpv", Args: func(p string) []string {
		return []string{"--no-video", "--really-quiet", "--ytdl=no", "--load-unsafe-playlists=no", "--demuxer-lavf-o=protocol_whitelist=file,pipe", "--", p}
	}},
	{Name: "ffplay", Args: func(p string) []string {
		return []string{"-nodisp", "-autoexit", "-loglevel", "quiet", "-protocol_whitelist", "file,pipe", p}
	}},
	{Name: "pw-play", Args: func(p string) []string { return []string{p} }, NeedsWAV: true},
	{Name: "paplay", Args: func(p string) []string { return []string{p} }, NeedsWAV: true},
	{Name: "aplay", Args: func(p string) []string { return []string{"-q", p} }, NeedsWAV: true},
}

// lookPath is replaced in tests.
var lookPath = exec.LookPath

// FindPlayer returns the best installed player: mpv > ffplay > pw-play >
// paplay > aplay.
func FindPlayer() (Player, error) {
	for _, p := range players {
		if _, err := lookPath(p.Name); err == nil {
			if p.NeedsWAV {
				if _, err := lookPath("ffmpeg"); err != nil {
					continue
				}
			}
			return p, nil
		}
	}
	return Player{}, errors.New("no audio player found (install mpv or ffmpeg)")
}

// Play starts playing path and returns the running command. Call Wait on it
// to know when playback ends, or Stop to end it early.
func Play(ctx context.Context, path string) (*exec.Cmd, error) {
	p, err := FindPlayer()
	if err != nil {
		return nil, err
	}
	if p.NeedsWAV && !strings.HasSuffix(path, ".wav") {
		wav := strings.TrimSuffix(path, filepath.Ext(path)) + ".play.wav"
		if st, err := os.Stat(wav); err != nil || st.Size() == 0 {
			wavTmp := wav + ".tmp.wav"
			_ = os.Remove(wavTmp)
			if err := Convert(ctx, path, wavTmp, "-ac", "1"); err != nil {
				_ = os.Remove(wavTmp)
				return nil, err
			}
			if err := os.Rename(wavTmp, wav); err != nil {
				_ = os.Remove(wavTmp)
				return nil, err
			}
		}
		path = wav
	}
	cmd := exec.Command(p.Name, p.Args(safeLocalPath(path))...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, io.Discard, io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

// Stop ends a player or recorder started here.
func Stop(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
	done := make(chan struct{})
	go func() {
		_, _ = cmd.Process.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// SignalStop sends SIGINT to cmd's process group without blocking the caller or
// calling Process.Wait when another goroutine is already waiting on cmd.Wait. If
// the process has already exited (done closed), SignalStop is a no-op so reaped
// PGIDs are never signaled. If it does not exit within 2s, it escalates to SIGKILL.
func SignalStop(cmd *exec.Cmd, done <-chan struct{}) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if done != nil {
		select {
		case <-done:
			return
		default:
		}
	}
	pid := cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGINT)
	if done != nil {
		go func() {
			select {
			case <-done:
				return
			case <-time.After(2 * time.Second):
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		}()
		return
	}
	waited := make(chan struct{})
	go func() {
		_, _ = cmd.Process.Wait()
		close(waited)
	}()
	go func() {
		select {
		case <-waited:
			return
		case <-time.After(2 * time.Second):
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	}()
}

// Convert runs ffmpeg to convert src into dst with extra output args.
func Convert(ctx context.Context, src, dst string, outArgs ...string) error {
	if _, err := lookPath("ffmpeg"); err != nil {
		return errors.New("ffmpeg is required to convert audio")
	}
	args := append([]string{"-y", "-loglevel", "error", "-protocol_whitelist", "file,pipe", "-i", safeLocalPath(src)}, outArgs...)
	args = append(args, safeLocalPath(dst))
	out, err := exec.CommandContext(ctx, "ffmpeg", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("ffmpeg: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return os.Chmod(dst, 0o600)
}

// --- recording ---

// Recorder describes a command that records mono 16-bit 48 kHz WAV.
type Recorder struct {
	Name string
	Args func(path string) []string
}

var recorders = []Recorder{
	{Name: "pw-record", Args: func(p string) []string {
		return []string{"--rate", "48000", "--channels", "1", "--format", "s16", p}
	}},
	{Name: "parecord", Args: func(p string) []string {
		return []string{"--rate=48000", "--channels=1", "--format=s16le", "--file-format=wav", p}
	}},
	{Name: "arecord", Args: func(p string) []string {
		return []string{"-q", "-f", "S16_LE", "-r", "48000", "-c", "1", "-t", "wav", p}
	}},
}

// FindRecorder returns the first installed recorder: pw-record > parecord >
// arecord.
func FindRecorder() (Recorder, error) {
	for _, r := range recorders {
		if _, err := lookPath(r.Name); err == nil {
			return r, nil
		}
	}
	return Recorder{}, errors.New("no audio recorder found (pw-record, parecord or arecord)")
}

// Record starts recording to path (a .wav file).
func Record(path string) (*exec.Cmd, error) {
	r, err := FindRecorder()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(r.Name, r.Args(safeLocalPath(path))...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, io.Discard, io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return cmd, nil
}

// VoiceClip is a recording ready to send.
type VoiceClip struct {
	Path     string // AAC in an MP4 container (audio/mp4), what Messenger expects
	MimeType string
	Duration time.Duration
	Waveform []byte // 64 values 0-255
}

const maxVoiceWAVBytes = 100 << 20

// PrepareVoiceClip converts a WAV recording to AAC/M4A and computes its
// duration and waveform.
func PrepareVoiceClip(ctx context.Context, wavPath string) (VoiceClip, error) {
	f, err := os.Open(wavPath)
	if err != nil {
		return VoiceClip{}, err
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil {
		if !st.Mode().IsRegular() {
			return VoiceClip{}, errors.New("recording path is not a regular file")
		}
		if st.Size() > maxVoiceWAVBytes {
			return VoiceClip{}, errors.New("the recording is too large")
		}
	}
	samples, rate, err := ReadWAV(io.LimitReader(f, maxVoiceWAVBytes+1))
	if err != nil {
		return VoiceClip{}, err
	}
	if int64(len(samples))*2 > maxVoiceWAVBytes {
		return VoiceClip{}, errors.New("the recording is too large")
	}
	if len(samples) == 0 || rate == 0 {
		return VoiceClip{}, errors.New("the recording is empty")
	}
	out := strings.TrimSuffix(wavPath, ".wav") + ".m4a"
	if err := Convert(ctx, wavPath, out, "-ac", "1", "-c:a", "aac", "-b:a", "64k", "-movflags", "+faststart"); err != nil {
		return VoiceClip{}, err
	}
	return VoiceClip{
		Path:     out,
		MimeType: "audio/mp4",
		Duration: time.Duration(len(samples)) * time.Second / time.Duration(rate),
		Waveform: Waveform(samples, 64),
	}, nil
}

// ReadWAV reads a 16-bit PCM WAV file and returns the first channel's
// samples and the sample rate. Recorders that stop abruptly leave wrong
// chunk sizes, so data runs to the end of the file.
func ReadWAV(r io.Reader) ([]int16, int, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, 0, err
	}
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, 0, errors.New("not a WAV file")
	}
	var rate, channels, bits int
	pos := 12
	for pos+8 <= len(data) {
		id := string(data[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		body := pos + 8
		switch id {
		case "fmt ":
			if body+16 > len(data) {
				return nil, 0, errors.New("short fmt chunk")
			}
			channels = int(binary.LittleEndian.Uint16(data[body+2:]))
			rate = int(binary.LittleEndian.Uint32(data[body+4:]))
			bits = int(binary.LittleEndian.Uint16(data[body+14:]))
		case "data":
			if bits != 16 || channels < 1 {
				return nil, 0, fmt.Errorf("unsupported WAV format (%d-bit, %d channels)", bits, channels)
			}
			end := len(data)
			if size > 0 && size < 0x7fffffff && body+size <= len(data) {
				end = body + size
			}
			frame := 2 * channels
			n := (end - body) / frame
			out := make([]int16, n)
			for i := 0; i < n; i++ {
				out[i] = int16(binary.LittleEndian.Uint16(data[body+i*frame:]))
			}
			return out, rate, nil
		}
		if size < 0 || body+size > len(data) {
			break
		}
		pos = body + size + size%2
	}
	return nil, 0, errors.New("WAV file has no audio data")
}

// Waveform reduces samples to n loudness values (RMS per bucket),
// normalized so the loudest bucket is 255.
func Waveform(samples []int16, n int) []byte {
	out := make([]byte, n)
	if len(samples) == 0 || n <= 0 {
		return out
	}
	rms := make([]float64, n)
	peak := 0.0
	for i := 0; i < n; i++ {
		start, end := i*len(samples)/n, (i+1)*len(samples)/n
		if end <= start {
			continue
		}
		var sum float64
		for _, s := range samples[start:end] {
			v := float64(s)
			sum += v * v
		}
		rms[i] = math.Sqrt(sum / float64(end-start))
		peak = math.Max(peak, rms[i])
	}
	if peak == 0 {
		return out
	}
	for i, v := range rms {
		out[i] = byte(math.Round(v / peak * 255))
	}
	return out
}

// WaveBars draws a waveform as width block characters (▁▂▃▄▅▆▇█).
func WaveBars(wave []byte, width int) string {
	if width <= 0 {
		return ""
	}
	const bars = "▁▂▃▄▅▆▇█"
	runes := []rune(bars)
	if len(wave) == 0 {
		return strings.Repeat("▁", width)
	}
	var b strings.Builder
	for i := 0; i < width; i++ {
		start, end := i*len(wave)/width, (i+1)*len(wave)/width
		if end <= start {
			end = start + 1
		}
		peak := byte(0)
		for _, v := range wave[start:min(end, len(wave))] {
			peak = max(peak, v)
		}
		b.WriteRune(runes[int(peak)*(len(runes)-1)/255])
	}
	return b.String()
}

// FormatDuration renders 0:07, 1:23 or 1:02:03.
func FormatDuration(d time.Duration) string {
	s := int(d.Round(time.Second) / time.Second)
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// OpenExternal opens path in the desktop's default application.
func OpenExternal(path string) error {
	cmd := exec.Command("xdg-open", safeLocalPath(path))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, io.Discard, io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// OpenExternalURL validates an http(s) URL and launches the desktop browser.
func OpenExternalURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("invalid URL")
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return errors.New("invalid URL")
		}
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return errors.New("invalid URL")
	}
	cmd := exec.Command("xdg-open", raw)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, io.Discard, io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// TailLevel returns the loudness (0-1) of roughly the last tenth of a
// second of a WAV file that is still being recorded.
func TailLevel(path string) float64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() <= 44 {
		return 0
	}
	const window = 9600 // 0.1 s of 48 kHz 16-bit mono
	start := max(44, st.Size()-window)
	start -= (start - 44) % 2
	buf := make([]byte, st.Size()-start)
	if _, err := f.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		return 0
	}
	n := len(buf) / 2
	if n == 0 {
		return 0
	}
	var sum float64
	for i := 0; i < n; i++ {
		v := float64(int16(binary.LittleEndian.Uint16(buf[2*i:])))
		sum += v * v
	}
	rms := math.Sqrt(sum/float64(n)) / 32768
	if rms <= 0 {
		return 0
	}
	// Map -50 dBFS..0 dBFS to 0..1 so quiet speech still moves the meter.
	db := 20 * math.Log10(rms)
	return math.Max(0, math.Min(1, (db+50)/50))
}
