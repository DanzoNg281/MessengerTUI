package meta

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waArmadilloApplication"
	"go.mau.fi/whatsmeow/proto/waArmadilloBackupCommon"
	"go.mau.fi/whatsmeow/proto/waArmadilloBackupMessage"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
	"go.mau.fi/whatsmeow/proto/waMediaTransport"
	"go.mau.fi/whatsmeow/proto/waMsgApplication"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/util/keys"
	"google.golang.org/protobuf/proto"

	"go.mau.fi/mautrix-meta/pkg/messagix/methods"
	"go.mau.fi/mautrix-meta/pkg/messagix/securehistory"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"
	"go.mau.fi/mautrix-meta/pkg/messagix/types"

	"github.com/truong/messenger-tui/internal/media"
)

func TestPlainMediaOf(t *testing.T) {
	wm := &table.WrappedMessage{
		LSInsertMessage: &table.LSInsertMessage{Text: "look"},
		BlobAttachments: []*table.LSInsertBlobAttachment{
			{AttachmentType: table.AttachmentTypeImage, AttachmentFbid: "11", PreviewUrl: "https://x/p.jpg?sig=1", PreviewUrlMimeType: "image/jpeg", PreviewWidth: 800, PreviewHeight: 600, PlayableUrl: "https://x/full.jpg"},
			{AttachmentType: table.AttachmentTypeAudio, AttachmentFbid: "12", PlayableUrl: "https://x/a.mp4", PlayableUrlMimeType: "audio/mp4", PlayableDurationMs: 12345},
		},
		Stickers: []*table.LSInsertStickerAttachment{{PreviewUrl: "https://x/s.png?a=b", PreviewUrlMimeType: "image/png"}},
	}
	got := plainMediaOf(wm)
	if len(got) != 3 {
		t.Fatalf("got %d attachments", len(got))
	}
	img, voice, sticker := got[0], got[1], got[2]
	if img.Kind != MediaImage || img.url != "https://x/p.jpg?sig=1" || img.Width != 800 || img.Key() != "fb:11" {
		t.Errorf("image = %+v", img)
	}
	if voice.Kind != MediaVoice || voice.url != "https://x/a.mp4" || voice.Duration != 12345*time.Millisecond {
		t.Errorf("voice = %+v", voice)
	}
	if sticker.Kind != MediaSticker || sticker.Key() != "fburl:https://x/s.png" || !sticker.Downloadable() {
		t.Errorf("sticker = %+v", sticker)
	}
}

func TestConsumerMediaVoiceAndImage(t *testing.T) {
	tr := &waMediaTransport.WAMediaTransport{
		Integral:  &waMediaTransport.WAMediaTransport_Integral{FileSHA256: []byte{0xab, 0xcd}, DirectPath: proto.String("/v/x")},
		Ancillary: &waMediaTransport.WAMediaTransport_Ancillary{Mimetype: proto.String("audio/mp4")},
	}
	audio := &waConsumerApplication.ConsumerApplication_AudioMessage{PTT: proto.Bool(true)}
	if err := audio.Set(&waMediaTransport.AudioTransport{
		Integral:  &waMediaTransport.AudioTransport_Integral{Transport: tr},
		Ancillary: &waMediaTransport.AudioTransport_Ancillary{Seconds: proto.Uint32(9), Waveform: []byte{1, 2, 3}},
	}); err != nil {
		t.Fatal(err)
	}
	msg := &waConsumerApplication.ConsumerApplication{Payload: &waConsumerApplication.ConsumerApplication_Payload{
		Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{Content: &waConsumerApplication.ConsumerApplication_Content{
			Content: &waConsumerApplication.ConsumerApplication_Content_AudioMessage{AudioMessage: audio},
		}},
	}}
	text, body, att := fbMessageContent(msg)
	if text != "[voice message]" || body != "" || len(att) != 1 {
		t.Fatalf("text=%q body=%q att=%d", text, body, len(att))
	}
	if a := att[0]; a.Kind != MediaVoice || a.Duration != 9*time.Second || a.Key() != "wa:abcd" || !a.Downloadable() || len(a.Waveform) != 3 {
		t.Fatalf("voice = %+v", a)
	}

	img := &waConsumerApplication.ConsumerApplication_ImageMessage{Caption: &waCommon.MessageText{Text: proto.String("sunset")}}
	if err := img.Set(&waMediaTransport.ImageTransport{
		Integral:  &waMediaTransport.ImageTransport_Integral{Transport: tr},
		Ancillary: &waMediaTransport.ImageTransport_Ancillary{Width: proto.Uint32(640), Height: proto.Uint32(480)},
	}); err != nil {
		t.Fatal(err)
	}
	msg.Payload.Payload = &waConsumerApplication.ConsumerApplication_Payload_Content{Content: &waConsumerApplication.ConsumerApplication_Content{
		Content: &waConsumerApplication.ConsumerApplication_Content_ImageMessage{ImageMessage: img},
	}}
	text, body, att = fbMessageContent(msg)
	if text != "[photo] sunset" || body != "sunset" || len(att) != 1 || att[0].Width != 640 || att[0].Kind != MediaImage {
		t.Fatalf("image: text=%q body=%q att=%+v", text, body, att)
	}
}

func TestConsumerMediaVideoAndGIF(t *testing.T) {
	makeVideo := func(mime string, gif bool, caption string) *waConsumerApplication.ConsumerApplication {
		tr := &waMediaTransport.WAMediaTransport{
			Integral:  &waMediaTransport.WAMediaTransport_Integral{FileSHA256: []byte{0x01, 0x02}, DirectPath: proto.String("/v/g")},
			Ancillary: &waMediaTransport.WAMediaTransport_Ancillary{Mimetype: proto.String(mime)},
		}
		vid := &waConsumerApplication.ConsumerApplication_VideoMessage{}
		if caption != "" {
			vid.Caption = &waCommon.MessageText{Text: proto.String(caption)}
		}
		if err := vid.Set(&waMediaTransport.VideoTransport{
			Integral: &waMediaTransport.VideoTransport_Integral{Transport: tr},
			Ancillary: &waMediaTransport.VideoTransport_Ancillary{
				Width:       proto.Uint32(320),
				Height:      proto.Uint32(240),
				GifPlayback: proto.Bool(gif),
			},
		}); err != nil {
			t.Fatal(err)
		}
		return &waConsumerApplication.ConsumerApplication{Payload: &waConsumerApplication.ConsumerApplication_Payload{
			Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{Content: &waConsumerApplication.ConsumerApplication_Content{
				Content: &waConsumerApplication.ConsumerApplication_Content_VideoMessage{VideoMessage: vid},
			}},
		}}
	}

	text, body, att := fbMessageContent(makeVideo("image/gif", true, ""))
	if text != "[GIF]" || body != "" || len(att) != 1 || att[0].Kind != MediaGIF || !att[0].Kind.IsVisual() {
		t.Fatalf("gif image/gif: text=%q body=%q att=%+v", text, body, att)
	}

	text, body, att = fbMessageContent(makeVideo("video/mp4", true, "haha"))
	if text != "[GIF] haha" || body != "haha" || len(att) != 1 || att[0].Kind != MediaGIF {
		t.Fatalf("gif video/mp4: text=%q body=%q att=%+v", text, body, att)
	}

	text, body, att = fbMessageContent(makeVideo("video/mp4", false, "clip"))
	if text != "[video] clip" || body != "clip" || len(att) != 1 || att[0].Kind != MediaVideo {
		t.Fatalf("video: text=%q body=%q att=%+v", text, body, att)
	}
}

func TestWaveformData(t *testing.T) {
	wd := waveformData([]byte{0, 255, 51}, 3*time.Second)
	if wd.SamplingFrequency != 1 || wd.Amplitudes[1] != 1 || wd.Amplitudes[2] != 0.2 {
		t.Fatalf("%+v", wd)
	}
}

func TestDetectVideoMIME(t *testing.T) {
	ftyp := func(brand string) []byte {
		b := make([]byte, 24)
		b[3] = 24
		copy(b[4:8], "ftyp")
		copy(b[8:12], brand)
		return b
	}

	validCases := []struct {
		name string
		path string
		data []byte
		want string
	}{
		{"mp4-isom", "clip.mp4", ftyp("isom"), "video/mp4"},
		{"mp4-mp42", "clip.mp4", ftyp("mp42"), "video/mp4"},
		{"mp4-av01", "clip.mp4", ftyp("av01"), "video/mp4"},
		{"mp4-m4v", "clip.m4v", ftyp("M4V "), "video/mp4"},
		{"mov-ftyp", "clip.mov", ftyp("qt  "), "video/quicktime"},
		{"mov-classic", "clip.mov", append([]byte{0, 0, 0, 16}, []byte("moov12345678")...), "video/quicktime"},
		{"3gp", "clip.3gp", ftyp("3gp4"), "video/3gpp"},
		{"webm", "clip.webm", append([]byte{0x1a, 0x45, 0xdf, 0xa3, 0x42, 0x82}, []byte("webm")...), "video/webm"},
		{"mkv", "clip.mkv", append([]byte{0x1a, 0x45, 0xdf, 0xa3, 0x42, 0x82}, []byte("matroska")...), "video/x-matroska"},
		{"avi", "clip.avi", []byte("RIFF\x24\x00\x00\x00AVI LIST"), "video/x-msvideo"},
		{"flv", "clip.flv", []byte{'F', 'L', 'V', 0x01, 0x05, 0, 0, 0, 9}, "video/x-flv"},
		{"ogv", "clip.ogv", []byte("OggS\x00\x02\x00\x00\x00\x00\x00\x00"), "video/ogg"},
		{"mpeg", "clip.mpg", []byte{0x00, 0x00, 0x01, 0xba, 0x44, 0x00, 0x04, 0x00}, "video/mpeg"},
	}
	for _, tc := range validCases {
		got, err := detectVideoMIME(tc.path, tc.data)
		if err != nil || got != tc.want {
			t.Errorf("%s: detectVideoMIME(%q) = %q, %v; want %q", tc.name, tc.path, got, err, tc.want)
		}
	}

	rejectCases := []struct {
		name string
		path string
		data []byte
	}{
		{"empty", "empty.mp4", nil},
		{"plain-text-as-mp4", "fake.mp4", []byte("hello world not a video")},
		{"png-as-mp4", "pic.mp4", []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")},
		{"gif", "anim.gif", []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")},
		{"jpeg", "pic.jpg", []byte("\xff\xd8\xff\xe0\x00\x10JFIF")},
		{"m4a-audio-brand", "voice.m4a", ftyp("M4A ")},
		{"m4a-ext-isom", "voice.m4a", ftyp("isom")},
		{"heic-image", "photo.heic", ftyp("heic")},
		{"avif-image", "photo.avif", ftyp("avif")},
		{"ogg-audio", "voice.ogg", []byte("OggS\x00\x02\x00\x00\x00\x00\x00\x00")},
		{"random-binary", "junk.mp4", []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c}},
	}
	for _, tc := range rejectCases {
		if got, err := detectVideoMIME(tc.path, tc.data); err == nil {
			t.Errorf("%s: expected rejection for %q, got %q", tc.name, tc.path, got)
		}
	}
}

func TestSendVideoValidation(t *testing.T) {
	c := newTestClient(100)
	chat := Chat{ID: 201}

	if _, err := c.SendVideo(context.Background(), chat, filepath.Join(t.TempDir(), "missing.mp4")); err == nil {
		t.Fatal("SendVideo accepted missing file")
	}

	emptyPath := filepath.Join(t.TempDir(), "empty.mp4")
	if err := os.WriteFile(emptyPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SendVideo(context.Background(), chat, emptyPath); err == nil {
		t.Fatal("SendVideo accepted empty file")
	}

	txtPath := filepath.Join(t.TempDir(), "notes.mp4")
	if err := os.WriteFile(txtPath, []byte("not a video file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SendVideo(context.Background(), chat, txtPath); err == nil || !strings.Contains(err.Error(), "doesn't look like a video") {
		t.Fatalf("expected clear non-video error, got %v", err)
	}
}

func TestPlainVideoUploadAndTaskHelpers(t *testing.T) {
	raw := []byte("video-bytes")
	att := Media{Kind: MediaVideo, MimeType: "video/mp4", FileName: "demo.mp4"}
	up := buildPlainMediaUpload(att, raw)
	if up.Filename != "demo.mp4" || up.MimeType != "video/mp4" || !bytes.Equal(up.MediaData, raw) || up.IsVoiceClip || up.WaveformData != nil {
		t.Fatalf("unexpected upload payload: %+v", up)
	}

	// Verify mautrix-meta FileMetadata.GetFbId extracts VideoID for video uploads.
	meta := &types.FileMetadata{VideoID: 778899}
	if got := meta.GetFbId(); got != 778899 {
		t.Fatalf("FileMetadata.GetFbId() = %d, want 778899", got)
	}

	task := buildPlainMediaTask(555, 999, 778899)
	if task.ThreadId != 555 || task.Otid != 999 || task.SendType != table.MEDIA || task.SyncGroup != 1 || len(task.AttachmentFBIds) != 1 || task.AttachmentFBIds[0] != 778899 {
		t.Fatalf("unexpected SendMessageTask: %+v", task)
	}
}

func TestBuildE2EEVideoMessageAndBackupRoundTrip(t *testing.T) {
	if e2eeMediaType(MediaVideo) != whatsmeow.MediaVideo {
		t.Fatalf("e2eeMediaType(MediaVideo) = %v, want MediaVideo", e2eeMediaType(MediaVideo))
	}
	if e2eeMediaType(MediaGIF) != whatsmeow.MediaVideo {
		t.Fatalf("e2eeMediaType(MediaGIF) = %v, want MediaVideo", e2eeMediaType(MediaGIF))
	}
	if e2eeMediaType(MediaVoice) != whatsmeow.MediaAudio {
		t.Fatalf("e2eeMediaType(MediaVoice) = %v, want MediaAudio", e2eeMediaType(MediaVoice))
	}
	if e2eeMediaType(MediaFile) != whatsmeow.MediaDocument {
		t.Fatalf("e2eeMediaType(MediaFile) = %v, want MediaDocument", e2eeMediaType(MediaFile))
	}
	if e2eeMediaType(MediaImage) != whatsmeow.MediaImage {
		t.Fatalf("e2eeMediaType(MediaImage) = %v, want MediaImage", e2eeMediaType(MediaImage))
	}

	now := time.Unix(1700000000, 0)
	att := Media{
		Kind:     MediaVideo,
		MimeType: "video/mp4",
		Width:    1280,
		Height:   720,
		Duration: 4200 * time.Millisecond,
		FileName: "clip.mp4",
	}
	up := whatsmeow.UploadResponse{
		DirectPath:       "/v/video-path",
		ObjectID:         "obj-vid-1",
		FileSHA256:       []byte{0x11, 0x22, 0x33},
		FileEncSHA256:    []byte{0x44, 0x55, 0x66},
		MediaKey:         []byte{0x77, 0x88, 0x99},
		StreamingSidecar: []byte{0xaa, 0xbb},
	}
	thumbUp := &whatsmeow.UploadResponse{
		DirectPath:    "/v/thumb-path",
		ObjectID:      "obj-thumb-1",
		FileSHA256:    []byte{0x01, 0x02},
		FileEncSHA256: []byte{0x03, 0x04},
		MediaKey:      []byte{0x05, 0x06},
	}

	thumb := buildE2EEThumbnail(att, thumbUp, 640, 360, now)
	if thumb.GetDownloadableThumbnail().GetDirectPath() != "/v/thumb-path" || thumb.GetThumbnailWidth() != 640 || thumb.GetThumbnailHeight() != 360 {
		t.Fatalf("unexpected downloadable thumbnail: %+v", thumb)
	}
	fallbackThumb := buildE2EEThumbnail(att, nil, 0, 0, now)
	if fallbackThumb.GetDownloadableThumbnail() != nil || fallbackThumb.GetThumbnailWidth() != 400 || fallbackThumb.GetThumbnailHeight() != 225 {
		t.Fatalf("unexpected fallback thumbnail: %+v", fallbackThumb)
	}

	msg, err := buildE2EEMediaMessage(att, up, 123456, thumb, now)
	if err != nil {
		t.Fatalf("buildE2EEMediaMessage: %v", err)
	}
	vidMsg := msg.GetPayload().GetContent().GetVideoMessage()
	if vidMsg == nil {
		t.Fatal("expected VideoMessage payload")
	}
	vt, err := vidMsg.Decode()
	if err != nil {
		t.Fatalf("decoding VideoTransport: %v", err)
	}
	if vt.GetAncillary().GetGifPlayback() {
		t.Fatal("real video must set GifPlayback=false")
	}
	if vt.GetAncillary().GetWidth() != 1280 || vt.GetAncillary().GetHeight() != 720 {
		t.Fatalf("dimensions = %dx%d, want 1280x720", vt.GetAncillary().GetWidth(), vt.GetAncillary().GetHeight())
	}
	if vt.GetAncillary().GetSeconds() != 5 {
		t.Fatalf("seconds = %d, want 5 (ceiling of 4.2s)", vt.GetAncillary().GetSeconds())
	}
	if !bytes.Equal(vt.GetAncillary().GetSidecar(), []byte{0xaa, 0xbb}) {
		t.Fatalf("sidecar = %x, want aabb", vt.GetAncillary().GetSidecar())
	}
	anc := vt.GetIntegral().GetTransport().GetAncillary()
	if anc.GetMimetype() != "video/mp4" {
		t.Fatalf("mimetype = %q, want video/mp4", anc.GetMimetype())
	}
	if anc.FileLength != nil {
		t.Fatalf("expected FileLength=nil for video transport (matching mautrix-meta), got %d", *anc.FileLength)
	}
	if anc.GetThumbnail().GetDownloadableThumbnail().GetObjectID() != "obj-thumb-1" {
		t.Fatalf("missing downloadable thumbnail on transport: %+v", anc.GetThumbnail())
	}

	// Round-trip through fbMessageContent.
	text, body, decodedAtt := fbMessageContent(msg)
	if text != "[video]" || body != "" || len(decodedAtt) != 1 {
		t.Fatalf("fbMessageContent: text=%q body=%q att=%+v", text, body, decodedAtt)
	}
	if a := decodedAtt[0]; a.Kind != MediaVideo || a.MimeType != "video/mp4" || a.Width != 1280 || a.Height != 720 || a.Duration != 5*time.Second || !a.Downloadable() {
		t.Fatalf("decoded video attachment = %+v", a)
	}

	// Round-trip through 1:1 E2EE encrypted history backup builder.
	id := makeWAMessageID(methods.GenerateEpochID())
	meta := &waMsgApplication.MessageApplication_Metadata{
		FrankingVersion: proto.Int32(0),
		FrankingKey:     []byte("0123456789abcdef0123456789abcdef"),
	}
	sent, err := buildMinosSentMessage("backup-1", 100, keys.NewKeyPair(), waTypes.NewJID("200", waTypes.MessengerServer), id, msg, meta)
	if err != nil {
		t.Fatalf("buildMinosSentMessage(video): %v", err)
	}
	var app waMsgApplication.MessageApplication
	if err := proto.Unmarshal(sent.TransportBytes, &app); err != nil {
		t.Fatalf("unmarshal backup video transport: %v", err)
	}
	decoded, err := whatsmeow.DecodeFBApplication(&app)
	if err != nil {
		t.Fatalf("DecodeFBApplication: %v", err)
	}
	bText, _, bAtt := fbMessageContent(decoded.Message)
	if bText != "[video]" || len(bAtt) != 1 || bAtt[0].Kind != MediaVideo {
		t.Fatalf("backup round-trip = %q %+v", bText, bAtt)
	}

	// Duration edge cases.
	if videoDurationSeconds(0) != nil {
		t.Fatal("zero duration should produce nil seconds")
	}
	if got := videoDurationSeconds(250 * time.Millisecond); got == nil || *got != 1 {
		t.Fatalf("250ms -> %v, want 1", got)
	}
}

func makeSyntheticMP4ForMeta(t *testing.T) (string, bool) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sample.mp4")
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		cmd := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-y", "-f", "lavfi", "-i", "testsrc=duration=1:size=64x48:rate=10", "-pix_fmt", "yuv420p", path)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("generating test mp4: %v: %s", err, string(out))
		}
		return path, true
	}
	// Minimal valid ftyp MP4 stub when ffmpeg is unavailable.
	stub := make([]byte, 32)
	stub[3] = 24
	copy(stub[4:8], "ftyp")
	copy(stub[8:12], "isom")
	if err := os.WriteFile(path, stub, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, false
}

func TestSendVideoPlainAndE2EEEndToEnd(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	videoPath, hasFFmpeg := makeSyntheticMP4ForMeta(t)
	videoBytes, err := os.ReadFile(videoPath)
	if err != nil {
		t.Fatal(err)
	}

	c := newTestClient(100)
	c.applyTable(&table.LSTable{
		LSDeleteThenInsertThread: []*table.LSDeleteThenInsertThread{
			{
				ThreadKey:                    401,
				ThreadType:                   table.ONE_TO_ONE,
				Snippet:                      "before plain",
				LastActivityTimestampMs:      1000,
				LastReadWatermarkTimestampMs: 500,
				UnreadMessageCount:           2,
			},
			{
				ThreadKey:                    402,
				ThreadType:                   table.ENCRYPTED_OVER_WA_ONE_TO_ONE,
				Snippet:                      "before e2ee",
				LastActivityTimestampMs:      1000,
				LastReadWatermarkTimestampMs: 500,
				UnreadMessageCount:           3,
			},
		},
	}, true)

	var plainAtt Media
	c.sendMediaPlainHook = func(_ context.Context, _ Chat, data []byte, att Media) (string, error) {
		if !bytes.Equal(data, videoBytes) {
			t.Error("plain hook received mismatched bytes")
		}
		plainAtt = att
		return "mid.plain.vid", nil
	}
	var e2eeAtt Media
	var e2eeSource string
	c.sendMediaE2EEHook = func(ctx context.Context, _ Chat, data []byte, att Media, sourcePath string) (string, time.Time, []byte, error) {
		if !bytes.Equal(data, videoBytes) {
			t.Error("e2ee hook received mismatched bytes")
		}
		e2eeAtt = att
		e2eeSource = sourcePath
		thumb, _, _ := extractVideoThumb(ctx, sourcePath)
		return "wa.e2ee.vid", time.Unix(2000, 0), thumb, nil
	}

	// Plain send.
	plainMsg, err := c.SendVideo(context.Background(), findChat(t, c, 401), videoPath)
	if err != nil {
		t.Fatalf("SendVideo(plain): %v", err)
	}
	if plainMsg.ID != "mid.plain.vid" || plainMsg.Text != "[video]" || !plainMsg.FromMe || plainMsg.Encrypted {
		t.Fatalf("unexpected plain msg: %+v", plainMsg)
	}
	if len(plainMsg.Media) != 1 || plainMsg.Media[0].Kind != MediaVideo || plainMsg.Media[0].MimeType != "video/mp4" || !plainMsg.Media[0].Downloadable() {
		t.Fatalf("unexpected plain media: %+v", plainMsg.Media)
	}
	if hasFFmpeg && (plainAtt.Width != 64 || plainAtt.Height != 48 || plainAtt.Duration < 800*time.Millisecond) {
		t.Fatalf("expected probed metadata, got %+v", plainAtt)
	}
	cachedPlain, err := c.MediaPath(context.Background(), plainMsg.Media[0])
	if err != nil {
		t.Fatalf("MediaPath(plain sent video): %v", err)
	}
	if got, err := os.ReadFile(cachedPlain); err != nil || !bytes.Equal(got, videoBytes) {
		t.Fatalf("cached plain video mismatch: err=%v len=%d", err, len(got))
	}
	chPlain := findChat(t, c, 401)
	if chPlain.Snippet != "[video]" || chPlain.Unread || chPlain.UnreadCount != 0 {
		t.Fatalf("recordOutgoing plain chat = %+v, want snippet=[video] read", chPlain)
	}

	// E2EE send.
	e2eeMsg, err := c.SendVideo(context.Background(), findChat(t, c, 402), videoPath)
	if err != nil {
		t.Fatalf("SendVideo(e2ee): %v", err)
	}
	if e2eeMsg.ID != "wa.e2ee.vid" || e2eeMsg.Text != "[video]" || !e2eeMsg.FromMe || !e2eeMsg.Encrypted {
		t.Fatalf("unexpected e2ee msg: %+v", e2eeMsg)
	}
	if e2eeSource != videoPath || e2eeAtt.Kind != MediaVideo || e2eeAtt.MimeType != "video/mp4" {
		t.Fatalf("unexpected e2ee hook inputs: source=%q att=%+v", e2eeSource, e2eeAtt)
	}
	if len(e2eeMsg.Media) != 1 || e2eeMsg.Media[0].Kind != MediaVideo || !e2eeMsg.Media[0].Downloadable() {
		t.Fatalf("unexpected e2ee media: %+v", e2eeMsg.Media)
	}
	cachedE2EE, err := c.MediaPath(context.Background(), e2eeMsg.Media[0])
	if err != nil {
		t.Fatalf("MediaPath(e2ee sent video): %v", err)
	}
	if got, err := os.ReadFile(cachedE2EE); err != nil || !bytes.Equal(got, videoBytes) {
		t.Fatalf("cached e2ee video mismatch: err=%v len=%d", err, len(got))
	}
	if hasFFmpeg {
		cacheDir, err := media.CacheDir()
		if err != nil {
			t.Fatal(err)
		}
		posterPath := media.CachePath(cacheDir, "poster:"+e2eeMsg.Media[0].Key(), ".jpg")
		if st, err := os.Stat(posterPath); err != nil || st.Size() == 0 {
			t.Fatalf("expected pre-cached poster at %q, stat err=%v", posterPath, err)
		}
	}
	chE2EE := findChat(t, c, 402)
	if chE2EE.Snippet != "[video]" || chE2EE.Unread || chE2EE.UnreadCount != 0 {
		t.Fatalf("recordOutgoing e2ee chat = %+v, want snippet=[video] read", chE2EE)
	}
}

func TestConsumerMediaReceiverFetchSticker(t *testing.T) {
	// Ancillary.ReceiverFetchID with unset dimensions defaults to 96x96.
	stk1 := &waConsumerApplication.ConsumerApplication_StickerMessage{}
	if err := stk1.Set(&waMediaTransport.StickerTransport{
		Ancillary: &waMediaTransport.StickerTransport_Ancillary{ReceiverFetchID: proto.String("rf-111")},
	}); err != nil {
		t.Fatal(err)
	}
	msg1 := &waConsumerApplication.ConsumerApplication{
		Payload: &waConsumerApplication.ConsumerApplication_Payload{
			Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{
				Content: &waConsumerApplication.ConsumerApplication_Content{
					Content: &waConsumerApplication.ConsumerApplication_Content_StickerMessage{StickerMessage: stk1},
				},
			},
		},
	}
	text, body, att := fbMessageContent(msg1)
	if text != "[sticker]" || body != "" || len(att) != 1 {
		t.Fatalf("rf ancillary sticker: text=%q body=%q att=%+v", text, body, att)
	}
	if a := att[0]; a.Kind != MediaSticker || !a.Downloadable() || a.Key() != "rf:rf-111" || a.Width != 96 || a.Height != 96 {
		t.Fatalf("rf ancillary sticker att = %+v", a)
	}

	// Integral.ReceiverFetchID with explicit dimensions.
	stk2 := &waConsumerApplication.ConsumerApplication_StickerMessage{}
	if err := stk2.Set(&waMediaTransport.StickerTransport{
		Integral:  &waMediaTransport.StickerTransport_Integral{ReceiverFetchID: proto.String("rf-222")},
		Ancillary: &waMediaTransport.StickerTransport_Ancillary{Width: proto.Uint32(128), Height: proto.Uint32(128)},
	}); err != nil {
		t.Fatal(err)
	}
	msg2 := &waConsumerApplication.ConsumerApplication{
		Payload: &waConsumerApplication.ConsumerApplication_Payload{
			Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{
				Content: &waConsumerApplication.ConsumerApplication_Content{
					Content: &waConsumerApplication.ConsumerApplication_Content_StickerMessage{StickerMessage: stk2},
				},
			},
		},
	}
	_, _, att2 := fbMessageContent(msg2)
	if len(att2) != 1 || att2[0].Key() != "rf:rf-222" || att2[0].Width != 128 || !att2[0].Downloadable() {
		t.Fatalf("rf integral sticker = %+v", att2)
	}
}

func TestMediaPathReceiverFetchAndCaching(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	webpBytes := []byte{
		82, 73, 70, 70, 28, 0, 0, 0, 87, 69, 66, 80,
		86, 80, 56, 76, 15, 0, 0, 0, 47, 3, 192, 0, 0, 7, 16, 245, 143, 254, 7, 34, 162, 255, 1, 0,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/webp")
		_, _ = w.Write(webpBytes)
	}))
	defer srv.Close()

	c := newTestClient(100)
	c.skipAttachmentHostCheck = true
	hookCalls := 0
	c.receiverFetchHook = func(_ context.Context, id string) (string, string, error) {
		hookCalls++
		return srv.URL + "/stk/" + id + ".webp", "image/webp", nil
	}
	md := Media{Kind: MediaSticker, key: "rf:test-99", receiverFetchID: "test-99"}
	p1, err := c.MediaPath(context.Background(), md)
	if err != nil {
		t.Fatalf("MediaPath 1: %v", err)
	}
	if !strings.HasSuffix(p1, ".webp") || hookCalls != 1 {
		t.Fatalf("p1=%q hookCalls=%d", p1, hookCalls)
	}
	got, err := os.ReadFile(p1)
	if err != nil || !bytes.Equal(got, webpBytes) {
		t.Fatalf("cached file mismatch: err=%v len=%d", err, len(got))
	}

	// Second call must hit local cache without calling receiverFetchHook again.
	p2, err := c.MediaPath(context.Background(), md)
	if err != nil || p2 != p1 || hookCalls != 1 {
		t.Fatalf("cache hit failed: p2=%q err=%v hookCalls=%d", p2, err, hookCalls)
	}
}

func TestPlainStickerFallbackAndThumbsUp(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	c := newTestClient(100)
	c.skipAttachmentHostCheck = true

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/primary" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("PNGDATA"))
	}))
	defer srv.Close()

	wm := &table.WrappedMessage{
		LSInsertMessage: &table.LSInsertMessage{ThreadKey: 1, MessageId: "st-1", SenderId: 2},
		Stickers: []*table.LSInsertStickerAttachment{{
			PlayableUrl:         srv.URL + "/primary",
			PlayableUrlMimeType: "image/png",
			PreviewUrl:          srv.URL + "/fallback",
			PreviewUrlMimeType:  "image/png",
		}},
	}
	att := plainMediaOf(wm)
	if len(att) != 1 || att[0].fallbackURL != srv.URL+"/fallback" {
		t.Fatalf("plainMediaOf sticker = %+v", att)
	}
	p, err := c.MediaPath(context.Background(), att[0])
	if err != nil {
		t.Fatalf("MediaPath fallback failed: %v", err)
	}
	if got, _ := os.ReadFile(p); string(got) != "PNGDATA" {
		t.Fatalf("fallback bytes = %q", string(got))
	}

	// Thumbs-up plain sticker without media URL renders as 👍.
	c.mu.Lock()
	thumbMsg := c.plainMessageLocked(&table.WrappedMessage{
		LSInsertMessage: &table.LSInsertMessage{ThreadKey: 1, MessageId: "like-1", SenderId: 2, StickerId: 369239263222822},
	})
	c.mu.Unlock()
	if thumbMsg.Text != "👍" || thumbMsg.Body != "👍" {
		t.Fatalf("plain thumbs-up = %+v", thumbMsg)
	}

	// E2EE Armadillo CommonSticker renders as 👍.
	likeType := waArmadilloApplication.Armadillo_Content_CommonSticker_LARGE_LIKE
	armLike := &waArmadilloApplication.Armadillo{
		Payload: &waArmadilloApplication.Armadillo_Payload{
			Payload: &waArmadilloApplication.Armadillo_Payload_Content{
				Content: &waArmadilloApplication.Armadillo_Content{
					Content: &waArmadilloApplication.Armadillo_Content_CommonSticker_{
						CommonSticker: &waArmadilloApplication.Armadillo_Content_CommonSticker{StickerType: &likeType},
					},
				},
			},
		},
	}
	if txt, _, _, _ := fbMessageContentWithLinks(armLike); txt != "👍" {
		t.Fatalf("armadillo CommonSticker = %q, want 👍", txt)
	}
}

func TestArchiveMessagePatchesDirectPathFromAttachments(t *testing.T) {
	c := newTestClient(100)
	stk := &waConsumerApplication.ConsumerApplication_StickerMessage{}
	if err := stk.Set(&waMediaTransport.StickerTransport{
		Integral: &waMediaTransport.StickerTransport_Integral{
			Transport: &waMediaTransport.WAMediaTransport{
				Integral: &waMediaTransport.WAMediaTransport_Integral{
					FileSHA256: []byte{0x11, 0x22},
				},
				Ancillary: &waMediaTransport.WAMediaTransport_Ancillary{
					ObjectID: proto.String("obj-99"),
					Mimetype: proto.String("image/webp"),
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	ca := &waConsumerApplication.ConsumerApplication{
		Payload: &waConsumerApplication.ConsumerApplication_Payload{
			Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{
				Content: &waConsumerApplication.ConsumerApplication_Content{
					Content: &waConsumerApplication.ConsumerApplication_Content_StickerMessage{StickerMessage: stk},
				},
			},
		},
	}
	payload, err := proto.Marshal(ca)
	if err != nil {
		t.Fatal(err)
	}
	appBytes, err := proto.Marshal(&waMsgApplication.MessageApplication{
		Payload: &waMsgApplication.MessageApplication_Payload{
			Content: &waMsgApplication.MessageApplication_Payload_SubProtocol{
				SubProtocol: &waMsgApplication.MessageApplication_SubProtocolPayload{
					FutureProof: waCommon.FutureProofBehavior_PLACEHOLDER.Enum(),
					SubProtocol: &waMsgApplication.MessageApplication_SubProtocolPayload_ConsumerMessage{
						ConsumerMessage: &waCommon.SubProtocol{Payload: payload, Version: proto.Int32(whatsmeow.FBConsumerMessageVersion)},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	dm := &securehistory.DecryptedMessage{
		ID: "arch-stk-1",
		Message: &securehistory.DecryptedProtobuf{
			TimestampMS: 2000,
			Message: &waArmadilloBackupMessage.BackupMessage{
				Metadata: &waArmadilloBackupCommon.Metadata{
					SenderID:    proto.String("201"),
					MessageID:   proto.String("arch-stk-1"),
					TimestampMS: proto.Int64(2000),
				},
				Payload: &waArmadilloBackupMessage.BackupMessage_EncryptedTransportMessage{
					EncryptedTransportMessage: appBytes,
				},
			},
		},
		Attachments: []securehistory.ArchiveAttachment{{ObjectID: "obj-99", URL: "/direct/stk/99"}},
	}
	c.mu.Lock()
	msg, ok := c.archiveMessageLocked(Chat{ID: 201, Encrypted: true}, dm)
	c.mu.Unlock()
	if !ok || len(msg.Media) != 1 {
		t.Fatalf("archive sticker = ok=%v media=%+v", ok, msg.Media)
	}
	if msg.Media[0].transport.GetDirectPath() != "/direct/stk/99" {
		t.Fatalf("DirectPath = %q, want /direct/stk/99", msg.Media[0].transport.GetDirectPath())
	}
}
