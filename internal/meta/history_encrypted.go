package meta

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	armadillo "go.mau.fi/whatsmeow/proto"
	"go.mau.fi/whatsmeow/proto/waArmadilloApplication"
	"go.mau.fi/whatsmeow/proto/waArmadilloBackupMessage"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
	"go.mau.fi/whatsmeow/proto/waMsgApplication"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/util/keys"
	"google.golang.org/protobuf/proto"

	"go.mau.fi/mautrix-meta/pkg/messagix/securehistory"
)

// HasEncryptedHistory reports whether this machine is enrolled to read the
// account's encrypted history backup.
func (c *Client) HasEncryptedHistory() bool {
	if err := c.ensureState(); err != nil {
		return false
	}
	return c.state.HistoryDevice != nil && c.state.HistoryDevice.ID != ""
}

func (c *Client) ensureState() error {
	c.e2eeMu.Lock()
	defer c.e2eeMu.Unlock()
	if c.state != nil {
		return nil
	}
	s, err := loadState(c.paths.StateFile)
	if err != nil {
		return err
	}
	c.state = s
	return nil
}

// HistoryBackupExists asks Messenger whether the account has an encrypted
// history backup protected by a PIN.
func (c *Client) HistoryBackupExists(ctx context.Context) (bool, error) {
	_, err := c.mx.GetSecureHistoryClient().GetBackup(ctx)
	if errors.Is(err, securehistory.ErrNoPINBackup) {
		return false, nil
	}
	return err == nil, err
}

// PINError is a wrong-PIN result. AttemptsRemaining is nil when Messenger
// didn't say.
type PINError struct {
	AttemptsRemaining *int
	Err               error
}

func (e *PINError) Error() string {
	if e.AttemptsRemaining != nil {
		return fmt.Sprintf("Messenger didn't accept the PIN (%d attempts remaining)", *e.AttemptsRemaining)
	}
	return "Messenger didn't accept the PIN: " + e.Err.Error()
}

func (e *PINError) Unwrap() error { return e.Err }

// RestoreEncryptedHistory enrolls this machine with the account's encrypted
// history backup using the 6-digit Messenger PIN. The PIN is used once and
// never stored. Requires Connect with encryption.
func (c *Client) RestoreEncryptedHistory(ctx context.Context, pin []byte) error {
	if c.HasEncryptedHistory() {
		return nil
	}
	if err := c.e2eeReady.WaitTimeoutCtx(ctx, ConnectTimeout); err != nil {
		return fmt.Errorf("not connected to encrypted chats: %w", err)
	}
	history := c.mx.GetSecureHistoryClient()
	backup, err := history.GetBackup(ctx)
	if errors.Is(err, securehistory.ErrNoPINBackup) {
		return ErrNoHistoryBackup
	} else if err != nil {
		return fmt.Errorf("checking the history backup: %w", err)
	}
	recovery, err := history.RecoverPIN(ctx, backup, pin)
	if err != nil {
		var re *securehistory.RecoveryError
		if errors.As(err, &re) {
			return &PINError{AttemptsRemaining: re.AttemptsRemaining, Err: err}
		}
		return fmt.Errorf("checking the PIN: %w", err)
	}
	virtual, err := history.GetVirtualDevice(ctx, backup, c.me.FBID, recovery.Code)
	if err != nil {
		return err
	}
	epochs, err := virtual.DeriveEpochs()
	if err != nil {
		return err
	}
	c.e2eeMu.Lock()
	identity := c.device.IdentityKey
	c.e2eeMu.Unlock()
	enrollment, err := virtual.PrepareDevice(backup.ID, history.RegistrationID, identity, epochs)
	if err != nil {
		return err
	}
	device, err := history.AddDevice(ctx, enrollment)
	if err != nil {
		return fmt.Errorf("enrolling with the history backup: %w", err)
	}
	c.e2eeMu.Lock()
	defer c.e2eeMu.Unlock()
	c.state.HistoryDevice = device
	return saveState(c.paths.StateFile, c.state)
}

func (c *Client) encryptedHistory(ctx context.Context, chat Chat, cursor string, limit int) (HistoryPage, error) {
	c.mu.Lock()
	openKey := c.openThreadOf[chat.ID]
	c.mu.Unlock()

	if !c.HasEncryptedHistory() {
		// Without the backup we can still show messages from before the
		// chat moved to end-to-end encryption.
		if openKey != 0 {
			page, err := c.plainHistory(ctx, openKey, 0, "", true, limit)
			if err == nil && len(page.Messages) > 0 {
				page.Note = "Showing messages from before this chat was encrypted. " + ErrNeedHistoryPIN.Error() + " to see newer ones."
				return page, nil
			}
		}
		return HistoryPage{}, ErrNeedHistoryPIN
	}

	ts := time.Now().Add(time.Minute).UnixMilli()
	if strings.HasPrefix(cursor, "e:") {
		v, err := strconv.ParseInt(strings.TrimPrefix(cursor, "e:"), 10, 64)
		if err != nil {
			return HistoryPage{}, fmt.Errorf("invalid history cursor %q", cursor)
		}
		ts = v
	} else if cursor != "" {
		return HistoryPage{}, fmt.Errorf("invalid history cursor %q", cursor)
	}

	c.e2eeMu.Lock()
	device := c.state.HistoryDevice
	c.e2eeMu.Unlock()
	jid := chatJID(chat)
	history := c.mx.GetSecureHistoryClient()
	res, err := history.FetchMessages(ctx, device, jid.User, true, ts, limit)
	if err != nil {
		return HistoryPage{}, fmt.Errorf("fetching encrypted history: %w", err)
	}
	if res.Epochs != nil && len(res.Epochs.Edges) > 0 {
		updated, err := device.WithEpochs(res.Epochs)
		if err != nil {
			return HistoryPage{}, err
		}
		device = updated
		c.e2eeMu.Lock()
		c.state.HistoryDevice = updated
		err = saveState(c.paths.StateFile, c.state)
		c.e2eeMu.Unlock()
		if err != nil {
			return HistoryPage{}, err
		}
	}

	page := HistoryPage{}
	decrypted := res.Decrypt(ctx, device, jid.User, c.me.FBID, jid.Server == waTypes.GroupServer)
	c.mu.Lock()
	for _, dm := range decrypted {
		if m, ok := c.archiveMessageLocked(chat, dm); ok {
			page.Messages = append(page.Messages, m)
		}
	}
	if cursor == "" {
		if ch := c.chats[chat.ID]; ch != nil && ch.Unread {
			unreadFound := 0
			for _, m := range page.Messages {
				if !m.FromMe && m.Time.UnixMilli() > ch.lastReadMs {
					unreadFound++
					c.trackUnreadE2EELocked(chat.ID, m.ID, m.SenderID)
				}
			}
			if ch.UnreadCount == 0 && unreadFound > 0 {
				ch.UnreadCount = unreadFound
			}
		}
	}
	c.mu.Unlock()
	slices.SortFunc(page.Messages, func(a, b Message) int { return a.Time.Compare(b.Time) })

	if res.Range != nil && res.Range.HasMoreBefore != nil && *res.Range.HasMoreBefore && res.Range.Before < ts {
		page.HasMore = true
		page.Cursor = "e:" + strconv.FormatInt(res.Range.Before, 10)
	} else if openKey != 0 {
		// Continue into the pre-encryption history of the same chat.
		page.HasMore = true
		page.Cursor = plainCursor(openKey, 0, "")
	}
	return page, nil
}

func (c *Client) archiveMessageLocked(chat Chat, dm *securehistory.DecryptedMessage) (Message, bool) {
	if dm == nil || dm.Message == nil || dm.Message.Message == nil {
		return Message{}, false
	}
	bm := dm.Message.Message
	payload, ok := bm.GetPayload().(*waArmadilloBackupMessage.BackupMessage_EncryptedTransportMessage)
	if !ok {
		return Message{}, false
	}
	var app waMsgApplication.MessageApplication
	if err := proto.Unmarshal(payload.EncryptedTransportMessage, &app); err != nil {
		return Message{}, false
	}
	decoded, err := whatsmeow.DecodeFBApplication(&app)
	if err != nil {
		return Message{}, false
	}
	text, body, att, links, replyOverride := fbMessageContentFull(decoded.Message)
	if text == "" {
		return Message{}, false
	}
	if len(dm.Attachments) > 0 && len(att) > 0 {
		paths := make(map[string]string, len(dm.Attachments))
		for _, a := range dm.Attachments {
			if a.ObjectID != "" && a.URL != "" {
				paths[a.ObjectID] = a.URL
			}
		}
		for i := range att {
			if att[i].transport != nil && att[i].transport.GetDirectPath() == "" && att[i].objectID != "" {
				if p := paths[att[i].objectID]; p != "" {
					cloned := proto.CloneOf(att[i].transport)
					cloned.DirectPath = proto.String(p)
					att[i].transport = cloned
				}
			}
		}
	}
	senderID, _ := strconv.ParseInt(bm.GetMetadata().GetSenderID(), 10, 64)
	msgID := bm.GetMetadata().GetMessageID()
	msg := Message{
		ID:         msgID,
		ChatID:     chat.ID,
		SenderID:   senderID,
		SenderName: c.nameLocked(senderID),
		FromMe:     senderID == c.me.FBID,
		Text:       text,
		Body:       body,
		Media:      att,
		Links:      links,
		ReplyTo:    c.waReplyOfLocked(&app, replyOverride),
		Time:       time.UnixMilli(dm.Message.TimestampMS),
		Encrypted:  true,
	}
	if ca, ok := decoded.Message.(*waConsumerApplication.ConsumerApplication); ok && ca.GetPayload().GetApplicationData().GetRevoke() != nil {
		msg.Unsent = true
	} else {
		c.applySupplementalsLocked(&msg, dm.Supplementals)
	}
	return msg, true
}

func (c *Client) applySupplementalsLocked(msg *Message, supplementals map[string]*securehistory.DecryptedProtobuf) {
	if len(supplementals) == 0 {
		return
	}
	var editTime int64
	type entry struct {
		senderID int64
		tsMs     int64
		text     string
	}
	latest := make(map[int64]entry)
	for _, sup := range supplementals {
		if sup == nil || sup.Message == nil {
			continue
		}
		payload, ok := sup.Message.GetPayload().(*waArmadilloBackupMessage.BackupMessage_EncryptedTransportMessage)
		if !ok {
			continue
		}
		var app waMsgApplication.MessageApplication
		if err := proto.Unmarshal(payload.EncryptedTransportMessage, &app); err != nil {
			continue
		}
		decoded, err := whatsmeow.DecodeFBApplication(&app)
		if err != nil {
			continue
		}
		ca, ok := decoded.Message.(*waConsumerApplication.ConsumerApplication)
		if !ok {
			continue
		}
		meta := sup.Message.GetMetadata()
		senderID, _ := strconv.ParseInt(meta.GetSenderID(), 10, 64)
		tsMs := meta.GetTimestampMS()
		if senderID != 0 && senderID == msg.SenderID {
			if revoke := ca.GetPayload().GetApplicationData().GetRevoke(); revoke != nil {
				if id := revoke.GetKey().GetID(); id == "" || id == msg.ID {
					msg.Unsent, msg.Edited = true, false
					msg.Text, msg.Body = "[message unsent]", "[message unsent]"
					msg.Media, msg.Links, msg.ReplyTo = nil, nil, nil
					return
				}
			}
			if edit := ca.GetPayload().GetContent().GetEditMessage(); edit.GetMessage() != nil && (!msg.Edited || tsMs > editTime) {
				if id := edit.GetKey().GetID(); id == "" || id == msg.ID {
					msg.Edited, editTime = true, tsMs
					msg.Text, msg.Body = edit.GetMessage().GetText(), edit.GetMessage().GetText()
					msg.Media, msg.Links = nil, nil
				}
			}
		}
		rm := ca.GetPayload().GetContent().GetReactionMessage()
		if rm == nil {
			continue
		}
		if target := rm.GetKey().GetID(); target != "" && target != msg.ID {
			continue
		}
		if tsMs == 0 && rm.GetSenderTimestampMS() > 0 {
			tsMs = rm.GetSenderTimestampMS()
		}
		prev, exists := latest[senderID]
		if !exists || tsMs > prev.tsMs || (tsMs == prev.tsMs && rm.GetText() == "") {
			latest[senderID] = entry{senderID: senderID, tsMs: tsMs, text: rm.GetText()}
		}
	}
	out := make([]Reaction, 0, len(latest))
	for _, e := range latest {
		emoji := displayReaction(e.text)
		if emoji == "" {
			continue
		}
		out = append(out, Reaction{
			Emoji:      emoji,
			SenderID:   e.senderID,
			SenderName: c.nameLocked(e.senderID),
			FromMe:     e.senderID == c.me.FBID,
			Time:       time.UnixMilli(e.tsMs),
		})
	}
	if len(out) == 0 {
		return
	}
	sortReactions(out)
	msg.Reactions = out
}

const historyUploadTimeout = 2 * time.Minute

func marshalSentFBMessage(message armadillo.RealMessageApplicationSub, metadata *waMsgApplication.MessageApplication_Metadata) ([]byte, error) {
	var subproto waMsgApplication.MessageApplication_SubProtocolPayload
	subproto.FutureProof = waCommon.FutureProofBehavior_PLACEHOLDER.Enum()
	switch typedMsg := message.(type) {
	case *waConsumerApplication.ConsumerApplication:
		payload, err := proto.Marshal(typedMsg)
		if err != nil {
			return nil, err
		}
		subproto.SubProtocol = &waMsgApplication.MessageApplication_SubProtocolPayload_ConsumerMessage{
			ConsumerMessage: &waCommon.SubProtocol{Payload: payload, Version: proto.Int32(whatsmeow.FBConsumerMessageVersion)},
		}
	case *waArmadilloApplication.Armadillo:
		payload, err := proto.Marshal(typedMsg)
		if err != nil {
			return nil, err
		}
		subproto.SubProtocol = &waMsgApplication.MessageApplication_SubProtocolPayload_Armadillo{
			Armadillo: &waCommon.SubProtocol{Payload: payload, Version: proto.Int32(whatsmeow.FBArmadilloMessageVersion)},
		}
	default:
		return nil, fmt.Errorf("unsupported message type %T", message)
	}
	return proto.Marshal(&waMsgApplication.MessageApplication{
		Payload: &waMsgApplication.MessageApplication_Payload{
			Content: &waMsgApplication.MessageApplication_Payload_SubProtocol{SubProtocol: &subproto},
		},
		Metadata: metadata,
	})
}

func buildMinosSentMessage(
	backupID string,
	senderID int64,
	identity *keys.KeyPair,
	chat waTypes.JID,
	messageID string,
	message armadillo.RealMessageApplicationSub,
	metadata *waMsgApplication.MessageApplication_Metadata,
) (*securehistory.MinosSentMessage, error) {
	if backupID == "" || senderID <= 0 || identity == nil || metadata == nil || len(metadata.GetFrankingKey()) == 0 {
		return nil, errors.New("missing encrypted history upload parameters")
	}
	otherUserID, err := strconv.ParseInt(chat.User, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid chat ID: %w", err)
	}
	otid, err := strconv.ParseInt(messageID, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("invalid message ID: %w", err)
	}
	transportBytes, err := marshalSentFBMessage(message, metadata)
	if err != nil {
		return nil, fmt.Errorf("marshaling sent message: %w", err)
	}
	franking := hmac.New(sha256.New, metadata.GetFrankingKey())
	franking.Write(transportBytes)
	var deletedID string
	if ca, ok := message.(*waConsumerApplication.ConsumerApplication); ok {
		deletedID = ca.GetPayload().GetApplicationData().GetRevoke().GetKey().GetID()
	}
	return &securehistory.MinosSentMessage{
		DeletedID:      deletedID,
		BackupID:       backupID,
		SenderID:       senderID,
		OtherUserID:    otherUserID,
		MessageID:      messageID,
		TimestampMS:    otid >> 22,
		TransportBytes: transportBytes,
		FrankingTag:    franking.Sum(nil),
		IdentityPriv:   identity.Priv,
		IdentityPub:    identity.Pub,
	}, nil
}

// uploadSentMessageToHistory uploads a sent 1:1 E2EE message to Messenger's
// encrypted backup when this device is enrolled in secure history. It runs in
// the background so backup errors never fail or delay sending. Group E2EE
// chats are skipped because mautrix-meta's Minos uploader only supports 1:1
// threads (labyrinth_1_1).
func (c *Client) uploadSentMessageToHistory(
	ctx context.Context,
	chat waTypes.JID,
	messageID string,
	message armadillo.RealMessageApplicationSub,
	metadata *waMsgApplication.MessageApplication_Metadata,
) {
	if chat.Server != waTypes.MessengerServer || metadata == nil || len(metadata.GetFrankingKey()) == 0 || c.mx == nil {
		return
	}
	c.e2eeMu.Lock()
	var historyDevice *securehistory.Device
	if c.state != nil {
		historyDevice = c.state.HistoryDevice
	}
	waDevice := c.device
	c.e2eeMu.Unlock()
	if historyDevice == nil || historyDevice.ID == "" || historyDevice.BackupID == "" || waDevice == nil || waDevice.IdentityKey == nil {
		return
	}
	historyClient := c.mx.GetSecureHistoryClient()
	if historyClient == nil || historyClient.AppID == "" {
		return
	}
	sentMsg, err := buildMinosSentMessage(historyDevice.BackupID, c.me.FBID, waDevice.IdentityKey, chat, messageID, message, metadata)
	if err != nil {
		c.log.Warn().Err(err).Msg("Failed to prepare sent message for encrypted history backup")
		return
	}
	uploadCtx := context.WithoutCancel(ctx)
	go func() {
		uploadCtx, cancel := context.WithTimeout(uploadCtx, historyUploadTimeout)
		defer cancel()
		if err := historyClient.UploadSentMessage(uploadCtx, sentMsg); err != nil {
			c.log.Warn().Err(err).Msg("Failed to upload sent message to encrypted history backup")
		} else {
			c.log.Debug().Msg("Uploaded sent message to encrypted history backup")
		}
	}()
}
