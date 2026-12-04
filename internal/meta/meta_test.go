package meta

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"io"
	"strconv"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/exsync"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
	"go.mau.fi/whatsmeow/proto/waMsgApplication"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"go.mau.fi/whatsmeow/util/keys"
	"google.golang.org/protobuf/proto"

	"go.mau.fi/mautrix-meta/pkg/messagix/methods"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"
)

func newTestClient(meFBID int64) *Client {
	return &Client{
		log:            zerolog.New(io.Discard),
		me:             Me{Name: "Test User", FBID: meFBID},
		events:         make(chan Event, 32),
		chats:          map[int64]*Chat{},
		contacts:       map[int64]string{},
		participants:   map[int64][]int64{},
		openThreadOf:   map[int64]int64{},
		encryptedOf:    map[int64]int64{},
		initialUpserts: map[int64]*table.UpsertMessages{},
		collectors:     map[int64]chan *table.UpsertMessages{},
		unreadE2EE:     map[int64][]pendingReceipt{},
		plainReady:     exsync.NewEvent(),
		e2eeReady:      exsync.NewEvent(),
	}
}

func findChat(t *testing.T, c *Client, id int64) Chat {
	t.Helper()
	for _, ch := range c.Chats() {
		if ch.ID == id {
			return ch
		}
	}
	t.Fatalf("chat %d not found in %+v", id, c.Chats())
	return Chat{}
}

func drainEvents(c *Client) []Event {
	var out []Event
	for {
		select {
		case e := <-c.events:
			out = append(out, e)
		default:
			return out
		}
	}
}

func TestStartupUnreadPlainAndHybrid(t *testing.T) {
	c := newTestClient(100)

	initial := &table.LSTable{
		LSVerifyContactRowExists: []*table.LSVerifyContactRowExists{
			{ContactId: 201, Name: "Alice"},
			{ContactId: 202, Name: "Bob"},
			{ContactId: 203, Name: "Carol"},
		},
		LSDeleteThenInsertThread: []*table.LSDeleteThenInsertThread{
			{
				ThreadKey:                    201,
				ThreadType:                   table.ONE_TO_ONE,
				Snippet:                      "server count",
				LastActivityTimestampMs:      5000,
				LastReadWatermarkTimestampMs: 2000,
				UnreadMessageCount:           4,
			},
			{
				ThreadKey:                    202,
				ThreadType:                   table.ONE_TO_ONE,
				Snippet:                      "derived from upserts",
				LastActivityTimestampMs:      6000,
				LastReadWatermarkTimestampMs: 3000,
				UnreadMessageCount:           0,
			},
			{
				ThreadKey:                    203,
				ThreadType:                   table.ONE_TO_ONE,
				Snippet:                      "all read",
				LastActivityTimestampMs:      7000,
				LastReadWatermarkTimestampMs: 7000,
			},
		},
		LSInsertNewMessageRange: []*table.LSInsertNewMessageRange{
			{ThreadKey: 202, MinTimestampMs: 2000, MaxTimestampMs: 6000},
		},
		LSUpsertMessage: []*table.LSUpsertMessage{
			{ThreadKey: 202, MessageId: "m1", SenderId: 202, TimestampMs: 2500, Text: "old"},
			{ThreadKey: 202, MessageId: "m2", SenderId: 202, TimestampMs: 4000, Text: "new 1"},
			{ThreadKey: 202, MessageId: "m3", SenderId: 100, TimestampMs: 5000, Text: "from me"},
			{ThreadKey: 202, MessageId: "m4", SenderId: 202, TimestampMs: 6000, Text: "new 2"},
		},
	}
	c.applyTable(initial, true)

	ch201 := findChat(t, c, 201)
	if !ch201.Unread || ch201.UnreadCount != 4 {
		t.Fatalf("chat 201 unread=%v count=%d, want true/4", ch201.Unread, ch201.UnreadCount)
	}
	ch202 := findChat(t, c, 202)
	if !ch202.Unread || ch202.UnreadCount != 2 {
		t.Fatalf("chat 202 unread=%v count=%d, want true/2", ch202.Unread, ch202.UnreadCount)
	}
	ch203 := findChat(t, c, 203)
	if ch203.Unread || ch203.UnreadCount != 0 {
		t.Fatalf("chat 203 unread=%v count=%d, want false/0", ch203.Unread, ch203.UnreadCount)
	}

	// Sync group 95 arrives after Connect with hybrid/E2EE threads.
	sync95 := &table.LSTable{
		LSVerifyHybridThreadExists: []*table.LSVerifyHybridThreadExists{
			{
				ThreadKey:                    9001,
				ThreadJID:                    301,
				ThreadType:                   table.ENCRYPTED_OVER_WA_ONE_TO_ONE,
				LastActivityTimestampMS:      9000,
				LastReadWatermarkTimestampMS: 4000,
			},
			{
				ThreadKey:                    9002,
				ThreadJID:                    302,
				ThreadType:                   table.ENCRYPTED_OVER_WA_ONE_TO_ONE,
				LastActivityTimestampMS:      8000,
				LastReadWatermarkTimestampMS: 8000,
			},
		},
		LSDeleteThenInsertThread: []*table.LSDeleteThenInsertThread{
			{
				ThreadKey:                    9001,
				ThreadType:                   table.ENCRYPTED_OVER_WA_ONE_TO_ONE,
				Snippet:                      "secret hi",
				LastActivityTimestampMs:      9000,
				LastReadWatermarkTimestampMs: 4000,
				UnreadMessageCount:           3,
			},
		},
	}
	c.applyTable(sync95, false)

	ch301 := findChat(t, c, 301)
	if !ch301.Encrypted || !ch301.Unread || ch301.UnreadCount != 3 || ch301.Snippet != "secret hi" {
		t.Fatalf("chat 301 = %+v, want encrypted unread=true count=3", ch301)
	}
	ch302 := findChat(t, c, 302)
	if !ch302.Encrypted || ch302.Unread || ch302.UnreadCount != 0 {
		t.Fatalf("chat 302 = %+v, want encrypted unread=false count=0", ch302)
	}

	evts := drainEvents(c)
	if len(evts) != 1 {
		t.Fatalf("expected 1 ChatsEvent after sync 95, got %#v", evts)
	}
	if _, ok := evts[0].(ChatsEvent); !ok {
		t.Fatalf("expected ChatsEvent, got %T", evts[0])
	}
}

func TestLiveUnreadAndRemoteReadSync(t *testing.T) {
	c := newTestClient(100)
	c.applyTable(&table.LSTable{
		LSDeleteThenInsertThread: []*table.LSDeleteThenInsertThread{
			{
				ThreadKey:                    501,
				ThreadType:                   table.ONE_TO_ONE,
				LastActivityTimestampMs:      1000,
				LastReadWatermarkTimestampMs: 1000,
			},
		},
	}, true)

	// Incoming live message increments UnreadCount.
	c.applyTable(&table.LSTable{
		LSInsertMessage: []*table.LSInsertMessage{
			{ThreadKey: 501, MessageId: "live1", SenderId: 501, TimestampMs: 2000, Text: "hey"},
		},
	}, false)
	ch := findChat(t, c, 501)
	if !ch.Unread || ch.UnreadCount != 1 || ch.Snippet != "hey" {
		t.Fatalf("after live msg: %+v", ch)
	}
	drainEvents(c)

	// Server read receipt from another device clears unread and emits ReadEvent.
	c.applyTable(&table.LSTable{
		LSMarkThreadReadV2: []*table.LSMarkThreadReadV2{
			{ThreadKey: 501, LastReadWatermarkTimestampMs: 2000},
		},
	}, false)
	ch = findChat(t, c, 501)
	if ch.Unread || ch.UnreadCount != 0 {
		t.Fatalf("after remote mark read: %+v", ch)
	}
	evts := drainEvents(c)
	if len(evts) != 1 {
		t.Fatalf("expected ReadEvent, got %#v", evts)
	}
	re, ok := evts[0].(ReadEvent)
	if !ok || re.ChatID != 501 {
		t.Fatalf("expected ReadEvent{501}, got %#v", evts[0])
	}

	// E2EE incoming message followed by WA ReadSelf receipt.
	info := waTypes.MessageInfo{
		MessageSource: waTypes.MessageSource{
			Chat:   waTypes.NewJID("601", waTypes.MessengerServer),
			Sender: waTypes.NewJID("601", waTypes.MessengerServer),
		},
		ID:        "wa1",
		Timestamp: time.Unix(10, 0),
	}
	c.emitEncrypted(info, "hi e2ee", "hi e2ee", nil)
	ch601 := findChat(t, c, 601)
	if !ch601.Unread || ch601.UnreadCount != 1 {
		t.Fatalf("after e2ee msg: %+v", ch601)
	}
	drainEvents(c)

	c.handleWAEvent(&events.Receipt{
		MessageSource: waTypes.MessageSource{Chat: waTypes.NewJID("601", waTypes.MessengerServer)},
		MessageIDs:    []waTypes.MessageID{"wa1"},
		Timestamp:     time.Unix(10, 0),
		Type:          waTypes.ReceiptTypeReadSelf,
	})
	ch601 = findChat(t, c, 601)
	if ch601.Unread || ch601.UnreadCount != 0 {
		t.Fatalf("after WA ReadSelf: %+v", ch601)
	}
	evts = drainEvents(c)
	if len(evts) != 1 {
		t.Fatalf("expected ReadEvent after WA ReadSelf, got %#v", evts)
	}
}

func TestMarkReadGuardsAndPlainTransport(t *testing.T) {
	c := newTestClient(100)
	type plainCall struct {
		threadID, watermarkMs, syncGroup int64
	}
	var calls []plainCall
	var failNext error
	c.markReadPlain = func(_ context.Context, threadID, watermarkMs, syncGroup int64) error {
		calls = append(calls, plainCall{threadID, watermarkMs, syncGroup})
		return failNext
	}

	c.applyTable(&table.LSTable{
		LSDeleteThenInsertThread: []*table.LSDeleteThenInsertThread{
			{
				ThreadKey:                    701,
				ThreadType:                   table.ONE_TO_ONE,
				LastActivityTimestampMs:      5000,
				LastReadWatermarkTimestampMs: 2000,
				UnreadMessageCount:           2,
			},
			{
				ThreadKey:                    702,
				ThreadType:                   table.ONE_TO_ONE,
				LastActivityTimestampMs:      5000,
				LastReadWatermarkTimestampMs: 5000,
			},
		},
	}, true)

	// Disconnected transport -> safe no-op, local unread preserved.
	if err := c.MarkRead(context.Background(), findChat(t, c, 701)); err != nil {
		t.Fatalf("disconnected MarkRead returned error: %v", err)
	}
	if len(calls) != 0 || !findChat(t, c, 701).Unread {
		t.Fatalf("expected no-op while disconnected: calls=%+v chat=%+v", calls, findChat(t, c, 701))
	}

	// Connect plain transport; already-read chat is a no-op.
	c.plainReady.Set()
	if err := c.MarkRead(context.Background(), findChat(t, c, 702)); err != nil {
		t.Fatalf("read chat MarkRead returned error: %v", err)
	}
	if len(calls) != 0 {
		t.Fatalf("expected no calls for already-read chat, got %+v", calls)
	}

	// Transport error leaves local unread intact.
	failNext = errors.New("network blip")
	if err := c.MarkRead(context.Background(), findChat(t, c, 701)); err == nil {
		t.Fatal("expected error from failing transport")
	}
	if ch := findChat(t, c, 701); !ch.Unread || ch.UnreadCount != 2 {
		t.Fatalf("failed MarkRead should not clear unread: %+v", ch)
	}
	calls = nil
	failNext = nil

	// Successful MarkRead sends sync group 1, clears local unread, emits ReadEvent.
	if err := c.MarkRead(context.Background(), findChat(t, c, 701)); err != nil {
		t.Fatalf("MarkRead error: %v", err)
	}
	if len(calls) != 1 || calls[0] != (plainCall{701, 5000, 1}) {
		t.Fatalf("unexpected plain calls: %+v", calls)
	}
	if ch := findChat(t, c, 701); ch.Unread || ch.UnreadCount != 0 {
		t.Fatalf("chat 701 still unread: %+v", ch)
	}
	evts := drainEvents(c)
	if len(evts) != 1 {
		t.Fatalf("expected 1 ReadEvent, got %#v", evts)
	}
	if re, ok := evts[0].(ReadEvent); !ok || re.ChatID != 701 {
		t.Fatalf("got %#v", evts[0])
	}

	// Calling MarkRead again is now a no-op.
	if err := c.MarkRead(context.Background(), findChat(t, c, 701)); err != nil {
		t.Fatalf("second MarkRead error: %v", err)
	}
	if len(calls) != 1 {
		t.Fatalf("expected no duplicate call, got %+v", calls)
	}
}

func TestMarkReadE2EEOneToOneAndGroup(t *testing.T) {
	c := newTestClient(100)
	type plainCall struct {
		threadID, watermarkMs, syncGroup int64
	}
	type e2eeCall struct {
		ids    []string
		chat   waTypes.JID
		sender waTypes.JID
	}
	var plainCalls []plainCall
	var e2eeCalls []e2eeCall
	c.markReadPlain = func(_ context.Context, threadID, watermarkMs, syncGroup int64) error {
		plainCalls = append(plainCalls, plainCall{threadID, watermarkMs, syncGroup})
		return nil
	}
	c.markReadE2EE = func(_ context.Context, ids []string, _ time.Time, chat, sender waTypes.JID) error {
		e2eeCalls = append(e2eeCalls, e2eeCall{ids: append([]string(nil), ids...), chat: chat, sender: sender})
		return nil
	}
	c.plainReady.Set()
	c.e2eeReady.Set()

	// 1:1 E2EE chat with hybrid key + live incoming message.
	c.applyTable(&table.LSTable{
		LSVerifyHybridThreadExists: []*table.LSVerifyHybridThreadExists{
			{
				ThreadKey:                    9100,
				ThreadJID:                    801,
				ThreadType:                   table.ENCRYPTED_OVER_WA_ONE_TO_ONE,
				LastActivityTimestampMS:      10000,
				LastReadWatermarkTimestampMS: 5000,
			},
		},
	}, false)
	c.emitEncrypted(waTypes.MessageInfo{
		MessageSource: waTypes.MessageSource{
			Chat:   waTypes.NewJID("801", waTypes.MessengerServer),
			Sender: waTypes.NewJID("801", waTypes.MessengerServer),
		},
		ID:        "dm-msg-1",
		Timestamp: time.Unix(10, 0),
	}, "hello", "hello", nil)
	drainEvents(c)

	if err := c.MarkRead(context.Background(), findChat(t, c, 801)); err != nil {
		t.Fatalf("MarkRead 1:1 E2EE error: %v", err)
	}
	// Second-aligned timestamp 10000ms is rounded to 10999ms for sync group 95.
	if len(plainCalls) != 1 || plainCalls[0] != (plainCall{9100, 10999, 95}) {
		t.Fatalf("unexpected sync95 calls: %+v", plainCalls)
	}
	if len(e2eeCalls) != 1 || e2eeCalls[0].chat.String() != "801@msgr" || !e2eeCalls[0].sender.IsEmpty() || len(e2eeCalls[0].ids) != 1 || e2eeCalls[0].ids[0] != "dm-msg-1" {
		t.Fatalf("unexpected e2ee 1:1 calls: %+v", e2eeCalls)
	}
	if ch := findChat(t, c, 801); ch.Unread || ch.UnreadCount != 0 {
		t.Fatalf("chat 801 still unread: %+v", ch)
	}

	// Group E2EE chat with messages from two different senders.
	plainCalls = nil
	e2eeCalls = nil
	groupJID := waTypes.NewJID("999001", waTypes.GroupServer)
	c.emitEncrypted(waTypes.MessageInfo{
		MessageSource: waTypes.MessageSource{Chat: groupJID, Sender: waTypes.NewJID("201", waTypes.MessengerServer)},
		ID:            "g1",
		Timestamp:     time.Unix(20, 0),
	}, "one", "one", nil)
	c.emitEncrypted(waTypes.MessageInfo{
		MessageSource: waTypes.MessageSource{Chat: groupJID, Sender: waTypes.NewJID("202", waTypes.MessengerServer)},
		ID:            "g2",
		Timestamp:     time.Unix(21, 0),
	}, "two", "two", nil)
	c.emitEncrypted(waTypes.MessageInfo{
		MessageSource: waTypes.MessageSource{Chat: groupJID, Sender: waTypes.NewJID("201", waTypes.MessengerServer)},
		ID:            "g3",
		Timestamp:     time.Unix(22, 0),
	}, "three", "three", nil)
	drainEvents(c)

	if err := c.MarkRead(context.Background(), findChat(t, c, 999001)); err != nil {
		t.Fatalf("MarkRead group E2EE error: %v", err)
	}
	if len(e2eeCalls) != 2 {
		t.Fatalf("expected 2 per-sender group receipt calls, got %+v", e2eeCalls)
	}
	if e2eeCalls[0].chat != groupJID || e2eeCalls[0].sender.String() != "201@msgr" || len(e2eeCalls[0].ids) != 2 {
		t.Fatalf("first group receipt = %+v", e2eeCalls[0])
	}
	if e2eeCalls[1].chat != groupJID || e2eeCalls[1].sender.String() != "202@msgr" || len(e2eeCalls[1].ids) != 1 || e2eeCalls[1].ids[0] != "g2" {
		t.Fatalf("second group receipt = %+v", e2eeCalls[1])
	}
	if ch := findChat(t, c, 999001); ch.Unread || ch.UnreadCount != 0 {
		t.Fatalf("group chat still unread: %+v", ch)
	}
}

func TestMarkReadPreservesNewerInFlightMessage(t *testing.T) {
	c := newTestClient(100)
	c.plainReady.Set()
	c.applyTable(&table.LSTable{
		LSDeleteThenInsertThread: []*table.LSDeleteThenInsertThread{
			{
				ThreadKey:                    750,
				ThreadType:                   table.ONE_TO_ONE,
				LastActivityTimestampMs:      5000,
				LastReadWatermarkTimestampMs: 2000,
				UnreadMessageCount:           2,
			},
		},
	}, true)
	c.markReadPlain = func(_ context.Context, _, _, _ int64) error {
		// Simulate a newer message arriving while MarkRead is in flight.
		c.applyTable(&table.LSTable{
			LSInsertMessage: []*table.LSInsertMessage{
				{ThreadKey: 750, MessageId: "newer", SenderId: 750, TimestampMs: 8000, Text: "just arrived"},
			},
		}, false)
		return nil
	}
	if err := c.MarkRead(context.Background(), findChat(t, c, 750)); err != nil {
		t.Fatalf("MarkRead error: %v", err)
	}
	ch := findChat(t, c, 750)
	if !ch.Unread || ch.UnreadCount != 1 {
		t.Fatalf("expected chat to remain unread with UnreadCount=1 for newer in-flight message, got %+v", ch)
	}
	for _, evt := range drainEvents(c) {
		if _, ok := evt.(ReadEvent); ok {
			t.Fatalf("unexpected ReadEvent emitted when newer message arrived in flight: %#v", evt)
		}
	}
}

func TestStaleThreadSyncDoesNotRegressReadState(t *testing.T) {
	c := newTestClient(100)
	c.plainReady.Set()
	c.markReadPlain = func(_ context.Context, _, _, _ int64) error { return nil }

	c.applyTable(&table.LSTable{
		LSDeleteThenInsertThread: []*table.LSDeleteThenInsertThread{
			{
				ThreadKey:                    760,
				ThreadType:                   table.ONE_TO_ONE,
				LastActivityTimestampMs:      5000,
				LastReadWatermarkTimestampMs: 2000,
				UnreadMessageCount:           3,
			},
		},
	}, true)

	if err := c.MarkRead(context.Background(), findChat(t, c, 760)); err != nil {
		t.Fatalf("MarkRead error: %v", err)
	}
	drainEvents(c)

	// Stale server snapshot echoing the same LastActivityTimestampMs with older watermark.
	c.applyTable(&table.LSTable{
		LSDeleteThenInsertThread: []*table.LSDeleteThenInsertThread{
			{
				ThreadKey:                    760,
				ThreadType:                   table.ONE_TO_ONE,
				LastActivityTimestampMs:      5000,
				LastReadWatermarkTimestampMs: 2000,
				UnreadMessageCount:           3,
			},
		},
		LSUpdateOrInsertThread: []*table.LSUpdateOrInsertThread{
			{
				ThreadKey:                    760,
				ThreadType:                   table.ONE_TO_ONE,
				LastActivityTimestampMs:      5000,
				LastReadWatermarkTimestampMs: 2000,
			},
		},
	}, false)

	ch := findChat(t, c, 760)
	if ch.Unread || ch.UnreadCount != 0 {
		t.Fatalf("stale sync resurrected unread state: %+v", ch)
	}
}

func TestMarkReadE2EESkipsRedundantSyncGroup95OnFlush(t *testing.T) {
	c := newTestClient(100)
	plainCount := 0
	e2eeCount := 0
	c.markReadPlain = func(_ context.Context, _, _, _ int64) error {
		plainCount++
		return nil
	}
	c.markReadE2EE = func(_ context.Context, _ []string, _ time.Time, _, _ waTypes.JID) error {
		e2eeCount++
		return nil
	}
	c.plainReady.Set() // only plain connected initially

	c.applyTable(&table.LSTable{
		LSVerifyHybridThreadExists: []*table.LSVerifyHybridThreadExists{
			{
				ThreadKey:                    9200,
				ThreadJID:                    820,
				ThreadType:                   table.ENCRYPTED_OVER_WA_ONE_TO_ONE,
				LastActivityTimestampMS:      10000,
				LastReadWatermarkTimestampMS: 5000,
			},
		},
	}, false)
	c.emitEncrypted(waTypes.MessageInfo{
		MessageSource: waTypes.MessageSource{
			Chat:   waTypes.NewJID("820", waTypes.MessengerServer),
			Sender: waTypes.NewJID("820", waTypes.MessengerServer),
		},
		ID:        "pending-wa-1",
		Timestamp: time.Unix(10, 0),
	}, "hey", "hey", nil)
	drainEvents(c)

	// First MarkRead sends sync group 95 only (E2EE not connected yet).
	if err := c.MarkRead(context.Background(), findChat(t, c, 820)); err != nil {
		t.Fatalf("first MarkRead error: %v", err)
	}
	if plainCount != 1 || e2eeCount != 0 {
		t.Fatalf("after first MarkRead: plain=%d e2ee=%d, want 1/0", plainCount, e2eeCount)
	}
	drainEvents(c)

	// Once E2EE connects, follow-up MarkRead flushes WA receipt without resending sync group 95.
	c.e2eeReady.Set()
	if err := c.MarkRead(context.Background(), findChat(t, c, 820)); err != nil {
		t.Fatalf("second MarkRead error: %v", err)
	}
	if plainCount != 1 || e2eeCount != 1 {
		t.Fatalf("after second MarkRead: plain=%d e2ee=%d, want 1/1", plainCount, e2eeCount)
	}
	if evts := drainEvents(c); len(evts) != 0 {
		t.Fatalf("expected no duplicate ReadEvent on WA receipt flush, got %#v", evts)
	}
}

func TestRecordOutgoingUpdatesPlainAndE2EEChats(t *testing.T) {
	c := newTestClient(100)
	c.applyTable(&table.LSTable{
		LSDeleteThenInsertThread: []*table.LSDeleteThenInsertThread{
			{
				ThreadKey:                    401,
				ThreadType:                   table.ONE_TO_ONE,
				Snippet:                      "old plain",
				LastActivityTimestampMs:      1000,
				LastReadWatermarkTimestampMs: 500,
				UnreadMessageCount:           1,
			},
			{
				ThreadKey:                    402,
				ThreadType:                   table.ENCRYPTED_OVER_WA_ONE_TO_ONE,
				Snippet:                      "old e2ee",
				LastActivityTimestampMs:      1000,
				LastReadWatermarkTimestampMs: 500,
				UnreadMessageCount:           2,
			},
		},
	}, true)

	now := time.UnixMilli(5000)
	c.recordOutgoing(findChat(t, c, 401), Message{ChatID: 401, FromMe: true, Text: "sent plain", Time: now})
	c.recordOutgoing(findChat(t, c, 402), Message{ChatID: 402, FromMe: true, Text: "[GIF]", Time: now, Encrypted: true})

	chPlain := findChat(t, c, 401)
	if chPlain.Snippet != "sent plain" || !chPlain.LastActivity.Equal(now) || chPlain.Unread || chPlain.UnreadCount != 0 {
		t.Fatalf("plain chat after outgoing = %+v", chPlain)
	}
	chE2EE := findChat(t, c, 402)
	if chE2EE.Snippet != "[GIF]" || !chE2EE.LastActivity.Equal(now) || chE2EE.Unread || chE2EE.UnreadCount != 0 {
		t.Fatalf("e2ee chat after outgoing = %+v", chE2EE)
	}
}

func TestBuildMinosSentMessageRoundTrip(t *testing.T) {
	otid := methods.GenerateEpochID() | webStanzaIDPlatformBits
	id := makeWAMessageID(otid)
	parsedID, err := strconv.ParseInt(id, 10, 64)
	if err != nil || parsedID&webStanzaIDPlatformBits != 0 {
		t.Fatalf("makeWAMessageID(%d) = %q (err=%v), platform bits not cleared", otid, id, err)
	}

	msg := &waConsumerApplication.ConsumerApplication{
		Payload: &waConsumerApplication.ConsumerApplication_Payload{
			Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{
				Content: &waConsumerApplication.ConsumerApplication_Content{
					Content: &waConsumerApplication.ConsumerApplication_Content_MessageText{
						MessageText: &waCommon.MessageText{Text: proto.String("backup test")},
					},
				},
			},
		},
	}
	frankingKey := []byte("0123456789abcdef0123456789abcdef")
	meta := &waMsgApplication.MessageApplication_Metadata{
		FrankingVersion: proto.Int32(0),
		FrankingKey:     frankingKey,
	}
	kp := keys.NewKeyPair()
	sent, err := buildMinosSentMessage("backup-1", 100, kp, waTypes.NewJID("200", waTypes.MessengerServer), id, msg, meta)
	if err != nil {
		t.Fatalf("buildMinosSentMessage error: %v", err)
	}
	if sent.BackupID != "backup-1" || sent.SenderID != 100 || sent.OtherUserID != 200 || sent.MessageID != id {
		t.Fatalf("unexpected metadata: %+v", sent)
	}
	if sent.TimestampMS != (otid&^webStanzaIDPlatformBits)>>22 {
		t.Fatalf("unexpected TimestampMS=%d", sent.TimestampMS)
	}
	mac := hmac.New(sha256.New, frankingKey)
	mac.Write(sent.TransportBytes)
	if !hmac.Equal(sent.FrankingTag, mac.Sum(nil)) {
		t.Fatal("FrankingTag mismatch")
	}

	var app waMsgApplication.MessageApplication
	if err := proto.Unmarshal(sent.TransportBytes, &app); err != nil {
		t.Fatalf("unmarshal TransportBytes: %v", err)
	}
	decoded, err := whatsmeow.DecodeFBApplication(&app)
	if err != nil {
		t.Fatalf("DecodeFBApplication: %v", err)
	}
	text, body, _ := fbMessageContent(decoded.Message)
	if text != "backup test" || body != "backup test" {
		t.Fatalf("decoded text=%q body=%q", text, body)
	}

	// Group chat and missing enrollment are safely ignored.
	c := newTestClient(100)
	c.uploadSentMessageToHistory(context.Background(), waTypes.NewJID("999", waTypes.GroupServer), id, msg, meta)
	c.uploadSentMessageToHistory(context.Background(), waTypes.NewJID("200", waTypes.MessengerServer), id, msg, meta)
}
