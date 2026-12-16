package meta

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	_ "github.com/mattn/go-sqlite3" // SQLite driver for the whatsmeow key store
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waArmadilloApplication"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waConsumerApplication"
	"go.mau.fi/whatsmeow/proto/waMsgApplication"
	"go.mau.fi/whatsmeow/store/sqlstore"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"

	"go.mau.fi/mautrix-meta/pkg/messagix/methods"
	"go.mau.fi/mautrix-meta/pkg/messagix/securehistory"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"

	"github.com/truong/messenger-tui/internal/media"
)

// State is the small amount of per-account state we keep next to the key
// store. It contains key material (the history enrollment), so it is saved
// with owner-only permissions.
type State struct {
	WADeviceID    uint16                `json:"wa_device_id,omitempty"`
	HistoryDevice *securehistory.Device `json:"history_device,omitempty"`
}

func loadState(path string) (*State, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &State{}, nil
	} else if err != nil {
		return nil, err
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return &s, nil
}

func saveState(path string, s *State) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return media.WriteFileAtomic(path, data)
}

func (c *Client) openStoreLocked(ctx context.Context) error {
	if c.store != nil {
		return nil
	}
	if err := os.MkdirAll(c.paths.Dir, 0o700); err != nil {
		return err
	}
	// Create the file ourselves so it starts out owner-only.
	f, err := os.OpenFile(c.paths.E2EEDB, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	_ = f.Close()
	if err := os.Chmod(c.paths.E2EEDB, 0o600); err != nil {
		return err
	}
	dsn := "file:" + c.paths.E2EEDB + "?_foreign_keys=on&_journal_mode=WAL&_busy_timeout=5000&_cache_size=-1024"
	c.store, err = sqlstore.New(ctx, "sqlite3", dsn, waLog.Zerolog(c.log.With().Str("component", "keystore").Logger()))
	if err != nil {
		return fmt.Errorf("opening key store: %w", err)
	}
	if c.state == nil {
		if c.state, err = loadState(c.paths.StateFile); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) e2eeClient() *whatsmeow.Client {
	c.e2eeMu.Lock()
	defer c.e2eeMu.Unlock()
	return c.e2ee
}

func (c *Client) connectE2EE(ctx context.Context) error {
	c.e2eeMu.Lock()
	if c.e2ee != nil {
		c.e2eeMu.Unlock()
		return nil
	}
	ctx = c.log.With().Str("component", "e2ee").Logger().WithContext(ctx)
	if err := c.openStoreLocked(ctx); err != nil {
		c.e2eeMu.Unlock()
		return err
	}
	if c.state.WADeviceID != 0 {
		jid := waTypes.JID{User: strconv.FormatInt(c.me.FBID, 10), Device: c.state.WADeviceID, Server: waTypes.MessengerServer}
		dev, err := c.store.GetDevice(ctx, jid)
		if err != nil {
			c.e2eeMu.Unlock()
			return fmt.Errorf("loading device keys: %w", err)
		}
		c.device = dev
	}
	if c.device == nil {
		c.device = c.store.NewDevice()
		c.mx.SetDevice(c.device)
		c.status("Registering messenger-tui as a new Messenger device (your phone may show a notice)...")
		if err := c.mx.RegisterE2EE(ctx, c.me.FBID); err != nil {
			c.e2eeMu.Unlock()
			return fmt.Errorf("registering device: %w", err)
		}
		if err := c.device.Save(ctx); err != nil {
			c.e2eeMu.Unlock()
			return fmt.Errorf("saving device keys: %w", err)
		}
		c.state.WADeviceID = c.device.ID.Device
		if err := saveState(c.paths.StateFile, c.state); err != nil {
			c.e2eeMu.Unlock()
			return err
		}
	} else {
		c.mx.SetDevice(c.device)
	}
	cli, err := c.mx.PrepareE2EEClient()
	if err != nil {
		c.e2eeMu.Unlock()
		return err
	}
	cli.AddEventHandlerWithSuccessStatus(c.handleWAEvent)
	c.e2ee = cli
	if err := cli.Connect(); err != nil {
		c.e2ee = nil
		c.e2eeMu.Unlock()
		return err
	}
	c.e2eeMu.Unlock()

	if err := c.e2eeReady.WaitTimeoutCtx(ctx, ConnectTimeout); err != nil {
		c.e2eeMu.Lock()
		if c.e2ee == cli {
			cli.Disconnect()
			c.e2ee = nil
		}
		c.e2eeMu.Unlock()
		return fmt.Errorf("waiting for the encrypted connection: %w", err)
	}
	return nil
}

// forgetDevice drops the local device after Messenger logged it out, so the
// next run registers a fresh one.
func (c *Client) forgetDevice() {
	c.e2eeMu.Lock()
	defer c.e2eeMu.Unlock()
	if c.device != nil {
		_ = c.device.Delete(context.Background())
	}
	c.device = nil
	if c.state != nil {
		c.state.WADeviceID = 0
		_ = saveState(c.paths.StateFile, c.state)
	}
}

func (c *Client) handleWAEvent(rawEvt any) bool {
	switch evt := rawEvt.(type) {
	case *events.FBMessage:
		if arm, ok := evt.Message.(*waArmadilloApplication.Armadillo); ok && evt.Info.IsFromMe &&
			arm.GetPayload().GetApplicationData().GetMetadataSync() != nil {
			return true // internal sync between our own devices
		}
		if ca, ok := evt.Message.(*waConsumerApplication.ConsumerApplication); ok {
			if rm := ca.GetPayload().GetContent().GetReactionMessage(); rm != nil {
				c.handleWAReaction(evt.Info, rm)
				return true
			}
		}
		text, body, att, links := fbMessageContentWithLinks(evt.Message)
		if text == "" {
			return true // receipts, typing and other non-content payloads
		}
		c.emitEncryptedWithLinks(evt.Info, text, body, att, links)
	case *events.UndecryptableMessage:
		if evt.DecryptFailMode == events.DecryptFailHide {
			return true
		}
		c.emitEncryptedWithLinks(evt.Info, "[couldn't decrypt this message]", "[couldn't decrypt this message]", nil, nil)
	case *events.ChatPresence:
		chatID, _ := strconv.ParseInt(evt.Chat.User, 10, 64)
		senderID, _ := strconv.ParseInt(evt.Sender.User, 10, 64)
		if senderID != c.me.FBID {
			c.mu.Lock()
			name := c.nameLocked(senderID)
			c.mu.Unlock()
			c.emit(TypingEvent{ChatID: chatID, SenderID: senderID, Name: name, Typing: evt.State == waTypes.ChatPresenceComposing})
		}
	case *events.Receipt:
		if evt.Type == waTypes.ReceiptTypeReadSelf {
			chatID, _ := strconv.ParseInt(evt.Chat.User, 10, 64)
			c.applyWAReadSelf(chatID, evt.MessageIDs, evt.Timestamp)
		}
	case *events.Connected:
		c.e2eeReady.Set()
		c.emit(StatusEvent{Component: "encrypted", Connected: true})
	case *events.Disconnected:
		c.e2eeReady.Clear()
		c.emit(StatusEvent{Component: "encrypted", Err: errors.New("disconnected, reconnecting")})
	case *events.CATRefreshError:
		c.emit(StatusEvent{Component: "encrypted", Err: evt.Error})
	case events.PermanentDisconnect:
		c.e2eeReady.Clear()
		if _, ok := evt.(*events.LoggedOut); ok {
			c.forgetDevice()
		}
		c.emit(StatusEvent{Component: "encrypted", Err: fmt.Errorf("permanently disconnected: %s", evt.PermanentDisconnectDescription())})
	}
	return true
}

func (c *Client) handleWAReaction(info waTypes.MessageInfo, rm *waConsumerApplication.ConsumerApplication_ReactionMessage) {
	if rm == nil {
		return
	}
	targetID := rm.GetKey().GetID()
	if targetID == "" {
		return
	}
	chatID, _ := strconv.ParseInt(info.Chat.User, 10, 64)
	if chatID == 0 && rm.GetKey().GetRemoteJID() != "" {
		if jid, err := waTypes.ParseJID(rm.GetKey().GetRemoteJID()); err == nil {
			chatID, _ = strconv.ParseInt(jid.User, 10, 64)
		}
	}
	senderID, _ := strconv.ParseInt(info.Sender.User, 10, 64)
	if info.IsFromMe && c.me.FBID > 0 {
		senderID = c.me.FBID
	}
	ts := info.Timestamp
	if ts.IsZero() && rm.GetSenderTimestampMS() > 0 {
		ts = time.UnixMilli(rm.GetSenderTimestampMS())
	}
	if ts.IsZero() {
		ts = time.Now()
	}
	c.mu.Lock()
	senderName := c.nameLocked(senderID)
	c.mu.Unlock()
	c.emit(ReactionEvent{
		ChatID:     chatID,
		MessageID:  targetID,
		SenderID:   senderID,
		SenderName: senderName,
		FromMe:     info.IsFromMe || (c.me.FBID > 0 && senderID == c.me.FBID),
		Emoji:      displayReaction(rm.GetText()),
		Time:       ts,
	})
}

func (c *Client) emitEncrypted(info waTypes.MessageInfo, text, body string, att []Media) {
	c.emitEncryptedWithLinks(info, text, body, att, nil)
}

func (c *Client) emitEncryptedWithLinks(info waTypes.MessageInfo, text, body string, att []Media, links []LinkPreview) {
	chatID, _ := strconv.ParseInt(info.Chat.User, 10, 64)
	senderID, _ := strconv.ParseInt(info.Sender.User, 10, 64)
	m := Message{
		ID:        info.ID,
		ChatID:    chatID,
		SenderID:  senderID,
		FromMe:    info.IsFromMe,
		Text:      text,
		Body:      body,
		Media:     att,
		Links:     links,
		Time:      info.Timestamp,
		Encrypted: true,
	}
	if m.FromMe {
		m.SenderID = c.me.FBID
	}
	c.mu.Lock()
	m.SenderName = c.nameLocked(m.SenderID)
	ch := c.chats[chatID]
	if ch == nil && chatID != 0 {
		tt := table.ENCRYPTED_OVER_WA_ONE_TO_ONE
		if info.Chat.Server == waTypes.GroupServer {
			tt = table.ENCRYPTED_OVER_WA_GROUP
		}
		c.upsertChatLocked(threadUpdate{key: chatID, threadType: tt})
		ch = c.chats[chatID]
	}
	if ch != nil {
		tsMs := m.Time.UnixMilli()
		if !m.Time.Before(ch.LastActivity) {
			ch.LastActivity = m.Time
			if tsMs > ch.lastActMs {
				ch.lastActMs = tsMs
			}
			ch.Snippet = text
		}
		if m.FromMe {
			if tsMs > ch.lastReadMs {
				ch.lastReadMs = tsMs
			}
			ch.Unread = false
			ch.UnreadCount = 0
			delete(c.unreadE2EE, chatID)
		} else if tsMs > ch.lastReadMs {
			ch.Unread = true
			ch.UnreadCount++
			c.trackUnreadE2EELocked(chatID, m.ID, m.SenderID)
		}
	}
	c.mu.Unlock()
	c.emit(MessageEvent{Message: m})
}

const webStanzaIDPlatformBits = 0x1f << 17

func makeWAMessageID(otid int64) string {
	return strconv.FormatInt(otid&^webStanzaIDPlatformBits, 10)
}

func chatJID(chat Chat) waTypes.JID {
	server := waTypes.MessengerServer
	if chat.threadType == table.ENCRYPTED_OVER_WA_GROUP || (chat.threadType == 0 && chat.Group) {
		server = waTypes.GroupServer
	}
	return waTypes.NewJID(strconv.FormatInt(chat.ID, 10), server)
}

// Send sends a text message to chat. Encrypted chats are encrypted on this
// machine before sending. Requires Connect (with encryption for encrypted
// chats).
func (c *Client) Send(ctx context.Context, chat Chat, text string) (Message, error) {
	if text == "" {
		return Message{}, errors.New("message is empty")
	}
	if !chat.Encrypted {
		return c.sendPlain(ctx, chat, text)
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
	meta := &waMsgApplication.MessageApplication_Metadata{}
	cli := c.e2eeClient()
	if cli == nil {
		return Message{}, errors.New("encrypted chats aren't connected yet")
	}
	resp, err := cli.SendFBMessage(ctx, jid, msg, meta, whatsmeow.SendRequestExtra{ID: id})
	if err != nil {
		return Message{}, fmt.Errorf("sending encrypted message: %w", err)
	}
	c.uploadSentMessageToHistory(ctx, jid, id, msg, meta)
	ts := resp.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	m := Message{ID: id, ChatID: chat.ID, SenderID: c.me.FBID, SenderName: c.me.Name, FromMe: true, Text: text, Body: text, Time: ts, Encrypted: true}
	c.recordOutgoing(chat, m)
	return m, nil
}
