package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	videoProbeTimeout  = 10 * time.Second
	videoPosterTimeout = 15 * time.Second
	posterMaxSide      = 640
	posterSeekOffset   = 500 * time.Millisecond
)

var (
	posterScaleFilter = fmt.Sprintf(
		"scale='min(%d,iw)':'min(%d,ih)':force_original_aspect_ratio=decrease",
		posterMaxSide, posterMaxSide,
	)
	// startCmd is replaced in unit tests so playback helpers never spawn real
	// GUI windows or play audio aloud.
	startCmd = func(cmd *exec.Cmd) error { return cmd.Start() }
)

// VideoInfo holds basic metadata probed from a video file.
type VideoInfo struct {
	Width    int
	Height   int
	Duration time.Duration
	FPS      float64
	HasAudio bool
}

type ffprobeOutput struct {
	Streams []struct {
		CodecType  string `json:"codec_type"`
		Width      int    `json:"width"`
		Height     int    `json:"height"`
		RFrameRate string `json:"r_frame_rate"`
	} `json:"streams"`
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

// ProbeVideo inspects path with ffprobe and returns its video dimensions,
// duration, frame rate and whether it contains an audio stream.
func ProbeVideo(ctx context.Context, path string) (VideoInfo, error) {
	if strings.TrimSpace(path) == "" {
		return VideoInfo{}, errors.New("video path is empty")
	}
	ffprobePath, err := lookPath("ffprobe")
	if err != nil {
		return VideoInfo{}, errors.New("ffprobe is required to inspect videos (install ffmpeg)")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	probeCtx, cancel := context.WithTimeout(ctx, videoProbeTimeout)
	defer cancel()

	cmd := exec.CommandContext(
		probeCtx,
		ffprobePath,
		"-v", "error",
		"-show_entries", "stream=codec_type,width,height,r_frame_rate:format=duration",
		"-of", "json",
		"-i", path,
	)
	cmd.Stdin = nil
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = killProcessGroupNow(cmd)
	cmd.WaitDelay = time.Second

	if err := cmd.Run(); err != nil {
		if probeCtx.Err() != nil {
			return VideoInfo{}, fmt.Errorf("ffprobe timed out or cancelled: %w", probeCtx.Err())
		}
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return VideoInfo{}, fmt.Errorf("ffprobe: %w: %s", err, msg)
		}
		return VideoInfo{}, fmt.Errorf("ffprobe: %w", err)
	}

	var parsed ffprobeOutput
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		return VideoInfo{}, fmt.Errorf("parsing ffprobe output: %w", err)
	}

	var info VideoInfo
	foundVideo := false
	for _, s := range parsed.Streams {
		switch s.CodecType {
		case "video":
			if !foundVideo || (info.Width == 0 && s.Width > 0 && s.Height > 0) {
				info.Width = max(s.Width, 0)
				info.Height = max(s.Height, 0)
				info.FPS = parseFrameRate(s.RFrameRate)
				foundVideo = true
			}
		case "audio":
			info.HasAudio = true
		}
	}
	if !foundVideo {
		return VideoInfo{}, errors.New("no video stream found")
	}
	info.Duration = parseDurationSeconds(parsed.Format.Duration)
	return info, nil
}

// ExtractVideoPoster extracts a JPEG poster frame scaled to fit within 640px
// on its longest side, storing it atomically with 0600 permissions under
// cacheDir using a "poster:" key prefix. Already cached posters are returned
// immediately.
func ExtractVideoPoster(ctx context.Context, videoPath, cacheDir, cacheKey string) (string, error) {
	if strings.TrimSpace(videoPath) == "" {
		return "", errors.New("video path is empty")
	}
	if strings.TrimSpace(cacheDir) == "" {
		return "", errors.New("poster cache directory is empty")
	}
	if strings.TrimSpace(cacheKey) == "" {
		return "", errors.New("poster cache key is empty")
	}

	outPath := CachePath(cacheDir, "poster:"+cacheKey, ".jpg")
	if st, err := os.Stat(outPath); err == nil && st.Size() > 0 {
		return outPath, nil
	}

	ffmpegPath, err := lookPath("ffmpeg")
	if err != nil {
		return "", errors.New("ffmpeg is required to extract video posters")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	posterCtx, cancel := context.WithTimeout(ctx, videoPosterTimeout)
	defer cancel()

	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return "", err
	}

	data, err := extractPosterFrame(posterCtx, ffmpegPath, videoPath, posterSeekOffset)
	if err != nil || len(data) == 0 {
		if posterCtx.Err() != nil {
			return "", fmt.Errorf("extracting video poster: %w", posterCtx.Err())
		}
		data, err = extractPosterFrame(posterCtx, ffmpegPath, videoPath, 0)
		if err != nil {
			return "", err
		}
		if len(data) == 0 {
			return "", errors.New("ffmpeg produced an empty poster frame")
		}
	}

	if err := writeFileAtomicUnique(outPath, data); err != nil {
		return "", err
	}
	return outPath, nil
}

func extractPosterFrame(ctx context.Context, ffmpegPath, videoPath string, seek time.Duration) ([]byte, error) {
	args := []string{"-nostdin", "-v", "error"}
	if seek > 0 {
		args = append(args, "-ss", formatFFmpegSeconds(seek))
	}
	args = append(args,
		"-i", videoPath,
		"-frames:v", "1",
		"-vf", posterScaleFilter,
		"-strict", "-1",
		"-q:v", "4",
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"pipe:1",
	)
	cmd := exec.CommandContext(ctx, ffmpegPath, args...)
	cmd.Stdin = nil
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = killProcessGroupNow(cmd)
	cmd.WaitDelay = time.Second

	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("ffmpeg poster: %w: %s", err, msg)
		}
		return nil, fmt.Errorf("ffmpeg poster: %w", err)
	}
	return stdout.Bytes(), nil
}

// VideoStream decodes a video file into raw RGB24 frames streamed from ffmpeg.
type VideoStream struct {
	Width  int
	Height int
	FPS    int

	ctx    context.Context
	cmd    *exec.Cmd
	stdout *os.File

	mu      sync.Mutex
	stopCtx func() bool

	closeOnce sync.Once
	closeErr  error
}

// StartVideoStream spawns ffmpeg in its own process group to stream raw RGB24
// frames scaled to width x height at fps frames per second starting at startAt.
// Call Close when done to terminate and reap the child process.
func StartVideoStream(ctx context.Context, path string, width, height, fps int, startAt time.Duration) (*VideoStream, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("video path is empty")
	}
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("invalid video stream dimensions %dx%d", width, height)
	}
	if fps <= 0 {
		return nil, fmt.Errorf("invalid video stream fps %d", fps)
	}
	if width > math.MaxInt/3/height {
		return nil, fmt.Errorf("video stream dimensions %dx%d overflow frame size", width, height)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if st, err := os.Stat(path); err != nil {
		return nil, err
	} else if st.IsDir() {
		return nil, fmt.Errorf("%s is a directory", path)
	}
	ffmpegPath, err := lookPath("ffmpeg")
	if err != nil {
		return nil, errors.New("ffmpeg is required to play videos inline")
	}
	if startAt < 0 {
		startAt = 0
	}

	args := []string{"-nostdin", "-v", "error"}
	if startAt > 0 {
		args = append(args, "-ss", formatFFmpegSeconds(startAt))
	}
	args = append(args,
		"-i", path,
		"-an",
		"-f", "rawvideo",
		"-pix_fmt", "rgb24",
		"-vf", fmt.Sprintf("scale=%d:%d,fps=%d", width, height, fps),
		"pipe:1",
	)

	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("creating video stream pipe: %w", err)
	}

	cmd := exec.Command(ffmpegPath, args...)
	cmd.Stdin = nil
	cmd.Stdout = pw
	cmd.Stderr = io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return nil, fmt.Errorf("starting ffmpeg video stream: %w", err)
	}
	_ = pw.Close()

	s := &VideoStream{
		Width:  width,
		Height: height,
		FPS:    fps,
		ctx:    ctx,
		cmd:    cmd,
		stdout: pr,
	}
	if ctx.Done() != nil {
		s.mu.Lock()
		s.stopCtx = context.AfterFunc(ctx, func() { _ = s.Close() })
		s.mu.Unlock()
	}
	return s, nil
}

// FrameBytes returns the exact number of bytes in one RGB24 frame.
func (s *VideoStream) FrameBytes() int {
	if s == nil {
		return 0
	}
	return s.Width * s.Height * 3
}

// ReadFrame reads the next raw RGB24 frame into buf, which must hold at least
// FrameBytes bytes. Returns io.EOF at the end of the video.
func (s *VideoStream) ReadFrame(buf []byte) error {
	if s == nil || s.stdout == nil {
		return os.ErrClosed
	}
	need := s.FrameBytes()
	if len(buf) < need {
		return fmt.Errorf("frame buffer too small: got %d bytes, need %d", len(buf), need)
	}
	_, err := io.ReadFull(s.stdout, buf[:need])
	if err != nil && s.ctx != nil && s.ctx.Err() != nil {
		return s.ctx.Err()
	}
	return err
}

// Close kills the ffmpeg process group, reaps the child process, and closes
// the frame pipe. It is safe to call multiple times or concurrently.
func (s *VideoStream) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.mu.Lock()
		stop := s.stopCtx
		s.stopCtx = nil
		s.mu.Unlock()
		if stop != nil {
			stop()
		}
		if s.stdout != nil {
			_ = s.stdout.Close()
		}
		if s.cmd != nil && s.cmd.Process != nil {
			pgid := s.cmd.Process.Pid
			_ = syscall.Kill(-pgid, syscall.SIGTERM)
			done := make(chan error, 1)
			go func() {
				done <- s.cmd.Wait()
			}()
			timer := time.NewTimer(time.Second)
			defer timer.Stop()
			select {
			case err := <-done:
				s.closeErr = ignoreSignalExit(err)
			case <-timer.C:
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
				s.closeErr = ignoreSignalExit(<-done)
			}
		}
	})
	return s.closeErr
}

// FindVideoPlayer returns the preferred external video player name ("ffplay"
// first, falling back to "xdg-open").
func FindVideoPlayer() (string, error) {
	for _, name := range []string{"ffplay", "xdg-open"} {
		if _, err := lookPath(name); err == nil {
			return name, nil
		}
	}
	return "", errors.New("no video player found (install ffmpeg or xdg-utils)")
}

func videoExternalCommand(path, title string) (string, []string, error) {
	if strings.TrimSpace(path) == "" {
		return "", nil, errors.New("video path is empty")
	}
	if bin, err := lookPath("ffplay"); err == nil {
		if strings.TrimSpace(title) == "" {
			title = filepath.Base(path)
		}
		return bin, []string{"-autoexit", "-loglevel", "error", "-window_title", title, path}, nil
	}
	if bin, err := lookPath("xdg-open"); err == nil {
		return bin, []string{path}, nil
	}
	return "", nil, errors.New("no video player found (install ffmpeg or xdg-utils)")
}

// PlayVideoExternal launches path in ffplay (or xdg-open if ffplay is not
// installed) in its own process group.
func PlayVideoExternal(ctx context.Context, path, title string) (*exec.Cmd, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bin, args, err := videoExternalCommand(path, title)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, io.Discard, io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = killProcessGroupGraceful(cmd)
	cmd.WaitDelay = time.Second
	if err := startCmd(cmd); err != nil {
		return nil, err
	}
	return cmd, nil
}

func audioAtCommand(path string, startAt time.Duration) (string, []string, error) {
	if strings.TrimSpace(path) == "" {
		return "", nil, errors.New("audio path is empty")
	}
	if startAt < 0 {
		startAt = 0
	}
	sec := formatFFmpegSeconds(startAt)
	if bin, err := lookPath("ffplay"); err == nil {
		return bin, []string{"-nodisp", "-autoexit", "-loglevel", "quiet", "-ss", sec, path}, nil
	}
	if bin, err := lookPath("mpv"); err == nil {
		return bin, []string{"--no-video", "--really-quiet", "--start=" + sec, path}, nil
	}
	return "", nil, errors.New("no audio player found (install ffmpeg or mpv)")
}

// PlayAudioAt starts audio-only playback of path from startAt in its own
// process group so Stop can terminate it cleanly.
func PlayAudioAt(ctx context.Context, path string, startAt time.Duration) (*exec.Cmd, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bin, args, err := audioAtCommand(path, startAt)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, io.Discard, io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = killProcessGroupGraceful(cmd)
	cmd.WaitDelay = time.Second
	if err := startCmd(cmd); err != nil {
		return nil, err
	}
	return cmd, nil
}

func killProcessGroupNow(cmd *exec.Cmd) func() error {
	return func() error {
		if cmd == nil || cmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
}

func killProcessGroupGraceful(cmd *exec.Cmd) func() error {
	return func() error {
		if cmd == nil || cmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		return err
	}
}

func ignoreSignalExit(err error) error {
	if err == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return nil
	}
	return err
}

func writeFileAtomicUnique(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".poster-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

func formatFFmpegSeconds(d time.Duration) string {
	if d <= 0 {
		return "0"
	}
	s := strconv.FormatFloat(d.Seconds(), 'f', 3, 64)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	if s == "" || s == "-0" {
		return "0"
	}
	return s
}

func parseFrameRate(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" || strings.EqualFold(s, "n/a") {
		return 0
	}
	if numStr, denStr, ok := strings.Cut(s, "/"); ok {
		num, err1 := strconv.ParseFloat(strings.TrimSpace(numStr), 64)
		den, err2 := strconv.ParseFloat(strings.TrimSpace(denStr), 64)
		if err1 != nil || err2 != nil || den <= 0 || num <= 0 {
			return 0
		}
		v := num / den
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return 0
		}
		return v
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func parseDurationSeconds(s string) time.Duration {
	s = strings.TrimSpace(s)
	if s == "" || strings.EqualFold(s, "n/a") {
		return 0
	}
	sec, err := strconv.ParseFloat(s, 64)
	if err != nil || sec <= 0 || math.IsNaN(sec) || math.IsInf(sec, 0) {
		return 0
	}
	maxSec := float64(math.MaxInt64) / float64(time.Second)
	if sec >= maxSec {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(math.Round(sec * float64(time.Second)))
}
