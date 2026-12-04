package meta

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waArmadilloBackupMessage"
	"go.mau.fi/whatsmeow/proto/waMsgApplication"
	waTypes "go.mau.fi/whatsmeow/types"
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
	text, body, att := fbMessageContent(decoded.Message)
	if text == "" {
		return Message{}, false
	}
	senderID, _ := strconv.ParseInt(bm.GetMetadata().GetSenderID(), 10, 64)
	return Message{
		ID:         bm.GetMetadata().GetMessageID(),
		ChatID:     chat.ID,
		SenderID:   senderID,
		SenderName: c.nameLocked(senderID),
		FromMe:     senderID == c.me.FBID,
		Text:       text,
		Body:       body,
		Media:      att,
		Time:       time.UnixMilli(dm.Message.TimestampMS),
		Encrypted:  true,
	}, true
}
