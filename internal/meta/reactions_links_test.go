package meta

import (
	"context"
	"strings"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waArmadilloApplication"
	"go.mau.fi/whatsmeow/proto/waArmadilloBackupCommon"
	"go.mau.fi/whatsmeow/proto/waArmadilloBackupMessage"
	"go.mau.fi/whatsmeow/proto/waArmadilloXMA"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
	"go.mau.fi/whatsmeow/proto/waMediaTransport"
	"go.mau.fi/whatsmeow/proto/waMsgApplication"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"go.mau.fi/mautrix-meta/pkg/messagix/securehistory"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"
)

func TestPlainHistoryAndLiveReactions(t *testing.T) {
	c := newTestClient(100)
	initial := &table.LSTable{
		LSVerifyContactRowExists: []*table.LSVerifyContactRowExists{
			{ContactId: 201, Name: "Alice"},
			{ContactId: 202, Name: "Bob"},
		},
		LSDeleteThenInsertThread: []*table.LSDeleteThenInsertThread{
			{ThreadKey: 500, ThreadType: table.ONE_TO_ONE, LastActivityTimestampMs: 5000},
		},
		LSInsertNewMessageRange: []*table.LSInsertNewMessageRange{
			{ThreadKey: 500, MinTimestampMs: 1000, MaxTimestampMs: 5000},
		},
		LSUpsertMessage: []*table.LSUpsertMessage{
			{ThreadKey: 500, MessageId: "m1", SenderId: 201, TimestampMs: 3000, Text: "hi"},
		},
		LSUpsertReaction: []*table.LSUpsertReaction{
			{ThreadKey: 500, TimestampMs: 3100, MessageId: "m1", ActorId: 201, Reaction: "👍"},
			{ThreadKey: 500, TimestampMs: 3200, MessageId: "m1", ActorId: 201, Reaction: "❤"},
			{ThreadKey: 500, TimestampMs: 3300, MessageId: "m1", ActorId: 100, Reaction: "😂"},
		},
	}
	c.applyTable(initial, true)

	um := c.initialUpserts[500]
	if um == nil || len(um.Messages) != 1 {
		t.Fatalf("unexpected initial upserts: %+v", um)
	}
	msg := c.plainMessageLocked(um.Messages[0])
	if len(msg.Reactions) != 2 {
		t.Fatalf("reactions = %+v, want 2 deduplicated reactions", msg.Reactions)
	}
	if msg.Reactions[0].SenderID != 201 || msg.Reactions[0].Emoji != "❤️" || msg.Reactions[0].SenderName != "Alice" || msg.Reactions[0].FromMe {
		t.Fatalf("reaction[0] = %+v", msg.Reactions[0])
	}
	if msg.Reactions[1].SenderID != 100 || msg.Reactions[1].Emoji != "😂" || !msg.Reactions[1].FromMe {
		t.Fatalf("reaction[1] = %+v", msg.Reactions[1])
	}

	// Live upsert and delete emit ReactionEvent and keep initialUpserts updated.
	c.applyTable(&table.LSTable{
		LSUpsertReaction: []*table.LSUpsertReaction{
			{ThreadKey: 500, TimestampMs: 4000, MessageId: "m1", ActorId: 202, Reaction: "🔥"},
		},
		LSDeleteReaction: []*table.LSDeleteReaction{
			{ThreadKey: 500, MessageId: "m1", ActorId: 100},
		},
	}, false)

	evts := drainEvents(c)
	if len(evts) != 2 {
		t.Fatalf("got %d events, want 2: %#v", len(evts), evts)
	}
	re0, ok0 := evts[0].(ReactionEvent)
	re1, ok1 := evts[1].(ReactionEvent)
	if !ok0 || !ok1 {
		t.Fatalf("unexpected event types: %T, %T", evts[0], evts[1])
	}
	if re0.ChatID != 500 || re0.MessageID != "m1" || re0.SenderID != 202 || re0.Emoji != "🔥" || re0.SenderName != "Bob" {
		t.Fatalf("re0 = %+v", re0)
	}
	if re1.ChatID != 500 || re1.MessageID != "m1" || re1.SenderID != 100 || !re1.FromMe || re1.Emoji != "" {
		t.Fatalf("re1 = %+v", re1)
	}

	msgAfter := c.plainMessageLocked(c.initialUpserts[500].Messages[0])
	if len(msgAfter.Reactions) != 2 || msgAfter.Reactions[1].SenderID != 202 {
		t.Fatalf("cached initialUpserts reactions = %+v", msgAfter.Reactions)
	}
}

func TestE2EELiveAndBackupReactions(t *testing.T) {
	c := newTestClient(100)
	c.contacts[201] = "Alice"
	c.contacts[202] = "Bob"

	// Live incoming E2EE reaction must emit ReactionEvent, not a fake MessageEvent.
	rm := &waConsumerApplication.ConsumerApplication{
		Payload: &waConsumerApplication.ConsumerApplication_Payload{
			Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{
				Content: &waConsumerApplication.ConsumerApplication_Content{
					Content: &waConsumerApplication.ConsumerApplication_Content_ReactionMessage{
						ReactionMessage: &waConsumerApplication.ConsumerApplication_ReactionMessage{
							Key: &waCommon.MessageKey{
								RemoteJID: proto.String("201@msgr"),
								ID:        proto.String("wa-msg-1"),
							},
							Text:              proto.String("❤"),
							SenderTimestampMS: proto.Int64(5000),
						},
					},
				},
			},
		},
	}
	c.handleWAEvent(&events.FBMessage{
		Info: waTypes.MessageInfo{
			MessageSource: waTypes.MessageSource{
				Chat:   waTypes.NewJID("201", waTypes.MessengerServer),
				Sender: waTypes.NewJID("201", waTypes.MessengerServer),
			},
			ID:        "rx-evt-1",
			Timestamp: time.UnixMilli(5000),
		},
		Message: rm,
	})
	// Removal event.
	rmRemove := proto.Clone(rm).(*waConsumerApplication.ConsumerApplication)
	rmRemove.GetPayload().GetContent().GetReactionMessage().Text = proto.String("")
	c.handleWAEvent(&events.FBMessage{
		Info: waTypes.MessageInfo{
			MessageSource: waTypes.MessageSource{
				Chat:   waTypes.NewJID("201", waTypes.MessengerServer),
				Sender: waTypes.NewJID("201", waTypes.MessengerServer),
			},
			ID:        "rx-evt-2",
			Timestamp: time.UnixMilli(6000),
		},
		Message: rmRemove,
	})

	evts := drainEvents(c)
	if len(evts) != 2 {
		t.Fatalf("expected 2 ReactionEvents, got %#v", evts)
	}
	for _, ev := range evts {
		if _, isMsg := ev.(MessageEvent); isMsg {
			t.Fatalf("reaction leaked as MessageEvent: %#v", ev)
		}
	}
	rxAdd := evts[0].(ReactionEvent)
	rxDel := evts[1].(ReactionEvent)
	if rxAdd.ChatID != 201 || rxAdd.MessageID != "wa-msg-1" || rxAdd.Emoji != "❤️" || rxAdd.SenderName != "Alice" {
		t.Fatalf("rxAdd = %+v", rxAdd)
	}
	if rxDel.MessageID != "wa-msg-1" || rxDel.Emoji != "" {
		t.Fatalf("rxDel = %+v", rxDel)
	}

	// Backup supplementals inside archiveMessageLocked.
	marshalConsumer := func(ca *waConsumerApplication.ConsumerApplication) []byte {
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
							ConsumerMessage: &waCommon.SubProtocol{
								Payload: payload,
								Version: proto.Int32(whatsmeow.FBConsumerMessageVersion),
							},
						},
					},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return appBytes
	}

	parentBytes := marshalConsumer(&waConsumerApplication.ConsumerApplication{
		Payload: &waConsumerApplication.ConsumerApplication_Payload{
			Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{
				Content: &waConsumerApplication.ConsumerApplication_Content{
					Content: &waConsumerApplication.ConsumerApplication_Content_MessageText{
						MessageText: &waCommon.MessageText{Text: proto.String("backup parent")},
					},
				},
			},
		},
	})

	makeSup := func(sender string, ts int64, targetID, emoji string) *securehistory.DecryptedProtobuf {
		b := marshalConsumer(wrapWAReaction(&waConsumerApplication.ConsumerApplication_ReactionMessage{
			Key:  &waCommon.MessageKey{ID: proto.String(targetID)},
			Text: proto.String(emoji),
		}))
		return &securehistory.DecryptedProtobuf{
			TimestampMS: ts,
			Message: &waArmadilloBackupMessage.BackupMessage{
				Metadata: &waArmadilloBackupCommon.Metadata{
					SenderID:    proto.String(sender),
					MessageID:   proto.String("sup-" + sender + "-" + emoji),
					TimestampMS: proto.Int64(ts),
				},
				Payload: &waArmadilloBackupMessage.BackupMessage_EncryptedTransportMessage{
					EncryptedTransportMessage: b,
				},
			},
		}
	}

	dm := &securehistory.DecryptedMessage{
		ID: "arch-1",
		Message: &securehistory.DecryptedProtobuf{
			TimestampMS: 1000,
			Message: &waArmadilloBackupMessage.BackupMessage{
				Metadata: &waArmadilloBackupCommon.Metadata{
					SenderID:    proto.String("201"),
					MessageID:   proto.String("arch-1"),
					TimestampMS: proto.Int64(1000),
				},
				Payload: &waArmadilloBackupMessage.BackupMessage_EncryptedTransportMessage{
					EncryptedTransportMessage: parentBytes,
				},
			},
		},
		Supplementals: map[string]*securehistory.DecryptedProtobuf{
			"k1": makeSup("100", 1100, "arch-1", "👍"),
			"k2": makeSup("100", 1200, "arch-1", "❤"), // updates sender 100
			"k3": makeSup("202", 1300, "arch-1", "😂"), // added
			"k4": makeSup("202", 1400, "arch-1", ""),  // removed sender 202
			"k5": makeSup("201", 1500, "other", "😮"),  // different target ID
		},
	}

	c.mu.Lock()
	archived, ok := c.archiveMessageLocked(Chat{ID: 201, Encrypted: true}, dm)
	c.mu.Unlock()
	if !ok {
		t.Fatal("archiveMessageLocked returned false")
	}
	if len(archived.Reactions) != 1 {
		t.Fatalf("archived reactions = %+v, want only sender 100 ❤️", archived.Reactions)
	}
	if r := archived.Reactions[0]; r.SenderID != 100 || !r.FromMe || r.Emoji != "❤️" {
		t.Fatalf("archived reaction = %+v", r)
	}
}

func TestClientReactDispatch(t *testing.T) {
	c := newTestClient(100)
	c.openThreadOf[800] = 9001 // hybrid encrypted chat -> open Messenger thread 9001

	type plainCall struct {
		thread int64
		msgID  string
		emoji  string
	}
	var plainCalls []plainCall
	c.reactPlainHook = func(_ context.Context, threadKey int64, msgID, emoji string) error {
		plainCalls = append(plainCalls, plainCall{threadKey, msgID, emoji})
		return nil
	}

	type e2eeCall struct {
		jid   waTypes.JID
		key   *waCommon.MessageKey
		emoji string
	}
	var e2eeCalls []e2eeCall
	c.reactE2EEHook = func(_ context.Context, jid waTypes.JID, key *waCommon.MessageKey, emoji string) error {
		e2eeCalls = append(e2eeCalls, e2eeCall{jid, key, emoji})
		return nil
	}

	// Empty message ID rejected.
	if err := c.React(context.Background(), Chat{ID: 500}, Message{ID: ""}, "❤️"); err == nil {
		t.Fatal("expected error reacting to empty message ID")
	}

	// Plain chat add and remove strips U+FE0F on wire.
	if err := c.React(context.Background(), Chat{ID: 500}, Message{ID: "p1"}, "❤️"); err != nil {
		t.Fatalf("plain React add: %v", err)
	}
	if err := c.React(context.Background(), Chat{ID: 500}, Message{ID: "p1"}, ""); err != nil {
		t.Fatalf("plain React remove: %v", err)
	}

	// Pre-E2EE plain message inside hybrid encrypted chat routes to openThreadOf.
	if err := c.React(context.Background(), Chat{ID: 800, Encrypted: true}, Message{ID: "pre1", Encrypted: false}, "👍"); err != nil {
		t.Fatalf("hybrid pre-E2EE React: %v", err)
	}

	if len(plainCalls) != 3 {
		t.Fatalf("plainCalls = %+v, want 3", plainCalls)
	}
	if plainCalls[0] != (plainCall{500, "p1", "❤"}) {
		t.Fatalf("plainCalls[0] = %+v", plainCalls[0])
	}
	if plainCalls[1] != (plainCall{500, "p1", ""}) {
		t.Fatalf("plainCalls[1] = %+v", plainCalls[1])
	}
	if plainCalls[2] != (plainCall{9001, "pre1", "👍"}) {
		t.Fatalf("plainCalls[2] = %+v", plainCalls[2])
	}

	// E2EE 1:1 reaction (no Participant).
	if err := c.React(context.Background(), Chat{ID: 800, Encrypted: true}, Message{ID: "e1", SenderID: 800, Encrypted: true}, "❤️"); err != nil {
		t.Fatalf("e2ee 1:1 React: %v", err)
	}
	// E2EE group reaction (sets Participant).
	if err := c.React(context.Background(), Chat{ID: 999, Group: true, Encrypted: true}, Message{ID: "eg1", SenderID: 202, Encrypted: true}, "🔥"); err != nil {
		t.Fatalf("e2ee group React: %v", err)
	}
	if len(e2eeCalls) != 2 {
		t.Fatalf("e2eeCalls = %+v, want 2", e2eeCalls)
	}
	if c0 := e2eeCalls[0]; c0.jid.String() != "800@msgr" || c0.key.GetID() != "e1" || c0.key.GetParticipant() != "" || c0.emoji != "❤" {
		t.Fatalf("e2eeCalls[0] = %+v %+v", c0.jid, c0.key)
	}
	if c1 := e2eeCalls[1]; c1.jid.String() != "999@g.us" || c1.key.GetID() != "eg1" || c1.key.GetParticipant() != "202@msgr" || c1.emoji != "🔥" {
		t.Fatalf("e2eeCalls[1] = %+v %+v", c1.jid, c1.key)
	}
}

func TestPlainXMAAndSecurityCleaning(t *testing.T) {
	c := newTestClient(100)

	// Disallowed schemes rejected.
	for _, bad := range []string{"javascript:alert(1)", "file:///etc/passwd", "data:text/html,hi"} {
		if got := cleanShareURL(bad); got != "" {
			t.Errorf("cleanShareURL(%q) = %q, want empty", bad, got)
		}
	}
	// l.php unwrapping + fb:// translation.
	if got := cleanShareURL("https://l.facebook.com/l.php?u=https%3A%2F%2Fwww.facebook.com%2Fpost%2F42&h=abc"); got != "https://www.facebook.com/post/42" {
		t.Errorf("l.php unwrap = %q", got)
	}
	if got := cleanShareURL("fb://reel/987654"); got != "https://www.facebook.com/reel/987654" {
		t.Errorf("fb://reel = %q", got)
	}

	wm := &table.WrappedMessage{
		LSInsertMessage: &table.LSInsertMessage{
			ThreadKey: 500,
			MessageId: "xma-1",
			SenderId:  201,
			Text:      "check this post out",
		},
		XMAAttachments: []*table.WrappedXMA{
			{
				LSInsertXmaAttachment: &table.LSInsertXmaAttachment{
					HeaderTitle:        "Golang Weekly",
					TitleText:          "Go 1.27 Released",
					SubtitleText:       "Highlights from the release notes",
					PreviewUrlLarge:    "https://scontent.xx.fbcdn.net/thumb.jpg",
					PreviewUrlMimeType: "image/jpeg",
					PreviewWidth:       800,
					PreviewHeight:      420,
				},
				CTA: &table.LSInsertAttachmentCta{
					ActionUrl: "https://l.facebook.com/l.php?u=https%3A%2F%2Fwww.facebook.com%2Fgolang%2Fposts%2F123",
				},
			},
		},
	}
	msg := c.plainMessageLocked(wm)
	if len(msg.Links) != 1 || len(msg.Media) != 1 {
		t.Fatalf("links=%+v media=%+v", msg.Links, msg.Media)
	}
	lp := msg.Links[0]
	if lp.URL != "https://www.facebook.com/golang/posts/123" || lp.Author != "Golang Weekly" || lp.Title != "Go 1.27 Released" || lp.Kind != "Facebook post" || lp.MediaIndex != 0 {
		t.Fatalf("lp = %+v", lp)
	}
	if strings.Contains(msg.Text, "[shared link or post]") || !strings.Contains(msg.Text, "https://www.facebook.com/golang/posts/123") {
		t.Fatalf("msg.Text = %q", msg.Text)
	}

	// TargetId fallback when ActionUrl is empty + native fb:// CTA ignored/converted.
	wmTarget := &table.WrappedMessage{
		LSInsertMessage: &table.LSInsertMessage{ThreadKey: 500, MessageId: "xma-2", SenderId: 201},
		XMAAttachments: []*table.WrappedXMA{
			{
				LSInsertXmaAttachment: &table.LSInsertXmaAttachment{
					TitleText: "Community update",
					TargetId:  55667788,
				},
			},
		},
	}
	msg2 := c.plainMessageLocked(wmTarget)
	if len(msg2.Links) != 1 || msg2.Links[0].URL != "https://www.facebook.com/55667788" {
		t.Fatalf("TargetId fallback = %+v", msg2.Links)
	}

	// Bloks XmaDataclass fallback.
	dataclass := `{"content":{"custom_template_data":{"payload":"{\"layout\":{\"bloks_payload\":{\"tree\":{\"bk.components.Flexbox\":{\"children\":[{\"bk.components.Text\":{\"text\":\"Bloks Post Title\"}},{\"bk.components.Text\":{\"text\":\"Bloks Subtitle\"}},{\"bk.components.Image\":{\"url\":\"https://cdn.example.com/p.png\",\"on_click\":\"(bk.action.navigation.OpenUrlV2, \\\"https://www.facebook.com/story/99\\\")\"}}]}}}}}"}}}`
	wmBloks := &table.WrappedMessage{
		LSInsertMessage: &table.LSInsertMessage{ThreadKey: 500, MessageId: "xma-3", SenderId: 201},
		XMAAttachments: []*table.WrappedXMA{
			{LSInsertXmaAttachment: &table.LSInsertXmaAttachment{XmaDataclass: dataclass}},
		},
	}
	msg3 := c.plainMessageLocked(wmBloks)
	if len(msg3.Links) != 1 || msg3.Links[0].Title != "Bloks Post Title" || msg3.Links[0].Subtitle != "Bloks Subtitle" || msg3.Links[0].URL != "https://www.facebook.com/story/99" || msg3.Links[0].MediaIndex != 0 || len(msg3.Media) != 1 {
		t.Fatalf("bloks XMA = %+v media=%+v", msg3.Links, msg3.Media)
	}

	// Call log XMA stays placeholder and produces no LinkPreview.
	wmCall := &table.WrappedMessage{
		LSInsertMessage: &table.LSInsertMessage{ThreadKey: 500, MessageId: "xma-call", SenderId: 201},
		XMAAttachments: []*table.WrappedXMA{
			{
				LSInsertXmaAttachment: &table.LSInsertXmaAttachment{TitleText: "Audio call"},
				CTA:                   &table.LSInsertAttachmentCta{Type_: "xma_rtc_audio"},
			},
		},
	}
	msgCall := c.plainMessageLocked(wmCall)
	if len(msgCall.Links) != 0 || msgCall.Text != "Audio call" {
		t.Fatalf("call XMA = text:%q links:%+v", msgCall.Text, msgCall.Links)
	}
}

func TestE2EELinkAndFacebookPostExtraction(t *testing.T) {
	// Armadillo ExtendedContentMessage with TargetID + encrypted preview ImageTransport.
	imgPayload, err := proto.Marshal(&waMediaTransport.ImageTransport{
		Integral: &waMediaTransport.ImageTransport_Integral{
			Transport: &waMediaTransport.WAMediaTransport{
				Integral:  &waMediaTransport.WAMediaTransport_Integral{FileSHA256: []byte{0xde, 0xad}, DirectPath: proto.String("/preview/1")},
				Ancillary: &waMediaTransport.WAMediaTransport_Ancillary{Mimetype: proto.String("image/jpeg")},
			},
		},
		Ancillary: &waMediaTransport.ImageTransport_Ancillary{
			Width:  proto.Uint32(600),
			Height: proto.Uint32(400),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	tt := waArmadilloXMA.ExtendedContentMessage_FB_SHORT
	arm := &waArmadilloApplication.Armadillo{
		Payload: &waArmadilloApplication.Armadillo_Payload{
			Payload: &waArmadilloApplication.Armadillo_Payload_Content{
				Content: &waArmadilloApplication.Armadillo_Content{
					Content: &waArmadilloApplication.Armadillo_Content_ExtendedContentMessage{
						ExtendedContentMessage: &waArmadilloXMA.ExtendedContentMessage{
							TargetType:   &tt,
							TargetID:     proto.String("778899"),
							HeaderTitle:  proto.String("Creator Page"),
							TitleText:    proto.String("Funny Reel"),
							SubtitleText: proto.String("Watch this"),
							MessageText:  proto.String("Check out this reel"),
							Previews:     []*waCommon.SubProtocol{{Payload: imgPayload, Version: proto.Int32(2)}},
						},
					},
				},
			},
		},
	}
	text, body, att, links := fbMessageContentWithLinks(arm)
	if body != "Check out this reel" || len(att) != 1 || len(links) != 1 {
		t.Fatalf("armadillo: text=%q body=%q att=%d links=%+v", text, body, len(att), links)
	}
	if links[0].URL != "https://www.facebook.com/reel/778899" || links[0].Kind != "Facebook reel" || links[0].Author != "Creator Page" || links[0].MediaIndex != 0 {
		t.Fatalf("armadillo link = %+v", links[0])
	}
	if att[0].Width != 600 || !att[0].Downloadable() {
		t.Fatalf("armadillo preview media = %+v", att[0])
	}

	// Consumer ExtendedTextMessage with URL preview + thumbnail.
	etm := &waConsumerApplication.ConsumerApplication_ExtendedTextMessage{
		Text:         &waCommon.MessageText{Text: proto.String("See https://example.com/news")},
		CanonicalURL: proto.String("https://example.com/news"),
		Title:        proto.String("Example News"),
		Description:  proto.String("Breaking story"),
		Thumbnail:    &waCommon.SubProtocol{Payload: imgPayload, Version: proto.Int32(1)},
	}
	cons := &waConsumerApplication.ConsumerApplication{
		Payload: &waConsumerApplication.ConsumerApplication_Payload{
			Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{
				Content: &waConsumerApplication.ConsumerApplication_Content{
					Content: &waConsumerApplication.ConsumerApplication_Content_ExtendedTextMessage{
						ExtendedTextMessage: etm,
					},
				},
			},
		},
	}
	cText, cBody, cAtt, cLinks := fbMessageContentWithLinks(cons)
	if cText != "See https://example.com/news" || cBody != cText || len(cLinks) != 1 || len(cAtt) != 1 {
		t.Fatalf("consumer ETM: text=%q links=%+v att=%d", cText, cLinks, len(cAtt))
	}
	if cLinks[0].URL != "https://example.com/news" || cLinks[0].Title != "Example News" || cLinks[0].MediaIndex != 0 {
		t.Fatalf("cLinks[0] = %+v", cLinks[0])
	}

	// Sanitization strips C0/C1 control characters and OSC-8 breakouts from reactions and E2EE TargetID/TargetUsername.
	if got := displayReaction("\x1b[31m❤\x07\u009b"); got != "[31m❤️" || strings.ContainsAny(got, "\x1b\x07\n\u009b") {
		t.Fatalf("displayReaction failed to strip controls: %q", got)
	}
	if got := wireReaction("👍\n\u009d"); got != "👍" {
		t.Fatalf("wireReaction failed to strip controls: %q", got)
	}
	badID := "123\x07\x1b]8;;https://evil.test\x07"
	badArm := &waArmadilloApplication.Armadillo{
		Payload: &waArmadilloApplication.Armadillo_Payload{
			Payload: &waArmadilloApplication.Armadillo_Payload_Content{
				Content: &waArmadilloApplication.Armadillo_Content{
					Content: &waArmadilloApplication.Armadillo_Content_ExtendedContentMessage{
						ExtendedContentMessage: &waArmadilloXMA.ExtendedContentMessage{
							TargetType:     &tt,
							TargetID:       &badID,
							TargetUsername: proto.String("user/../../etc"),
							TitleText:      proto.String("Bad Link"),
						},
					},
				},
			},
		},
	}
	_, _, _, badLinks := fbMessageContentWithLinks(badArm)
	if len(badLinks) != 1 || badLinks[0].URL != "" {
		t.Fatalf("expected malicious TargetID/TargetUsername to be rejected from URL, got %+v", badLinks)
	}
}

func TestClientReactWhenE2EENilDoesNotPanic(t *testing.T) {
	c := newTestClient(100)
	c.e2eeReady.Set()
	err := c.React(context.Background(), Chat{ID: 42, Encrypted: true}, Message{ID: "m1"}, "❤️")
	if err == nil {
		t.Fatal("expected error when e2ee client is nil, got nil")
	}
}
