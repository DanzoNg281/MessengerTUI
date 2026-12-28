package meta

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.mau.fi/mautrix-meta/pkg/messagix/methods"
	"go.mau.fi/mautrix-meta/pkg/messagix/socket"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"
)

// HistoryTimeout bounds how long we wait for Messenger to return a page.
var HistoryTimeout = 20 * time.Second

func (c *Client) plainMessageLocked(wm *table.WrappedMessage) Message {
	m := Message{
		ID:       wm.MessageId,
		ChatID:   c.chatKeyLocked(wm.ThreadKey),
		SenderID: wm.SenderId,
		FromMe:   wm.SenderId == c.me.FBID,
		Edited:   wm.EditCount > 0 && !wm.IsUnsent,
		Text:     wm.Text,
		Time:     time.UnixMilli(wm.TimestampMs),
	}
	m.SenderName = c.nameLocked(m.SenderID)
	var extra []string
	if len(wm.Stickers) > 0 {
		extra = append(extra, "[sticker]")
	}
	for _, a := range wm.BlobAttachments {
		extra = append(extra, attachmentLabel(a.AttachmentType))
	}
	for _, a := range wm.Attachments {
		extra = append(extra, attachmentLabel(a.AttachmentType))
	}
	m.Body = wm.Text
	if !wm.IsUnsent {
		m.Media = plainMediaOf(wm)
		m.Reactions = c.plainReactionsLocked(wm.Reactions)
		links, xmaExtra := plainXMAsOf(wm, &m.Media)
		m.Links = links
		m.ReplyTo = c.plainReplyOfLocked(wm)
		extra = append(extra, xmaExtra...)
	}
	if !wm.IsUnsent && wm.Text == "" && len(m.Media) == 0 && isThumbsUpStickerID(wm.StickerId) {
		m.Text = "👍"
		m.Body = "👍"
	} else if wm.IsUnsent {
		m.Unsent = true
		m.Text = "[message unsent]"
		m.Body = m.Text
	} else if len(m.Links) > 0 {
		text := formatLinksSummary(m.Body, m.Links)
		if len(extra) > 0 {
			text = strings.TrimSpace(text + " " + strings.Join(extra, " "))
		}
		m.Text = text
	} else if len(extra) > 0 {
		m.Text = strings.TrimSpace(m.Text + " " + strings.Join(extra, " "))
	}
	if m.Text == "" {
		m.Text = "[unsupported message]"
	}
	return m
}

func isThumbsUpStickerID(id int64) bool {
	switch id {
	case 369239263222822, 369239343222814, 369239383222810:
		return true
	}
	return false
}

func (c *Client) plainReactionsLocked(raw []*table.LSUpsertReaction) []Reaction {
	if len(raw) == 0 {
		return nil
	}
	latest := make(map[int64]*table.LSUpsertReaction, len(raw))
	for _, r := range raw {
		if r == nil {
			continue
		}
		prev, ok := latest[r.ActorId]
		if !ok || r.TimestampMs > prev.TimestampMs || (r.TimestampMs == prev.TimestampMs && r.Reaction == "") {
			latest[r.ActorId] = r
		}
	}
	out := make([]Reaction, 0, len(latest))
	for actorID, r := range latest {
		emoji := displayReaction(r.Reaction)
		if emoji == "" {
			continue
		}
		out = append(out, Reaction{
			Emoji:      emoji,
			SenderID:   actorID,
			SenderName: c.nameLocked(actorID),
			FromMe:     actorID == c.me.FBID,
			Time:       time.UnixMilli(r.TimestampMs),
		})
	}
	if len(out) == 0 {
		return nil
	}
	sortReactions(out)
	return out
}

func attachmentLabel(t table.AttachmentType) string {
	switch t {
	case table.AttachmentTypeImage, table.AttachmentTypeEphemeralImage:
		return "[photo]"
	case table.AttachmentTypeVideo, table.AttachmentTypeEphemeralVideo:
		return "[video]"
	case table.AttachmentTypeAudio:
		return "[voice message]"
	case table.AttachmentTypeAnimatedImage:
		return "[GIF]"
	case table.AttachmentTypeSticker:
		return "[sticker]"
	}
	return "[attachment]"
}

// cursor formats:
//
//	p:<threadKey>:<timestampMs>:<messageID>   plain Messenger history
//	e:<timestampMs>                            encrypted (backup) history
func plainCursor(thread, ts int64, msgID string) string {
	return fmt.Sprintf("p:%d:%d:%s", thread, ts, msgID)
}

func parsePlainCursor(s string) (thread, ts int64, msgID string, err error) {
	parts := strings.SplitN(s, ":", 4)
	if len(parts) != 4 || parts[0] != "p" {
		return 0, 0, "", fmt.Errorf("invalid history cursor %q", s)
	}
	thread, err = strconv.ParseInt(parts[1], 10, 64)
	if err == nil && parts[2] != "" {
		ts, err = strconv.ParseInt(parts[2], 10, 64)
	}
	return thread, ts, parts[3], err
}

// History returns older messages for chat. Pass an empty cursor for the
// latest page, then HistoryPage.Cursor for each older page. Requires Connect.
func (c *Client) History(ctx context.Context, chat Chat, cursor string, limit int) (HistoryPage, error) {
	if limit <= 0 {
		limit = 20
	}
	if strings.HasPrefix(cursor, "p:") {
		thread, ts, id, err := parsePlainCursor(cursor)
		if err != nil {
			return HistoryPage{}, err
		}
		return c.plainHistory(ctx, thread, ts, id, false, limit)
	}
	if !chat.Encrypted {
		return c.plainHistory(ctx, chat.ID, 0, "", true, limit)
	}
	return c.encryptedHistory(ctx, chat, cursor, limit)
}

// plainHistory gathers up to about limit messages, making at most three
// requests so a short first page (Messenger often returns only a few) is
// topped up without hammering the server.
func (c *Client) plainHistory(ctx context.Context, thread, beforeTS int64, beforeID string, latest bool, limit int) (HistoryPage, error) {
	page, err := c.plainHistoryOnce(ctx, thread, beforeTS, beforeID, latest)
	for i := 0; err == nil && i < 2 && page.HasMore && len(page.Messages) < limit; i++ {
		_, ts, id, perr := parsePlainCursor(page.Cursor)
		if perr != nil {
			break
		}
		older, oerr := c.plainHistoryOnce(ctx, thread, ts, id, false)
		if oerr != nil {
			break
		}
		older.Messages = append(older.Messages, page.Messages...)
		page.Messages, page.Cursor, page.HasMore = older.Messages, older.Cursor, older.HasMore
	}
	return page, err
}

func (c *Client) plainHistoryOnce(ctx context.Context, thread, beforeTS int64, beforeID string, latest bool) (HistoryPage, error) {
	c.mu.Lock()
	initial := c.initialUpserts[thread]
	c.mu.Unlock()
	if latest && initial != nil && len(initial.Messages) > 0 {
		return c.pageFromUpsert(thread, initial, ""), nil
	}
	if err := c.plainReady.WaitTimeoutCtx(ctx, ConnectTimeout); err != nil {
		return HistoryPage{}, fmt.Errorf("not connected to Messenger: %w", err)
	}

	ch := make(chan *table.UpsertMessages, 1)
	c.mu.Lock()
	c.collectors[thread] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.collectors[thread] == ch {
			delete(c.collectors, thread)
		}
		c.mu.Unlock()
	}()

	var task socket.Task
	if latest || beforeID == "" {
		task = &socket.CreateThreadTask{ThreadFBID: thread, SyncGroup: 1}
	} else {
		task = &socket.FetchMessagesTask{
			ThreadKey:            thread,
			Direction:            0,
			ReferenceTimestampMs: beforeTS,
			ReferenceMessageId:   beforeID,
			SyncGroup:            1,
			Cursor:               c.mx.GetCursor(1),
		}
	}
	resp, err := c.mx.ExecuteTasks(ctx, task)
	if err != nil {
		return HistoryPage{}, fmt.Errorf("requesting history: %w", err)
	}
	if resp != nil {
		upserts, _ := resp.WrapMessages()
		if um := upserts[thread]; um != nil {
			c.applyTable(resp, false) // pick up contact names in the response
			return c.pageFromUpsert(thread, um, beforeID), nil
		}
	}
	select {
	case um := <-ch:
		return c.pageFromUpsert(thread, um, beforeID), nil
	case <-time.After(HistoryTimeout):
		return HistoryPage{}, fmt.Errorf("messenger didn't return history within %s", HistoryTimeout)
	case <-ctx.Done():
		return HistoryPage{}, ctx.Err()
	}
}

func (c *Client) pageFromUpsert(thread int64, um *table.UpsertMessages, skipID string) HistoryPage {
	c.mu.Lock()
	page := HistoryPage{Messages: make([]Message, 0, len(um.Messages))}
	for _, wm := range um.Messages {
		if wm.MessageId == skipID {
			continue
		}
		page.Messages = append(page.Messages, c.plainMessageLocked(wm))
	}
	c.mu.Unlock()
	slices.SortFunc(page.Messages, func(a, b Message) int { return a.Time.Compare(b.Time) })
	if r := um.Range; r != nil && r.HasMoreBefore && r.MinMessageId != "" {
		page.HasMore = true
		page.Cursor = plainCursor(thread, r.MinTimestampMs, r.MinMessageId)
	}
	return page
}

var linkRe = regexp.MustCompile(`(?i)\bhttps?://|\bwww\.`)

func (c *Client) sendPlainWithReply(ctx context.Context, chat Chat, text string, target Message) (Message, error) {
	if err := c.plainReady.WaitTimeoutCtx(ctx, ConnectTimeout); err != nil {
		return Message{}, fmt.Errorf("not connected to Messenger: %w", err)
	}
	if err := c.mx.WaitUntilCanSendMessages(ctx, 15*time.Second); err != nil {
		return Message{}, fmt.Errorf("messenger isn't ready to send yet: %w", err)
	}
	otid := methods.GenerateEpochID()
	task := &socket.SendMessageTask{
		ThreadId:         chat.ID,
		Otid:             otid,
		Source:           table.MESSENGER_INBOX_IN_THREAD,
		InitiatingSource: table.FACEBOOK_INBOX,
		SendType:         table.TEXT,
		SyncGroup:        1,
		Text:             text,
		ReplyMetaData:    buildPlainReplyMeta(target),
	}
	if linkRe.MatchString(text) {
		task.TextHasLinks = 1
	}
	resp, err := c.mx.ExecuteTasks(ctx, task)
	if err != nil {
		return Message{}, fmt.Errorf("sending: %w", err)
	}
	m := Message{
		ChatID:     chat.ID,
		SenderID:   c.me.FBID,
		SenderName: c.me.Name,
		FromMe:     true,
		Text:       text,
		Body:       text,
		Time:       time.Now(),
		ReplyTo:    replyPreviewFromMessage(target, c.me.FBID),
	}
	otidStr := strconv.FormatInt(otid, 10)
	if resp != nil {
		for _, r := range resp.LSReplaceOptimsiticMessage {
			if r.OfflineThreadingId == otidStr {
				m.ID = r.MessageId
			}
		}
	}
	c.recordOutgoing(chat, m)
	return m, nil
}
