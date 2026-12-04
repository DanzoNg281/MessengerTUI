# messenger-tui

A terminal client for your personal Facebook Messenger chats, written in Go.

**Status:** step 1 of 4, browser sign-in. Loading chats is next.

> **Warning:** Meta has no official API for personal Messenger chats. This app
> uses the unofficial, reverse-engineered protocol from
> [mautrix-meta](https://github.com/mautrix/meta) (`messagix`). That can break
> Meta's terms of service, Meta may flag, checkpoint or lock your account, and
> it can stop working whenever Meta changes things. Use it at your own risk.

## Sign in

```sh
go build -o messenger-tui ./cmd/messenger-tui
./messenger-tui login     # opens a Chrome window, sign in to Facebook (2FA works)
./messenger-tui whoami    # shows your name and how many chats the first sync returned
./messenger-tui logout    # deletes the saved session and the sign-in browser profile
```

`login` starts a visible Google Chrome/Chromium window with its own profile
(it does not touch your normal browser profile) at facebook.com. Sign in as
usual. When the session cookies appear, the window closes by itself and the
cookies are saved. Nothing is printed except status messages.

Files (under your user config dir, e.g. `~/.config/messenger-tui/`):

- `session.json`: Facebook session cookies, owner-only permissions (0600)
- `browser-profile/`: the dedicated Chrome profile used for sign-in

Treat `session.json` like a password: anyone with it can use your account.

Set `MESSENGER_TUI_DEBUG=1` to see library logs on stderr.

## Roadmap

1. Browser sign-in with saved session ← you are here
2. Load chats, history and live messages (including end-to-end encrypted chats)
3. Bubble Tea TUI: categorized chat sidebar, message pane, sending
4. Polish: unread markers, notifications, config, single-binary install
