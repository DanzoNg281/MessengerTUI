package meta

import (
	"context"
	"testing"

	"go.mau.fi/mautrix-meta/pkg/messagix/securehistory"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"
	"go.mau.fi/whatsmeow/proto/waArmadilloBackupCommon"
	"go.mau.fi/whatsmeow/proto/waArmadilloBackupMessage"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waMsgApplication"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"go.mau.fi/whatsmeow/util/keys"
	"google.golang.org/protobuf/proto"
)

func TestChangeOwnership(t *testing.T) {
	c := newTestClient(100)
	ch := Chat{ID: 201}
	for _, msg := range []Message{
		{ID: "a", ChatID: 201, SenderID: 201},
		{ID: "a", ChatID: 201, SenderID: 201, FromMe: true},
		{ID: "b", ChatID: 202, SenderID: 100, FromMe: true},
		{ChatID: 201, SenderID: 100, FromMe: true},
		{ID: "a", ChatID: 201, SenderID: 100, FromMe: true, Unsent: true},
	} {
		if err := c.ChangeMessage(context.Background(), ch, msg, "", true); err == nil {
			t.Fatal("invalid unsend accepted")
		}
	}
}

func TestLiveChanges(t *testing.T) {
	c := newTestClient(100)
	c.applyTable(&table.LSTable{
		LSEditMessage:   []*table.LSEditMessage{{MessageID: "original", Text: "updated"}},
		LSDeleteMessage: []*table.LSDeleteMessage{{MessageId: "original", ThreadKey: 201}},
	}, false)
	evts := drainEvents(c)
	if len(evts) != 2 || evts[0].(ChangeEvent).Text != "updated" || !evts[1].(ChangeEvent).Unsend {
		t.Fatalf("plain events: %#v", evts)
	}
	jid := waTypes.NewJID("201", waTypes.MessengerServer)
	key := buildWAReactionKey(jid, Message{ID: "original", FromMe: true}, 100)
	for _, unsend := range []bool{false, true} {
		payload := changePayload(key, "updated", unsend)
		c.handleWAEvent(&events.FBMessage{Info: waTypes.MessageInfo{MessageSource: waTypes.MessageSource{Chat: jid, IsFromMe: true}}, Message: payload})
		evts = drainEvents(c)
		if len(evts) != 1 {
			t.Fatalf("expected one event, got %d", len(evts))
		}
		e := evts[0].(ChangeEvent)
		if e.MessageID != "original" || e.Unsend != unsend || e.ChatID != 201 || e.SenderID != 100 || (!unsend && e.Text != "updated") {
			t.Fatalf("encrypted event: %+v", e)
		}
		if unsend {
			sent, err := buildMinosSentMessage("backup", 100, keys.NewKeyPair(), jid, "123", payload, &waMsgApplication.MessageApplication_Metadata{FrankingKey: make([]byte, 32)})
			if err != nil || sent.DeletedID != "original" {
				t.Fatalf("missing deletion target: %v", err)
			}
		}
	}
}

func TestArchivedChanges(t *testing.T) {
	c := newTestClient(100)
	makeChange := func(id, sender, text string, ts int64) *securehistory.DecryptedProtobuf {
		payload := changePayload(&waCommon.MessageKey{ID: proto.String(id)}, text, text == "")
		b, err := marshalSentFBMessage(payload, &waMsgApplication.MessageApplication_Metadata{})
		if err != nil {
			t.Fatal(err)
		}
		return &securehistory.DecryptedProtobuf{Message: &waArmadilloBackupMessage.BackupMessage{
			Metadata: &waArmadilloBackupCommon.Metadata{SenderID: &sender, TimestampMS: &ts},
			Payload:  &waArmadilloBackupMessage.BackupMessage_EncryptedTransportMessage{EncryptedTransportMessage: b},
		}}
	}
	msg := Message{ID: "a", SenderID: 201, Body: "before"}
	sup := map[string]*securehistory.DecryptedProtobuf{
		"1": makeChange("a", "201", "latest", 200),
		"2": makeChange("a", "201", "old", 100),
		"3": makeChange("a", "202", "", 300),
		"4": makeChange("b", "201", "", 400),
	}
	c.applySupplementalsLocked(&msg, sup)
	if !msg.Edited || msg.Body != "latest" || msg.Unsent {
		t.Fatalf("edit: %+v", msg)
	}
	sup["5"] = makeChange("a", "201", "", 500)
	c.applySupplementalsLocked(&msg, sup)
	if !msg.Unsent || msg.Edited || msg.Text != "[message unsent]" {
		t.Fatalf("unsend: %+v", msg)
	}
}
