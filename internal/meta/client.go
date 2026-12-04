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
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"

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

	plainReady *exsync.Event

	e2eeMu    sync.Mutex
	e2ee      *whatsmeow.Client
	store     *sqlstore.Container
	device    *store.Device
	state     *State
	e2eeReady *exsync.Event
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
	for _, h := range tbl.LSVerifyHybridThreadExists {
		c.linkOpenThreadLocked(h.ThreadKey, h.ThreadJID)
	}
	for _, h := range tbl.LSUpdateThreadAuthorityAndMappingWithOTIDFromJID {
		c.linkOpenThreadLocked(h.ThreadKey, h.ThreadJID)
	}
	for _, t := range tbl.LSDeleteThenInsertThread {
		c.upsertChatLocked(c.chatKeyLocked(t.ThreadKey), t.ThreadType, t.ThreadName, t.Snippet, t.LastActivityTimestampMs, t.LastReadWatermarkTimestampMs)
	}
	for _, t := range tbl.LSUpdateOrInsertThread {
		c.upsertChatLocked(c.chatKeyLocked(t.ThreadKey), t.ThreadType, t.ThreadName, t.Snippet, t.LastActivityTimestampMs, t.LastReadWatermarkTimestampMs)
	}
	for _, s := range tbl.LSUpdateThreadSnippet {
		if ch := c.chats[c.chatKeyLocked(s.ThreadKey)]; ch != nil {
			ch.Snippet = s.Snippet
		}
	}
	for _, p := range tbl.LSAddParticipantIdToGroupThread {
		key := c.chatKeyLocked(p.ThreadKey)
		if !slices.Contains(c.participants[key], p.ContactId) {
			c.participants[key] = append(c.participants[key], p.ContactId)
		}
	}

	var deliver []func()
	for key, um := range upserts {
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
			if ch := c.chats[m.ChatID]; ch != nil && m.Time.After(ch.LastActivity) {
				ch.LastActivity = m.Time
				ch.Snippet = m.Text
				ch.Unread = !m.FromMe
			}
			live = append(live, m)
		}
	}
	c.mu.Unlock()

	for _, d := range deliver {
		d()
	}
	for _, m := range live {
		c.emit(MessageEvent{Message: m})
	}
	for _, t := range typing {
		c.emit(t)
	}
}

func (c *Client) upsertChatLocked(key int64, tt table.ThreadType, name, snippet string, lastActMs, readMs int64) {
	if key == 0 {
		return
	}
	ch := c.chats[key]
	if ch == nil {
		ch = &Chat{ID: key}
		c.chats[key] = ch
	}
	if tt != 0 {
		ch.threadType = tt
	}
	ch.Group = !ch.threadType.IsOneToOne()
	ch.Encrypted = ch.threadType.IsWhatsApp()
	if name != "" {
		ch.Name = name
	}
	if snippet != "" {
		ch.Snippet = snippet
	}
	if lastActMs > 0 {
		ch.LastActivity = time.UnixMilli(lastActMs)
		ch.Unread = readMs < lastActMs
	}
}

func (c *Client) linkOpenThreadLocked(openKey, encryptedKey int64) {
	if openKey == 0 || encryptedKey == 0 || openKey == encryptedKey {
		return
	}
	c.openThreadOf[encryptedKey] = openKey
	c.encryptedOf[openKey] = encryptedKey
	// Fold anything already recorded under the Messenger key into the chat.
	if old := c.chats[openKey]; old != nil {
		delete(c.chats, openKey)
		if c.chats[encryptedKey] == nil {
			old.ID = encryptedKey
			c.chats[encryptedKey] = old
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
