package meta

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"go.mau.fi/util/variationselector"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
	waTypes "go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	"go.mau.fi/mautrix-meta/pkg/messagix/methods"
	"go.mau.fi/mautrix-meta/pkg/messagix/socket"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"
)

func cleanReactionText(emoji string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, emoji)
	cleaned = strings.TrimSpace(cleaned)
	if cleaned == "" {
		return ""
	}
	if r := []rune(cleaned); len(r) > 32 {
		cleaned = string(r[:32])
	}
	return cleaned
}

// displayReaction normalizes an incoming or outgoing emoji for terminal display.
// Empty stays empty (reaction removed).
func displayReaction(emoji string) string {
	s := cleanReactionText(emoji)
	if s == "" {
		return ""
	}
	return variationselector.Add(s)
}

// wireReaction normalizes a user-chosen emoji for Meta's reaction protocol.
// Empty stays empty (reaction removed).
func wireReaction(emoji string) string {
	s := cleanReactionText(emoji)
	if s == "" {
		return ""
	}
	return variationselector.Remove(s)
}

func buildWAReactionKey(jid waTypes.JID, msg Message, meFBID int64) *waCommon.MessageKey {
	key := &waCommon.MessageKey{
		RemoteJID: proto.String(jid.String()),
		ID:        proto.String(msg.ID),
	}
	if msg.FromMe || (meFBID > 0 && msg.SenderID == meFBID) {
		key.FromMe = proto.Bool(true)
	}
	if jid.Server != waTypes.MessengerServer && jid.Server != waTypes.DefaultUserServer {
		pID := msg.SenderID
		if pID == 0 && msg.FromMe {
			pID = meFBID
		}
		if pID > 0 {
			key.Participant = proto.String(waTypes.NewJID(strconv.FormatInt(pID, 10), waTypes.MessengerServer).String())
		}
	}
	return key
}

func wrapWAReaction(rm *waConsumerApplication.ConsumerApplication_ReactionMessage) *waConsumerApplication.ConsumerApplication {
	return &waConsumerApplication.ConsumerApplication{
		Payload: &waConsumerApplication.ConsumerApplication_Payload{
			Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{
				Content: &waConsumerApplication.ConsumerApplication_Content{
					Content: &waConsumerApplication.ConsumerApplication_Content_ReactionMessage{
						ReactionMessage: rm,
					},
				},
			},
		},
	}
}

func sortReactions(rx []Reaction) {
	slices.SortStableFunc(rx, func(a, b Reaction) int {
		if c := a.Time.Compare(b.Time); c != 0 {
			return c
		}
		return cmp.Compare(a.SenderID, b.SenderID)
	})
}

// React adds, changes, or removes (when emoji is "") the current user's reaction on msg.
func (c *Client) React(ctx context.Context, chat Chat, msg Message, emoji string) error {
	if strings.TrimSpace(msg.ID) == "" {
		return errors.New("can't react to a message without an ID")
	}
	wire := wireReaction(emoji)
	if !msg.Encrypted {
		threadKey := chat.ID
		if chat.Encrypted {
			c.mu.Lock()
			if openKey := c.openThreadOf[chat.ID]; openKey != 0 {
				threadKey = openKey
			}
			c.mu.Unlock()
		}
		if c.reactPlainHook != nil {
			return c.reactPlainHook(ctx, threadKey, msg.ID, wire)
		}
		if err := c.plainReady.WaitTimeoutCtx(ctx, ConnectTimeout); err != nil {
			return fmt.Errorf("not connected to Messenger: %w", err)
		}
		_, err := c.mx.ExecuteTasks(ctx, &socket.SendReactionTask{
			ThreadKey:       threadKey,
			TimestampMs:     time.Now().UnixMilli(),
			MessageID:       msg.ID,
			Reaction:        wire,
			ActorID:         c.me.FBID,
			SyncGroup:       1,
			SendAttribution: table.MESSENGER_INBOX_IN_THREAD,
		})
		if err != nil {
			return fmt.Errorf("sending reaction: %w", err)
		}
		return nil
	}

	jid := chatJID(chat)
	key := buildWAReactionKey(jid, msg, c.me.FBID)
	if c.reactE2EEHook != nil {
		return c.reactE2EEHook(ctx, jid, key, wire)
	}
	if err := c.e2eeReady.WaitTimeoutCtx(ctx, ConnectTimeout); err != nil {
		return fmt.Errorf("not connected to encrypted chats: %w", err)
	}
	cli := c.e2eeClient()
	if cli == nil {
		return errors.New("not connected to encrypted chats")
	}
	consumerMsg := wrapWAReaction(&waConsumerApplication.ConsumerApplication_ReactionMessage{
		Key:               key,
		Text:              proto.String(wire),
		SenderTimestampMS: proto.Int64(time.Now().UnixMilli()),
	})
	_, err := cli.SendFBMessage(ctx, jid, consumerMsg, nil, whatsmeow.SendRequestExtra{
		ID: makeWAMessageID(methods.GenerateEpochID()),
	})
	if err != nil {
		return fmt.Errorf("sending encrypted reaction: %w", err)
	}
	return nil
}
