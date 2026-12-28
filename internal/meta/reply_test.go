package meta

import (
	"context"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waArmadilloBackupCommon"
	"go.mau.fi/whatsmeow/proto/waArmadilloBackupMessage"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
	"go.mau.fi/whatsmeow/proto/waMsgApplication"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"go.mau.fi/mautrix-meta/pkg/messagix/securehistory"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"
)

func TestPlainReplyExtraction(t *testing.T) {
	c := newTestClient(100)
	c.contacts[201] = "Alice"

	// Reply with text.
	wmText := &table.WrappedMessage{
		LSInsertMessage: &table.LSInsertMessage{
			ThreadKey:        500,
			MessageId:        "m2",
			SenderId:         100,
			TimestampMs:      2000,
			Text:             "on my way",
			ReplySourceId:    "m1",
			ReplyToUserId:    201,
			ReplyMessageText: "are you coming?",
		},
	}
	msg := c.plainMessageLocked(wmText)
	if msg.ReplyTo == nil {
		t.Fatal("expected ReplyTo on plain text reply")
	}
	if msg.ReplyTo.MessageID != "m1" || msg.ReplyTo.SenderID != 201 || msg.ReplyTo.SenderName != "Alice" || msg.ReplyTo.FromMe || msg.ReplyTo.Text != "are you coming?" {
		t.Fatalf("unexpected ReplyTo: %+v", msg.ReplyTo)
	}

	// Self-reply to an attachment without ReplyMessageText.
	wmAtt := &table.WrappedMessage{
		LSInsertMessage: &table.LSInsertMessage{
			ThreadKey:           500,
			MessageId:           "m3",
			SenderId:            201,
			TimestampMs:         3000,
			Text:                "nice shot",
			ReplySourceId:       "m-img",
			ReplyToUserId:       100,
			ReplyAttachmentType: table.AttachmentTypeImage,
		},
	}
	msgAtt := c.plainMessageLocked(wmAtt)
	if msgAtt.ReplyTo == nil || !msgAtt.ReplyTo.FromMe || msgAtt.ReplyTo.SenderName != "You" || msgAtt.ReplyTo.Text != "[photo]" {
		t.Fatalf("unexpected attachment ReplyTo: %+v", msgAtt.ReplyTo)
	}

	// Fallback to ReplySnippet when text and attachment type are absent.
	wmSnip := &table.WrappedMessage{
		LSInsertMessage: &table.LSInsertMessage{
			ThreadKey:     500,
			MessageId:     "m4",
			SenderId:      201,
			TimestampMs:   4000,
			Text:          "yeah",
			ReplySourceId: "m0",
			ReplySnippet:  "earlier note",
		},
	}
	msgSnip := c.plainMessageLocked(wmSnip)
	if msgSnip.ReplyTo == nil || msgSnip.ReplyTo.Text != "earlier note" {
		t.Fatalf("unexpected snippet ReplyTo: %+v", msgSnip.ReplyTo)
	}

	// No ReplySourceId -> nil ReplyTo.
	wmPlain := &table.WrappedMessage{
		LSInsertMessage: &table.LSInsertMessage{
			ThreadKey:    500,
			MessageId:    "m5",
			SenderId:     201,
			Text:         "hi",
			ReplySnippet: "ignored without source id",
		},
	}
	if got := c.plainMessageLocked(wmPlain).ReplyTo; got != nil {
		t.Fatalf("expected nil ReplyTo without ReplySourceId, got %+v", got)
	}
}

func TestE2EEReplyLiveAndArchiveAndBuilders(t *testing.T) {
	c := newTestClient(100)
	c.contacts[201] = "Alice"

	quotedConsumer, err := proto.Marshal(&waConsumerApplication.ConsumerApplication{
		Payload: &waConsumerApplication.ConsumerApplication_Payload{
			Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{
				Content: &waConsumerApplication.ConsumerApplication_Content{
					Content: &waConsumerApplication.ConsumerApplication_Content_MessageText{
						MessageText: &waCommon.MessageText{Text: proto.String("quoted hello")},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	replyBody := &waConsumerApplication.ConsumerApplication{
		Payload: &waConsumerApplication.ConsumerApplication_Payload{
			Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{
				Content: &waConsumerApplication.ConsumerApplication_Content{
					Content: &waConsumerApplication.ConsumerApplication_Content_MessageText{
						MessageText: &waCommon.MessageText{Text: proto.String("hi back")},
					},
				},
			},
		},
	}
	app := &waMsgApplication.MessageApplication{
		Metadata: &waMsgApplication.MessageApplication_Metadata{
			QuotedMessage: &waMsgApplication.MessageApplication_Metadata_QuotedMessage{
				StanzaID:    proto.String("wa-orig-1"),
				Participant: proto.String("201@msgr"),
				Payload: &waMsgApplication.MessageApplication_Payload{
					Content: &waMsgApplication.MessageApplication_Payload_SubProtocol{
						SubProtocol: &waMsgApplication.MessageApplication_SubProtocolPayload{
							SubProtocol: &waMsgApplication.MessageApplication_SubProtocolPayload_ConsumerMessage{
								ConsumerMessage: &waCommon.SubProtocol{
									Payload: quotedConsumer,
									Version: proto.Int32(whatsmeow.FBConsumerMessageVersion),
								},
							},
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
			ID:        "wa-reply-1",
			Timestamp: time.UnixMilli(5000),
		},
		Message:       replyBody,
		FBApplication: app,
	})

	evts := drainEvents(c)
	if len(evts) != 1 {
		t.Fatalf("got %d events, want 1: %#v", len(evts), evts)
	}
	me, ok := evts[0].(MessageEvent)
	if !ok || me.Message.ReplyTo == nil {
		t.Fatalf("expected MessageEvent with ReplyTo, got %#v", evts[0])
	}
	if rp := me.Message.ReplyTo; rp.MessageID != "wa-orig-1" || rp.SenderID != 201 || rp.SenderName != "Alice" || rp.Text != "quoted hello" {
		t.Fatalf("unexpected live E2EE ReplyTo: %+v", rp)
	}

	// Nil QuotedMessage.Payload still captures stanza ID and participant.
	appNoPayload := &waMsgApplication.MessageApplication{
		Metadata: &waMsgApplication.MessageApplication_Metadata{
			QuotedMessage: &waMsgApplication.MessageApplication_Metadata_QuotedMessage{
				StanzaID:    proto.String("wa-orig-2"),
				Participant: proto.String("100@msgr"),
			},
		},
	}
	c.mu.Lock()
	rpSelf := c.waReplyOfLocked(appNoPayload, nil)
	c.mu.Unlock()
	if rpSelf == nil || rpSelf.MessageID != "wa-orig-2" || !rpSelf.FromMe || rpSelf.SenderName != "You" || rpSelf.Text != "" {
		t.Fatalf("unexpected self ReplyTo: %+v", rpSelf)
	}

	// Archive message preserves QuotedMessage metadata.
	rawReply, err := proto.Marshal(replyBody)
	if err != nil {
		t.Fatal(err)
	}
	appFull := proto.Clone(app).(*waMsgApplication.MessageApplication)
	appFull.Payload = &waMsgApplication.MessageApplication_Payload{
		Content: &waMsgApplication.MessageApplication_Payload_SubProtocol{
			SubProtocol: &waMsgApplication.MessageApplication_SubProtocolPayload{
				FutureProof: waCommon.FutureProofBehavior_PLACEHOLDER.Enum(),
				SubProtocol: &waMsgApplication.MessageApplication_SubProtocolPayload_ConsumerMessage{
					ConsumerMessage: &waCommon.SubProtocol{
						Payload: rawReply,
						Version: proto.Int32(whatsmeow.FBConsumerMessageVersion),
					},
				},
			},
		},
	}
	appBytes, err := proto.Marshal(appFull)
	if err != nil {
		t.Fatal(err)
	}
	dm := &securehistory.DecryptedMessage{
		ID: "arch-reply-1",
		Message: &securehistory.DecryptedProtobuf{
			TimestampMS: 6000,
			Message: &waArmadilloBackupMessage.BackupMessage{
				Metadata: &waArmadilloBackupCommon.Metadata{
					SenderID:    proto.String("201"),
					MessageID:   proto.String("arch-reply-1"),
					TimestampMS: proto.Int64(6000),
				},
				Payload: &waArmadilloBackupMessage.BackupMessage_EncryptedTransportMessage{
					EncryptedTransportMessage: appBytes,
				},
			},
		},
	}
	c.mu.Lock()
	archived, ok := c.archiveMessageLocked(Chat{ID: 201, Encrypted: true}, dm)
	c.mu.Unlock()
	if !ok || archived.ReplyTo == nil || archived.ReplyTo.MessageID != "wa-orig-1" || archived.ReplyTo.Text != "quoted hello" {
		t.Fatalf("archived ReplyTo = %+v (ok=%v)", archived.ReplyTo, ok)
	}

	// Outgoing builders.
	if buildPlainReplyMeta(Message{}) != nil {
		t.Fatal("expected nil plain reply metadata for empty target")
	}
	pm := buildPlainReplyMeta(Message{ID: "p-1", SenderID: 201})
	if pm == nil || pm.ReplyMessageId != "p-1" || pm.ReplySourceType != 1 || pm.ReplySender != 201 {
		t.Fatalf("unexpected plain reply meta: %+v", pm)
	}
	if buildWAQuotedMessage(Message{}, 100) != nil {
		t.Fatal("expected nil WA quoted message for empty target")
	}
	qmOther := buildWAQuotedMessage(Message{ID: "w-1", SenderID: 201}, 100)
	if qmOther.GetStanzaID() != "w-1" || qmOther.GetParticipant() != "201@msgr" {
		t.Fatalf("unexpected qmOther: %+v", qmOther)
	}
	qmSelf := buildWAQuotedMessage(Message{ID: "w-2", FromMe: true}, 100)
	if qmSelf.GetStanzaID() != "w-2" || qmSelf.GetParticipant() != "100@msgr" {
		t.Fatalf("unexpected qmSelf: %+v", qmSelf)
	}

	// Dispatch hooks in SendReply.
	var gotPlainTarget, gotE2EETarget Message
	c.sendReplyPlainHook = func(_ context.Context, chat Chat, text string, target Message) (Message, error) {
		gotPlainTarget = target
		return Message{ID: "sp-1", ChatID: chat.ID, Text: text, ReplyTo: replyPreviewFromMessage(target, c.me.FBID)}, nil
	}
	c.sendReplyE2EEHook = func(_ context.Context, chat Chat, text string, target Message) (Message, error) {
		gotE2EETarget = target
		return Message{ID: "se-1", ChatID: chat.ID, Text: text, Encrypted: true, ReplyTo: replyPreviewFromMessage(target, c.me.FBID)}, nil
	}
	if _, err := c.SendReply(context.Background(), Chat{ID: 500}, "", Message{ID: "m1"}); err == nil {
		t.Fatal("expected error for empty reply text")
	}
	if _, err := c.SendReply(context.Background(), Chat{ID: 500}, "reply!", Message{ID: "m1", SenderID: 201}); err != nil {
		t.Fatalf("plain SendReply: %v", err)
	}
	if gotPlainTarget.ID != "m1" {
		t.Fatalf("gotPlainTarget = %+v", gotPlainTarget)
	}
	if _, err := c.SendReply(context.Background(), Chat{ID: 201, Encrypted: true}, "e2ee reply!", Message{ID: "w1", SenderID: 201}); err != nil {
		t.Fatalf("e2ee SendReply: %v", err)
	}
	if gotE2EETarget.ID != "w1" {
		t.Fatalf("gotE2EETarget = %+v", gotE2EETarget)
	}
}
