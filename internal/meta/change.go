package meta

import (
	"context"
	"errors"
	"strings"
	"time"

	"go.mau.fi/mautrix-meta/pkg/messagix/methods"
	"go.mau.fi/mautrix-meta/pkg/messagix/socket"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	wa "go.mau.fi/whatsmeow/proto/waConsumerApplication"
	"go.mau.fi/whatsmeow/proto/waMsgApplication"
	"google.golang.org/protobuf/proto"
)

// ChangeEvent targets an existing message. Plain edits only include a message ID.
type ChangeEvent struct {
	ChatID, SenderID int64
	MessageID, Text  string
	Unsend           bool
}

func (ChangeEvent) isEvent() {}

func changePayload(key *waCommon.MessageKey, text string, unsend bool) *wa.ConsumerApplication {
	p := &wa.ConsumerApplication_Payload{}
	if unsend {
		p.Payload = &wa.ConsumerApplication_Payload_ApplicationData{
			ApplicationData: &wa.ConsumerApplication_ApplicationData{
				ApplicationContent: &wa.ConsumerApplication_ApplicationData_Revoke{
					Revoke: &wa.ConsumerApplication_RevokeMessage{Key: key},
				},
			},
		}
	} else {
		p.Payload = &wa.ConsumerApplication_Payload_Content{
			Content: &wa.ConsumerApplication_Content{
				Content: &wa.ConsumerApplication_Content_EditMessage{
					EditMessage: &wa.ConsumerApplication_EditMessage{
						Key: key, Message: &waCommon.MessageText{Text: proto.String(text)},
						TimestampMS: proto.Int64(time.Now().UnixMilli()),
					},
				},
			},
		}
	}
	return &wa.ConsumerApplication{Payload: p}
}

// ChangeMessage edits text or requests removal for everyone. Hybrid threads
// may contain both transports, so dispatch by the original message.
func (c *Client) ChangeMessage(ctx context.Context, chat Chat, msg Message, text string, unsend bool) error {
	if !msg.FromMe || c.me.FBID == 0 || msg.SenderID != c.me.FBID || msg.ID == "" ||
		msg.Unsent || chat.ID == 0 || chat.ID != msg.ChatID {
		return errors.New("select one of your own sent messages")
	}
	if !unsend && (strings.TrimSpace(text) == "" || msg.Body == "" || len(msg.Media) != 0) {
		return errors.New("only text messages can be edited")
	}
	if !msg.Encrypted {
		if err := c.plainReady.WaitTimeoutCtx(ctx, ConnectTimeout); err != nil {
			return err
		}
		if unsend {
			_, err := c.mx.ExecuteTasks(ctx, &socket.DeleteMessageTask{MessageId: msg.ID})
			return err
		}
		resp, err := c.mx.ExecuteTasks(ctx, &socket.EditMessageTask{MessageID: msg.ID, Text: text})
		if err != nil {
			return err
		}
		if resp != nil {
			for _, edit := range resp.LSEditMessage {
				if edit.MessageID == msg.ID && edit.Text != text {
					return errors.New("Messenger did not confirm the edit. Check the conversation")
				}
			}
		}
		return nil
	}
	if !chat.Encrypted {
		return errors.New("chat encryption changed")
	}
	if err := c.e2eeReady.WaitTimeoutCtx(ctx, ConnectTimeout); err != nil {
		return err
	}
	jid := chatJID(chat)
	payload := changePayload(buildWAReactionKey(jid, msg, c.me.FBID), text, unsend)
	id := makeWAMessageID(methods.GenerateEpochID())
	metadata := &waMsgApplication.MessageApplication_Metadata{}
	_, err := c.e2ee.SendFBMessage(ctx, jid, payload, metadata, whatsmeow.SendRequestExtra{ID: id})
	if err == nil {
		c.uploadSentMessageToHistory(ctx, jid, id, payload, metadata)
	}
	return err
}
