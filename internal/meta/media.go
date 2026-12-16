package meta

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"math"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
	"go.mau.fi/whatsmeow/proto/waMediaTransport"
	"go.mau.fi/whatsmeow/proto/waMsgApplication"
	"google.golang.org/protobuf/proto"

	"go.mau.fi/mautrix-meta/pkg/messagix"
	"go.mau.fi/mautrix-meta/pkg/messagix/httpclient"
	"go.mau.fi/mautrix-meta/pkg/messagix/methods"
	"go.mau.fi/mautrix-meta/pkg/messagix/socket"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"
	"go.mau.fi/mautrix-meta/pkg/messagix/useragent"

	"github.com/truong/messenger-tui/internal/media"
)

// MediaKind classifies an attachment.
type MediaKind int

const (
	MediaImage MediaKind = iota
	MediaSticker
	MediaGIF
	MediaVoice
	MediaVideo
	MediaFile
)

// Label is a short placeholder such as "[photo]".
func (k MediaKind) Label() string {
	return [...]string{"[photo]", "[sticker]", "[GIF]", "[voice message]", "[video]", "[file]"}[k]
}

// IsVisual reports whether the attachment can be drawn as an image.
func (k MediaKind) IsVisual() bool { return k == MediaImage || k == MediaSticker || k == MediaGIF }

// Media is one attachment. Fetch it with Client.MediaPath.
type Media struct {
	Kind     MediaKind
	MimeType string
	Width    int
	Height   int
	Duration time.Duration
	Waveform []byte
	FileName string

	key             string
	url             string // plain chats: Facebook CDN URL
	fallbackURL     string // plain fallback URL when primary download fails
	receiverFetchID string // E2EE receiver-fetch sticker ID (resolved via messagix OHTTP)
	objectID        string // WA attachment object ID (for archive DirectPath patching)
	transport       *waMediaTransport.WAMediaTransport_Integral
	waType          whatsmeow.MediaType
}

// Key identifies the attachment (stable across runs, used for caching).
func (m Media) Key() string { return m.key }

// Downloadable reports whether MediaPath can fetch it.
func (m Media) Downloadable() bool {
	return m.url != "" || m.transport != nil || m.receiverFetchID != ""
}

func plainMedia(kind MediaKind, fbid, url, mime string, w, h, durMs int64, name string) Media {
	key := "fb:" + fbid
	if fbid == "" {
		base, query, hasQuery := strings.Cut(url, "?")
		if hasQuery && strings.HasSuffix(base, "/safe_image.php") && query != "" {
			sum := sha256.Sum256([]byte(url))
			key = "fburl:" + base + "#" + hex.EncodeToString(sum[:8])
		} else {
			key = "fburl:" + base
		}
	}
	return Media{Kind: kind, MimeType: mime, Width: int(w), Height: int(h), Duration: time.Duration(durMs) * time.Millisecond, FileName: name, key: key, url: url}
}

func kindForAttachment(t table.AttachmentType, mime string) MediaKind {
	switch t {
	case table.AttachmentTypeImage, table.AttachmentTypeEphemeralImage:
		return MediaImage
	case table.AttachmentTypeAnimatedImage:
		return MediaGIF
	case table.AttachmentTypeSticker, table.AttachmentTypeSelfieSticker, table.AttachmentTypeThirdPartySticker:
		return MediaSticker
	case table.AttachmentTypeAudio, table.AttachmentTypeSoundBite:
		return MediaVoice
	case table.AttachmentTypeVideo, table.AttachmentTypeEphemeralVideo:
		return MediaVideo
	}
	if strings.HasPrefix(mime, "image/") {
		return MediaImage
	}
	if strings.HasPrefix(mime, "video/") {
		return MediaVideo
	}
	return MediaFile
}

// plainMediaLocked extracts attachments from a plain (Lightspeed) message.
func plainMediaOf(wm *table.WrappedMessage) []Media {
	var out []Media
	for _, a := range wm.BlobAttachments {
		kind := kindForAttachment(a.AttachmentType, a.AttachmentMimeType)
		url, mime := a.PreviewUrl, a.PreviewUrlMimeType
		w, h := a.PreviewWidth, a.PreviewHeight
		if kind == MediaVoice || kind == MediaVideo || kind == MediaFile || url == "" {
			url, mime = a.PlayableUrl, a.PlayableUrlMimeType
		}
		if url == "" {
			url = firstNonEmpty(a.PreviewUrlFallback, a.PlayableUrlFallback)
		}
		out = append(out, plainMedia(kind, a.AttachmentFbid, url, firstNonEmpty(mime, a.AttachmentMimeType), w, h, a.PlayableDurationMs, a.Filename))
	}
	for _, a := range wm.Attachments {
		kind := kindForAttachment(a.AttachmentType, a.ImageUrlMimeType)
		url, mime := a.PreviewUrl, a.PreviewUrlMimeType
		if kind == MediaVoice || kind == MediaVideo || url == "" {
			url, mime = a.PlayableUrl, a.PlayableUrlMimeType
		}
		if url == "" {
			url = firstNonEmpty(a.ImageUrl, a.PreviewUrlFallback, a.PlayableUrlFallback, a.ImageUrlFallback)
		}
		out = append(out, plainMedia(kind, a.AttachmentFbid, url, mime, a.PreviewWidth, a.PreviewHeight, a.PlayableDurationMs, a.Filename))
	}
	for _, s := range wm.Stickers {
		var url, mime, fallback string
		if s.PlayableUrl != "" && !strings.HasPrefix(strings.ToLower(s.PlayableUrlMimeType), "video/") {
			url = s.PlayableUrl
			mime = firstNonEmpty(s.PlayableUrlMimeType, s.PreviewUrlMimeType, s.ImageUrlMimeType)
			fallback = firstNonEmpty(s.PreviewUrl, s.ImageUrl, s.PlayableUrlFallback, s.PreviewUrlFallback, s.ImageUrlFallback)
		} else {
			url = firstNonEmpty(s.PreviewUrl, s.ImageUrl, s.PlayableUrl, s.PreviewUrlFallback, s.ImageUrlFallback, s.PlayableUrlFallback)
			mime = firstNonEmpty(s.PreviewUrlMimeType, s.ImageUrlMimeType, s.PlayableUrlMimeType)
			fallback = firstNonEmpty(s.ImageUrl, s.PreviewUrlFallback, s.ImageUrlFallback, s.PlayableUrlFallback)
		}
		if url == "" {
			continue
		}
		if fallback == url {
			fallback = ""
		}
		md := plainMedia(MediaSticker, s.AttachmentFbid, url, mime, s.PreviewWidth, s.PreviewHeight, 0, s.AccessibilitySummaryText)
		md.fallbackURL = fallback
		out = append(out, md)
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// waMediaFromTransport builds Media for an encrypted attachment.
func waMediaFromTransport(kind MediaKind, t *waMediaTransport.WAMediaTransport, waType whatsmeow.MediaType) Media {
	m := Media{
		Kind:      kind,
		MimeType:  t.GetAncillary().GetMimetype(),
		objectID:  t.GetAncillary().GetObjectID(),
		transport: t.GetIntegral(),
		waType:    waType,
	}
	if sha := t.GetIntegral().GetFileSHA256(); len(sha) > 0 {
		m.key = "wa:" + hex.EncodeToString(sha)
	} else {
		m.key = "wa:" + t.GetAncillary().GetObjectID()
	}
	return m
}

// consumerMedia extracts attachments from an encrypted message.
func consumerMedia(c *waConsumerApplication.ConsumerApplication_Content) []Media {
	switch v := c.GetContent().(type) {
	case *waConsumerApplication.ConsumerApplication_Content_ImageMessage:
		if t, err := v.ImageMessage.Decode(); err == nil {
			m := waMediaFromTransport(MediaImage, t.GetIntegral().GetTransport(), whatsmeow.MediaImage)
			m.Width, m.Height = int(t.GetAncillary().GetWidth()), int(t.GetAncillary().GetHeight())
			return []Media{m}
		}
	case *waConsumerApplication.ConsumerApplication_Content_StickerMessage:
		if t, err := v.StickerMessage.Decode(); err == nil {
			w, h := int(t.GetAncillary().GetWidth()), int(t.GetAncillary().GetHeight())
			if w <= 0 {
				w = 96
			}
			if h <= 0 {
				h = 96
			}
			if rfID := firstNonEmpty(t.GetAncillary().GetReceiverFetchID(), t.GetIntegral().GetReceiverFetchID()); rfID != "" {
				return []Media{{
					Kind:            MediaSticker,
					Width:           w,
					Height:          h,
					key:             "rf:" + rfID,
					receiverFetchID: rfID,
				}}
			}
			if tr := t.GetIntegral().GetTransport(); tr != nil {
				m := waMediaFromTransport(MediaSticker, tr, whatsmeow.MediaImage)
				m.Width, m.Height = w, h
				return []Media{m}
			}
		}
	case *waConsumerApplication.ConsumerApplication_Content_AudioMessage:
		if t, err := v.AudioMessage.Decode(); err == nil {
			m := waMediaFromTransport(MediaVoice, t.GetIntegral().GetTransport(), whatsmeow.MediaAudio)
			m.Duration = time.Duration(t.GetAncillary().GetSeconds()) * time.Second
			m.Waveform = t.GetAncillary().GetWaveform()
			return []Media{m}
		}
	case *waConsumerApplication.ConsumerApplication_Content_VideoMessage:
		if t, err := v.VideoMessage.Decode(); err == nil {
			kind := MediaVideo
			if t.GetAncillary().GetGifPlayback() {
				kind = MediaGIF
			}
			m := waMediaFromTransport(kind, t.GetIntegral().GetTransport(), whatsmeow.MediaVideo)
			m.Width, m.Height = int(t.GetAncillary().GetWidth()), int(t.GetAncillary().GetHeight())
			m.Duration = time.Duration(t.GetAncillary().GetSeconds()) * time.Second
			if m.Kind == MediaVideo && strings.HasPrefix(m.MimeType, "image/") {
				if m.MimeType == "image/gif" {
					m.Kind = MediaGIF
				} else {
					m.Kind = MediaImage
				}
			}
			return []Media{m}
		}
	case *waConsumerApplication.ConsumerApplication_Content_DocumentMessage:
		if t, err := v.DocumentMessage.Decode(); err == nil {
			m := waMediaFromTransport(MediaFile, t.GetIntegral().GetTransport(), whatsmeow.MediaDocument)
			m.FileName = v.DocumentMessage.GetFileName()
			return []Media{m}
		}
	}
	return nil
}

// MaxMediaSize caps downloads.
const MaxMediaSize = 100 << 20

type limitedFile struct {
	*os.File
	max int64
}

func (lf *limitedFile) Write(p []byte) (int, error) {
	off, err := lf.File.Seek(0, io.SeekCurrent)
	if err != nil {
		return 0, err
	}
	if off < 0 || off > lf.max || int64(len(p)) > lf.max-off {
		return 0, fmt.Errorf("attachment exceeds %d byte limit", lf.max)
	}
	return lf.File.Write(p)
}

func (lf *limitedFile) WriteAt(p []byte, off int64) (int, error) {
	if off < 0 || off > lf.max || int64(len(p)) > lf.max-off {
		return 0, fmt.Errorf("attachment exceeds %d byte limit", lf.max)
	}
	return lf.File.WriteAt(p, off)
}

func (lf *limitedFile) Truncate(size int64) error {
	if size < 0 || size > lf.max {
		return fmt.Errorf("attachment exceeds %d byte limit", lf.max)
	}
	return lf.File.Truncate(size)
}

// MediaPath downloads (and for encrypted chats decrypts) an attachment into
// ~/.cache/messenger-tui/media and returns the local file path. Files that
// are already cached are returned immediately.
func (c *Client) MediaPath(ctx context.Context, m Media) (string, error) {
	if !m.Downloadable() {
		return "", errors.New("this attachment can't be downloaded")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dir, err := media.CacheDir()
	if err != nil {
		return "", err
	}
	if m.receiverFetchID != "" {
		for _, ext := range []string{".webp", ".png", ".gif", ".jpg", ".bin"} {
			cached := media.CachePath(dir, m.key, ext)
			if st, serr := os.Stat(cached); serr == nil && st.Size() > 0 {
				now := time.Now()
				_ = os.Chtimes(cached, now, now)
				return cached, nil
			}
		}
		var rfURL, rfMime string
		if c.receiverFetchHook != nil {
			rfURL, rfMime, err = c.receiverFetchHook(ctx, m.receiverFetchID)
		} else if c.mx == nil {
			err = errors.New("messenger client isn't connected")
		} else {
			var rfm *messagix.ReceiverFetchMedia
			rfm, err = c.mx.FetchReceiverFetchMedia(ctx, m.receiverFetchID)
			if err == nil {
				rfURL, rfMime = rfm.URL, rfm.MimeType
			}
		}
		if err != nil {
			return "", fmt.Errorf("fetching sticker %s: %w", m.receiverFetchID, err)
		}
		if !c.skipAttachmentHostCheck {
			if err := checkAttachmentURL(rfURL); err != nil {
				return "", fmt.Errorf("downloading sticker: %w", err)
			}
		}
		httpCli := attachmentHTTP
		if c.skipAttachmentHostCheck {
			httpCli = http.DefaultClient
		}
		dst, err := downloadURLToFile(ctx, httpCli, rfURL, rfMime, dir, func(sniffMIME string) string {
			return media.CachePath(dir, m.key, media.ExtFor(firstNonEmpty(rfMime, sniffMIME)))
		}, MaxMediaSize)
		if err != nil {
			return "", fmt.Errorf("downloading sticker: %w", err)
		}
		return dst, nil
	}
	path := media.CachePath(dir, m.key, media.ExtFor(m.MimeType))
	if st, err := os.Stat(path); err == nil && st.Size() > 0 {
		now := time.Now()
		_ = os.Chtimes(path, now, now)
		return path, nil
	}
	if m.transport != nil {
		cli := c.e2eeClient()
		if cli == nil {
			return "", errors.New("encrypted chats aren't connected yet")
		}
		f, err := os.CreateTemp(dir, ".e2ee-*.tmp")
		if err != nil {
			return "", err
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
			return "", err
		}
		lf := &limitedFile{File: f, max: MaxMediaSize}
		if derr := cli.DownloadFBToFile(ctx, m.transport, m.waType, lf); derr != nil {
			_ = f.Close()
			return "", fmt.Errorf("downloading attachment: %w", derr)
		}
		st, serr := f.Stat()
		if serr != nil {
			_ = f.Close()
			return "", fmt.Errorf("downloading attachment: %w", serr)
		}
		if st.Size() <= 0 {
			_ = f.Close()
			return "", errors.New("downloading attachment: encrypted payload was empty")
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return "", err
		}
		if err := f.Close(); err != nil {
			return "", err
		}
		if err := os.Rename(tmp, path); err != nil {
			return "", err
		}
		cleanup = false
		return path, nil
	}
	if m.url == "local" {
		return "", errors.New("local attachment is no longer in cache")
	}
	fetchPlainURL := func(rawURL string) (string, error) {
		if !c.skipAttachmentHostCheck {
			if err := checkAttachmentURL(rawURL); err != nil {
				return "", err
			}
		}
		httpCli := attachmentHTTP
		if c.skipAttachmentHostCheck {
			httpCli = http.DefaultClient
		}
		return downloadURLToFile(ctx, httpCli, rawURL, m.MimeType, dir, func(string) string { return path }, MaxMediaSize)
	}
	dst, err := fetchPlainURL(m.url)
	if err != nil && m.fallbackURL != "" && m.fallbackURL != m.url {
		if fbDst, ferr := fetchPlainURL(m.fallbackURL); ferr == nil {
			dst, err = fbDst, nil
		}
	}
	if err != nil {
		return "", fmt.Errorf("downloading attachment: %w", err)
	}
	return dst, nil
}

// attachmentHostSuffixes lists the hosts server-provided attachment URLs may
// point at. Anything else is refused so a crafted message cannot make the
// client fetch from an arbitrary or local address.
var attachmentHostSuffixes = []string{
	"fbcdn.net", "facebook.com", "fbsbx.com", "messenger.com", "cdninstagram.com", "fb.com",
}

// attachmentHTTP applies a per-hop host and https check on redirects.
var attachmentHTTP = &http.Client{
	Timeout: 2 * time.Minute,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		return checkAttachmentURL(req.URL.String())
	},
}

func checkAttachmentURL(raw string) error {
	u, err := neturl.Parse(raw)
	if err != nil {
		return fmt.Errorf("bad attachment URL: %w", err)
	}
	if u.Scheme != "https" {
		return fmt.Errorf("refusing non-https attachment URL (host %q)", u.Hostname())
	}
	host := strings.ToLower(u.Hostname())
	for _, suf := range attachmentHostSuffixes {
		if host == suf || strings.HasSuffix(host, "."+suf) {
			return nil
		}
	}
	return fmt.Errorf("refusing attachment from unexpected host %q", host)
}

var fetchHTTP = media.NewSafeHTTPClient(2 * time.Minute)

func downloadURLToFile(ctx context.Context, client *http.Client, rawURL, mime, dstDir string, finalPath func(sniffMIME string) string, maxBytes int64) (string, error) {
	if maxBytes <= 0 {
		return "", errors.New("download size limit must be positive")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "*/*")
	if strings.HasPrefix(mime, "image/") {
		req.Header.Set("Accept", "image/avif,image/webp,*/*")
	}
	req.Header.Set("User-Agent", useragent.UserAgent)
	req.Header.Set("Sec-Fetch-Mode", "no-cors")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d (the link may have expired; reopen the chat)", resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return "", fmt.Errorf("attachment is too large (%d bytes, limit %d)", resp.ContentLength, maxBytes)
	}

	var head [512]byte
	headLimit := len(head)
	if maxBytes < int64(len(head)) {
		headLimit = int(maxBytes) + 1
	}
	n := 0
	for n < headLimit {
		nr, rerr := resp.Body.Read(head[n:headLimit])
		n += nr
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}
	if n == 0 {
		return "", errors.New("attachment download returned empty body")
	}
	if int64(n) > maxBytes {
		return "", fmt.Errorf("attachment exceeds %d byte limit", maxBytes)
	}
	sniff := http.DetectContentType(head[:n])

	f, err := os.CreateTemp(dstDir, ".dl-*.tmp")
	if err != nil {
		return "", err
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
		return "", err
	}
	if n > 0 {
		if _, err := f.Write(head[:n]); err != nil {
			_ = f.Close()
			return "", err
		}
	}
	remaining := maxBytes - int64(n) + 1
	written, err := io.Copy(f, io.LimitReader(resp.Body, remaining))
	if err != nil {
		_ = f.Close()
		return "", err
	}
	if int64(n)+written > maxBytes {
		_ = f.Close()
		return "", fmt.Errorf("attachment exceeds %d byte limit", maxBytes)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	dst := finalPath(sniff)
	if err := os.Rename(tmp, dst); err != nil {
		return "", err
	}
	cleanup = false
	return dst, nil
}

func readFileBounded(path string, maxBytes int64) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", filepath.Base(path))
	}
	if st.Size() > maxBytes {
		return nil, fmt.Errorf("%s is too large (%d bytes, limit %d)", filepath.Base(path), st.Size(), maxBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	stOpen, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !stOpen.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", filepath.Base(path))
	}
	if stOpen.Size() > maxBytes {
		return nil, fmt.Errorf("%s is too large (%d bytes, limit %d)", filepath.Base(path), stOpen.Size(), maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s is too large (exceeds %d byte limit)", filepath.Base(path), maxBytes)
	}
	return data, nil
}

// --- sending ---

// SendImage sends a photo from a local file.
func (c *Client) SendImage(ctx context.Context, chat Chat, path string) (Message, error) {
	data, err := readFileBounded(path, MaxMediaSize)
	if err != nil {
		return Message{}, err
	}
	mime := http.DetectContentType(data)
	if !strings.HasPrefix(mime, "image/") {
		return Message{}, fmt.Errorf("%s doesn't look like an image (%s)", filepath.Base(path), mime)
	}
	cfg, _, _ := image.DecodeConfig(bytes.NewReader(data))
	att := Media{Kind: MediaImage, MimeType: mime, Width: cfg.Width, Height: cfg.Height, FileName: filepath.Base(path)}
	return c.sendMedia(ctx, chat, data, att)
}

// SendVoice sends a voice clip (AAC in MP4, "audio/mp4").
func (c *Client) SendVoice(ctx context.Context, chat Chat, path string, duration time.Duration, waveform []byte) (Message, error) {
	data, err := readFileBounded(path, MaxMediaSize)
	if err != nil {
		return Message{}, err
	}
	att := Media{Kind: MediaVoice, MimeType: "audio/mp4", Duration: duration, Waveform: waveform, FileName: "voice-message.m4a"}
	return c.sendMedia(ctx, chat, data, att)
}

// SendGIF sends an animated GIF from a local file.
func (c *Client) SendGIF(ctx context.Context, chat Chat, path string) (Message, error) {
	data, err := readFileBounded(path, MaxMediaSize)
	if err != nil {
		return Message{}, err
	}
	if mime := http.DetectContentType(data); mime != "image/gif" {
		return Message{}, fmt.Errorf("%s isn't a GIF (%s)", filepath.Base(path), mime)
	}
	cfg, _, _ := image.DecodeConfig(bytes.NewReader(data))
	return c.sendMedia(ctx, chat, data, Media{Kind: MediaGIF, MimeType: "image/gif", Width: cfg.Width, Height: cfg.Height, FileName: filepath.Base(path)})
}

// SendFile sends any file as a document attachment.
func (c *Client) SendFile(ctx context.Context, chat Chat, path string) (Message, error) {
	data, err := readFileBounded(path, MaxMediaSize)
	if err != nil {
		return Message{}, err
	}
	mime := http.DetectContentType(data)
	if ext := media.ExtFor(mime); ext == ".bin" && strings.HasPrefix(mime, "text/plain") {
		mime = "text/plain"
	}
	return c.sendMedia(ctx, chat, data, Media{Kind: MediaFile, MimeType: mime, FileName: filepath.Base(path)})
}

// SendVideo sends a video clip from a local file.
func (c *Client) SendVideo(ctx context.Context, chat Chat, path string) (Message, error) {
	data, err := readFileBounded(path, MaxMediaSize)
	if err != nil {
		return Message{}, err
	}
	mime, err := detectVideoMIME(path, data)
	if err != nil {
		return Message{}, err
	}
	att := Media{
		Kind:     MediaVideo,
		MimeType: mime,
		FileName: filepath.Base(path),
	}
	if info, err := media.ProbeVideo(ctx, path); err == nil {
		att.Width = info.Width
		att.Height = info.Height
		att.Duration = info.Duration
	}
	return c.sendMediaWithSource(ctx, chat, data, att, path)
}

func detectVideoMIME(path string, data []byte) (string, error) {
	name := filepath.Base(path)
	if len(data) == 0 {
		return "", fmt.Errorf("%s is empty", name)
	}
	ext := strings.ToLower(filepath.Ext(path))
	detected := strings.ToLower(strings.TrimSpace(strings.Split(http.DetectContentType(data), ";")[0]))

	// ISO BMFF containers (MP4, QuickTime MOV, 3GP, M4V, plus non-video M4A/HEIC/AVIF).
	if len(data) >= 12 && string(data[4:8]) == "ftyp" {
		brand := string(data[8:12])
		switch brand {
		case "M4A ", "M4B ", "M4P ", "F4A ", "F4B ":
			return "", fmt.Errorf("%s doesn't look like a video (audio/mp4)", name)
		case "avif", "avis", "heic", "heix", "heim", "heis", "mif1", "msf1", "jp2 ", "jpx ", "jpm ", "crx ":
			return "", fmt.Errorf("%s doesn't look like a video (image container %q)", name, strings.TrimSpace(brand))
		case "qt  ":
			return "video/quicktime", nil
		case "M4V ":
			return "video/mp4", nil
		}
		if strings.HasPrefix(brand, "3gp") || strings.HasPrefix(brand, "3g2") {
			return "video/3gpp", nil
		}
		if isAudioExt(ext) || isImageExt(ext) {
			return "", fmt.Errorf("%s doesn't look like a video (%s)", name, ext)
		}
		switch brand {
		case "isom", "iso2", "iso3", "iso4", "iso5", "iso6", "mp41", "mp42", "mp71", "mp4v", "avc1", "av01", "hev1", "hvc1", "dash", "f4v ", "MSNV", "nvr1", "kddi":
			return "video/mp4", nil
		}
		if detected == "video/mp4" {
			return "video/mp4", nil
		}
		return "", fmt.Errorf("%s doesn't look like a video (ftyp %q)", name, strings.TrimSpace(brand))
	}

	// Classic QuickTime MOV without an ftyp box.
	if len(data) >= 8 && (ext == ".mov" || ext == ".qt") {
		switch string(data[4:8]) {
		case "moov", "mdat", "wide", "free", "skip", "pnot":
			return "video/quicktime", nil
		}
	}

	// Matroska / WebM (EBML header).
	if len(data) >= 4 && data[0] == 0x1a && data[1] == 0x45 && data[2] == 0xdf && data[3] == 0xa3 {
		head := data[:min(len(data), 128)]
		switch {
		case bytes.Contains(head, []byte("webm")):
			return "video/webm", nil
		case bytes.Contains(head, []byte("matroska")) || ext == ".mkv":
			return "video/x-matroska", nil
		default:
			return "video/webm", nil
		}
	}

	// AVI (RIFF....AVI ).
	if len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "AVI " {
		return "video/x-msvideo", nil
	}

	// FLV.
	if len(data) >= 4 && string(data[0:3]) == "FLV" && data[3] == 0x01 {
		return "video/x-flv", nil
	}

	// Ogg video (.ogv only, so .ogg/.opus audio isn't accepted as video).
	if len(data) >= 4 && string(data[0:4]) == "OggS" && ext == ".ogv" {
		return "video/ogg", nil
	}

	// MPEG program or video stream.
	if len(data) >= 4 && data[0] == 0x00 && data[1] == 0x00 && data[2] == 0x01 && (data[3] == 0xba || data[3] == 0xb3) {
		return "video/mpeg", nil
	}

	if strings.HasPrefix(detected, "video/") {
		if detected == "video/avi" {
			return "video/x-msvideo", nil
		}
		return detected, nil
	}
	return "", fmt.Errorf("%s doesn't look like a video (%s)", name, detected)
}

func isAudioExt(ext string) bool {
	switch ext {
	case ".m4a", ".mp3", ".wav", ".ogg", ".opus", ".flac", ".aac":
		return true
	}
	return false
}

func isImageExt(ext string) bool {
	switch ext {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".avif", ".heic", ".heif":
		return true
	}
	return false
}

// FetchURL downloads a GIF or image link (for example a GIPHY link) into
// the cache so it can be sent like a local file.
func FetchURL(ctx context.Context, url string) (string, error) {
	if err := media.CheckPublicHTTPURL(url); err != nil {
		return "", err
	}
	dir, err := media.CacheDir()
	if err != nil {
		return "", err
	}
	return downloadURLToFile(ctx, fetchHTTP, url, "image/gif", dir, func(sniff string) string {
		return media.CachePath(dir, "link:"+url, media.ExtFor(sniff))
	}, MaxMediaSize)
}

var sentMediaSeq atomic.Int64

func (c *Client) sendMedia(ctx context.Context, chat Chat, data []byte, att Media) (Message, error) {
	return c.sendMediaWithSource(ctx, chat, data, att, "")
}

func (c *Client) sendMediaWithSource(ctx context.Context, chat Chat, data []byte, att Media, sourcePath string) (Message, error) {
	m := Message{ChatID: chat.ID, SenderID: c.me.FBID, SenderName: c.me.Name, FromMe: true, Time: time.Now(), Encrypted: chat.Encrypted, Text: att.Kind.Label()}
	var thumbData []byte
	if chat.Encrypted {
		var (
			id  string
			ts  time.Time
			err error
		)
		if c.sendMediaE2EEHook != nil {
			id, ts, thumbData, err = c.sendMediaE2EEHook(ctx, chat, data, att, sourcePath)
		} else {
			id, ts, thumbData, err = c.sendMediaE2EE(ctx, chat, data, att, sourcePath)
		}
		if err != nil {
			return Message{}, err
		}
		m.ID = id
		if !ts.IsZero() {
			m.Time = ts
		}
	} else {
		var (
			id  string
			err error
		)
		if c.sendMediaPlainHook != nil {
			id, err = c.sendMediaPlainHook(ctx, chat, data, att)
		} else {
			id, err = c.sendMediaPlain(ctx, chat, data, att)
		}
		if err != nil {
			return Message{}, err
		}
		m.ID = id
	}
	// Cache our own copy so it shows immediately without a download.
	if dir, err := media.CacheDir(); err == nil {
		att.key = fmt.Sprintf("sent:%d-%d", time.Now().UnixNano(), sentMediaSeq.Add(1))
		_ = media.WriteFileAtomic(media.CachePath(dir, att.key, media.ExtFor(att.MimeType)), data)
		if att.Kind == MediaVideo && len(thumbData) > 0 {
			_ = media.WriteFileAtomic(media.CachePath(dir, "poster:"+att.key, ".jpg"), thumbData)
		}
		att.url = "local"
	}
	m.Media = []Media{att}
	c.recordOutgoing(chat, m)
	return m, nil
}

func buildPlainMediaUpload(att Media, data []byte) *httpclient.MercuryUploadMedia {
	upload := &httpclient.MercuryUploadMedia{
		Filename:    att.FileName,
		MimeType:    att.MimeType,
		MediaData:   data,
		IsVoiceClip: att.Kind == MediaVoice,
	}
	if att.Kind == MediaVoice && len(att.Waveform) > 0 {
		upload.WaveformData = waveformData(att.Waveform, att.Duration)
	}
	return upload
}

func buildPlainMediaTask(threadID, otid, fbid int64) *socket.SendMessageTask {
	return &socket.SendMessageTask{
		ThreadId:         threadID,
		Otid:             otid,
		Source:           table.MESSENGER_INBOX_IN_THREAD,
		InitiatingSource: table.FACEBOOK_INBOX,
		SendType:         table.MEDIA,
		SyncGroup:        1,
		AttachmentFBIds:  []int64{fbid},
	}
}

func (c *Client) sendMediaPlain(ctx context.Context, chat Chat, data []byte, att Media) (string, error) {
	if err := c.plainReady.WaitTimeoutCtx(ctx, ConnectTimeout); err != nil {
		return "", fmt.Errorf("not connected to Messenger: %w", err)
	}
	upload := buildPlainMediaUpload(att, data)
	resp, err := c.mx.GetHTTP().SendMercuryUploadRequest(ctx, chat.ID, upload)
	if err != nil {
		return "", fmt.Errorf("uploading: %w", err)
	}
	var fbid int64
	if resp != nil && resp.Payload.RealMetadata != nil {
		fbid = resp.Payload.RealMetadata.GetFbId()
	}
	if fbid == 0 {
		return "", errors.New("upload didn't return an attachment ID")
	}
	if err := c.mx.WaitUntilCanSendMessages(ctx, 15*time.Second); err != nil {
		return "", err
	}
	otid := methods.GenerateEpochID()
	res, err := c.mx.ExecuteTasks(ctx, buildPlainMediaTask(chat.ID, otid, fbid))
	if err != nil {
		return "", fmt.Errorf("sending: %w", err)
	}
	otidStr := strconv.FormatInt(otid, 10)
	if res != nil {
		for _, r := range res.LSReplaceOptimsiticMessage {
			if r.OfflineThreadingId == otidStr {
				return r.MessageId, nil
			}
		}
	}
	return "", nil
}

func waveformData(wave []byte, d time.Duration) *httpclient.WaveformData {
	wd := &httpclient.WaveformData{Amplitudes: make([]float64, len(wave)), SamplingFrequency: 9}
	if ms := d.Milliseconds(); ms > 0 {
		wd.SamplingFrequency = max(int(math.Round(float64(len(wave))*1000/float64(ms))), 1)
	}
	for i, a := range wave {
		wd.Amplitudes[i] = float64(a) / 255
	}
	return wd
}

func e2eeMediaType(kind MediaKind) whatsmeow.MediaType {
	switch kind {
	case MediaVoice:
		return whatsmeow.MediaAudio
	case MediaGIF, MediaVideo:
		// Matches mautrix-meta (pkg/msgconv/to-whatsapp.go): both real videos
		// and Messenger E2EE GIFs upload as MediaVideo inside a VideoMessage.
		return whatsmeow.MediaVideo
	case MediaFile:
		return whatsmeow.MediaDocument
	default:
		return whatsmeow.MediaImage
	}
}

func clampThumbDimensions(w, h int) (int, int) {
	if w <= 0 || h <= 0 {
		return 400, 400
	}
	if w > 400 || h > 400 {
		if w >= h {
			return 400, max(1, h*400/max(w, 1))
		}
		return max(1, w*400/max(h, 1)), 400
	}
	return w, h
}

func buildE2EEThumbnail(att Media, thumbUp *whatsmeow.UploadResponse, thumbW, thumbH int, now time.Time) *waMediaTransport.WAMediaTransport_Ancillary_Thumbnail {
	if thumbUp != nil {
		w, h := thumbW, thumbH
		if w <= 0 || h <= 0 {
			w, h = clampThumbDimensions(att.Width, att.Height)
		}
		return &waMediaTransport.WAMediaTransport_Ancillary_Thumbnail{
			DownloadableThumbnail: &waMediaTransport.WAMediaTransport_Ancillary_Thumbnail_DownloadableThumbnail{
				FileSHA256:        thumbUp.FileSHA256,
				FileEncSHA256:     thumbUp.FileEncSHA256,
				DirectPath:        proto.String(thumbUp.DirectPath),
				MediaKey:          thumbUp.MediaKey,
				MediaKeyTimestamp: proto.Int64(now.Unix()),
				ObjectID:          proto.String(thumbUp.ObjectID),
			},
			ThumbnailWidth:  proto.Uint32(uint32(w)),
			ThumbnailHeight: proto.Uint32(uint32(h)),
		}
	}
	w, h := clampThumbDimensions(att.Width, att.Height)
	return &waMediaTransport.WAMediaTransport_Ancillary_Thumbnail{
		ThumbnailWidth:  proto.Uint32(uint32(w)),
		ThumbnailHeight: proto.Uint32(uint32(h)),
	}
}

func videoDurationSeconds(d time.Duration) *uint32 {
	if d <= 0 {
		return nil
	}
	secs := (d + time.Second - 1) / time.Second
	if secs <= 0 {
		secs = 1
	}
	if secs > math.MaxUint32 {
		secs = math.MaxUint32
	}
	return proto.Uint32(uint32(secs))
}

func buildE2EEMediaMessage(
	att Media,
	up whatsmeow.UploadResponse,
	fileLen uint64,
	thumb *waMediaTransport.WAMediaTransport_Ancillary_Thumbnail,
	now time.Time,
) (*waConsumerApplication.ConsumerApplication, error) {
	if thumb == nil {
		thumb = buildE2EEThumbnail(att, nil, 0, 0, now)
	}
	fileLength := proto.Uint64(fileLen)
	if att.Kind == MediaVideo {
		// Matches mautrix-meta (pkg/msgconv/to-whatsapp.go): video transports
		// omit FileLength on WAMediaTransport_Ancillary.
		fileLength = nil
	}
	transport := &waMediaTransport.WAMediaTransport{
		Integral: &waMediaTransport.WAMediaTransport_Integral{
			FileSHA256:        up.FileSHA256,
			MediaKey:          up.MediaKey,
			FileEncSHA256:     up.FileEncSHA256,
			DirectPath:        proto.String(up.DirectPath),
			MediaKeyTimestamp: proto.Int64(now.Unix()),
		},
		Ancillary: &waMediaTransport.WAMediaTransport_Ancillary{
			FileLength: fileLength,
			Mimetype:   proto.String(att.MimeType),
			Thumbnail:  thumb,
			ObjectID:   proto.String(up.ObjectID),
		},
	}
	content := &waConsumerApplication.ConsumerApplication_Content{}
	var err error
	switch att.Kind {
	case MediaVoice:
		audio := &waConsumerApplication.ConsumerApplication_AudioMessage{PTT: proto.Bool(true)}
		err = audio.Set(&waMediaTransport.AudioTransport{
			Integral: &waMediaTransport.AudioTransport_Integral{Transport: transport},
			Ancillary: &waMediaTransport.AudioTransport_Ancillary{
				Seconds:  proto.Uint32(uint32(max(0, int64(math.Round(att.Duration.Seconds()))))),
				Waveform: att.Waveform,
			},
		})
		content.Content = &waConsumerApplication.ConsumerApplication_Content_AudioMessage{AudioMessage: audio}
	case MediaGIF:
		caption := &waCommon.MessageText{}
		video := &waConsumerApplication.ConsumerApplication_VideoMessage{Caption: caption}
		err = video.Set(&waMediaTransport.VideoTransport{
			Integral: &waMediaTransport.VideoTransport_Integral{Transport: transport},
			Ancillary: &waMediaTransport.VideoTransport_Ancillary{
				Width:       proto.Uint32(uint32(max(att.Width, 0))),
				Height:      proto.Uint32(uint32(max(att.Height, 0))),
				Caption:     caption,
				GifPlayback: proto.Bool(true),
				IsHd:        proto.Bool(false),
			},
		})
		content.Content = &waConsumerApplication.ConsumerApplication_Content_VideoMessage{VideoMessage: video}
	case MediaVideo:
		caption := &waCommon.MessageText{}
		video := &waConsumerApplication.ConsumerApplication_VideoMessage{Caption: caption}
		err = video.Set(&waMediaTransport.VideoTransport{
			Integral: &waMediaTransport.VideoTransport_Integral{Transport: transport},
			Ancillary: &waMediaTransport.VideoTransport_Ancillary{
				Width:       proto.Uint32(uint32(max(att.Width, 0))),
				Height:      proto.Uint32(uint32(max(att.Height, 0))),
				Seconds:     videoDurationSeconds(att.Duration),
				Caption:     caption,
				GifPlayback: proto.Bool(false),
				Sidecar:     up.StreamingSidecar,
				IsHd:        proto.Bool(false),
			},
		})
		content.Content = &waConsumerApplication.ConsumerApplication_Content_VideoMessage{VideoMessage: video}
	case MediaFile:
		doc := &waConsumerApplication.ConsumerApplication_DocumentMessage{FileName: proto.String(att.FileName)}
		err = doc.Set(&waMediaTransport.DocumentTransport{
			Integral:  &waMediaTransport.DocumentTransport_Integral{Transport: transport},
			Ancillary: &waMediaTransport.DocumentTransport_Ancillary{},
		})
		content.Content = &waConsumerApplication.ConsumerApplication_Content_DocumentMessage{DocumentMessage: doc}
	default:
		img := &waConsumerApplication.ConsumerApplication_ImageMessage{Caption: &waCommon.MessageText{}}
		err = img.Set(&waMediaTransport.ImageTransport{
			Integral: &waMediaTransport.ImageTransport_Integral{Transport: transport},
			Ancillary: &waMediaTransport.ImageTransport_Ancillary{
				Width:  proto.Uint32(uint32(max(att.Width, 0))),
				Height: proto.Uint32(uint32(max(att.Height, 0))),
			},
		})
		content.Content = &waConsumerApplication.ConsumerApplication_Content_ImageMessage{ImageMessage: img}
	}
	if err != nil {
		return nil, err
	}
	return &waConsumerApplication.ConsumerApplication{
		Payload: &waConsumerApplication.ConsumerApplication_Payload{
			Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{Content: content},
		},
	}, nil
}

func extractVideoThumb(ctx context.Context, path string) ([]byte, int, int) {
	if path == "" {
		return nil, 0, 0
	}
	tmpDir, err := os.MkdirTemp("", "messenger-tui-poster-*")
	if err != nil {
		return nil, 0, 0
	}
	defer os.RemoveAll(tmpDir)
	posterPath, err := media.ExtractVideoPoster(ctx, path, tmpDir, "upload")
	if err != nil {
		return nil, 0, 0
	}
	data, err := readFileBounded(posterPath, MaxMediaSize)
	if err != nil || len(data) == 0 {
		return nil, 0, 0
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return data, 0, 0
	}
	return data, cfg.Width, cfg.Height
}

func (c *Client) sendMediaE2EE(ctx context.Context, chat Chat, data []byte, att Media, sourcePath string) (string, time.Time, []byte, error) {
	if err := c.e2eeReady.WaitTimeoutCtx(ctx, ConnectTimeout); err != nil {
		return "", time.Time{}, nil, fmt.Errorf("not connected to encrypted chats: %w", err)
	}
	cli := c.e2eeClient()
	if cli == nil {
		return "", time.Time{}, nil, errors.New("encrypted chats aren't connected yet")
	}
	up, err := cli.Upload(ctx, data, e2eeMediaType(att.Kind))
	if err != nil {
		return "", time.Time{}, nil, fmt.Errorf("uploading: %w", err)
	}
	now := time.Now()
	var (
		thumbData []byte
		thumbUp   *whatsmeow.UploadResponse
		thumbW    int
		thumbH    int
	)
	if att.Kind == MediaVideo {
		thumbData, thumbW, thumbH = extractVideoThumb(ctx, sourcePath)
		if len(thumbData) > 0 {
			if uploaded, uerr := cli.Upload(ctx, thumbData, whatsmeow.MediaImage); uerr == nil {
				thumbUp = &uploaded
			} else {
				c.log.Warn().Err(uerr).Msg("Failed to upload video thumbnail")
			}
		}
	}
	thumb := buildE2EEThumbnail(att, thumbUp, thumbW, thumbH, now)
	msg, err := buildE2EEMediaMessage(att, up, uint64(len(data)), thumb, now)
	if err != nil {
		return "", time.Time{}, nil, err
	}
	id := makeWAMessageID(methods.GenerateEpochID())
	jid := chatJID(chat)
	meta := &waMsgApplication.MessageApplication_Metadata{}
	resp, err := cli.SendFBMessage(ctx, jid, msg, meta, whatsmeow.SendRequestExtra{ID: id})
	if err != nil {
		return "", time.Time{}, nil, fmt.Errorf("sending encrypted attachment: %w", err)
	}
	c.uploadSentMessageToHistory(ctx, jid, id, msg, meta)
	return id, resp.Timestamp, thumbData, nil
}
