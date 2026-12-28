// Package meta is a thin wrapper around mautrix-meta's messagix client for
// personal Facebook Messenger chats, including end-to-end encrypted ones.
// It is the only package that imports messagix or whatsmeow, so the TUI only
// sees the plain types in model.go.
package meta

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	zlog "github.com/rs/zerolog/log"
	"go.mau.fi/util/exsync"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	waTypes "go.mau.fi/whatsmeow/types"

	"go.mau.fi/mautrix-meta/pkg/messagix"
	"go.mau.fi/mautrix-meta/pkg/messagix/cookies"
	"go.mau.fi/mautrix-meta/pkg/messagix/httpclient"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"
	"go.mau.fi/mautrix-meta/pkg/messagix/types"

	"github.com/truong/messenger-tui/internal/session"
)

// ConnectTimeout bounds how long Connect waits for each socket.
var ConnectTimeout = 45 * time.Second

// Options configures a Client.
type Options struct {
	// Status receives short human-readable progress lines. Optional.
	Status func(string)
	// LogOutput receives library logs when MESSENGER_TUI_DEBUG is set.
	// Defaults to stderr; the TUI points it at a file.
	LogOutput io.Writer
}

// Client is one signed-in Messenger account.
type Client struct {
	paths  session.Paths
	opts   Options
	log    zerolog.Logger
	mx     *messagix.Client
	me     Me
	events chan Event

	mu             sync.Mutex
	chats          map[int64]*Chat
	contacts       map[int64]string
	participants   map[int64][]int64
	openThreadOf   map[int64]int64 // encrypted chat ID -> its Messenger ("open") thread key
	encryptedOf    map[int64]int64 // Messenger thread key -> encrypted chat ID
	initialUpserts map[int64]*table.UpsertMessages
	collectors     map[int64]chan *table.UpsertMessages
	unreadE2EE     map[int64][]pendingReceipt

	plainReady *exsync.Event

	e2eeMu    sync.Mutex
	e2ee      *whatsmeow.Client
	store     *sqlstore.Container
	device    *store.Device
	state     *State
	e2eeReady *exsync.Event

	// Optional transport hooks used by unit tests (nil in production).
	markReadPlain      func(ctx context.Context, threadID, watermarkMs, syncGroup int64) error
	markReadE2EE       func(ctx context.Context, ids []string, ts time.Time, chat, sender waTypes.JID) error
	sendMediaPlainHook func(ctx context.Context, chat Chat, data []byte, att Media) (string, error)
	sendMediaE2EEHook  func(ctx context.Context, chat Chat, data []byte, att Media, sourcePath string) (string, time.Time, []byte, error)
	reactPlainHook     func(ctx context.Context, threadKey int64, msgID, emoji string) error
	reactE2EEHook      func(ctx context.Context, jid waTypes.JID, key *waCommon.MessageKey, emoji string) error
	sendReplyPlainHook func(ctx context.Context, chat Chat, text string, target Message) (Message, error)
	sendReplyE2EEHook  func(ctx context.Context, chat Chat, text string, target Message) (Message, error)
	receiverFetchHook  func(ctx context.Context, receiverFetchID string) (url, mime string, err error)
}

// Open loads the Messenger inbox with the saved session. It fetches the
// current user, the most recent chats and their latest messages, but does not
// open a live connection; call Connect for that.
func Open(ctx context.Context, sess *session.Session, paths session.Paths, opts Options) (*Client, error) {
	log := logger(opts.LogOutput)
	// messagix's table decoder logs through the global zerolog logger.
	zlog.Logger = log

	vals := make(map[cookies.MetaCookieName]string, len(sess.Cookies))
	for k, v := range sess.Cookies {
		vals[cookies.MetaCookieName(k)] = v
	}
	ck := &cookies.Cookies{Platform: types.Facebook}
	ck.UpdateValues(vals)

	c := &Client{
		paths:          paths,
		opts:           opts,
		log:            log,
		mx:             messagix.NewClient(ck, log.With().Str("component", "messagix").Logger(), &messagix.Config{}),
		events:         make(chan Event, 256),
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
	user, tbl, err := c.mx.LoadMessagesPage(ctx)
	if err != nil {
		return nil, mapLoadError(err)
	}
	c.me = Me{Name: user.GetName(), FBID: user.GetFBID()}
	if c.me.FBID != ck.GetUserID() {
		return nil, errors.New("signed-in account does not match the saved session; run `messenger-tui login`")
	}
	c.applyTable(tbl, true)
	return c, nil
}

func logger(out io.Writer) zerolog.Logger {
	if os.Getenv("MESSENGER_TUI_DEBUG") != "" {
		if out == nil {
			out = os.Stderr
		}
		return zerolog.New(zerolog.ConsoleWriter{Out: out, NoColor: out != os.Stderr}).With().Timestamp().Logger()
	}
	return zerolog.New(io.Discard)
}

func mapLoadError(err error) error {
	switch {
	case errors.Is(err, httpclient.ErrTokenInvalidated):
		return ErrSessionExpired
	case errors.Is(err, httpclient.ErrChallengeRequired), errors.Is(err, httpclient.ErrCheckpointRequired):
		return fmt.Errorf("facebook wants you to confirm it's you: open facebook.com in a browser, clear the check, then run `messenger-tui login` again (%w)", err)
	case errors.Is(err, httpclient.ErrConsentRequired):
		return fmt.Errorf("facebook needs you to accept something on facebook.com first, then run `messenger-tui login` again (%w)", err)
	case errors.Is(err, httpclient.ErrAccountSuspended):
		return fmt.Errorf("facebook reports this account as suspended (%w)", err)
	case errors.Is(err, httpclient.ErrRateLimited):
		return fmt.Errorf("facebook is rate limiting this account, try again later (%w)", err)
	}
	return fmt.Errorf("loading Messenger: %w", err)
}

func (c *Client) status(msg string) {
	if c.opts.Status != nil {
		c.opts.Status(msg)
	}
}

func (c *Client) emit(e Event) {
	select {
	case c.events <- e:
	default: // nobody is listening fast enough; drop rather than block the socket
	}
}

// Me returns the signed-in user.
func (c *Client) Me() Me { return c.me }

// Events streams new messages and connection changes after Connect.
func (c *Client) Events() <-chan Event { return c.events }

// Connect opens the live Messenger socket and, when withEncryption is true,
// the end-to-end encrypted socket too. The first encrypted connect registers
// messenger-tui as a new device on the account.
func (c *Client) Connect(ctx context.Context, withEncryption bool) error {
	c.mx.SetEventHandler(c.handleMetaEvent)
	if err := c.mx.Connect(ctx); err != nil {
		return fmt.Errorf("connecting to Messenger: %w", err)
	}
	if err := c.plainReady.WaitTimeoutCtx(ctx, ConnectTimeout); err != nil {
		return fmt.Errorf("connecting to Messenger: %w", err)
	}
	if withEncryption {
		if err := c.connectE2EE(ctx); err != nil {
			return fmt.Errorf("connecting to encrypted chats: %w", err)
		}
	}
	return nil
}

// ConnectEncryption opens the end-to-end encrypted socket after Connect.
// Keeping it separate lets a UI use plain chats while this is still in
// progress or if it fails.
func (c *Client) ConnectEncryption(ctx context.Context) error {
	if err := c.connectE2EE(ctx); err != nil {
		return fmt.Errorf("connecting to encrypted chats: %w", err)
	}
	return nil
}

// Close disconnects both sockets and closes the key store.
func (c *Client) Close() {
	c.e2eeMu.Lock()
	if c.e2ee != nil {
		c.e2ee.Disconnect()
	}
	if c.store != nil {
		_ = c.store.Close()
	}
	c.e2eeMu.Unlock()
	c.mx.Disconnect()
}

func (c *Client) handleMetaEvent(ctx context.Context, rawEvt any) {
	switch evt := rawEvt.(type) {
	case *table.LSTable:
		c.applyTable(evt, false)
	case *messagix.ConnectedEvent, *messagix.ReconnectedEvent:
		c.plainReady.Set()
		c.emit(StatusEvent{Component: "messenger", Connected: true})
	case *messagix.TransientDisconnectEvent:
		c.plainReady.Clear()
		c.emit(StatusEvent{Component: "messenger", Err: evt.Err})
	case *messagix.PermanentErrorEvent:
		c.plainReady.Clear()
		c.emit(StatusEvent{Component: "messenger", Err: fmt.Errorf("permanently disconnected: %w", evt.Err)})
	}
}

// applyTable folds a Lightspeed table (initial inbox load or a live update)
// into the chat/contact state and routes messages.
func (c *Client) applyTable(tbl *table.LSTable, initial bool) {
	if tbl == nil {
		return
	}
	upserts, inserts := tbl.WrapMessages()
	c.log.Debug().
		Bool("initial", initial).
		Int("dti_threads", len(tbl.LSDeleteThenInsertThread)).
		Int("uoi_threads", len(tbl.LSUpdateOrInsertThread)).
		Int("verify_threads", len(tbl.LSVerifyThreadExists)).
		Int("hybrid", len(tbl.LSVerifyHybridThreadExists)).
		Int("contacts", len(tbl.LSVerifyContactRowExists)+len(tbl.LSDeleteThenInsertContact)).
		Int("inserts", len(inserts)).
		Int("upserts", len(upserts)).
		Msg("Applying table")

	c.mu.Lock()
	for _, ct := range tbl.LSVerifyContactRowExists {
		if ct.Name != "" {
			c.contacts[ct.ContactId] = ct.Name
		}
	}
	for _, ct := range tbl.LSDeleteThenInsertContact {
		if ct.Name != "" {
			c.contacts[ct.Id] = ct.Name
		}
	}
	// Encrypted chats are described by "hybrid" rows: the thread metadata
	// uses a Messenger thread key, which maps to the encrypted chat's ID.
	chatsChanged := false
	serverCountSet := map[int64]bool{}
	for _, h := range tbl.LSVerifyHybridThreadExists {
		c.linkOpenThreadLocked(h.ThreadKey, h.ThreadJID)
		key := h.ThreadJID
		if key == 0 {
			key = c.chatKeyLocked(h.ThreadKey)
		}
		tt := h.ThreadType
		if tt == 0 {
			if h.IsGroupThread {
				tt = table.ENCRYPTED_OVER_WA_GROUP
			} else {
				tt = table.ENCRYPTED_OVER_WA_ONE_TO_ONE
			}
		}
		c.upsertChatLocked(threadUpdate{
			key:        key,
			threadType: tt,
			lastActMs:  h.LastActivityTimestampMS,
			readMs:     h.LastReadWatermarkTimestampMS,
		})
		chatsChanged = true
	}
	for _, h := range tbl.LSUpdateThreadAuthorityAndMappingWithOTIDFromJID {
		c.linkOpenThreadLocked(h.ThreadKey, h.ThreadJID)
	}
	for _, t := range tbl.LSDeleteThenInsertThread {
		key := c.chatKeyLocked(t.ThreadKey)
		c.upsertChatLocked(threadUpdate{
			key:            key,
			threadType:     t.ThreadType,
			name:           t.ThreadName,
			snippet:        t.Snippet,
			lastActMs:      t.LastActivityTimestampMs,
			readMs:         t.LastReadWatermarkTimestampMs,
			hasUnreadCount: true,
			unreadCount:    int(t.UnreadMessageCount),
		})
		if t.UnreadMessageCount > 0 {
			serverCountSet[key] = true
		}
		chatsChanged = true
	}
	for _, t := range tbl.LSUpdateOrInsertThread {
		c.upsertChatLocked(threadUpdate{
			key:        c.chatKeyLocked(t.ThreadKey),
			threadType: t.ThreadType,
			name:       t.ThreadName,
			snippet:    t.Snippet,
			lastActMs:  t.LastActivityTimestampMs,
			readMs:     t.LastReadWatermarkTimestampMs,
		})
		chatsChanged = true
	}
	for _, s := range tbl.LSUpdateThreadSnippet {
		if ch := c.chats[c.chatKeyLocked(s.ThreadKey)]; ch != nil {
			ch.Snippet = s.Snippet
			chatsChanged = true
		}
	}
	for _, p := range tbl.LSAddParticipantIdToGroupThread {
		key := c.chatKeyLocked(p.ThreadKey)
		if !slices.Contains(c.participants[key], p.ContactId) {
			c.participants[key] = append(c.participants[key], p.ContactId)
		}
	}

	var reads []ReadEvent
	for _, r := range tbl.LSMarkThreadRead {
		if evt, ok := c.applyReadWatermarkLocked(c.chatKeyLocked(r.ThreadKey), r.LastReadWatermarkTimestampMs); ok && !initial {
			reads = append(reads, evt)
			chatsChanged = true
		}
	}
	for _, r := range tbl.LSMarkThreadReadV2 {
		if evt, ok := c.applyReadWatermarkLocked(c.chatKeyLocked(r.ThreadKey), r.LastReadWatermarkTimestampMs); ok && !initial {
			reads = append(reads, evt)
			chatsChanged = true
		}
	}
	for _, r := range tbl.LSUpdateReadReceipt {
		if r.ContactId == c.me.FBID {
			if evt, ok := c.applyReadWatermarkLocked(c.chatKeyLocked(r.ThreadKey), r.ReadWatermarkTimestampMs); ok && !initial {
				reads = append(reads, evt)
				chatsChanged = true
			}
		}
	}

	var deliver []func()
	for key, um := range upserts {
		if ch := c.chats[c.chatKeyLocked(key)]; ch != nil && ch.Unread && ch.UnreadCount == 0 && um != nil && len(um.Messages) > 0 {
			n := 0
			for _, wm := range um.Messages {
				if wm.SenderId != c.me.FBID && wm.TimestampMs > ch.lastReadMs {
					n++
				}
			}
			if n > 0 {
				ch.UnreadCount = n
			}
		}
		if initial {
			c.initialUpserts[key] = um
		} else if ch, ok := c.collectors[key]; ok {
			delete(c.collectors, key)
			deliver = append(deliver, func() { ch <- um })
		}
	}
	for _, rng := range tbl.LSUpdateExistingMessageRange {
		if ch, ok := c.collectors[rng.ThreadKey]; ok {
			delete(c.collectors, rng.ThreadKey)
			empty := &table.UpsertMessages{Range: &table.LSInsertNewMessageRange{ThreadKey: rng.ThreadKey}}
			deliver = append(deliver, func() { ch <- empty })
		}
	}
	var typing []TypingEvent
	for _, t := range tbl.LSUpdateTypingIndicator {
		if t.SenderId != c.me.FBID {
			typing = append(typing, TypingEvent{ChatID: c.chatKeyLocked(t.ThreadKey), SenderID: t.SenderId, Name: c.nameLocked(t.SenderId), Typing: t.IsTyping})
		}
	}
	var live []Message
	if !initial {
		for _, wm := range inserts {
			m := c.plainMessageLocked(wm)
			if ch := c.chats[m.ChatID]; ch != nil {
				tsMs := m.Time.UnixMilli()
				if !m.Time.Before(ch.LastActivity) {
					ch.LastActivity = m.Time
					if tsMs > ch.lastActMs {
						ch.lastActMs = tsMs
					}
					ch.Snippet = m.Text
				}
				if m.FromMe {
					if tsMs > ch.lastReadMs {
						ch.lastReadMs = tsMs
					}
					ch.Unread = false
					ch.UnreadCount = 0
				} else if tsMs > ch.lastReadMs {
					ch.Unread = true
					if !serverCountSet[m.ChatID] {
						ch.UnreadCount++
					}
				}
			}
			live = append(live, m)
		}
	}
	var reactions []ReactionEvent
	for _, r := range tbl.LSUpsertReaction {
		if r.MessageId == "" {
			continue
		}
		c.upsertInitialReactionLocked(r)
		if !initial {
			ts := time.Now()
			if r.TimestampMs > 0 {
				ts = time.UnixMilli(r.TimestampMs)
			}
			reactions = append(reactions, ReactionEvent{
				ChatID:     c.chatKeyLocked(r.ThreadKey),
				MessageID:  r.MessageId,
				SenderID:   r.ActorId,
				SenderName: c.nameLocked(r.ActorId),
				FromMe:     r.ActorId == c.me.FBID,
				Emoji:      displayReaction(r.Reaction),
				Time:       ts,
			})
		}
	}
	for _, r := range tbl.LSDeleteReaction {
		if r.MessageId == "" {
			continue
		}
		c.deleteInitialReactionLocked(r.ThreadKey, r.MessageId, r.ActorId)
		if !initial {
			reactions = append(reactions, ReactionEvent{
				ChatID:     c.chatKeyLocked(r.ThreadKey),
				MessageID:  r.MessageId,
				SenderID:   r.ActorId,
				SenderName: c.nameLocked(r.ActorId),
				FromMe:     r.ActorId == c.me.FBID,
				Emoji:      "",
				Time:       time.Now(),
			})
		}
	}
	var changes []ChangeEvent
	if !initial {
		for _, e := range tbl.LSEditMessage {
			changes = append(changes, ChangeEvent{MessageID: e.MessageID, Text: e.Text})
		}
		for _, d := range tbl.LSDeleteMessage {
			changes = append(changes, ChangeEvent{ChatID: c.chatKeyLocked(d.ThreadKey), MessageID: d.MessageId, Unsend: true})
		}
	}
	c.mu.Unlock()

	for _, d := range deliver {
		d()
	}
	for _, m := range live {
		c.emit(MessageEvent{Message: m})
	}
	for _, change := range changes {
		c.emit(change)
	}
	for _, rx := range reactions {
		c.emit(rx)
	}
	for _, t := range typing {
		c.emit(t)
	}
	for _, r := range reads {
		c.emit(r)
	}
	if !initial && chatsChanged && len(live) == 0 && len(reads) == 0 && len(reactions) == 0 {
		c.emit(ChatsEvent{})
	}
}

func (c *Client) upsertInitialReactionLocked(r *table.LSUpsertReaction) {
	um := c.initialUpserts[r.ThreadKey]
	if um == nil {
		return
	}
	for _, wm := range um.Messages {
		if wm.MessageId != r.MessageId {
			continue
		}
		replaced := false
		for i, cur := range wm.Reactions {
			if cur.ActorId == r.ActorId {
				wm.Reactions[i] = r
				replaced = true
				break
			}
		}
		if !replaced {
			wm.Reactions = append(wm.Reactions, r)
		}
		return
	}
}

func (c *Client) deleteInitialReactionLocked(threadKey int64, msgID string, actorID int64) {
	um := c.initialUpserts[threadKey]
	if um == nil {
		return
	}
	for _, wm := range um.Messages {
		if wm.MessageId != msgID {
			continue
		}
		wm.Reactions = slices.DeleteFunc(wm.Reactions, func(r *table.LSUpsertReaction) bool {
			return r.ActorId == actorID
		})
		return
	}
}

type threadUpdate struct {
	key            int64
	threadType     table.ThreadType
	name           string
	snippet        string
	lastActMs      int64
	readMs         int64
	hasUnreadCount bool
	unreadCount    int
}

func (c *Client) upsertChatLocked(u threadUpdate) {
	if u.key == 0 {
		return
	}
	ch := c.chats[u.key]
	if ch == nil {
		ch = &Chat{ID: u.key}
		c.chats[u.key] = ch
	}
	if u.threadType != 0 {
		ch.threadType = u.threadType
	}
	ch.Group = !ch.threadType.IsOneToOne()
	ch.Encrypted = ch.threadType.IsWhatsApp()
	if u.name != "" {
		ch.Name = u.name
	}
	if u.snippet != "" {
		ch.Snippet = u.snippet
	}
	if u.lastActMs > ch.lastActMs {
		ch.lastActMs = u.lastActMs
		ch.LastActivity = time.UnixMilli(u.lastActMs)
	}
	if u.readMs > ch.lastReadMs {
		ch.lastReadMs = u.readMs
	}
	if ch.lastActMs > 0 && ch.lastReadMs >= ch.lastActMs {
		ch.Unread = false
		ch.UnreadCount = 0
		delete(c.unreadE2EE, u.key)
		return
	}
	if u.hasUnreadCount && u.unreadCount > 0 {
		ch.Unread = true
		ch.UnreadCount = u.unreadCount
		return
	}
	if ch.lastActMs > 0 && ch.lastReadMs < ch.lastActMs {
		ch.Unread = true
	}
}

func (c *Client) linkOpenThreadLocked(openKey, encryptedKey int64) {
	if openKey == 0 || encryptedKey == 0 || openKey == encryptedKey {
		return
	}
	c.openThreadOf[encryptedKey] = openKey
	c.encryptedOf[openKey] = encryptedKey
	if ps := c.participants[openKey]; len(ps) > 0 {
		for _, p := range ps {
			if !slices.Contains(c.participants[encryptedKey], p) {
				c.participants[encryptedKey] = append(c.participants[encryptedKey], p)
			}
		}
		delete(c.participants, openKey)
	}
	// Fold anything already recorded under the Messenger key into the chat.
	if old := c.chats[openKey]; old != nil {
		delete(c.chats, openKey)
		dst := c.chats[encryptedKey]
		if dst == nil {
			old.ID = encryptedKey
			c.chats[encryptedKey] = old
			return
		}
		if dst.Name == "" && old.Name != "" {
			dst.Name = old.Name
		}
		if dst.threadType == 0 && old.threadType != 0 {
			dst.threadType = old.threadType
			dst.Group = !dst.threadType.IsOneToOne()
			dst.Encrypted = dst.threadType.IsWhatsApp()
		}
		if old.lastActMs > dst.lastActMs {
			dst.lastActMs = old.lastActMs
			dst.LastActivity = old.LastActivity
			if old.Snippet != "" {
				dst.Snippet = old.Snippet
			}
		} else if dst.Snippet == "" && old.Snippet != "" {
			dst.Snippet = old.Snippet
		}
		if old.lastReadMs > dst.lastReadMs {
			dst.lastReadMs = old.lastReadMs
		}
		if dst.lastActMs > 0 && dst.lastReadMs >= dst.lastActMs {
			dst.Unread = false
			dst.UnreadCount = 0
		} else {
			if old.UnreadCount > dst.UnreadCount {
				dst.UnreadCount = old.UnreadCount
			}
			if dst.UnreadCount > 0 || (dst.lastActMs > 0 && dst.lastReadMs < dst.lastActMs) {
				dst.Unread = true
			}
		}
	}
}

// chatKeyLocked maps a Messenger thread key to the chat ID we show, which
// differs for chats that moved to end-to-end encryption.
func (c *Client) chatKeyLocked(threadKey int64) int64 {
	if k, ok := c.encryptedOf[threadKey]; ok {
		return k
	}
	return threadKey
}

func (c *Client) nameLocked(id int64) string {
	if id == c.me.FBID {
		return c.me.Name
	}
	if n := c.contacts[id]; n != "" {
		return n
	}
	return strconv.FormatInt(id, 10)
}

func (c *Client) chatNameLocked(ch *Chat) string {
	if ch.Name != "" {
		return ch.Name
	}
	if !ch.Group {
		return c.nameLocked(ch.ID)
	}
	var names []string
	for _, p := range c.participants[ch.ID] {
		if p != c.me.FBID {
			names = append(names, c.nameLocked(p))
		}
	}
	if len(names) == 0 {
		return "Group " + strconv.FormatInt(ch.ID, 10)
	}
	if len(names) > 3 {
		names = append(names[:3], fmt.Sprintf("+%d", len(names)-3))
	}
	return strings.Join(names, ", ")
}

// Chats returns known chats, most recently active first.
func (c *Client) Chats() []Chat {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Chat, 0, len(c.chats))
	for _, ch := range c.chats {
		if isFolder(ch.threadType) {
			continue
		}
		cp := *ch
		cp.Name = c.chatNameLocked(ch)
		out = append(out, cp)
	}
	slices.SortFunc(out, func(a, b Chat) int { return b.LastActivity.Compare(a.LastActivity) })
	return out
}

func isFolder(tt table.ThreadType) bool {
	return tt == table.FOLDER || tt == table.COMMUNITY_FOLDER || tt == table.COMMUNITY_CHANNEL_CATEGORY
}

// LoadMoreChats asks Messenger for older chats, one page per call for both
// plain and encrypted chats. It returns false when there is nothing more.
// Requires Connect.
func (c *Client) LoadMoreChats(ctx context.Context) (bool, error) {
	more := false
	for _, group := range []int64{1, 95} {
		if c.mx.GetSyncGroupKeyStore(group) == nil {
			// The chat-list ranges (95 = encrypted chats) arrive a moment
			// after the socket connects.
			wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := c.mx.WaitForInitialThreadRange(wctx, group)
			cancel()
			if err != nil {
				c.log.Debug().Err(err).Int64("sync_group", group).Msg("Initial thread range didn't arrive")
			}
		}
		ks := c.mx.GetSyncGroupKeyStore(group)
		if ks == nil || !ks.HasMoreBefore {
			continue
		}
		gen := c.mx.ThreadRangeGeneration(group)
		_, tbl, err := c.mx.FetchMoreThreads(ctx, group)
		if err != nil {
			return more, err
		}
		if tbl == nil {
			continue
		}
		c.applyTable(tbl, false)
		wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		_ = c.mx.WaitForThreadRange(wctx, group, gen)
		cancel()
		more = true
	}
	return more, nil
}

// ResolveChat finds a chat by numeric ID or by a case-insensitive part of
// its name.
func (c *Client) ResolveChat(query string) (Chat, error) {
	chats := c.Chats()
	if id, err := strconv.ParseInt(query, 10, 64); err == nil {
		for _, ch := range chats {
			if ch.ID == id {
				return ch, nil
			}
		}
		return Chat{}, fmt.Errorf("no chat with ID %d in the loaded list (try `messenger-tui chats --more 3`)", id)
	}
	q := strings.ToLower(query)
	var hits []Chat
	for _, ch := range chats {
		name := strings.ToLower(ch.Name)
		if name == q {
			return ch, nil
		}
		if strings.Contains(name, q) {
			hits = append(hits, ch)
		}
	}
	switch len(hits) {
	case 0:
		return Chat{}, fmt.Errorf("no chat matches %q (see `messenger-tui chats`)", query)
	case 1:
		return hits[0], nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%q matches %d chats, use the ID instead:", query, len(hits))
	for _, h := range hits {
		fmt.Fprintf(&b, "\n  %d  %s", h.ID, h.Name)
	}
	return Chat{}, errors.New(b.String())
}
