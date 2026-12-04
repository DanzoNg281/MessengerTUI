# messenger-tui

A terminal client for your personal Facebook Messenger chats, written in Go.

**Status:** step 2 of 4. Chats, history, live messages and sending work from the command line, including end-to-end encrypted chats. The full-screen TUI is next.

> **Warning:** Meta has no official API for personal Messenger chats. This app
> uses the unofficial, reverse-engineered protocol from
> [mautrix-meta](https://github.com/mautrix/meta) (`messagix`). That can break
> Meta's terms of service, Meta may flag, checkpoint or lock your account, and
> it can stop working whenever Meta changes things. Use it at your own risk.

## Build

Needs Go 1.26+ and a C compiler (the encryption key store uses SQLite through cgo).

```sh
go build -o messenger-tui ./cmd/messenger-tui
```

## Use

```sh
./messenger-tui login                    # Chrome window opens, sign in to Facebook (2FA works)
./messenger-tui whoami                   # your name and how many chats loaded
./messenger-tui chats                    # recent chats; 🔒 = end-to-end encrypted, 👥 = group
./messenger-tui chats --more 3           # also load 3 pages of older chats
./messenger-tui history "Book club"      # recent messages; prints a command for older pages
./messenger-tui watch                    # stream incoming messages (plain + encrypted), Ctrl-C to stop
./messenger-tui send "Alex" hello        # send a text message
./messenger-tui restore-history          # unlock older encrypted messages with your backup PIN
./messenger-tui logout                   # delete session, keys and browser profile
```

A `<chat>` is the numeric ID from `chats` or any unique part of the chat's name.

### End-to-end encrypted chats

Messenger encrypts personal chats by default. The first `watch` or `send` to an
encrypted chat registers messenger-tui as a new device on your account (your
phone may show a "new device" notice). Its encryption keys live only on this
computer in `e2ee.db`. New encrypted messages arrive live and are decrypted
locally, and messages you send are encrypted locally.

Older encrypted messages are stored in Messenger's encrypted backup. Run
`restore-history` once and enter your 6-digit Messenger PIN to unlock them.
The PIN is used once and never saved or logged. Messenger only allows a few
wrong attempts, so type it carefully.

### Files

All under your user config dir (e.g. `~/.config/messenger-tui/`, folder 0700):

- `session.json`: Facebook session cookies (0600). Treat it like a password.
- `e2ee.db`: encryption keys for this device (0600)
- `state.json`: device ID and the encrypted-history enrollment keys (0600)
- `browser-profile/`: the dedicated Chrome profile used for sign-in

`logout` deletes all of them. messenger-tui may still be listed as a device in
Messenger's settings, and you can remove it there.

Set `MESSENGER_TUI_DEBUG=1` to see library logs on stderr.

## Roadmap

1. Browser sign-in with saved session
2. Chats, history, live messages and sending, including end-to-end encrypted chats ← you are here
3. Bubble Tea TUI: categorized chat sidebar, message pane, compose box
4. Polish: unread markers, notifications, config, single-binary install
