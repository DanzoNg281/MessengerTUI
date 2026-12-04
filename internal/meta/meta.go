// Package meta is a thin wrapper around mautrix-meta's messagix client for
// Facebook Messenger. It is the only package that imports messagix, so the
// TUI never depends on the unofficial protocol directly. Later steps add
// live events (Connect + event handler), history paging, E2EE and sending
// here.
package meta

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/rs/zerolog"
	"go.mau.fi/mautrix-meta/pkg/messagix"
	"go.mau.fi/mautrix-meta/pkg/messagix/cookies"
	"go.mau.fi/mautrix-meta/pkg/messagix/httpclient"
	"go.mau.fi/mautrix-meta/pkg/messagix/table"
	"go.mau.fi/mautrix-meta/pkg/messagix/types"

	"github.com/truong/messenger-tui/internal/session"
)

// ErrSessionExpired means Facebook no longer accepts the saved cookies.
var ErrSessionExpired = errors.New("session expired or was logged out; run `messenger-tui login`")

// Client wraps one signed-in Messenger account.
type Client struct {
	mx *messagix.Client
}

// Me is the signed-in user.
type Me struct {
	Name string
	FBID int64
}

// Thread is a minimal view of a chat from the initial sync.
type Thread struct {
	Key         int64
	Name        string
	Snippet     string
	LastActMs   int64
	IsEncrypted bool
}

// New builds a client from a saved session. It does not touch the network.
func New(s *session.Session) *Client {
	vals := make(map[cookies.MetaCookieName]string, len(s.Cookies))
	for k, v := range s.Cookies {
		vals[cookies.MetaCookieName(k)] = v
	}
	c := &cookies.Cookies{Platform: types.Facebook}
	c.UpdateValues(vals)
	return &Client{mx: messagix.NewClient(c, logger(), &messagix.Config{})}
}

func logger() zerolog.Logger {
	if os.Getenv("MESSENGER_TUI_DEBUG") != "" {
		return zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr}).With().Timestamp().Logger()
	}
	return zerolog.New(io.Discard)
}

// Load fetches the Messenger inbox page and returns the current user and the
// threads in the initial sync.
func (c *Client) Load(ctx context.Context) (Me, []Thread, error) {
	user, tbl, err := c.mx.LoadMessagesPage(ctx)
	if err != nil {
		switch {
		case errors.Is(err, httpclient.ErrTokenInvalidated):
			return Me{}, nil, ErrSessionExpired
		case errors.Is(err, httpclient.ErrChallengeRequired), errors.Is(err, httpclient.ErrCheckpointRequired):
			return Me{}, nil, fmt.Errorf("facebook wants you to confirm it's you: open facebook.com in a browser, clear the check, then run `messenger-tui login` again (%w)", err)
		case errors.Is(err, httpclient.ErrConsentRequired):
			return Me{}, nil, fmt.Errorf("facebook needs you to accept something on facebook.com first, then run `messenger-tui login` again (%w)", err)
		case errors.Is(err, httpclient.ErrAccountSuspended):
			return Me{}, nil, fmt.Errorf("facebook reports this account as suspended (%w)", err)
		case errors.Is(err, httpclient.ErrRateLimited):
			return Me{}, nil, fmt.Errorf("facebook is rate limiting this account, try again later (%w)", err)
		}
		return Me{}, nil, fmt.Errorf("loading Messenger: %w", err)
	}
	me := Me{Name: user.GetName(), FBID: user.GetFBID()}
	if me.FBID != c.mx.GetCookies().GetUserID() {
		return me, nil, errors.New("signed-in account does not match the saved session; run `messenger-tui login`")
	}
	return me, threads(tbl), nil
}

func threads(tbl *table.LSTable) []Thread {
	if tbl == nil {
		return nil
	}
	out := make([]Thread, 0, len(tbl.LSDeleteThenInsertThread))
	for _, t := range tbl.LSDeleteThenInsertThread {
		out = append(out, Thread{
			Key:       t.ThreadKey,
			Name:      t.ThreadName,
			Snippet:   t.Snippet,
			LastActMs: t.LastActivityTimestampMs,
		})
	}
	return out
}
