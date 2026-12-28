package meta

import (
	"errors"
	"time"

	"go.mau.fi/mautrix-meta/pkg/messagix/table"
)

// Chat is one Messenger conversation (a "thread").
type Chat struct {
	ID           int64
	Name         string
	Group        bool
	Encrypted    bool // end-to-end encrypted (Messenger's default for personal chats)
	Snippet      string
	LastActivity time.Time
	Unread       bool
	UnreadCount  int // unread message count when known (0 when read or when only Unread is known)

	threadType table.ThreadType
	lastActMs  int64
	lastReadMs int64
}

// Reaction is one participant's emoji reaction on a message.
type Reaction struct {
	Emoji      string
	SenderID   int64
	SenderName string
	FromMe     bool
	Time       time.Time
}

// LinkPreview describes a shared Facebook post, reel, video, or external link.
type LinkPreview struct {
	URL        string // clean http(s) URL (with Facebook /l.php redirects unwrapped)
	Title      string // headline or post title
	Subtitle   string // secondary text, caption snippet, or description
	Author     string // Facebook page, group, or author name
	Source     string // site domain or platform label
	Kind       string // short label e.g. "Facebook post", "Facebook reel", "Shared link"
	MediaIndex int    // index into Message.Media for the preview thumbnail, or -1 if none
}

// ReplyPreview describes the message that a Message replies to.
type ReplyPreview struct {
	MessageID  string
	SenderID   int64
	SenderName string
	FromMe     bool
	Text       string // short snippet or placeholder like "[photo]"
}

// Message is a text-first view of a message. Media and other content types
// are shown as a short bracketed placeholder such as "[photo]".
type Message struct {
	ID         string
	ChatID     int64
	SenderID   int64
	SenderName string
	FromMe     bool
	Edited     bool
	Unsent     bool
	Text       string // display text including placeholders like "[photo]"
	Time       time.Time
	Encrypted  bool
	// Body is the user's own text without attachment placeholders.
	Body string
	// Media lists photos, stickers, voice clips and other attachments.
	Media []Media
	// Reactions lists emoji reactions currently on this message.
	Reactions []Reaction
	// Links lists shared link or native Facebook post previews.
	Links []LinkPreview
	// ReplyTo describes the quoted message when this message is a reply.
	ReplyTo *ReplyPreview
}

// HistoryPage is one page of older messages, oldest first.
type HistoryPage struct {
	Messages []Message
	// Cursor fetches the next (older) page. Empty when HasMore is false.
	Cursor  string
	HasMore bool
	// Note explains a partial result, e.g. encrypted history that needs the
	// backup PIN.
	Note string
}

// Event is something that happened after Connect. Read them from Events().
type Event interface{ isEvent() }

// MessageEvent is a new incoming or outgoing message.
type MessageEvent struct{ Message Message }

// StatusEvent reports connection changes. Component is "messenger" (the
// plain socket) or "encrypted" (the end-to-end encrypted socket).
type StatusEvent struct {
	Component string
	Connected bool
	Err       error
}

// TypingEvent reports that someone started or stopped typing.
type TypingEvent struct {
	ChatID   int64
	SenderID int64
	Name     string
	Typing   bool
}

// ReadEvent reports that a chat was marked read here or on another device.
type ReadEvent struct {
	ChatID int64
	ReadAt time.Time
}

// ChatsEvent reports that chat list metadata changed (for example encrypted
// chats arrived after Connect, or a thread's snippet or unread state updated).
type ChatsEvent struct{}

// ReactionEvent reports a reaction added, changed, or removed on a message.
// An empty Emoji means the sender removed their reaction.
type ReactionEvent struct {
	ChatID     int64
	MessageID  string
	SenderID   int64
	SenderName string
	FromMe     bool
	Emoji      string
	Time       time.Time
}

func (TypingEvent) isEvent()   {}
func (MessageEvent) isEvent()  {}
func (StatusEvent) isEvent()   {}
func (ReadEvent) isEvent()     {}
func (ChatsEvent) isEvent()    {}
func (ReactionEvent) isEvent() {}

// Me is the signed-in user.
type Me struct {
	Name string
	FBID int64
}

var (
	// ErrSessionExpired means Facebook no longer accepts the saved cookies.
	ErrSessionExpired = errors.New("session expired or was logged out; run `messenger-tui login`")
	// ErrNeedHistoryPIN means older encrypted messages need the Messenger
	// backup PIN to be restored once.
	ErrNeedHistoryPIN = errors.New("older encrypted messages need your Messenger backup PIN; run `messenger-tui restore-history`")
	// ErrNoHistoryBackup means the account has no encrypted history backup.
	ErrNoHistoryBackup = errors.New("this account has no Messenger encrypted history backup")
)
