package meta

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
	"go.mau.fi/whatsmeow/proto/waMediaTransport"
	"go.mau.fi/whatsmeow/proto/waMsgApplication"
	"google.golang.org/protobuf/proto"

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

	key       string
	url       string // plain chats: Facebook CDN URL
	transport *waMediaTransport.WAMediaTransport_Integral
	waType    whatsmeow.MediaType
}

// Key identifies the attachment (stable across runs, used for caching).
func (m Media) Key() string { return m.key }

// Downloadable reports whether MediaPath can fetch it.
func (m Media) Downloadable() bool { return m.url != "" || m.transport != nil }

func plainMedia(kind MediaKind, fbid, url, mime string, w, h, durMs int64, name string) Media {
	key := "fb:" + fbid
	if fbid == "" {
		key = "fburl:" + strings.SplitN(url, "?", 2)[0]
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
		out = append(out, plainMedia(kind, a.AttachmentFbid, url, firstNonEmpty(mime, a.AttachmentMimeType), w, h, a.PlayableDurationMs, a.Filename))
	}
	for _, a := range wm.Attachments {
		kind := kindForAttachment(a.AttachmentType, a.ImageUrlMimeType)
		url, mime := a.PreviewUrl, a.PreviewUrlMimeType
		if kind == MediaVoice || kind == MediaVideo || url == "" {
			url, mime = a.PlayableUrl, a.PlayableUrlMimeType
		}
		out = append(out, plainMedia(kind, a.AttachmentFbid, url, mime, a.PreviewWidth, a.PreviewHeight, a.PlayableDurationMs, a.Filename))
	}
	for _, s := range wm.Stickers {
		url := firstNonEmpty(s.PreviewUrl, s.PlayableUrl)
		out = append(out, plainMedia(MediaSticker, "", url, firstNonEmpty(s.PreviewUrlMimeType, s.PlayableUrlMimeType), s.PreviewWidth, s.PreviewHeight, 0, ""))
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
		if t, err := v.StickerMessage.Decode(); err == nil && t.GetAncillary().GetReceiverFetchID() == "" {
			m := waMediaFromTransport(MediaSticker, t.GetIntegral().GetTransport(), whatsmeow.MediaImage)
			m.Width, m.Height = int(t.GetAncillary().GetWidth()), int(t.GetAncillary().GetHeight())
			return []Media{m}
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

// MediaPath downloads (and for encrypted chats decrypts) an attachment into
// ~/.cache/messenger-tui/media and returns the local file path. Files that
// are already cached are returned immediately.
func (c *Client) MediaPath(ctx context.Context, m Media) (string, error) {
	if !m.Downloadable() {
		return "", errors.New("this attachment can't be downloaded")
	}
	dir, err := media.CacheDir()
	if err != nil {
		return "", err
	}
	path := media.CachePath(dir, m.key, media.ExtFor(m.MimeType))
	if st, err := os.Stat(path); err == nil && st.Size() > 0 {
		return path, nil
	}
	var data []byte
	if m.transport != nil {
		c.e2eeMu.Lock()
		cli := c.e2ee
		c.e2eeMu.Unlock()
		if cli == nil {
			return "", errors.New("encrypted chats aren't connected yet")
		}
		data, err = cli.DownloadFB(ctx, m.transport, m.waType)
	} else {
		data, err = downloadURL(ctx, m.url, m.MimeType)
	}
	if err != nil {
		return "", fmt.Errorf("downloading attachment: %w", err)
	}
	if err := media.WriteFileAtomic(path, data); err != nil {
		return "", err
	}
	return path, nil
}

var mediaHTTP = &http.Client{Timeout: 2 * time.Minute}

func downloadURL(ctx context.Context, url, mime string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "*/*")
	if strings.HasPrefix(mime, "image/") {
		req.Header.Set("Accept", "image/avif,image/webp,*/*")
	}
	req.Header.Set("User-Agent", useragent.UserAgent)
	req.Header.Set("Sec-Fetch-Mode", "no-cors")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := mediaHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d (the link may have expired; reopen the chat)", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, MaxMediaSize))
}

// --- sending ---

// SendImage sends a photo from a local file.
func (c *Client) SendImage(ctx context.Context, chat Chat, path string) (Message, error) {
	data, err := os.ReadFile(path)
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
	data, err := os.ReadFile(path)
	if err != nil {
		return Message{}, err
	}
	att := Media{Kind: MediaVoice, MimeType: "audio/mp4", Duration: duration, Waveform: waveform, FileName: "voice-message.m4a"}
	return c.sendMedia(ctx, chat, data, att)
}

// SendGIF sends an animated GIF from a local file.
func (c *Client) SendGIF(ctx context.Context, chat Chat, path string) (Message, error) {
	data, err := os.ReadFile(path)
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
	data, err := os.ReadFile(path)
	if err != nil {
		return Message{}, err
	}
	mime := http.DetectContentType(data)
	if ext := media.ExtFor(mime); ext == ".bin" && strings.HasPrefix(mime, "text/plain") {
		mime = "text/plain"
	}
	return c.sendMedia(ctx, chat, data, Media{Kind: MediaFile, MimeType: mime, FileName: filepath.Base(path)})
}

// FetchURL downloads a GIF or image link (for example a GIPHY link) into
// the cache so it can be sent like a local file.
func FetchURL(ctx context.Context, url string) (string, error) {
	data, err := downloadURL(ctx, url, "image/gif")
	if err != nil {
		return "", err
	}
	dir, err := media.CacheDir()
	if err != nil {
		return "", err
	}
	path := media.CachePath(dir, "link:"+url, media.ExtFor(http.DetectContentType(data)))
	return path, media.WriteFileAtomic(path, data)
}

func (c *Client) sendMedia(ctx context.Context, chat Chat, data []byte, att Media) (Message, error) {
	m := Message{ChatID: chat.ID, SenderID: c.me.FBID, SenderName: c.me.Name, FromMe: true, Time: time.Now(), Encrypted: chat.Encrypted, Text: att.Kind.Label()}
	if chat.Encrypted {
		id, ts, err := c.sendMediaE2EE(ctx, chat, data, att)
		if err != nil {
			return Message{}, err
		}
		m.ID = id
		if !ts.IsZero() {
			m.Time = ts
		}
	} else {
		id, err := c.sendMediaPlain(ctx, chat, data, att)
		if err != nil {
			return Message{}, err
		}
		m.ID = id
	}
	// Cache our own copy so it shows immediately without a download.
	if dir, err := media.CacheDir(); err == nil {
		att.key = "sent:" + strconv.FormatInt(time.Now().UnixNano(), 10)
		_ = media.WriteFileAtomic(media.CachePath(dir, att.key, media.ExtFor(att.MimeType)), data)
		att.url = "local"
	}
	m.Media = []Media{att}
	c.recordOutgoing(chat, m)
	return m, nil
}

func (c *Client) sendMediaPlain(ctx context.Context, chat Chat, data []byte, att Media) (string, error) {
	if err := c.plainReady.WaitTimeoutCtx(ctx, ConnectTimeout); err != nil {
		return "", fmt.Errorf("not connected to Messenger: %w", err)
	}
	upload := &httpclient.MercuryUploadMedia{
		Filename:    att.FileName,
		MimeType:    att.MimeType,
		MediaData:   data,
		IsVoiceClip: att.Kind == MediaVoice,
	}
	if att.Kind == MediaVoice && len(att.Waveform) > 0 {
		upload.WaveformData = waveformData(att.Waveform, att.Duration)
	}
	resp, err := c.mx.GetHTTP().SendMercuryUploadRequest(ctx, chat.ID, upload)
	if err != nil {
		return "", fmt.Errorf("uploading: %w", err)
	}
	fbid := resp.Payload.RealMetadata.GetFbId()
	if fbid == 0 {
		return "", errors.New("upload didn't return an attachment ID")
	}
	if err := c.mx.WaitUntilCanSendMessages(ctx, 15*time.Second); err != nil {
		return "", err
	}
	otid := methods.GenerateEpochID()
	res, err := c.mx.ExecuteTasks(ctx, &socket.SendMessageTask{
		ThreadId:         chat.ID,
		Otid:             otid,
		Source:           table.MESSENGER_INBOX_IN_THREAD,
		InitiatingSource: table.FACEBOOK_INBOX,
		SendType:         table.MEDIA,
		SyncGroup:        1,
		AttachmentFBIds:  []int64{fbid},
	})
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

func (c *Client) sendMediaE2EE(ctx context.Context, chat Chat, data []byte, att Media) (string, time.Time, error) {
	if err := c.e2eeReady.WaitTimeoutCtx(ctx, ConnectTimeout); err != nil {
		return "", time.Time{}, fmt.Errorf("not connected to encrypted chats: %w", err)
	}
	waType := whatsmeow.MediaImage
	switch att.Kind {
	case MediaVoice:
		waType = whatsmeow.MediaAudio
	case MediaGIF:
		// Matches mautrix-meta (pkg/msgconv/to-whatsapp.go): Messenger E2EE
		// expects raw image/gif uploaded as MediaVideo inside a VideoMessage
		// with GifPlayback=true (not video/mp4 and not ImageMessage).
		waType = whatsmeow.MediaVideo
	case MediaFile:
		waType = whatsmeow.MediaDocument
	}
	up, err := c.e2ee.Upload(ctx, data, waType)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("uploading: %w", err)
	}
	w, h := att.Width, att.Height
	if w > 400 || h > 400 { // thumbnail dimensions, as the official clients expect
		if w >= h {
			w, h = 400, max(1, h*400/max(w, 1))
		} else {
			w, h = max(1, w*400/max(h, 1)), 400
		}
	}
	if w == 0 || h == 0 {
		w, h = 400, 400
	}
	transport := &waMediaTransport.WAMediaTransport{
		Integral: &waMediaTransport.WAMediaTransport_Integral{
			FileSHA256:        up.FileSHA256,
			MediaKey:          up.MediaKey,
			FileEncSHA256:     up.FileEncSHA256,
			DirectPath:        &up.DirectPath,
			MediaKeyTimestamp: proto.Int64(time.Now().Unix()),
		},
		Ancillary: &waMediaTransport.WAMediaTransport_Ancillary{
			FileLength: proto.Uint64(uint64(len(data))),
			Mimetype:   proto.String(att.MimeType),
			Thumbnail: &waMediaTransport.WAMediaTransport_Ancillary_Thumbnail{
				ThumbnailWidth:  proto.Uint32(uint32(w)),
				ThumbnailHeight: proto.Uint32(uint32(h)),
			},
			ObjectID: &up.ObjectID,
		},
	}
	content := &waConsumerApplication.ConsumerApplication_Content{}
	switch att.Kind {
	case MediaVoice:
		audio := &waConsumerApplication.ConsumerApplication_AudioMessage{PTT: proto.Bool(true)}
		err = audio.Set(&waMediaTransport.AudioTransport{
			Integral: &waMediaTransport.AudioTransport_Integral{Transport: transport},
			Ancillary: &waMediaTransport.AudioTransport_Ancillary{
				Seconds:  proto.Uint32(uint32(math.Round(att.Duration.Seconds()))),
				Waveform: att.Waveform,
			},
		})
		content.Content = &waConsumerApplication.ConsumerApplication_Content_AudioMessage{AudioMessage: audio}
	case MediaGIF:
		video := &waConsumerApplication.ConsumerApplication_VideoMessage{Caption: &waCommon.MessageText{}}
		err = video.Set(&waMediaTransport.VideoTransport{
			Integral: &waMediaTransport.VideoTransport_Integral{Transport: transport},
			Ancillary: &waMediaTransport.VideoTransport_Ancillary{
				Width:       proto.Uint32(uint32(att.Width)),
				Height:      proto.Uint32(uint32(att.Height)),
				GifPlayback: proto.Bool(true),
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
				Width:  proto.Uint32(uint32(att.Width)),
				Height: proto.Uint32(uint32(att.Height)),
			},
		})
		content.Content = &waConsumerApplication.ConsumerApplication_Content_ImageMessage{ImageMessage: img}
	}
	if err != nil {
		return "", time.Time{}, err
	}
	msg := &waConsumerApplication.ConsumerApplication{
		Payload: &waConsumerApplication.ConsumerApplication_Payload{
			Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{Content: content},
		},
	}
	id := makeWAMessageID(methods.GenerateEpochID())
	jid := chatJID(chat)
	meta := &waMsgApplication.MessageApplication_Metadata{}
	resp, err := c.e2ee.SendFBMessage(ctx, jid, msg, meta, whatsmeow.SendRequestExtra{ID: id})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sending encrypted attachment: %w", err)
	}
	c.uploadSentMessageToHistory(ctx, jid, id, msg, meta)
	return id, resp.Timestamp, nil
}
