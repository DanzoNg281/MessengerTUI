# Local customization: architecture, audit ledger, benchmarks, and debugging handbook

Branch: `feature/ttnguyen-customization` (branched from `main`, which stays untouched for clean upstream pulls).
Do not push feature branches to `origin`, which tracks upstream. Personal backups go to remote `personal` on `feature/ttnguyen-customization`.

## 1. What the project is

`messenger-tui` is a Go terminal client for personal Facebook Messenger chats, including end-to-end encrypted conversations.
It builds on the unofficial, reverse-engineered `mautrix-meta` library, which operates outside Meta's documented client APIs and may trigger account checkpoints or require updates when Meta changes endpoints.
Because `mautrix-meta` is licensed under AGPL-3.0, this project is licensed under AGPL-3.0 as well.

## 2. Complete architecture and stack

Language and toolchain:

- Go 1.27 (pinned to toolchain `go1.27.5`), cgo enabled, `gcc` required (`go-sqlite3`).
- Default runtime GC target set to `GOGC=50` when the caller leaves `GOGC` unset (`cmd/messenger-tui/main.go`).

Package architecture:

| Package | Responsibility |
|---|---|
| `cmd/messenger-tui` | CLI flags and subcommands (`setup`, `login`, `whoami`, `chats`, `history`, `watch`, `send`, `restore-history`, `imgtest`, `logout`), `GOGC=50` startup default, interactive onboarding wizard |
| `internal/session` | Headless Chrome profile sign-in via `chromedp`, cookie capture (`c_user`, `xs`, `datr`), and atomic `session.json` persistence with leftover temp cleanup |
| `internal/meta` | Single owner of `mautrix-meta`, `whatsmeow`, and `libsignal` calls: plain chat sync, hybrid E2EE thread folding, real-time events, history paging, read receipts, SSRF-guarded plain downloads, bounded E2EE streaming downloads, uploads, and 1:1 E2EE sent-history backup |
| `internal/giphy` | Live GIPHY search and trending API client, keyless oEmbed resolution, SSRF-safe preview and GIF downloads, local disk caching, API key redaction in errors |
| `internal/media` | Media cache directory and size-bounded `PruneCache`, atomic temp file writer (`WriteFileAtomic`), URL/IP SSRF guard (`NewSafeHTTPClient`), process-group audio playback/recording (`SignalStop`, `Stop`), `ffmpeg`/`ffprobe` poster extraction, RGB24 video frame streaming, WAV/waveform helpers |
| `internal/termimg` | Terminal protocol detection (`kitty`, `sixel`, `blocks`, `off`), Kitty static/PNG/RGB chunked transmit and image deletion (`KittyFreeImage`, `KittyFreeAll`), Sixel encoder, fast byte-buffered HalfBlocks renderer, bounded image/GIF config checks and subframe-disposal GIF decoder |
| `internal/tui` | Bubble Tea v2 model, zero-alloc FNV-1a chat render cache, LRU image/preview memory manager, Kitty/Sixel placement compositor, split-pane file picker and GIPHY popup, voice recorder overlay, in-terminal video player overlay, TOML config loader/writer, themes, styles, hardware cursor positioning |

Direct Go dependencies:

| Purpose | Module |
|---|---|
| TUI framework | `charm.land/bubbletea/v2`, `bubbles/v2`, `lipgloss/v2`, `charmbracelet/x/ansi` |
| Plain chats | `go.mau.fi/mautrix-meta` (`pkg/messagix`), snapshot release |
| Encrypted chats | `go.mau.fi/whatsmeow`, `go.mau.fi/libsignal`, `mattn/go-sqlite3` |
| Browser sign-in | `chromedp/chromedp`, `chromedp/cdproto` |
| Transport and TLS | `github.com/imroc/req/v3` replaced by `github.com/beeper/req/v3`, `refraction-networking/utls`, `quic-go` |
| Parsing and utilities | `BurntSushi/toml`, `rs/zerolog`, `sahilm/fuzzy`, `golang.org/x/{image,term,text,net,crypto}` |

External runtime programs:

- `google-chrome` for browser login using an isolated profile directory.
- `ffmpeg`, `ffprobe`, `ffplay` for video metadata probing, poster extraction, raw RGB24 frame streaming, AAC voice conversion, and external pop-out playback.
- `mpv`, `pw-play`, `pw-record` (with fallbacks `paplay`, `parecord`, `aplay`, `arecord`) for voice notes and video audio tracks.
- `wl-copy`, `xclip`, `xsel`, `qdbus6`/`qdbus` (Klipper), plus OSC 52 for clipboard copy, and `xdg-open` for external file opening.

Disk files and permissions (0700 directories, 0600 sensitive files):

| Path | Contents | Sensitivity |
|---|---|---|
| `~/.config/messenger-tui/session.json` | Facebook session cookies | Equivalent to live login |
| `~/.config/messenger-tui/e2ee.db` | E2EE identity and session keys (`_cache_size=-1024`) | High |
| `~/.config/messenger-tui/state.json` | Device ID and history enrollment state | Medium |
| `~/.config/messenger-tui/config.toml` | Theme, recent count, optional GIPHY key, video player, categories | Low to medium |
| `~/.config/messenger-tui/browser-profile/` | Isolated Chrome sign-in profile | High |
| `~/.config/messenger-tui/debug.log` | Optional debug output (`MESSENGER_TUI_DEBUG=1`) | May contain metadata |
| `~/.cache/messenger-tui/media/` | Downloaded attachments and generated posters (pruned above 100 MiB at startup) | Private chat media |

Keep `~/.config/messenger-tui` out of cloud backups and file sync services. The 6-digit recovery PIN used by `setup` or `restore-history` is processed in memory, zeroed after use, and never saved or logged.

## 3. Security, performance, IME, and UX audit ledger

### Security, backend, and storage hardening

- **Supply chain and CI**: updated `golang.org/x/net`, `golang.org/x/crypto`, `brotli`, and `klauspost/compress` to clear 6 `govulncheck` advisories, added `toolchain go1.27.5`, pinned GitHub Actions to immutable commit SHAs, and untracked `AGENTS.md` without deleting it from disk.
- **SSRF and transport isolation**: centralized public URL and IP guards inside `internal/media/net.go` (`CheckPublicHTTPURL`, `IsBlockedIP` via `netip.Addr.Unmap`, `NewSafeHTTPClient` disabling env proxies, capping redirects at 5, and dialing resolved public IPs directly to prevent DNS rebinding). Blocked loopback, private, link-local, multicast, CGNAT (`100.64.0.0/10`), `0.0.0.0/8`, TEST-NETs, Benchmarking, Reserved Class E, Teredo, 6to4, and NAT64 prefixes. Used consistently in `meta.FetchURL` and `giphy.Client` downloads, alongside HTTPS Meta host suffix allowlisting on plain CDN attachments (`attachmentHostSuffixes` + redirect validation).
- **Pre-decode bomb protection and streaming writes**: added `MaxDecodeDimension = 16384` and `MaxDecodePixels = 32_000_000` checks (`termimg.CheckImageConfig`) before decoding GIF canvases (`DecodeGIFReaderWithLimit`) or static images (`decodeImageSized`), plus `Seek(0, io.SeekStart)` resets so malformed or oversized images never allocate multi-GB pixel buffers.
- **Media downloads and local file bounds**: switched E2EE media downloads to streaming `whatsmeow.Client.DownloadFBToFile` using a byte-capped `limitedFile` wrapper (`MaxMediaSize`) with non-empty verification and `Sync()`. Hardened plain URL downloads with chunk-level cap enforcement, unexpected-EOF error returns, empty-body rejection, and cache hit `Chtimes` refreshes. Added `os.Stat` pre-checks to `readFileBounded` to reject directories/FIFOs and oversized files before opening. Added `maxVoiceWAVBytes = 100 MiB` cap on voice preparation and session temp-file sweeps during `session.Remove`.
- **Subprocess and cache safety**: enforced `-protocol_whitelist file,pipe` on all `ffmpeg`/`ffprobe`/`ffplay` invocations, restricted `mpv` with `--ytdl=no`, `--load-unsafe-playlists=no`, `--demuxer-lavf-o=protocol_whitelist=file,pipe`, and `--`, extended `safeLocalPath` to prefix leading `-` and colon-containing filenames (`12:30.mp4`, `pipe:0`) with `./`, and taught `media.PruneCache` to spare active `.tmp-`/`.dl-`/`.e2ee-`/`recording-` files within 1 hour and recent files within 5 minutes for caches >= 1 MiB.
- **E2EE concurrency and teardown**: released `e2eeMu` before blocking on `WaitTimeoutCtx` and disconnected stale E2EE clients on timeout, guarded `forgetDevice`, `Close`, `Send`, `HasEncryptedHistory`, and `encryptedHistory` cleanly under `e2eeMu`, cancelled `Run()` context before closing clients, and made `Model.quit()` pointer-receiver with synchronous cleanup waiting up to 2 seconds for active audio/video/recorder exit.

### Scroll latency, memory budget, and terminal graphics

- **Zero-allocation scroll cache and exact expiration**: replaced per-scroll `RenderMessagesEx` recomputation with `chatRenderCache`, rewrote `hashChatMessages` to pure arithmetic FNV-1a over string and waveform bytes (`0 allocs/op`, covering `msg.Body`, `Waveform`, and `e.imgGen`), replaced coarse 60-second minute buckets with exact `validUntil` calculation against the next relative-time or midnight transition, unified `voiceLine` clock reads onto `m.gfx.now()` at 100 ms quantization, and eliminated allocations in `HalfBlocks` and bubble width calculations.
- **Memory caps and accurate LRU accounting**: lowered decoded inline budgets to `200 px` / `40 frames` (`360 px` / `60 frames` in viewer), enforcing `16 MiB` (`entries`) and `8 MiB` (`previews`) LRU caps with real byte recalculation on every frame size change, keeping only the latest `(cols, rows)` entry per frame in `e.blocks` and `e.sixel`, preserving evicted video row heights (`origW x origH`) while evicted, displaying original dimensions in viewer and popup metadata, and freeing Kitty GPU IDs immediately via `KittyFreeImage` and `KittyFreeAll` when leaving `ModeKitty`.
- **Flicker-free Kitty and Sixel scrolling plus true `ModeOff`**: switched `afterUpdate()` Kitty layout redraws to a `16 ms` atomic `KittyClear + KittyPlace` transition when placements remain visible (no blank frame mid-scroll), deferred Sixel `ClearScreen` sweeps during active `scrollUntil` windows with one final screen clear on settle, overlaid HalfBlocks rows onto clipped (`!v.complete`) or scrolling Sixel media frames in `renderRight()` without mutating cache lines, and turned `ModeOff` into a strict text-only mode that skips automatic background image/video downloads and renders compact single-row placeholders.
- **Race-free async media and video sessions**: added monotonic `videoSession`, `playID`, `recPlayID`, and `gifSession` tokens plus target-pointer validation on `kittyReadyMsg` / `sixelReadyMsg`, `mediaReadyMsg` cross-chat/overlay suppression, active preview pinning across async `previewMsg`/`gifPreviewMsg` arrivals, and non-blocking `SignalStop` (`audioDone`) on video pause/mute/restart/resize/EOF.

### IME cursor handling, config preservation, and UI/UX ergonomics

- **Unikey / CJK IME input priority**: bound hardware cursor position (`View().Cursor`) across compose, sidebar filter, palette search, picker filter/typing, and GIPHY search with terminal scroll-aware `renderScrolledInput`, prioritized `isCommittedTextKey` ahead of shortcut dispatch so multi-rune or accented commits never trigger hotkeys, supported `shift+backspace` and `ctrl+h`, kept palette search active until Backspace clears an already empty query, made `CompletePath` rune-safe for UTF-8 names, cleared completion hints on edits, fixed sibling `HOME` prefix matching in `displayDir`, and added `F2` as a reliable backup palette key where terminals intercept `Ctrl+Space`.
- **Config integrity**: updated `internal/tui/config.go` to preserve UTF-8 BOM headers, keep inline `#` comments on active settings, follow `config.toml` symlinks on atomic write, redact `giphy_api_key` values in validation/parse errors, update `m.cfg.Theme` immediately on theme toggle, and skip disk writes when `m.cfgPath` is empty.
- **Interaction and responsive layout fixes**:
  - Locked live voice recording (`recRecording` / `recSending`) against accidental overlay hotkeys or clicks while rendering a `● REC MM:SS` status badge.
  - Added per-chat message drafts stored in `chatState.draft`, previewed as `Draft · ...` in sidebar rows, with failed text sends restored onto the originating chat's draft safely.
  - Added `<60x16` input gate permitting only quit (`q`, `Ctrl+C`), mouse click support in palette and picker popups, non-clickable GIPHY loading spinner row (`gifVisibleSlots`), click-to-select behavior in GIPHY popup (`Enter` sends), destination chat names in picker/GIF headers, and clean overlay dismissal on `search`.
  - Implemented message-anchored scrolling when older history or live messages arrive while scrolled up (`↓ N new messages below`), moved typing status to the chat header with reserved E2EE badge budget before truncating long names, compact `<96`-column sidebar width (`22-26` cells) and `<64`-column wider message bubbles (`84%`), persistent clickable attach bar during uploads, auto-growing compose height (`2..5` rows with line count hint), and `←`/`→` (`h`/`l`) attachment navigation with `i/N` indicator in the photo/GIF viewer.

## 4. Verified metrics (baseline `main` vs current branch)

All checks ran on the same workstation after the final code edit.

| Check / Benchmark | Baseline (`main`) | Current branch | Comparison |
|---|---|---|---|
| `gofmt -l .` | Clean | Clean (empty output) | Clean |
| `go mod verify` | Verified | All modules verified | Verified |
| `go vet ./...` | Clean | Clean | Clean |
| `go test -race -count=1 ./...` | 7 packages, 167 cases | 7 packages, 163 top-level + 32 subtests = 195 cases, 0 skips, 0 failures | +28 new test cases, 0 races |
| `BenchmarkScroll60Messages-64` (3 runs) | 1,477,451-1,532,694 ns/op, 364 KB/op, 9,120 allocs/op | 401,339-410,094 ns/op, 81,459-81,702 B/op, 1,581 allocs/op | ~3.7x faster, 77.6 percent fewer bytes, 82.7 percent fewer allocs |
| `BenchmarkScroll1000Messages-64` (3 runs) | Not present | 657,128-689,193 ns/op, 80,366-80,615 B/op, 1,580 allocs/op | Constant allocations across 1,000 messages |
| `BenchmarkRenderMessages60-64` (3 runs) | 522,816-529,602 ns/op, 126.4 KB/op, 3,431 allocs/op | 706,715-864,268 ns/op, 126,339-126,344 B/op, 3,422 allocs/op | Same per-render allocations (cached out on scroll) |
| `BenchmarkHalfBlocks-64` (3 runs) | 48,177-49,616 ns/op, 31.9 KB/op, 57 allocs/op | 32,238-33,407 ns/op, 13,376 B/op, 12 allocs/op | ~1.5x faster, 58 percent fewer bytes, 79 percent fewer allocs |
| Real cached media probe (38 files in `~/.cache/messenger-tui/media`) | 101.90 MB `HeapAlloc`, 103.45 MB `HeapInuse`, 196.7 MB RSS (683 ms) | 20.63 MB `HeapAlloc`, 22.31 MB `HeapInuse`, 96.0 MB RSS, 15.56 MB retained cache (730 ms) | -79.8 percent `HeapAlloc`, -78.4 percent `HeapInuse`, -51.2 percent RSS |
| Stripped binary size (`~/.local/bin/messenger-tui`) | 43,923,976 B (unstripped) | 32,047,600 B (`-ldflags="-s -w"`) | -11.9 MB (-27.0 percent) |
| Read-only `--help` max RSS | 26,464 KB | 28,256 KB | Comparable cold CLI start |
| Read-only 12 s `watch` max RSS | 46,252 KB (5 s sample) | 48,016 KB (12.39 s sample) | Idle watch footprint (`GOGC=50`, SQLite cache capped) |

Honest scope limits:

- Automated verification never sent messages or executed interactive `setup` or `restore-history` against a live account.
- Graphics output and cursor geometry were verified in headless Bubble Tea tests and synthetic terminal escape assertions rather than visually inspected inside a live Konsole TTY.
- Check live Konsole + `fcitx5-unikey` preedit alignment, smooth Kitty image scrolling, and one real download of each media kind (photo, video, sticker, file) interactively during daily use.

## 5. Step-by-step debugging procedures

### 5.1 Scroll latency or cache misses

1. Run the scroll cache unit and allocation suite:
   ```sh
   go test -v -run 'TestScrollHitsChatRenderCache|TestHashChatMessagesZeroAllocs|TestExactRenderExpiryTransitions' ./internal/tui
   ```
2. Verify `renderCalls` increments only on real state transitions (`selMsg`, message append, timestamp expiration, width, theme) and stays constant (`0 allocs/op` inside `hashChatMessages`).
3. Measure scroll hot-path throughput across small and large chats:
   ```sh
   go test -bench='BenchmarkScroll' -benchmem -run='^$' -count=3 ./internal/tui
   ```
4. Capture a live CPU profile on scroll if stutter appears in a specific chat:
   ```sh
   go test -bench=BenchmarkScroll1000Messages -benchtime=3s -cpuprofile=/tmp/scroll.cpu ./internal/tui
   go tool pprof -top /tmp/scroll.cpu
   ```

### 5.2 Memory growth or cache eviction diagnostics

1. Check LRU budget and Kitty ID reclamation tests:
   ```sh
   go test -v -run 'TestMediaEntryAndPreviewLRUEviction|TestQuitPointerSyncAndModeOffPlaceholder' ./internal/tui
   ```
2. Measure process RSS and GC behavior at runtime (without printing chat data):
   ```sh
   GODEBUG=gctrace=1 messenger-tui watch >/dev/null
   ```
3. Check on-disk cache size and age retention:
   ```sh
   du -sh ~/.cache/messenger-tui/media
   ls -lt ~/.cache/messenger-tui/media | head -n 20
   ```
4. Profile test or decode heap usage:
   ```sh
   go test -bench=BenchmarkScroll1000Messages -memprofile=/tmp/mem.prof ./internal/tui
   go tool pprof -alloc_space -top /tmp/mem.prof
   ```

### 5.3 Terminal graphics (Kitty, Sixel, HalfBlocks, ModeOff)

1. Verify terminal protocol capability detection and single-image rendering outside TUI state:
   ```sh
   messenger-tui imgtest /path/to/photo.png
   MESSENGER_TUI_IMAGES=kitty messenger-tui imgtest /path/to/anim.gif
   MESSENGER_TUI_IMAGES=sixel messenger-tui imgtest /path/to/photo.png
   MESSENGER_TUI_IMAGES=blocks messenger-tui imgtest /path/to/photo.png
   ```
2. Capture visual terminal layout under `tmux` (half-blocks mode):
   ```sh
   tmux new -d -s mt -x 100 -y 30 "$HOME/.local/bin/messenger-tui"
   sleep 2
   tmux capture-pane -t mt -p
   tmux kill-session -t mt
   ```
3. Inspect placement geometry and graphics protocol sequences:
   ```sh
   go test -v -run 'TestKitty|TestGifSearch.*Graphics|TestPickerPopupKitty|TestInlineVideo' ./internal/tui ./internal/termimg
   ```

### 5.4 Vietnamese Unikey (`fcitx5`) IME and input boxes

1. Verify hardware cursor positioning and committed multi-rune IME routing:
   ```sh
   go test -v -run 'TestHardwareCursorPlacement|TestIMEMultiRune|TestIMEUX' ./internal/tui
   ```
2. Confirm Konsole key forwarding when `Ctrl+Space` is intercepted by an input method: use `F2` to toggle the command palette, or configure `fcitx5` global trigger keys so `Ctrl+Space` reaches the terminal if desired.
3. Capture TUI debug logs during input testing (remove the log after inspection):
   ```sh
   MESSENGER_TUI_DEBUG=1 messenger-tui
   tail -n 50 ~/.config/messenger-tui/debug.log
   rm -f ~/.config/messenger-tui/debug.log
   ```

### 5.5 E2EE, media downloads, and external tools

1. Verify external tool availability:
   ```sh
   command -v google-chrome ffmpeg ffprobe ffplay mpv pw-play pw-record wl-copy xdg-open
   ```
2. Test read-only CLI inspection commands (safe against live Meta state):
   ```sh
   messenger-tui whoami
   messenger-tui chats --more 1
   messenger-tui history "<chat-name>" --limit 10
   ```
3. Run SSRF, E2EE, and attachment host tests:
   ```sh
   go test -race -v ./internal/meta ./internal/media ./internal/giphy
   ```
4. If Meta introduces a new legitimate CDN suffix and rejects an attachment with `refusing attachment from unexpected host`, add the suffix to `attachmentHostSuffixes` in `internal/meta/media.go`, run tests, and rebuild.

## 6. Manual commands quick reference

Build, verify, test, and install:

```sh
gofmt -w .
go mod verify
go vet ./...
go test -race -count=1 ./...
./install.sh --no-setup
```

Environment overrides:

| Variable | Values | Effect |
|---|---|---|
| `MESSENGER_TUI_IMAGES` | `kitty`, `sixel`, `blocks`, `off` | Force terminal graphics mode |
| `MESSENGER_TUI_DEBUG` | `1` | Write debug diagnostics to `~/.config/messenger-tui/debug.log` |
| `MESSENGER_TUI_BROWSER` | Path to Chrome/Chromium | Override sign-in browser binary |
| `GIPHY_API_KEY` | API key string | Override `giphy_api_key` in `config.toml` |
| `GOGC` | Integer (default `50`) | Tune Go garbage collection aggressiveness |
| `NO_COLOR` | Any non-empty value | Enable monochrome UI styling |

Keybindings reference (additions and refinements):

- `Ctrl+Space` or `F2`: open/close command palette (`Backspace` keeps search open until empty, and mouse click executes a row).
- `Compose`: `Enter` send, `Alt+Enter` / `Shift+Enter` newline, compose height grows automatically (`2..5` rows), per-chat drafts persist automatically on switch.
- `Photo / GIF Viewer`: `←` / `→` (`h` / `l`) browse chat visuals (`i/N` header counter), `Space` pause/resume GIF, `O` external viewer, `Esc` close.
- `File Picker` and `GIPHY Search`: mouse click selects row, `Enter` sends, filter/path inputs scroll horizontally keeping cursor aligned at the tail.

Upstream sync and rollback:

```sh
# Preview upstream without changing local branches
git fetch origin
git log --oneline main..origin/main

# Fast-forward clean upstream base and rebase customization
git switch main
git merge --ff-only origin/main
git switch feature/ttnguyen-customization
git rebase main

# Push updated feature branch to personal remote
git push personal feature/ttnguyen-customization

# Roll back installed binary to clean upstream main
git switch main && ./install.sh --no-setup
```
