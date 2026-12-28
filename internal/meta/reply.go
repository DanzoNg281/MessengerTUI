package meta

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waArmadilloApplication"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
	"go.mau.fi/whatsmeow/proto/waMsgApplication"
	waTypes "go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"

	"go.mau.fi/mautrix-meta/pkg/messagix/methods"
	"go.mau.fi/mautrix-meta/pkg/messagix/socket"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"
)

func replyPreviewFromMessage(target Message, meFBID int64) *ReplyPreview {
	if target.ID == "" {
		return nil
	}
	fromMe := target.FromMe || (meFBID > 0 && target.SenderID == meFBID)
	senderName := strings.TrimSpace(target.SenderName)
	if fromMe {
		senderName = "You"
	}
	text := strings.TrimSpace(target.Body)
	if text == "" {
		text = strings.TrimSpace(target.Text)
	}
	return &ReplyPreview{
		MessageID:  target.ID,
		SenderID:   target.SenderID,
		SenderName: senderName,
		FromMe:     fromMe,
		Text:       text,
	}
}

func (c *Client) plainReplyOfLocked(wm *table.WrappedMessage) *ReplyPreview {
	if wm == nil || wm.ReplySourceId == "" {
		return nil
	}
	fromMe := wm.ReplyToUserId != 0 && wm.ReplyToUserId == c.me.FBID
	senderName := ""
	switch {
	case fromMe:
		senderName = "You"
	case wm.ReplyToUserId != 0:
		senderName = c.nameLocked(wm.ReplyToUserId)
	}
	text := strings.TrimSpace(wm.ReplyMessageText)
	if text == "" && wm.ReplyAttachmentType != table.AttachmentTypeNone {
		text = attachmentLabel(wm.ReplyAttachmentType)
	}
	if text == "" {
		text = strings.TrimSpace(wm.ReplySnippet)
	}
	return &ReplyPreview{
		MessageID:  wm.ReplySourceId,
		SenderID:   wm.ReplyToUserId,
		SenderName: senderName,
		FromMe:     fromMe,
		Text:       text,
	}
}

func decodeQuotedPayloadText(payload *waMsgApplication.MessageApplication_Payload) string {
	if payload == nil {
		return ""
	}
	sub := payload.GetSubProtocol()
	if sub == nil {
		return ""
	}
	if cm := sub.GetConsumerMessage(); len(cm.GetPayload()) > 0 {
		var msg waConsumerApplication.ConsumerApplication
		if err := proto.Unmarshal(cm.GetPayload(), &msg); err == nil {
			txt, body, _, _ := fbMessageContentWithLinks(&msg)
			return strings.TrimSpace(firstNonEmpty(body, txt))
		}
	}
	if am := sub.GetArmadillo(); len(am.GetPayload()) > 0 {
		var msg waArmadilloApplication.Armadillo
		if err := proto.Unmarshal(am.GetPayload(), &msg); err == nil {
			txt, body, _, _ := fbMessageContentWithLinks(&msg)
			return strings.TrimSpace(firstNonEmpty(body, txt))
		}
	}
	return ""
}

func (c *Client) waReplyOfLocked(app *waMsgApplication.MessageApplication, override *waCommon.MessageKey) *ReplyPreview {
	var msgID string
	var participant string
	var text string
	if qm := app.GetMetadata().GetQuotedMessage(); qm != nil && qm.GetStanzaID() != "" {
		msgID = qm.GetStanzaID()
		participant = qm.GetParticipant()
		text = decodeQuotedPayloadText(qm.GetPayload())
	} else if override != nil && override.GetID() != "" {
		msgID = override.GetID()
		participant = override.GetParticipant()
	}
	if msgID == "" {
		return nil
	}
	var senderID int64
	if participant != "" {
		if jid, err := waTypes.ParseJID(participant); err == nil {
			senderID, _ = strconv.ParseInt(jid.User, 10, 64)
		} else {
			senderID, _ = strconv.ParseInt(participant, 10, 64)
		}
	}
	fromMe := c.me.FBID > 0 && senderID == c.me.FBID
	if !fromMe && override != nil && override.GetFromMe() {
		fromMe = true
		senderID = c.me.FBID
	}
	senderName := ""
	switch {
	case fromMe:
		senderName = "You"
	case senderID != 0:
		senderName = c.nameLocked(senderID)
	}
	return &ReplyPreview{
		MessageID:  msgID,
		SenderID:   senderID,
		SenderName: senderName,
		FromMe:     fromMe,
		Text:       text,
	}
}

func buildPlainReplyMeta(target Message) *socket.ReplyMetaData {
	if target.ID == "" {
		return nil
	}
	return &socket.ReplyMetaData{
		ReplyMessageId:  target.ID,
		ReplySourceType: 1,
		ReplyType:       0,
		ReplySender:     target.SenderID,
	}
}

func buildWAQuotedMessage(target Message, meFBID int64) *waMsgApplication.MessageApplication_Metadata_QuotedMessage {
	if target.ID == "" {
		return nil
	}
	qm := &waMsgApplication.MessageApplication_Metadata_QuotedMessage{
		StanzaID: proto.String(target.ID),
	}
	senderID := target.SenderID
	if target.FromMe && senderID == 0 {
		senderID = meFBID
	}
	if senderID > 0 {
		qm.Participant = proto.String(waTypes.NewJID(strconv.FormatInt(senderID, 10), waTypes.MessengerServer).String())
	}
	return qm
}

// SendReply sends a text message replying to target (or a regular message when
// target.ID is empty). Requires Connect (with encryption for encrypted chats).
func (c *Client) SendReply(ctx context.Context, chat Chat, text string, target Message) (Message, error) {
	if text == "" {
		return Message{}, errors.New("message is empty")
	}
	if !chat.Encrypted {
		if c.sendReplyPlainHook != nil {
			return c.sendReplyPlainHook(ctx, chat, text, target)
		}
		return c.sendPlainWithReply(ctx, chat, text, target)
	}
	if c.sendReplyE2EEHook != nil {
		return c.sendReplyE2EEHook(ctx, chat, text, target)
	}
	if err := c.e2eeReady.WaitTimeoutCtx(ctx, ConnectTimeout); err != nil {
		return Message{}, fmt.Errorf("not connected to encrypted chats: %w", err)
	}
	msg := &waConsumerApplication.ConsumerApplication{
		Payload: &waConsumerApplication.ConsumerApplication_Payload{
			Payload: &waConsumerApplication.ConsumerApplication_Payload_Content{
				Content: &waConsumerApplication.ConsumerApplication_Content{
					Content: &waConsumerApplication.ConsumerApplication_Content_MessageText{
						MessageText: &waCommon.MessageText{Text: proto.String(text)},
					},
				},
			},
		},
	}
	id := makeWAMessageID(methods.GenerateEpochID())
	jid := chatJID(chat)
	meta := &waMsgApplication.MessageApplication_Metadata{
		QuotedMessage: buildWAQuotedMessage(target, c.me.FBID),
	}
	resp, err := c.e2ee.SendFBMessage(ctx, jid, msg, meta, whatsmeow.SendRequestExtra{ID: id})
	if err != nil {
		return Message{}, fmt.Errorf("sending encrypted message: %w", err)
	}
	c.uploadSentMessageToHistory(ctx, jid, id, msg, meta)
	ts := resp.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	m := Message{
		ID:         id,
		ChatID:     chat.ID,
		SenderID:   c.me.FBID,
		SenderName: c.me.Name,
		FromMe:     true,
		Text:       text,
		Body:       text,
		Time:       ts,
		Encrypted:  true,
		ReplyTo:    replyPreviewFromMessage(target, c.me.FBID),
	}
	c.recordOutgoing(chat, m)
	return m, nil
}
