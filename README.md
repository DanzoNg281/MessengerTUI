# messenger-tui

A terminal client for your personal Facebook Messenger chats, written in Go.

**Status:** step 4. Full-screen chat app with live messages, inline photos and voice messages, in plain and end-to-end encrypted chats.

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

Run `messenger-tui` with no arguments for the full-screen app (after `login`).

```
┌ Chats ─────────────┬ Book club  group ───────────────────────┐
│ ▾ Recent (10)      │ ──────────── Today ────────────          │
│ ▶ 🔒 Alex        2 │ Alex  09:12                              │
│      Book club     │   see you at 7?                          │
│ ▾ Family (3)       │ You  09:14                               │
│ ▾ People (25)      │   yes 👍                                 │
│ ▾ Groups (8)       ├──────────────────────────────────────────┤
│                    │ Type a message…                          │
└ ● Messenger ● Encrypted ──────────────────────── ? help q quit ┘
```

| Key | Action |
| --- | --- |
| Tab / Shift+Tab | switch between chat list, messages, compose box |
| j/k or ↑/↓, PgUp/PgDn | move / scroll (scrolling to the top loads older messages) |
| Enter | open chat and start typing; in the compose box: send |
| Alt+Enter (or Shift+Enter) | new line in the compose box |
| Space | open chat but stay in the list |
| Enter on a category, h/l | collapse/expand categories |
| / | filter chats by name (accents optional, "tuan" finds "Tuấn") |
| Ctrl+N | load more (older) chats |
| [ / ] (messages pane) | select previous / next photo or voice message |
| Enter or o | view the selected photo full size, or play the voice message |
| p or Space | play / stop the selected voice message |
| O | open the selected attachment in your default app |
| Ctrl+F | send a photo (type a path, Tab completes); or type `/attach <path>` |
| Ctrl+R | record a voice message; Enter sends, Esc discards |
| Esc | leave the compose box / clear the filter / close the photo |
| ? | help |
| q / Ctrl+C | quit (q only when not typing) |

Custom sidebar categories go in `~/.config/messenger-tui/config.toml`
(a commented example is created on first run):

```toml
recent_count = 10

[[category]]
name = "Family"
chats = ["Mom", "100001234567890"]   # chat names or IDs from `messenger-tui chats`
```

### Photos and voice messages

Photos and stickers are drawn inline. messenger-tui asks the terminal what
it supports at startup: the kitty graphics protocol (kitty, Konsole, WezTerm,
Ghostty), sixel (foot, VS Code with images enabled, Windows Terminal), or
colored half-block characters everywhere else (including inside tmux).
Check it with `messenger-tui imgtest some-photo.jpg`, and force a method with
`MESSENGER_TUI_IMAGES=kitty|sixel|blocks|off` if detection picks wrong.

Voice messages play through mpv, ffplay, or pw-play/paplay (converted with
ffmpeg). Recording uses pw-record, parecord or arecord, and clips are sent as
AAC (`audio/mp4`), the format Messenger's apps use. ffmpeg is required for
recording.

Downloaded attachments are cached in `~/.cache/messenger-tui/media` (0700)
and only fetched when they scroll into view. `logout` clears the cache.

The same features are available as commands, handy for scripts and testing:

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

Set `MESSENGER_TUI_DEBUG=1` to see library logs (on stderr for commands, in `debug.log` for the full-screen app).

## Roadmap

1. Browser sign-in with saved session
2. Chats, history, live messages and sending, including end-to-end encrypted chats
3. Bubble Tea TUI: categorized chat sidebar, message pane, compose box ← you are here
4. Polish: unread markers, notifications, config, single-binary install
