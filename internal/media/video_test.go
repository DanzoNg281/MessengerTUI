package media

import (
	"bytes"
	"context"
	"errors"
	"image"
	_ "image/jpeg"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func requireFFmpeg(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not in PATH")
	}
}

func requireFFprobe(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not in PATH")
	}
}

func makeTestVideo(t *testing.T, name string, duration string, size string, rate int, withAudio bool) string {
	t.Helper()
	requireFFmpeg(t)
	out := filepath.Join(t.TempDir(), name)
	args := []string{
		"-nostdin", "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=duration=" + duration + ":size=" + size + ":rate=" + strconvItoa(rate),
	}
	if withAudio {
		args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:duration="+duration, "-c:a", "aac")
	}
	args = append(args, "-pix_fmt", "yuv420p", out)
	cmd := exec.Command("ffmpeg", args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generating synthetic video failed: %v: %s", err, string(output))
	}
	return out
}

func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[i:])
}

func TestProbeVideo(t *testing.T) {
	requireFFmpeg(t)
	requireFFprobe(t)

	silentPath := makeTestVideo(t, "silent.mp4", "1", "64x48", 10, false)
	info, err := ProbeVideo(context.Background(), silentPath)
	if err != nil {
		t.Fatalf("ProbeVideo(silent): %v", err)
	}
	if info.Width != 64 || info.Height != 48 {
		t.Fatalf("dimensions = %dx%d, want 64x48", info.Width, info.Height)
	}
	if math.Abs(info.FPS-10) > 0.1 {
		t.Fatalf("fps = %.2f, want 10", info.FPS)
	}
	if info.Duration < 800*time.Millisecond || info.Duration > 1500*time.Millisecond {
		t.Fatalf("duration = %v, want ~1s", info.Duration)
	}
	if info.HasAudio {
		t.Fatal("silent video reported HasAudio=true")
	}

	audioPath := makeTestVideo(t, "withaudio.mp4", "1", "64x48", 10, true)
	info, err = ProbeVideo(context.Background(), audioPath)
	if err != nil {
		t.Fatalf("ProbeVideo(withAudio): %v", err)
	}
	if !info.HasAudio {
		t.Fatal("video with audio track reported HasAudio=false")
	}

	if _, err := ProbeVideo(context.Background(), filepath.Join(t.TempDir(), "missing.mp4")); err == nil {
		t.Fatal("ProbeVideo accepted missing file")
	}
	if _, err := ProbeVideo(context.Background(), ""); err == nil {
		t.Fatal("ProbeVideo accepted empty path")
	}
}

func TestProbeVideoMissingBinary(t *testing.T) {
	defer func(f func(string) (string, error)) { lookPath = f }(lookPath)
	lookPath = func(string) (string, error) { return "", errors.New("not found") }

	_, err := ProbeVideo(context.Background(), "/tmp/test.mp4")
	if err == nil || !strings.Contains(err.Error(), "ffprobe") {
		t.Fatalf("expected clear ffprobe missing error, got %v", err)
	}
}

func TestExtractVideoPoster(t *testing.T) {
	requireFFmpeg(t)

	videoPath := makeTestVideo(t, "clip.mp4", "1", "64x48", 10, false)
	cacheDir := t.TempDir()
	cacheKey := "wa:video-1"

	posterPath, err := ExtractVideoPoster(context.Background(), videoPath, cacheDir, cacheKey)
	if err != nil {
		t.Fatalf("ExtractVideoPoster: %v", err)
	}
	wantPath := CachePath(cacheDir, "poster:"+cacheKey, ".jpg")
	if posterPath != wantPath {
		t.Fatalf("posterPath = %q, want %q", posterPath, wantPath)
	}
	if posterPath == CachePath(cacheDir, cacheKey, ".mp4") {
		t.Fatal("poster path collided with video cache path")
	}

	st, err := os.Stat(posterPath)
	if err != nil {
		t.Fatalf("stat poster: %v", err)
	}
	if st.Size() == 0 {
		t.Fatal("poster file is empty")
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("poster permissions = %o, want 0600", perm)
	}

	data, err := os.ReadFile(posterPath)
	if err != nil {
		t.Fatalf("reading poster: %v", err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decoding poster JPEG: %v", err)
	}
	if format != "jpeg" || cfg.Width != 64 || cfg.Height != 48 {
		t.Fatalf("poster = %s %dx%d, want jpeg 64x48", format, cfg.Width, cfg.Height)
	}

	// Instant cache hit should succeed even if ffmpeg is unavailable.
	origLookPath := lookPath
	lookPath = func(string) (string, error) { return "", errors.New("ffmpeg unavailable") }
	hitPath, err := ExtractVideoPoster(context.Background(), videoPath, cacheDir, cacheKey)
	lookPath = origLookPath
	if err != nil || hitPath != posterPath {
		t.Fatalf("cache hit failed: path=%q err=%v", hitPath, err)
	}
}

func TestExtractVideoPosterShortAndDownscale(t *testing.T) {
	requireFFmpeg(t)

	// Very short clip (< 0.5s) exercises first-frame fallback.
	shortPath := makeTestVideo(t, "short.mp4", "0.2", "64x48", 10, false)
	cacheDir := t.TempDir()
	posterShort, err := ExtractVideoPoster(context.Background(), shortPath, cacheDir, "short-key")
	if err != nil {
		t.Fatalf("ExtractVideoPoster(short): %v", err)
	}
	raw, err := os.ReadFile(posterShort)
	if err != nil {
		t.Fatal(err)
	}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(raw)); err != nil || cfg.Width != 64 || cfg.Height != 48 {
		t.Fatalf("short poster decode = %+v err=%v", cfg, err)
	}

	// Wide clip (> 640px) scales down cleanly with longest side capped at 640px.
	widePath := makeTestVideo(t, "wide.mp4", "0.3", "960x480", 10, false)
	posterWide, err := ExtractVideoPoster(context.Background(), widePath, cacheDir, "wide-key")
	if err != nil {
		t.Fatalf("ExtractVideoPoster(wide): %v", err)
	}
	raw, err = os.ReadFile(posterWide)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode wide poster: %v", err)
	}
	if cfg.Width != 640 || cfg.Height != 320 {
		t.Fatalf("wide poster = %dx%d, want 640x320", cfg.Width, cfg.Height)
	}

	// Portrait clip (> 640px tall) caps height at 640px.
	tallPath := makeTestVideo(t, "tall.mp4", "0.3", "480x960", 10, false)
	posterTall, err := ExtractVideoPoster(context.Background(), tallPath, cacheDir, "tall-key")
	if err != nil {
		t.Fatalf("ExtractVideoPoster(tall): %v", err)
	}
	raw, err = os.ReadFile(posterTall)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err = image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode tall poster: %v", err)
	}
	if cfg.Width != 320 || cfg.Height != 640 {
		t.Fatalf("tall poster = %dx%d, want 320x640", cfg.Width, cfg.Height)
	}

	// Missing input leaves no stray temp files in cacheDir.
	emptyCache := t.TempDir()
	if _, err := ExtractVideoPoster(context.Background(), filepath.Join(t.TempDir(), "missing.mp4"), emptyCache, "bad-key"); err == nil {
		t.Fatal("ExtractVideoPoster accepted missing file")
	}
	entries, err := os.ReadDir(emptyCache)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected clean cacheDir on error, found %d entries", len(entries))
	}
}

func TestProbeVideoAudioOnlyRejected(t *testing.T) {
	requireFFmpeg(t)
	requireFFprobe(t)

	audioOnly := filepath.Join(t.TempDir(), "tone.m4a")
	cmd := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=440:duration=0.5", "-c:a", "aac", audioOnly)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generating audio-only m4a: %v: %s", err, string(out))
	}
	if _, err := ProbeVideo(context.Background(), audioOnly); err == nil {
		t.Fatal("ProbeVideo accepted audio-only file without a video stream")
	}
}

func TestVideoStreamReadAndCleanup(t *testing.T) {
	requireFFmpeg(t)

	videoPath := makeTestVideo(t, "stream.mp4", "1", "64x48", 10, false)
	stream, err := StartVideoStream(context.Background(), videoPath, 32, 24, 10, 0)
	if err != nil {
		t.Fatalf("StartVideoStream: %v", err)
	}
	if stream.Width != 32 || stream.Height != 24 || stream.FPS != 10 {
		t.Fatalf("stream metadata = %dx%d@%d", stream.Width, stream.Height, stream.FPS)
	}
	wantBytes := 32 * 24 * 3
	if stream.FrameBytes() != wantBytes {
		t.Fatalf("FrameBytes = %d, want %d", stream.FrameBytes(), wantBytes)
	}
	pid := stream.cmd.Process.Pid

	// Short buffer must be rejected without corrupting stream.
	if err := stream.ReadFrame(make([]byte, wantBytes-1)); err == nil {
		t.Fatal("ReadFrame accepted undersized buffer")
	}

	buf := make([]byte, wantBytes)
	frames := 0
	for {
		err := stream.ReadFrame(buf)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("ReadFrame #%d: %v", frames, err)
		}
		frames++
	}
	if frames < 8 || frames > 12 {
		t.Fatalf("read %d frames for 1s@10fps video, want ~10", frames)
	}

	// Close must be idempotent and reap ffmpeg cleanly.
	if err := stream.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("expected ffmpeg pid %d to be reaped (ESRCH), got err=%v", pid, err)
	}
}

func TestVideoStreamEarlyCloseAndSeek(t *testing.T) {
	requireFFmpeg(t)

	videoPath := makeTestVideo(t, "seek.mp4", "2", "64x48", 10, false)

	// Start partway through and close immediately after reading one frame.
	stream, err := StartVideoStream(context.Background(), videoPath, 32, 24, 10, 500*time.Millisecond)
	if err != nil {
		t.Fatalf("StartVideoStream(seek): %v", err)
	}
	pid := stream.cmd.Process.Pid
	buf := make([]byte, stream.FrameBytes())
	if err := stream.ReadFrame(buf); err != nil {
		t.Fatalf("first ReadFrame after seek: %v", err)
	}

	// Concurrent Close calls must be race-free and idempotent.
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := stream.Close(); err != nil {
				t.Errorf("concurrent Close: %v", err)
			}
		}()
	}
	wg.Wait()

	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("expected pid %d to be gone after early Close, got %v", pid, err)
	}

	// Context cancellation stops the stream cleanly even while ReadFrame is active.
	ctx, cancel := context.WithCancel(context.Background())
	stream2, err := StartVideoStream(ctx, videoPath, 32, 24, 10, 0)
	if err != nil {
		cancel()
		t.Fatalf("StartVideoStream(cancel): %v", err)
	}
	pid2 := stream2.cmd.Process.Pid
	readDone := make(chan error, 1)
	go func() {
		fbuf := make([]byte, stream2.FrameBytes())
		for {
			if err := stream2.ReadFrame(fbuf); err != nil {
				readDone <- err
				return
			}
		}
	}()
	cancel()
	if rerr := <-readDone; rerr == nil {
		t.Fatal("expected ReadFrame to return non-nil error after cancel")
	}
	if err := stream2.Close(); err != nil {
		t.Fatalf("Close after cancel: %v", err)
	}
	if err := syscall.Kill(pid2, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("expected pid %d to be gone after cancel, got %v", pid2, err)
	}

	// Nil receiver safety.
	var nilStream *VideoStream
	if nilStream.FrameBytes() != 0 {
		t.Fatal("nil FrameBytes must be 0")
	}
	if err := nilStream.ReadFrame(nil); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("nil ReadFrame err = %v, want os.ErrClosed", err)
	}
	if err := nilStream.Close(); err != nil {
		t.Fatalf("nil Close err = %v", err)
	}
}

func TestExtForVideoTypes(t *testing.T) {
	cases := map[string]string{
		"video/mp4":        ".mp4",
		"video/webm":       ".webm",
		"video/quicktime":  ".mov",
		"video/x-matroska": ".mkv",
		"video/x-msvideo":  ".avi",
		"video/ogg":        ".ogv",
		"video/3gpp":       ".3gp",
	}
	for mime, want := range cases {
		if got := ExtFor(mime); got != want {
			t.Errorf("ExtFor(%q) = %q, want %q", mime, got, want)
		}
	}
}

func TestVideoStreamValidation(t *testing.T) {
	if _, err := StartVideoStream(context.Background(), "", 32, 24, 10, 0); err == nil {
		t.Fatal("accepted empty path")
	}
	if _, err := StartVideoStream(context.Background(), "/nonexistent/video.mp4", 0, 24, 10, 0); err == nil {
		t.Fatal("accepted zero width")
	}
	if _, err := StartVideoStream(context.Background(), "/nonexistent/video.mp4", 32, -1, 10, 0); err == nil {
		t.Fatal("accepted negative height")
	}
	if _, err := StartVideoStream(context.Background(), "/nonexistent/video.mp4", 32, 24, 0, 0); err == nil {
		t.Fatal("accepted zero fps")
	}
	if _, err := StartVideoStream(context.Background(), filepath.Join(t.TempDir(), "missing.mp4"), 32, 24, 10, 0); err == nil {
		t.Fatal("accepted missing file")
	}
	if _, err := StartVideoStream(context.Background(), "/nonexistent/video.mp4", 1<<31, 1<<31, 10, 0); err == nil {
		t.Fatal("accepted overflowing dimensions")
	}
}

func TestPlayVideoExternalMocked(t *testing.T) {
	defer func(lp func(string) (string, error), sc func(*exec.Cmd) error) {
		lookPath = lp
		startCmd = sc
	}(lookPath, startCmd)

	have := map[string]bool{}
	lookPath = func(name string) (string, error) {
		if have[name] {
			return "/usr/bin/" + name, nil
		}
		return "", errors.New("not found")
	}
	var started []*exec.Cmd
	startCmd = func(cmd *exec.Cmd) error {
		started = append(started, cmd)
		return nil
	}

	// Neither installed -> clear error.
	if _, err := FindVideoPlayer(); err == nil {
		t.Fatal("expected error when no video player exists")
	}
	if _, err := PlayVideoExternal(context.Background(), "/tmp/clip.mp4", "Demo"); err == nil {
		t.Fatal("expected PlayVideoExternal error when no player exists")
	}

	// xdg-open fallback.
	have["xdg-open"] = true
	if name, err := FindVideoPlayer(); err != nil || name != "xdg-open" {
		t.Fatalf("FindVideoPlayer = %q, %v; want xdg-open", name, err)
	}
	cmd, err := PlayVideoExternal(context.Background(), "/tmp/clip.mp4", "Demo")
	if err != nil {
		t.Fatalf("PlayVideoExternal(xdg-open): %v", err)
	}
	wantXDG := []string{"/usr/bin/xdg-open", "/tmp/clip.mp4"}
	if !slices.Equal(cmd.Args, wantXDG) {
		t.Fatalf("xdg-open args = %q, want %q", cmd.Args, wantXDG)
	}
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		t.Fatal("expected Setpgid=true on PlayVideoExternal cmd")
	}

	// ffplay preferred over xdg-open.
	have["ffplay"] = true
	if name, err := FindVideoPlayer(); err != nil || name != "ffplay" {
		t.Fatalf("FindVideoPlayer = %q, %v; want ffplay", name, err)
	}
	cmd, err = PlayVideoExternal(context.Background(), "/tmp/clip.mp4", "My Video")
	if err != nil {
		t.Fatalf("PlayVideoExternal(ffplay): %v", err)
	}
	wantFFplay := []string{"/usr/bin/ffplay", "-autoexit", "-loglevel", "error", "-protocol_whitelist", "file,pipe", "-window_title", "My Video", "/tmp/clip.mp4"}
	if !slices.Equal(cmd.Args, wantFFplay) {
		t.Fatalf("ffplay args = %q, want %q", cmd.Args, wantFFplay)
	}

	// Empty title falls back to basename.
	cmd, err = PlayVideoExternal(context.Background(), "/tmp/vacation.mp4", "")
	if err != nil {
		t.Fatalf("PlayVideoExternal(default title): %v", err)
	}
	wantDefault := []string{"/usr/bin/ffplay", "-autoexit", "-loglevel", "error", "-protocol_whitelist", "file,pipe", "-window_title", "vacation.mp4", "/tmp/vacation.mp4"}
	if !slices.Equal(cmd.Args, wantDefault) {
		t.Fatalf("ffplay default-title args = %q, want %q", cmd.Args, wantDefault)
	}
	if len(started) != 3 {
		t.Fatalf("started %d mocked cmds, want 3", len(started))
	}
	if _, err := PlayVideoExternal(context.Background(), "", "Title"); err == nil {
		t.Fatal("PlayVideoExternal accepted empty path")
	}
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := PlayVideoExternal(cctx, "/tmp/clip.mp4", "Title"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled PlayVideoExternal err = %v, want context.Canceled", err)
	}
}

func TestPlayAudioAtMocked(t *testing.T) {
	defer func(lp func(string) (string, error), sc func(*exec.Cmd) error) {
		lookPath = lp
		startCmd = sc
	}(lookPath, startCmd)

	have := map[string]bool{}
	lookPath = func(name string) (string, error) {
		if have[name] {
			return "/usr/bin/" + name, nil
		}
		return "", errors.New("not found")
	}
	startCmd = func(cmd *exec.Cmd) error { return nil }

	// Neither ffplay nor mpv -> clear error.
	if _, err := PlayAudioAt(context.Background(), "/tmp/clip.mp4", time.Second); err == nil {
		t.Fatal("expected error when neither ffplay nor mpv exists")
	}

	// mpv fallback when ffplay is missing.
	have["mpv"] = true
	cmd, err := PlayAudioAt(context.Background(), "/tmp/clip.mp4", 1250*time.Millisecond)
	if err != nil {
		t.Fatalf("PlayAudioAt(mpv): %v", err)
	}
	wantMPV := []string{"/usr/bin/mpv", "--no-video", "--really-quiet", "--ytdl=no", "--load-unsafe-playlists=no", "--demuxer-lavf-o=protocol_whitelist=file,pipe", "--start=1.25", "--", "/tmp/clip.mp4"}
	if !slices.Equal(cmd.Args, wantMPV) {
		t.Fatalf("mpv args = %q, want %q", cmd.Args, wantMPV)
	}
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		t.Fatal("expected Setpgid=true on mpv PlayAudioAt cmd")
	}

	// ffplay preferred when available, negative startAt clamped to 0.
	have["ffplay"] = true
	cmd, err = PlayAudioAt(context.Background(), "/tmp/clip.mp4", -2*time.Second)
	if err != nil {
		t.Fatalf("PlayAudioAt(ffplay negative): %v", err)
	}
	wantZero := []string{"/usr/bin/ffplay", "-nodisp", "-autoexit", "-loglevel", "quiet", "-protocol_whitelist", "file,pipe", "-ss", "0", "/tmp/clip.mp4"}
	if !slices.Equal(cmd.Args, wantZero) {
		t.Fatalf("ffplay args = %q, want %q", cmd.Args, wantZero)
	}

	cmd, err = PlayAudioAt(context.Background(), "/tmp/clip.mp4", 3500*time.Millisecond)
	if err != nil {
		t.Fatalf("PlayAudioAt(ffplay): %v", err)
	}
	wantSeek := []string{"/usr/bin/ffplay", "-nodisp", "-autoexit", "-loglevel", "quiet", "-protocol_whitelist", "file,pipe", "-ss", "3.5", "/tmp/clip.mp4"}
	if !slices.Equal(cmd.Args, wantSeek) {
		t.Fatalf("ffplay seek args = %q, want %q", cmd.Args, wantSeek)
	}
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid {
		t.Fatal("expected Setpgid=true on ffplay PlayAudioAt cmd")
	}
	if _, err := PlayAudioAt(context.Background(), "", 0); err == nil {
		t.Fatal("PlayAudioAt accepted empty path")
	}
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := PlayAudioAt(cctx, "/tmp/clip.mp4", 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled PlayAudioAt err = %v, want context.Canceled", err)
	}
}

func TestPlayHelpersStopReapsProcessGroup(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not in PATH")
	}
	if _, err := exec.LookPath("sleep"); err != nil {
		t.Skip("sleep not in PATH")
	}
	// Headless mock binary that simply sleeps until signalled (no audio or GUI).
	mockBin := filepath.Join(t.TempDir(), "mock-player")
	if err := os.WriteFile(mockBin, []byte("#!/bin/sh\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	defer func(lp func(string) (string, error)) { lookPath = lp }(lookPath)
	lookPath = func(name string) (string, error) {
		if name == "ffplay" {
			return mockBin, nil
		}
		return "", errors.New("not found")
	}

	// Pass a cancellable context that cancels after Stop to ensure no
	// CommandContext watcher goroutine survives or kills a reaped PID.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	for _, tc := range []struct {
		name  string
		start func() (*exec.Cmd, error)
	}{
		{"PlayAudioAt", func() (*exec.Cmd, error) { return PlayAudioAt(ctx, "/tmp/fake.mp4", time.Second) }},
		{"PlayVideoExternal", func() (*exec.Cmd, error) { return PlayVideoExternal(ctx, "/tmp/fake.mp4", "Demo") }},
	} {
		cmd, err := tc.start()
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if cmd.Stdin != nil || cmd.Stdout != nil || cmd.Stderr != nil {
			t.Fatalf("%s: expected nil stdio streams for direct /dev/null binding", tc.name)
		}
		pid := cmd.Process.Pid
		Stop(cmd)
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("%s: expected pid %d to be reaped (ESRCH), got %v", tc.name, pid, err)
		}
	}
	cancel()
}

func TestParseFrameRateAndDuration(t *testing.T) {
	if got := parseFrameRate("30000/1001"); math.Abs(got-29.97003) > 0.001 {
		t.Fatalf("30000/1001 -> %v", got)
	}
	if got := parseFrameRate("0/0"); got != 0 {
		t.Fatalf("0/0 -> %v", got)
	}
	if got := parseFrameRate("N/A"); got != 0 {
		t.Fatalf("N/A -> %v", got)
	}
	if got := parseFrameRate("24"); got != 24 {
		t.Fatalf("24 -> %v", got)
	}
	if got := parseDurationSeconds("1.250000"); got != 1250*time.Millisecond {
		t.Fatalf("1.250000 -> %v", got)
	}
	if got := parseDurationSeconds("N/A"); got != 0 {
		t.Fatalf("N/A duration -> %v", got)
	}
	if got := formatFFmpegSeconds(1500 * time.Millisecond); got != "1.5" {
		t.Fatalf("formatFFmpegSeconds(1.5s) = %q", got)
	}
	if got := formatFFmpegSeconds(0); got != "0" {
		t.Fatalf("formatFFmpegSeconds(0) = %q", got)
	}
}
