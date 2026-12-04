package meta

import (
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
	"go.mau.fi/whatsmeow/proto/waMediaTransport"
	"google.golang.org/protobuf/proto"

	"go.mau.fi/mautrix-meta/pkg/messagix/table"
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
