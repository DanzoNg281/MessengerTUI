package meta

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	waTypes "go.mau.fi/whatsmeow/types"

	"go.mau.fi/mautrix-meta/pkg/messagix/socket"
)

const maxTrackedUnreadE2EE = 100

type pendingReceipt struct {
	id       string
	senderID int64
}

func (c *Client) plainConnected() bool {
	if c.markReadPlain != nil {
		return c.plainReady != nil && c.plainReady.IsSet()
	}
	return c.mx != nil && c.plainReady != nil && c.plainReady.IsSet()
}

func (c *Client) e2eeConnected() bool {
	if c.markReadE2EE != nil {
		return c.e2eeReady != nil && c.e2eeReady.IsSet()
	}
	c.e2eeMu.Lock()
	cli := c.e2ee
	c.e2eeMu.Unlock()
	return cli != nil && c.e2eeReady != nil && c.e2eeReady.IsSet()
}

func (c *Client) sendPlainMarkRead(ctx context.Context, threadID, watermarkMs, syncGroup int64) error {
	if c.markReadPlain != nil {
		return c.markReadPlain(ctx, threadID, watermarkMs, syncGroup)
	}
	_, err := c.mx.ExecuteTasks(ctx, &socket.ThreadMarkReadTask{
		ThreadId:            threadID,
		LastReadWatermarkTs: watermarkMs,
		SyncGroup:           syncGroup,
	})
	return err
}

func (c *Client) sendE2EEMarkRead(ctx context.Context, ids []string, ts time.Time, chat, sender waTypes.JID) error {
	if c.markReadE2EE != nil {
		return c.markReadE2EE(ctx, ids, ts, chat, sender)
	}
	c.e2eeMu.Lock()
	cli := c.e2ee
	c.e2eeMu.Unlock()
	if cli == nil {
		return nil
	}
	return cli.MarkRead(ctx, ids, ts, chat, sender)
}

func (c *Client) trackUnreadE2EELocked(chatID int64, msgID string, senderID int64) {
	if chatID == 0 || msgID == "" || senderID == c.me.FBID {
		return
	}
	if c.unreadE2EE == nil {
		c.unreadE2EE = map[int64][]pendingReceipt{}
	}
	list := c.unreadE2EE[chatID]
	for _, p := range list {
		if p.id == msgID {
			return
		}
	}
	list = append(list, pendingReceipt{id: msgID, senderID: senderID})
	if len(list) > maxTrackedUnreadE2EE {
		list = list[len(list)-maxTrackedUnreadE2EE:]
	}
	c.unreadE2EE[chatID] = list
}

func (c *Client) removeUnreadE2EELocked(chatID int64, ids []string) {
	list := c.unreadE2EE[chatID]
	if len(list) == 0 || len(ids) == 0 {
		return
	}
	kept := list[:0]
	for _, p := range list {
		if !slices.Contains(ids, p.id) {
			kept = append(kept, p)
		}
	}
	if len(kept) == 0 {
		delete(c.unreadE2EE, chatID)
	} else {
		c.unreadE2EE[chatID] = kept
	}
}

func (c *Client) applyReadWatermarkLocked(chatID, watermarkMs int64) (ReadEvent, bool) {
	if chatID == 0 || watermarkMs <= 0 {
		return ReadEvent{}, false
	}
	ch := c.chats[chatID]
	if ch == nil {
		return ReadEvent{}, false
	}
	wasUnread := ch.Unread || ch.UnreadCount > 0
	if watermarkMs > ch.lastReadMs {
		ch.lastReadMs = watermarkMs
	}
	if ch.lastActMs > 0 && ch.lastReadMs >= ch.lastActMs {
		ch.Unread = false
		ch.UnreadCount = 0
		delete(c.unreadE2EE, chatID)
		if wasUnread {
			return ReadEvent{ChatID: chatID, ReadAt: time.UnixMilli(ch.lastReadMs)}, true
		}
	}
	return ReadEvent{}, false
}

func (c *Client) applyWAReadSelf(chatID int64, msgIDs []string, readAt time.Time) {
	if chatID == 0 {
		return
	}
	c.mu.Lock()
	c.removeUnreadE2EELocked(chatID, msgIDs)
	var evt ReadEvent
	var emit bool
	if ch := c.chats[chatID]; ch != nil {
		readMs := readAt.UnixMilli()
		if readMs > 0 && readMs%1000 == 0 {
			readMs += 999
		}
		if readMs > ch.lastReadMs {
			ch.lastReadMs = readMs
		}
		wasUnread := ch.Unread || ch.UnreadCount > 0
		if ch.lastActMs == 0 || ch.lastReadMs >= ch.lastActMs {
			ch.Unread = false
			ch.UnreadCount = 0
			delete(c.unreadE2EE, chatID)
			if wasUnread {
				evt = ReadEvent{ChatID: chatID, ReadAt: readAt}
				emit = true
			}
		} else if len(msgIDs) > 0 && ch.UnreadCount > 0 {
			ch.UnreadCount = max(0, ch.UnreadCount-len(msgIDs))
		}
	}
	c.mu.Unlock()
	if emit {
		c.emit(evt)
	}
}

// recordOutgoing updates local chat metadata after a message is sent so
// Chats() reflects the new snippet, timestamp and read state immediately.
func (c *Client) recordOutgoing(chat Chat, m Message) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := c.chats[chat.ID]
	if ch == nil {
		return
	}
	tsMs := m.Time.UnixMilli()
	if !m.Time.Before(ch.LastActivity) {
		ch.LastActivity = m.Time
	}
	if tsMs > ch.lastActMs {
		ch.lastActMs = tsMs
	}
	if m.Text != "" {
		ch.Snippet = m.Text
	}
	if tsMs > ch.lastReadMs {
		ch.lastReadMs = tsMs
	}
	if ch.lastActMs > ch.lastReadMs {
		ch.lastReadMs = ch.lastActMs
	}
	ch.Unread = false
	ch.UnreadCount = 0
	delete(c.unreadE2EE, chat.ID)
}

// MarkRead sends a read receipt for chat when it has unread activity and the
// relevant transport is connected, then clears local unread state and emits a
// ReadEvent. Calling it on an already-read chat or before Connect is a safe
// no-op.
func (c *Client) MarkRead(ctx context.Context, chat Chat) error {
	if chat.ID == 0 {
		return nil
	}
	c.mu.Lock()
	ch := c.chats[chat.ID]
	openKey := c.openThreadOf[chat.ID]
	pending := slices.Clone(c.unreadE2EE[chat.ID])

	target := chat
	var hasUnread bool
	var wasUnread bool
	var watermarkMs int64
	var prevReadMs int64
	var snapUnread int
	if ch != nil {
		target = *ch
		prevReadMs = ch.lastReadMs
		snapUnread = ch.UnreadCount
		wasUnread = ch.Unread || ch.UnreadCount > 0 || (ch.lastActMs > 0 && ch.lastReadMs < ch.lastActMs)
		hasUnread = wasUnread || len(pending) > 0
		watermarkMs = max(ch.lastActMs, ch.LastActivity.UnixMilli(), chat.LastActivity.UnixMilli())
	} else {
		wasUnread = chat.Unread || chat.UnreadCount > 0
		hasUnread = wasUnread || len(pending) > 0
		watermarkMs = chat.LastActivity.UnixMilli()
	}
	c.mu.Unlock()

	if !hasUnread {
		return nil
	}
	if target.Encrypted && watermarkMs > 0 && watermarkMs%1000 == 0 {
		// WhatsApp timestamps are second-precision while Messenger's sync
		// group 95 activity timestamps carry milliseconds.
		watermarkMs += 999
	}

	var sentIDs []string
	sentAny := false

	if !target.Encrypted {
		if watermarkMs <= 0 || !c.plainConnected() {
			return nil
		}
		if err := c.sendPlainMarkRead(ctx, target.ID, watermarkMs, 1); err != nil {
			return fmt.Errorf("marking chat read: %w", err)
		}
		sentAny = true
	} else {
		if openKey != 0 && watermarkMs > prevReadMs && c.plainConnected() {
			if err := c.sendPlainMarkRead(ctx, openKey, watermarkMs, 95); err != nil {
				return fmt.Errorf("marking encrypted chat read: %w", err)
			}
			sentAny = true
		}
		if len(pending) > 0 && c.e2eeConnected() {
			jid := chatJID(target)
			readAt := time.Now()
			if watermarkMs > 0 {
				if wm := time.UnixMilli(watermarkMs); wm.After(readAt) {
					readAt = wm
				}
			}
			if !target.Group {
				ids := make([]string, len(pending))
				for i, p := range pending {
					ids[i] = p.id
				}
				if err := c.sendE2EEMarkRead(ctx, ids, readAt, jid, waTypes.JID{}); err != nil {
					return fmt.Errorf("sending encrypted read receipt: %w", err)
				}
				sentIDs = ids
				sentAny = true
			} else {
				var senderOrder []int64
				bySender := map[int64][]string{}
				for _, p := range pending {
					if _, exists := bySender[p.senderID]; !exists {
						senderOrder = append(senderOrder, p.senderID)
					}
					bySender[p.senderID] = append(bySender[p.senderID], p.id)
				}
				for _, senderID := range senderOrder {
					ids := bySender[senderID]
					var senderJID waTypes.JID
					if senderID != 0 {
						senderJID = waTypes.NewJID(strconv.FormatInt(senderID, 10), waTypes.MessengerServer)
					}
					if err := c.sendE2EEMarkRead(ctx, ids, readAt, jid, senderJID); err != nil {
						return fmt.Errorf("sending encrypted group read receipt: %w", err)
					}
					sentIDs = append(sentIDs, ids...)
					sentAny = true
				}
			}
		}
	}

	if !sentAny {
		return nil
	}

	readAt := time.Now()
	if watermarkMs > 0 {
		readAt = time.UnixMilli(watermarkMs)
	}
	emitRead := wasUnread
	c.mu.Lock()
	c.removeUnreadE2EELocked(target.ID, sentIDs)
	if ch := c.chats[target.ID]; ch != nil {
		if watermarkMs > ch.lastReadMs {
			ch.lastReadMs = watermarkMs
		}
		if ch.lastActMs == 0 || ch.lastActMs <= ch.lastReadMs {
			ch.Unread = false
			ch.UnreadCount = 0
		} else {
			emitRead = false
			if ch.UnreadCount > 0 {
				ch.UnreadCount = max(1, ch.UnreadCount-max(snapUnread, len(sentIDs)))
			}
		}
	}
	c.mu.Unlock()
	if emitRead {
		c.emit(ReadEvent{ChatID: target.ID, ReadAt: readAt})
	}
	return nil
}
