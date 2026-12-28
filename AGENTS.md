# messenger-tui: notes for coding agents

A terminal client for Truong's **personal Facebook Messenger** chats, written in Go.
It's a Bubble Tea TUI on top of the unofficial `mautrix-meta` library and handles
both plain and end-to-end encrypted chats.

## Owner and working rules

- Personal project for Truong's own use, on their Linux machine: KDE Plasma (Wayland),
  **Konsole**, Go 1.27+, Google Chrome. Audio tools: ffplay/ffmpeg, pw-play/pw-record
  (no mpv). No clipboard tool (wl-copy/xclip) is installed.
- **Local git only** (branch `main`, no remote). Never add remotes, push, or create
  repos unless asked. Truong pushes to GitHub themself.
- **Never send messages** on the account while testing. Read-only commands (`whoami`,
  `chats`, `history`, `watch` briefly, opening the TUI) are fine. Don't run live `login`,
  `setup`, or `restore-history` (they need the user's browser, 2FA and PIN).
- Don't record audio or play voice messages aloud unless asked.
- No rapid polling loops against Meta, because that risks getting the account flagged.
- Never print or commit cookie values, tokens, the PIN, or the user's Facebook ID.
  Avoid copying private chat content into notes, commits or reports.
- Writing style Truong likes: plain prose, no semicolons joining clauses.

## History and decisions

- 2026-12-04: started as a Microsoft Teams TUI (MSAL Go, browser OAuth). Later that day
  Truong switched to Messenger personal chats ("replace it"). The Teams code isn't here.
- Uses the unofficial, reverse-engineered **mautrix-meta** (`go.mau.fi/mautrix-meta`,
  `pkg/messagix`) for personal chats. Accepted risk: it breaks Meta's terms, the account
  could be checked or locked, and it can break when Meta changes things.
  The library is **AGPL-3.0**, so if this is ever distributed it must be AGPL too.
- Requirements Truong stressed: encrypted chats must work, sending is part of v1, and
  1:1 and group chats are grouped into categories like Messenger/Teams web.

## Layout

```
install.sh           turnkey source installer (--prefix, --no-setup, --uninstall)
LICENSE              GNU Affero General Public License v3.0 (AGPL-3.0)
README.md            friend-facing install, onboarding, security, and usage guide
cmd/messenger-tui/   CLI entry point, guided setup wizard, and subcommands (no args = full-screen TUI)
internal/session/    browser sign-in (chromedp) and session.json storage
internal/meta/       the ONLY package importing messagix/whatsmeow: chats, history,
                     live events, sending (text, image, GIF, voice, video, file), E2EE,
                     read receipts, media download/upload, typing events, and 1:1 E2EE
                     sent-message history backup
internal/giphy/      live GIPHY search, trending, keyless oEmbed resolution, preview/GIF/anim cache
internal/media/      cache dir, audio play/record via system tools, WAV/waveform, AAC convert,
                     video probing, poster extraction, raw RGB24 frame streaming, and video playback
internal/termimg/    terminal graphics: kitty (static + RGB24), sixel, half-blocks, GIF decoder, detection
internal/vnime/      in-process Vietnamese Telex and VNI input engine with English auto-restore
internal/tui/        Bubble Tea UI (model/view, themes, icons, palette, picker, GIF search, video player, config)
```

Keep all messagix/whatsmeow usage inside `internal/meta`. The TUI uses only its types
(`Chat`, `Message`, `Media`, `Event`).

## Commands

```sh
./install.sh [--prefix DIR] [--no-setup] [--uninstall]
go build -o messenger-tui ./cmd/messenger-tui
go vet ./... && go test ./...
./messenger-tui                      # full-screen app (prompts for first-time setup if not signed in)
./messenger-tui setup [--relogin]    # guided browser login, 6-digit E2EE PIN unlock, and optional GIPHY key
./messenger-tui login | whoami | chats [--more N] | history <chat> [--limit N] [--before CURSOR]
./messenger-tui watch | send <chat> <text> | restore-history | imgtest <image> | logout
```

Environment variables: `MESSENGER_TUI_IMAGES=kitty|sixel|blocks|off`,
`MESSENGER_TUI_DEBUG=1` (logs go to `~/.config/messenger-tui/debug.log` in the TUI),
`MESSENGER_TUI_BROWSER` (Chrome path), `GIPHY_API_KEY` (overrides `giphy_api_key`), `NO_COLOR`.

To check the TUI visually, run it in tmux and grab the screen with `capture-pane -p`
at a few sizes (80×24, 130×40). tmux only shows half-block images.

## Files on disk

- `~/.config/messenger-tui/` (0700): `session.json` (cookies c_user/xs/datr, 0600),
  `e2ee.db` (whatsmeow keys, 0600), `state.json` (device ID + history enrollment, 0600),
  `config.toml`, `browser-profile/`, `debug.log`.
- `~/.cache/messenger-tui/media` (0700): downloaded attachments. `logout` clears it.
- `config.toml` keys: `theme` ("messenger", "light", "dracula"), `recent_count`,
  `giphy_api_key` (optional free key from `developers.giphy.com`),
  `video_player` ("terminal" default, or "ffplay"),
  `vietnamese_input` ("off" default, "telex", or "vni"),
  and `[[category]]` with `name` and `chats` (names or IDs). A commented example is
  created on first run. Ctrl+Space t writes `theme`, Ctrl+Space p writes `video_player`,
  and Ctrl+Space l writes `vietnamese_input`.

## Steps done (one commit each)

1. Browser login: chromedp opens a visible Chrome with its own profile and saves the cookies.
2. Chats, history paging, live events, text sending, E2EE (device registration on first
   encrypted connect). Older encrypted history needs `restore-history` with the 6-digit
   Messenger PIN, which is used once and never stored or logged.
3. TUI with a categorized sidebar (Recent, custom categories, People, Groups), filtering
   that ignores accents, and live updates.
4. Inline images (kitty/sixel/half-blocks), full-size viewer, voice playback/recording
   (sent as AAC `audio/mp4`), media cache. (Mouse-wheel scrolling was added by another
   session in c34048f.)
5. Themes, chat bubbles, initials badges, rounded panes, **Ctrl+Space command palette**,
   attach menu (photo/GIF/file browser with preview, voice recorder with level meter),
   copy message, typing indicator, shortcuts sheet and built-in manual.
6. UI review and bug fixes (kitty/sixel popup clearing, distinct kitty placement IDs,
   long URL hardwrapping, overlay paste/wheel isolation, voice retry, 80×24/60×16 layouts),
   cohesive 1-cell monochrome icon refresh with CJK-safe group initials and blended avatar
   selection edges, mouse click support (photos/media, sidebar rows, panes, attach bar),
   live GIPHY search popup (`Ctrl+G` / `Ctrl+Space g`) with keyless `giphy.com` oEmbed,
   real startup unread counts, seen/read receipts (`MarkRead` + `ReadEvent`/`ChatsEvent`),
   and 1:1 E2EE sent-message history backup.
7. Live animated GIF playback across inline chat bubbles (kitty, sixel, half-blocks),
   full-size viewer (`Space` pause/resume), and GIPHY search previews (`DownloadAnimPreview`).
   Inline video poster thumbnails, switchable in-terminal RGB24 streaming video player
   (`Space`, `m`, `r`, `p`/`O`, `Esc`) and `ffplay` pop-out mode (`Ctrl+Space p`,
   `video_player` in `config.toml`), and video clip sending (`Ctrl+Space v`, `SendVideo`).
8. High-resolution Kitty/Sixel pixel previews inside the GIPHY search popup and attachment
   file picker, plus turnkey sharing support: AGPL-3.0 `LICENSE`, hardened `.gitignore`,
   `WriteGiphyAPIKey`, interactive `messenger-tui setup` and first-run onboarding (browser
   sign-in, zeroed and never-stored 6-digit PIN unlock, optional GIPHY key), `install.sh`,
   and updated `README.md`.

9. Message reply (plain `ReplyMetaData` / `WrappedMessage.Reply*` and E2EE
   `QuotedMessage` metadata, live and backup history, clickable jump-to-original quote
   previews, and compose reply bar).

## Key map (TUI)

- Ctrl+Space then: a photo, r voice, g GIF, v video, f file, / search, c copy, o open,
  e react, > reply, n more chats, t theme, i image mode,
  p video player mode, l Vietnamese input mode, ? shortcuts, m manual, R reload config,
  q quit, Tab search commands.
- Tab/Shift+Tab switch panes. Chat list: j/k, Enter open + type, Space open, h/l collapse.
- Messages: `[` `]` select message, `{` `}` jump between attachments/links, r reply, e react,
  y copy, Enter/o view, play, or open link, p play/stop voice, O open/pop out externally,
  g/G top/bottom.
- Full-size viewer and video player: Space pause/resume, m mute/unmute video, r restart
  video, p/O pop out video to ffplay, Esc/q close.
- Compose: Enter sends, Alt+Enter new line, Esc cancels reply (or returns to chat list).
  Ctrl+\ toggles Vietnamese typing (Telex/VNI <-> EN), Ctrl+F photo, Ctrl+G GIF search,
  Ctrl+R voice. (Ctrl+V is kept untouched for terminal paste.)
- Mouse: click photos/GIFs/videos/voice/files to view or play, click shared link/post cards
  or URLs to open in browser, click quoted reply previews to jump to the original message,
  click reaction pills to toggle reactions, right-click messages to react, click sidebar chats and
  section headers to open or collapse, click the attach bar actions (`+ ^Space`, photo, voice,
  GIF, video, file, and the `EN`/`TELEX`/`VNI` badge), click panes to switch focus, and use
  the wheel to scroll panes and overlays.
- Palette keys live in `internal/tui/palette.go` (`Commands`). A test checks there are no duplicate keys.

## Gotchas

- `go.mod` must keep `replace github.com/imroc/req/v3 => github.com/beeper/req/v3 ...`
  matching mautrix-meta's own go.mod. Go doesn't inherit replaces, and the build fails without it.
- Pinned to an unreleased mautrix-meta snapshot `v0.2611.1-0.20261204034619-0896a5760af3`
  because device registration in v0.2611.0 hit a Meta endpoint that was removed (ICDC fetch → 404).
  Move to the next tagged release when there is one, and update the replace line to match.
- mautrix-meta needs Go ≥ 1.26. whatsmeow's SQLite store uses mattn/go-sqlite3, which needs cgo (gcc).
- Encrypted chats come as "hybrid" threads: the Messenger thread key maps to the encrypted
  chat ID (`LSVerifyHybridThreadExists`). `internal/meta` folds them together, and its
  `chatKeyLocked` maps keys. The encrypted chat list arrives in sync group 95.
- messagix logs through the global zerolog logger. `meta.Open` silences it unless debugging.
- Ctrl+Space arrives as NUL in Konsole and is decoded as `ctrl+space`. Mouse capture is
  on for wheel scrolling, so selecting text needs Shift+drag.
- kitty/sixel images are drawn over blank cells after rendering (`syncGraphics` in
  `mediaview.go`). Placement geometry depends on `msgOriginRow/Col` and `MediaSpan.Col`
  in `view.go`/`format.go`, so keep these in sync when the layout changes. Popups hide
  background chat kitty placements while rendering their own Kitty/Sixel popup previews
  in the GIPHY search and file picker dialogs.
- Copy uses OSC 52 plus Klipper over D-Bus (`qdbus6`). wl-copy/xclip are used if installed.
- Live GIPHY search and trending need a free API key from `developers.giphy.com`
  (`GIPHY_API_KEY` or `giphy_api_key` in `config.toml`). Without a key, pasting any
  `giphy.com` or `gph.is` link still resolves via keyless oEmbed, and local `.gif` files
  and direct GIF links also work. Sending stickers and calls aren't supported.
- Sent 1:1 E2EE messages are uploaded to Messenger's encrypted history backup in the
  background when enrolled. E2EE group backup upload isn't supported by `mautrix-meta`'s
  `labyrinth_1_1` endpoint and is skipped cleanly.
- The TUI hasn't been checked in real Konsole by an agent. Graphics and colors were only
  seen through tmux.

## Backlog ideas

- Move to a tagged mautrix-meta release.
- E2EE group sent-message history backup if `mautrix-meta` adds support.
