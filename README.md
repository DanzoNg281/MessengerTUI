# messenger-tui

A fast, full-screen terminal client for personal Facebook Messenger chats, written in Go.

`messenger-tui` brings 1:1 and group Messenger conversations into your terminal with live plain and end-to-end encrypted (E2EE) messaging, inline photos, animated GIFs, video playback, and voice notes. Every user signs in with their own account on their own machine, and no credentials, device keys, or PINs are ever hardcoded or shared.

> [!WARNING]
> **Unofficial client.** Meta does not offer a public API for personal Messenger accounts. `messenger-tui` uses the unofficial, reverse-engineered Messenger protocol from [mautrix-meta](https://github.com/mautrix/meta) (`messagix`). Using an unofficial client can violate Meta's terms of service, Meta may checkpoint or lock your account, and protocol changes on Meta's side can break it at any time. Use it at your own risk.

## Features

- **Plain and end-to-end encrypted chats:** Live incoming and outgoing messages, read/seen receipts, typing indicators, unread badges, and older history paging across both standard and E2EE conversations.
- **Organized sidebar:** Groups chats into `Recent`, your custom categories from `config.toml`, `People`, and `Groups`, with instant accent-insensitive filtering (`tuan` matches `Tuấn`).
- **Inline photos and full-size viewer:** Automatically detects Kitty graphics (Konsole, kitty, WezTerm, Ghostty), Sixel (foot, Windows Terminal), or Unicode half-blocks (everywhere else, including `tmux`).
- **Animated GIFs and live GIPHY search:** Plays multi-frame GIFs inline, in the full-size viewer (`Space` to pause or resume), and inside the live GIPHY search and file picker popups (`Ctrl+G` or `Ctrl+Space g`) with high-resolution Kitty/Sixel previews. Pasting any `giphy.com` or `gph.is` link also works without an API key via oEmbed.
- **Inline video posters and dual-mode playback:** Renders video poster thumbnails inline, sends video clips (`Ctrl+Space v`), and plays videos either right inside the terminal via streaming RGB24 frames or in an external `ffplay` window (`Ctrl+Space p`).
- **Replies:** Quote and reply to messages across plain and E2EE chats (`r` or `Ctrl+Space >`) with clickable quoted previews that jump to the original message.
- **Voice messages and files:** Listen to voice clips inline or record your own with a live level meter (`Ctrl+R` or `Ctrl+Space w`), encoded as AAC (`audio/mp4`), plus send and open general file attachments.
- **Keyboard and mouse friendly:** Navigate entirely from the keyboard with a `Ctrl+Space` command palette, click chats, section headers, attachments, panes, and attach-bar buttons with mouse-wheel scrolling, and use real terminal hardware cursor positioning for OS IMEs plus optional built-in Vietnamese Telex/VNI typing (`Ctrl+\`) with zero hover preedit bubble.
- **Themes:** Built-in `messenger` (dark), `light`, and `dracula` color schemes (`Ctrl+Space t`), plus `NO_COLOR` support.

## Quick Install

### Prerequisites

- **Required to build:** Go **1.27+** and a C compiler (`gcc`, `cc`, or `clang`, needed by `go-sqlite3` for the local E2EE key store).
- **Required for first-time sign-in:** Google Chrome, Chromium, or Brave on the machine where you sign in (or set `MESSENGER_TUI_BROWSER` to the browser binary path).

### Recommended Dependencies

These tools are optional to build and start `messenger-tui`, and installing them enables video, voice, clipboard, external-open, and high-resolution graphics features:

| Category | Tools | What they enable |
| --- | --- | --- |
| **FFmpeg suite** | `ffmpeg`, `ffprobe`, `ffplay` | Video metadata probing, inline video poster thumbnails, in-terminal RGB24 video streaming, pop-out video playback, voice note AAC encoding, and audio playback |
| **Audio helpers** | `pw-record`/`pw-play` (PipeWire), `parecord`/`paplay` (PulseAudio), `arecord`/`aplay` (ALSA), or `mpv` | Recording voice notes and playing voice or video audio |
| **Clipboard tool** | `wl-copy` (`wl-clipboard` on Wayland), `xclip` or `xsel` (X11), or `qdbus6`/`qdbus` (KDE Klipper) | Copying selected messages with `y` or `Ctrl+Space c` alongside built-in OSC 52 |
| **Clipboard images** | `wl-paste` on Wayland or `xclip` on X11 | Preview and send a PNG with `Alt+V` |
| **Desktop notifications** | `notify-send` on Linux | Optional alerts, off by default |
| **Desktop opener** | `xdg-open` (`xdg-utils`) | Opening photos, files, and fallback videos in your default desktop app with `O` |
| **Graphics terminal** | Kitty graphics terminal (Konsole, kitty, WezTerm, Ghostty) or Sixel terminal (foot, Windows Terminal) | Pixel-accurate inline photos, animated GIFs, video playback, and popup previews (falls back to Unicode half-blocks elsewhere, including `tmux`) |

Install the recommended runtime tools for your system:

```sh
# Ubuntu / Debian (add pulseaudio-utils instead of pipewire-bin, or xclip on X11)
sudo apt update && sudo apt install -y ffmpeg pipewire-bin wl-clipboard xdg-utils

# Fedora (or ffmpeg-free, and xclip on X11)
sudo dnf install -y ffmpeg pipewire-utils wl-clipboard xdg-utils

# Arch Linux (add xclip on X11)
sudo pacman -S --needed ffmpeg pipewire wl-clipboard xdg-utils

# openSUSE (add xclip on X11)
sudo zypper install -y ffmpeg pipewire-tools wl-clipboard xdg-utils

# macOS (Homebrew)
brew install ffmpeg
```

### Install with `install.sh`

Clone the repository and run the installer script:

```sh
git clone <repo-url> messenger-tui
cd messenger-tui
./install.sh
```

`install.sh` checks your Go version, C compiler, browser, and recommended media, clipboard, and desktop-open tools, compiles a clean binary into `~/.local/bin/messenger-tui`, reminds you how to add `~/.local/bin` to your `PATH` if needed, and offers to launch `messenger-tui setup` right away.

Useful installer flags:

```sh
./install.sh --prefix ~/.local    # custom install prefix (binary goes in <prefix>/bin)
./install.sh --no-setup           # build and install only, without running interactive setup
./install.sh --uninstall          # remove the binary and ask before deleting local data
./install.sh --help               # show all installer options
```

You can also build a standalone binary directly in the project folder:

```sh
CGO_ENABLED=1 go build -trimpath -o messenger-tui ./cmd/messenger-tui
```

### Sharing a Clean Copy with a Friend

If you want to send the source code to a friend as an archive instead of a git clone, generate it with `git archive` from `HEAD`:

```sh
git archive --format=tar.gz --prefix=messenger-tui/ -o messenger-tui.tar.gz HEAD
```

`git archive` packages only committed source files and never includes untracked files, build artifacts, or anything from `~/.config/messenger-tui` or `~/.cache/messenger-tui`. Your friend can unpack it and run `./install.sh`:

```sh
tar -xzf messenger-tui.tar.gz
cd messenger-tui
./install.sh
```

## First-Run Onboarding, E2EE Keys, and Your 6-Digit PIN

Running `messenger-tui` for the first time in a terminal (or running `messenger-tui setup` directly) walks through three quick per-user steps:

1. **Browser sign-in:** Opens a dedicated Chrome/Chromium window at `facebook.com/login` so you sign in to your own account directly (2FA works normally). Once signed in, the window closes automatically and saves your session cookies to `~/.config/messenger-tui/session.json` with owner-only `0600` permissions.
2. **End-to-end encrypted device registration and 6-digit PIN unlock:** Connects to Messenger's encrypted transport, registers `messenger-tui` as a device on your account (your phone may show a standard new-device notice), and stores your device encryption keys locally in `e2ee.db` (`0600`). If your account has an encrypted history backup, setup asks once for your **6-digit Messenger PIN** using hidden terminal input so older encrypted messages can be decrypted on this computer.
   - **Your PIN is never saved.** The 6-digit PIN is used once to enroll your local device with Messenger's encrypted backup, zeroed from memory immediately after use, and **never** written to disk or logs.
   - **Skipping is safe.** Press `Enter` to skip the PIN prompt during setup and unlock older encrypted history anytime later with `messenger-tui restore-history`. Live encrypted messages work either way.
   - **Type carefully.** Messenger only allows a few wrong PIN attempts before temporarily locking the history backup. Syntax typos (anything other than 6 digits) are caught locally before anything is sent to Meta.
3. **Optional GIPHY API key:** Offers to save a free API key from [developers.giphy.com](https://developers.giphy.com/) into `config.toml` (`0600`) for live GIF search and trending results. Press `Enter` to skip if you don't have one yet. Even without a key, pasting `giphy.com` or `gph.is` links and sending local `.gif` files work out of the box.

## Keyboard and Mouse Controls

Press **Ctrl+Space** anywhere in the app to open the command palette, then press a shortcut key (or `Tab` to fuzzy-search commands):

| `Ctrl+Space` then | Action |
| --- | --- |
| `a` | Send a photo (file browser with preview) |
| `w` | Record a voice message (live level meter, listen before sending) |
| `g` | Send a GIF (live GIPHY search, local `.gif`, or link) |
| `v` | Send a video clip (file browser with poster preview) |
| `f` | Send any file |
| `/` | Search and filter chats by name |
| `c` | Copy the selected message to the clipboard |
| `o` | View, play, or open the selected attachment or link |
| `e` | React to the selected message (presets, custom emoji, or remove) |
| `r` or `>` | Reply to the selected (or latest) message |
| `s` / `y` | Search loaded messages or browse the media gallery |
| `k` | Open message actions, including edit, unsend and forward |
| `u` / `[` / `]` | Toggle unread chats only, go to previous or next unread chat |
| `j` / `d` | Jump to the first loaded unread message or mark the open chat read |
| `b` / `z` | Pin or mute the open chat locally, repeat to undo |
| `h` | Hide or show the sidebar |
| `:` / `A` / `I` | Insert emoji, attach a file with automatic type detection, or paste a clipboard image |
| `,` | Open settings and privacy controls |
| `n` | Load older conversations in the chat list |
| `t` | Switch theme (`messenger`, `light`, `dracula`) and save to `config.toml` |
| `i` | Cycle image rendering mode (`kitty`, `sixel`, `blocks`, `off`) |
| `p` | Switch video player mode (`terminal` or `ffplay` pop-out) and save to `config.toml` |
| `l` | Cycle built-in Vietnamese input (`off`, `telex`, `vni`) and save to `config.toml` |
| `?` / `m` | Open the keyboard shortcuts sheet or built-in manual |
| `R` | Reload `config.toml` |
| `q` | Quit |

Direct navigation and media keys:

| Key | Where | Action |
| --- | --- | --- |
| `Tab` / `Shift+Tab` | Anywhere | Cycle focus between chat list, messages, and compose box |
| `Ctrl+P` / `Ctrl+K` / `Ctrl+F` | Main panes | Search commands, chats, or loaded messages in the open chat |
| `Ctrl+B` / `Alt+↑` / `Alt+↓` | Main panes | Toggle sidebar, jump to previous or next unread chat |
| `u` | Chat list / Messages | Toggle unread chats only / jump to first loaded unread message |
| `F2` | Long error in footer | Read the next part of the error (or click the footer) |
| `j` / `k` or `↑` / `↓`, `PgUp` / `PgDn` | Chat list / Messages | Move selection or scroll (scrolling to the top loads older messages) |
| `h` / `l` | Chat list | Collapse or expand a sidebar category |
| `Enter` / `Space` | Chat list | Open chat and focus compose (`Enter`) or open chat (`Space`) |
| `Enter` / `Alt+Enter` | Compose | Send message (`Enter`) or insert a new line (`Alt+Enter` / `Shift+Enter`) |
| `F5` / `F6` / `F8` | Messages / Compose | Retry the displayed failed send, show the next failure, or discard the displayed item |
| `Ctrl+\` | Compose / Search | Toggle built-in Vietnamese typing (`TELEX`/`VNI` vs `EN`) with no hover bubble |
| `Ctrl+U` / `Ctrl+G` / `Ctrl+R` | Main panes | Attach a photo, video or document / search GIFs / record voice |
| `Ctrl+E` / `Alt+V` | Main panes | Insert emoji at the cursor / preview a clipboard PNG |
| `[` / `]` or `Shift+↑` / `Shift+↓` | Messages | Select previous or next message |
| `a` or `Shift+F10` | Messages | Open actions for the selected message |
| `{` / `}` | Messages | Jump between attachments and shared links |
| `r` | Messages | Reply to the selected (or latest) message (`Esc` in compose cancels reply) |
| `e` | Messages | Open reaction picker (`1-9` presets, `0` remove, `Tab` custom emoji) |
| `Enter` or `o` / `O` | Messages | View or play an attachment, open a shared or inline link in the browser, or pop out externally |
| `p` | Messages | Play or stop the selected voice message |
| `y` | Messages | Copy the selected message text |
| `Space` / `m` / `r` / `p` or `O` / `Esc` | Viewer / Video player | Pause or resume, mute or unmute video, restart video, pop out to `ffplay`, close |

Mouse support is enabled by default (hold `Shift` while dragging to select raw terminal text):
- Click chats to open them, or click section headers to collapse and expand categories.
- Click photos, GIFs, videos, voice notes, and files in a chat to view or play them.
- Click shared Facebook post cards or links (or use OSC 8 hyperlinks) to open them in your browser.
- Click reaction pills below a message to toggle your reaction, or right-click a message and choose **React**.
- Click the divider above the composer when scrolled up to return to the latest message.
- Click a quoted reply preview to jump to the original message or click the cancel button on the reply bar to clear a draft reply.
- Click actions on the `+ ^Space` attach bar below the compose box, click panes to focus them, and use the mouse wheel to scroll panes and popups.

### Drafts and failed sends

Each chat keeps its own draft and quoted reply while the app is running. The sidebar shows **Draft** when you switch away. Drafts and failed sends are kept in memory and cleared on exit. If you see a quit warning, press `Esc` to stay or `Ctrl+C` to quit.

Open a chat marked **Not sent** to see the failed item above the composer and the error in the footer. Click **Retry**, **Next**, or **Discard**, or use `F5`, `F6`, or `F8` in Messages or Compose. Retrying preserves the original recipient and quote and leaves your current draft alone. Check whether a timed-out message arrived before retrying to avoid sending a duplicate. Attachment retries read the file or link again. Voice messages return to the recorder for review.

### Search, message actions and attachments

`Ctrl+F` searches text, sender names and dates in the open chat. `Ctrl+Space y` opens its media gallery. Both use the messages already loaded when you open the popup. To include older messages, scroll up in the chat first. Type to filter, then press `Enter` to jump to a search result or open an attachment. In the gallery, `Tab` jumps to the original message.

Right-click a message or select it and press `a`. You can edit your own text or request **Unsend for everyone**. Messenger may reject a change. **Forward** sends a fresh copy of text and links or a single supported attachment. The confirmation shows the destination and its encryption status. Check both before sending, especially when copying from an encrypted chat to a plain one.

`Alt+V` previews a PNG from the clipboard (up to 24 MiB and 24 megapixels). Pasting a single existing absolute file path or local `file://` URL into Compose offers **Send attachment** and **Insert path as text**. These confirmations start on **Cancel**. `Ctrl+V` remains available for terminal paste.

### Privacy and preferences

Use `Ctrl+Space ,` to change settings. Notifications are off by default. **Private** shows only “New message”, **sender** includes the sender's name, and **preview** includes message text. Your desktop may retain notifications or display them on the lock screen. Mute and pin settings apply only to this client. Compact sidebar mode lists each chat once.

By default, opening a chat marks it read. On terminals that report focus, the app pauses automatic receipts while unfocused. Enable **Manual read receipts** to use `Ctrl+Space d` for explicit receipts. Other Messenger clients can still mark a chat read.

## Configuration and Local Files

User configuration and account data live inside `~/.config/messenger-tui/` (directory `0700`, Linux) or `~/Library/Application Support/messenger-tui/` (macOS). A commented `config.toml` (`0600`) is created automatically on first run:

**`internal/tui/config.go` · example settings**

```toml
theme = "messenger"          # "messenger", "light", or "dracula"
recent_count = 10            # chats shown in Recent (0 hides the section)
giphy_api_key = ""           # optional free key from https://developers.giphy.com
video_player = "terminal"    # "terminal" (inline RGB24) or "ffplay" (pop-out window)
vietnamese_input = "off"     # "off", "telex", or "vni"
notifications = "off"        # "off", "private", "sender", "preview"
manual_read = false
compact_sidebar = false
pinned = []                  # numeric chat IDs
muted = []                   # numeric chat IDs
shortcuts = { "alt+s" = "settings", "alt+f" = "find" }

[[category]]
name = "Family"
chats = ["Mom", "Dad", "100001234567890"]   # exact chat names or numeric IDs from `messenger-tui chats`

[[category]]
name = "Work"
chats = ["Project team"]
```

Custom shortcuts map `ctrl+` or `alt+` combinations to command IDs in `internal/tui/palette.go`. Press `Ctrl+Space R` to reload the file. To restore the old photo shortcut, map `"ctrl+f"` to `"photo"`.

Other local files on disk (never shared across machines):
- `session.json` (`0600`): Your Facebook session cookies. Treat this file like a password.
- `e2ee.db` (`0600`): Local SQLite key store for end-to-end encrypted chats on this device.
- `state.json` (`0600`): Device ID and encrypted history backup enrollment state (never contains your PIN).
- `browser-profile/` (`0700`): Dedicated browser profile used during sign-in.
- `~/.cache/messenger-tui/media` (`0700`): Downloaded attachment cache, cleared automatically on `messenger-tui logout`.

Environment variables:
- `MESSENGER_TUI_IMAGES=kitty|sixel|blocks|off` forces a specific terminal graphics protocol.
- `MESSENGER_TUI_BROWSER=/path/to/chrome` overrides automatic browser detection during sign-in.
- `GIPHY_API_KEY=...` overrides `giphy_api_key` in `config.toml`.
- `MESSENGER_TUI_DEBUG=1` writes detailed library logs (`debug.log` in the TUI, `stderr` in CLI subcommands).
- `NO_COLOR=1` switches the interface to monochrome styling.

## CLI Subcommands

```sh
messenger-tui                            # launch full-screen app (runs setup on first run)
messenger-tui setup [--relogin]          # guided login, E2EE PIN unlock, and optional GIPHY key
messenger-tui login                      # sign in via browser window (with optional PIN unlock)
messenger-tui whoami                     # print signed-in account name and loaded chat count
messenger-tui chats [--more N]           # list chats (with optional extra pages)
messenger-tui history <chat> [--limit N] [--before CURSOR]
messenger-tui watch                      # stream live plain and encrypted messages until Ctrl-C
messenger-tui send <chat> <text...>      # send a text message
messenger-tui restore-history            # unlock older encrypted history with your 6-digit PIN
messenger-tui imgtest <image>            # test how your terminal renders inline images
messenger-tui logout                     # delete local session, E2EE keys, browser profile, and cache
```

## License

`messenger-tui` is free software licensed under the **GNU Affero General Public License v3.0 (AGPL-3.0)**, matching the license of `mautrix-meta`. See [LICENSE](LICENSE) for the full license text.
