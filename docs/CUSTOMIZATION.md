# Local customization: architecture, multi-iteration assessment, audit ledger, and debugging handbook

Branch: `feature/ttnguyen-customization` (branched from `main`, merged cleanly with upstream `main` `v0.0.2`, and synced to both `origin` and `personal`).
Local `main` stays untouched for clean upstream fast-forwards.

## 1. What the project is

`messenger-tui` is a Go terminal client for personal Facebook Messenger chats, including end-to-end encrypted conversations.
It builds on the unofficial, reverse-engineered `mautrix-meta` library, which operates outside Meta's documented client APIs and may trigger account checkpoints or break when Meta changes endpoints.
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
| `internal/meta` | Single owner of `mautrix-meta`, `whatsmeow`, and `libsignal` calls: plain chat sync, hybrid E2EE thread folding, real-time events, history paging, reactions (`cleanReactionText` + `e2eeClient()`), shared link previews (`cleanShareURL`, `safeURLSegment`), `receiverFetchID` stickers, read receipts, SSRF-guarded plain downloads, bounded E2EE streaming downloads, uploads, and 1:1 E2EE sent-history backup |
| `internal/giphy` | Live GIPHY search and trending API client, keyless oEmbed resolution, SSRF-safe preview and GIF downloads, local disk caching, API key redaction in errors |
| `internal/media` | Media cache directory and size-bounded `PruneCache`, atomic temp file writer (`WriteFileAtomic`), URL/IP SSRF guard (`NewSafeHTTPClient`), separate `OpenExternal` (local paths) and `OpenExternalURL` (strict `http`/`https` browser launch), process-group audio playback/recording (`SignalStop`, `Stop`), `ffmpeg`/`ffprobe` poster extraction, RGB24 video frame streaming, WAV/waveform helpers |
| `internal/termimg` | Terminal protocol detection (`kitty`, `sixel`, `blocks`, `off`), Kitty static/PNG (`BestSpeed`)/RGB chunked transmit, `KittyPlaceCrop`, and image deletion (`KittyFreeImage`, `KittyFreeAll`), Sixel encoder (`ScaleRect`, `CropRect`), fast byte-buffered HalfBlocks renderer, bounded image/GIF config checks (`CheckImageConfig`), subframe-disposal GIF decoder, and two-pass streaming static/animated WebP decoder (`DecodeWebPWithLimits`) |
| `internal/vnime` | In-process Vietnamese Telex and VNI composition engine with word buffering, Backspace editing, and English auto-restore |
| `internal/tui` | Bubble Tea v2 model, zero-alloc FNV-1a chat render cache (`RenderLayout`), LRU image/preview memory manager, non-starving Kitty/Sixel placement compositor with cropped inline rendering and byte-bounded payload cache, emoji reaction picker and clickable link previews, split-pane file picker and GIPHY popup, voice recorder overlay, in-terminal video player overlay, TOML config loader/writer (`writeConfigStringSetting`), themes, styles, bar hardware cursor positioning (`activeCursor`), external IME commit isolation (`routeVNKey`, `isExternalTextCommit`), and clickable attach bar VN badge |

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
- `wl-copy`, `xclip`, `xsel`, `qdbus6`/`qdbus` (Klipper), plus OSC 52 for clipboard copy, and `xdg-open` for external file and URL opening.

Disk files and permissions (`0700` directories, `0600` sensitive files):

| Path | Contents | Sensitivity |
|---|---|---|
| `~/.config/messenger-tui/session.json` | Facebook session cookies | Equivalent to live login |
| `~/.config/messenger-tui/e2ee.db` | E2EE identity and session keys (`_cache_size=-1024`) | High |
| `~/.config/messenger-tui/state.json` | Device ID and history enrollment state | Medium |
| `~/.config/messenger-tui/config.toml` | Theme, recent count, optional GIPHY key, video player, `vietnamese_input`, categories | Low to medium |
| `~/.config/messenger-tui/browser-profile/` | Isolated Chrome sign-in profile | High |
| `~/.config/messenger-tui/debug.log` | Optional debug output (`MESSENGER_TUI_DEBUG=1`) | May contain metadata |
| `~/.cache/messenger-tui/media/` | Downloaded attachments and generated posters (pruned above 100 MiB at startup) | Private chat media |

Keep `~/.config/messenger-tui` out of cloud backups and file sync services. The 6-digit recovery PIN used by `setup` or `restore-history` is processed in memory, zeroed after use, and never saved or logged.

## 3. Iteration evolution and what each pass improved

| Iteration | Focus | Key architectural improvements | Regression caught or trade-off resolved |
|---|---|---|---|
| Baseline (`v0.0.1`) | Initial fork baseline | Plain + E2EE chats, inline Kitty/Sixel/HalfBlocks, GIF/video playback, setup wizard | Unbounded inline decode (up to `1280 px`), no decoded LRU cache, per-scroll full re-render, 6 dependency CVEs, SSRF-open attachment URLs |
| Iteration 1 (Security pass) | Supply chain & external tools | Cleared 6 `govulncheck` advisories, pinned Go `1.27.5` + CI SHAs, Meta HTTPS host allowlist on attachments, `-protocol_whitelist file,pipe` on FFmpeg | Initial docs flagged unlisted Meta CDN suffix risk on live traffic |
| Iteration 2 (Perf, Mem, IME v1) | Scroll, RAM & Unikey | Added `chatRenderCache` + zero-alloc FNV-1a `hashChatMessages`, `320`/`200`/`40` decode caps, `16 MiB`/`8 MiB` LRU eviction, `GOGC=50`, SSRF `NewSafeHTTPClient`, `CheckImageConfig`, `e2eeMu` locking, hardware cursor bindings | Introduced `RenderMessagesEx` caching (~3.7x faster scroll) and dropped cached media peak RSS by ~50% |
| Iteration 3 (Adversarial Audit & UI/UX) | Concurrency, lifecycle, UX | Reworked E2EE `DownloadFBToFile` streaming (`limitedFile`), `KittyFreeImage`/`KittyFreeAll`, `ModeOff` true no-download, exact timestamp expiry `validUntil`, synchronous `quit()`, per-chat drafts, `F2` palette key, `renderScrolledInput`, `<60x16` gate, `recRecording` lock, message-anchored scroll | Fixed coarse 60s expiry bugs, pointer-value quit leak, IME multi-rune drops in palette/picker |
| Upstream `v0.0.2` | Upstream feature release | Added `internal/vnime` (Telex/VNI), emoji reactions (`reactions.go`), shared link previews (`links.go`), animated WebP (`webp.go`), `receiverFetchID` stickers, non-starving `30 ms` graphics throttle + native `KittyPlaceCrop`/`sixelCrop`, `tea.CursorBar` cursor, clickable attach bar VN badge | Reintroduced unbounded `1280`/`640` decode (hitting `609,916 KB` RSS with WebP), lacked `CheckImageConfig` on animated WebP chunks/frames, lacked LRU eviction, unguarded `c.e2ee`, unsanitized reaction emojis |
| Merge Pass 1 | Combine `v0.0.2` + Iter 1–3 | Merged all `v0.0.2` features with Iter 1–3 security, scroll cache (`RenderLayout`), LRU memory caps, `WriteVietnameseInput` atomic config writer, `receiverFetchID` host allowlist, and WebP header checks | Introduced `isCommittedTextKey` bypass breaking built-in `vnime`, exposed `openExternal` URL corruption via `safeLocalPath`, WebP multi-frame peak RAM blowup, link preview thumbnail Catch-22 deadlock, `KeyExtended` keymap hits |
| Post-Audit Remediation | Final audit fixes | Fixed `OpenExternalURL`, two-pass streaming `DecodeWebPWithLimits` (`320` static / `200` anim), `CheckImageConfig` per ANMF bitstream, `Client.React` mutex snapshot, C0/C1 + OSC-8 sanitization, `LinkPreview` thumbnail spans, `routeVNKey` -> `PasteMsg` for `KeyExtended`, `handlePickerKeyMsg` -> `picker.handleKey`, modal z-order, Kitty payload byte cap, and `ModeKitty`/`ModeSixel` GIF cache isolation | Peak media probe RSS dropped from `609,916 KB` (`v0.0.2`) and `146,752 KB` (Merge Pass 1) down to `92,940 KB`, and all `197` top-level tests pass with `-race` |

## 4. Side-by-side verified metrics across iterations

All same-machine measurements below ran on `AMD Ryzen Threadripper PRO 9975WX 32-Cores` against the same cached attachment set in `~/.cache/messenger-tui/media` (`go build -ldflags="-s -w"` for scratch binary sizes, `./install.sh --no-setup` adds `-trimpath` on the installed binary).

### 4.1 Real cached media decode probe (`~/.cache/messenger-tui/media`)

- **Note on file count**: `v0.0.1`, Iteration 2, and Iteration 3 decoded `43` files (JPEG/PNG/GIF, skipping `.webp` because WebP decoding arrived in `v0.0.2`), while `v0.0.2`, Merge Pass 1, and Post-Audit Remediation decoded `50` files including static and animated `.webp` files.
- **Note on earlier session record**: Before `.webp` files and additional attachments grew the cache from `38` to `50` files, Iteration 3 vs `v0.0.1` recorded `101.90 MB -> 20.63 MB HeapAlloc` and `196.7 MB -> 96.0 MB RSS`, and Iteration 1 recorded `govulncheck` clearing `6 -> 0` findings, local HTTP attachment host test dropping `1 -> 0` requests, and FFmpeg output SHA-256 parity across poster/rawvideo/ffprobe/AAC.

| Milestone | Decoded / Retained | Pre-evict / Retained Pixels | `HeapAlloc` | `HeapInuse` | Peak Process RSS | Decode Elapsed | Stripped Binary Size |
|---|---|---|---|---|---|---|---|
| `v0.0.1` | `43 / 43` | `100.93 MiB / 100.93 MiB` | `105.21 MiB` | `106.87 MiB` | `208,420 KB` | `1.351 s` | `31,320,816 B` |
| Iteration 2 | `43 / 32` | `35.29 MiB / 13.03 MiB` | `3.31 MiB` | `5.02 MiB` | `100,596 KB` | `1.238 s` | `31,571,696 B` |
| Iteration 3 | `43 / 35` | `27.27 MiB / 14.11 MiB` | `3.33 MiB` | `5.19 MiB` | `103,096 KB` | `1.189 s` | `32,158,256 B` |
| Upstream `v0.0.2` | `50 / 50` | `386.73 MiB / 386.73 MiB` | `392.52 MiB` | `394.31 MiB` | `609,916 KB` | `3.444 s` | `32,226,960 B` |
| Merge Pass 1 | `50 / 21` | `55.06 MiB / 13.08 MiB` | `3.34 MiB` | `4.87 MiB` | `146,752 KB` | `1.911 s` | `33,003,024 B` |
| Post-Audit Remediation | `50 / 21` | `57.14 MiB / 14.55 MiB` | `3.35 MiB` | `4.81 MiB` | `92,940 KB` | `1.875 s` | `33,064,336 B` (`32,953,840 B` `-trimpath`) |

Why Post-Audit Remediation drops Peak RSS by `-36.7%` vs Merge Pass 1 (`92,940 KB` vs `146,752 KB`) and `-84.8%` vs `v0.0.2` (`609,916 KB`) while running `1.84x` faster (`1.875 s` vs `3.444 s`):

1. Two-pass streaming WebP decoding decodes only frames up to `lastKept`, one frame at a time, and immediately shrinks snapshots into the LRU cache instead of retaining every decoded full-canvas WebP frame simultaneously in `rawFrames`.
2. Restoring static `.webp` decode limits from `200 px` back to `320 px` (`maxStaticSide = maxPhotoSide`) preserves photo crispness (`14.55 MiB` vs `13.08 MiB` retained within the `16 MiB` budget) while cutting peak transient RSS sharply.

### 4.2 Scroll and render microbenchmarks (3 runs each, same machine)

- `v0.0.1` and `v0.0.2` did not include these benchmark functions. Earlier `v0.0.1` measurement with copied Iteration 2 benchmarks showed `1,477,451–1,532,694 ns/op`, `364 KB/op`, `9,120 allocs/op` on `BenchmarkScroll60Messages-64`, and `48,177–49,616 ns/op`, `31.9 KB/op`, `57 allocs/op` on `BenchmarkHalfBlocks-64`.

| Benchmark | Iteration 2 | Iteration 3 | Merge Pass 1 | Post-Audit Remediation |
|---|---|---|---|---|
| `BenchmarkScroll60Messages-64` | `319,664–371,165 ns/op`, `85,622–85,835 B/op`, `1,595 allocs/op` | `351,333–401,732 ns/op`, `81,688–82,551 B/op`, `1,581 allocs/op` | `310,916–331,064 ns/op`, `82,084–82,172 B/op`, `1,598 allocs/op` | `329,246–346,241 ns/op`, `82,121–82,271 B/op`, `1,598 allocs/op` |
| `BenchmarkScroll1000Messages-64` | Not present | `534,786–584,835 ns/op`, `80,319–80,451 B/op`, `1,580 allocs/op` | `559,771–585,534 ns/op`, `80,540–80,833 B/op`, `1,597 allocs/op` | `570,093–601,163 ns/op`, `80,558–80,790 B/op`, `1,597 allocs/op` |
| `BenchmarkRenderMessages60-64` | `493,218–604,791 ns/op`, `126,337–126,339 B/op`, `3,422 allocs/op` | `463,627–474,012 ns/op`, `126,336 B/op`, `3,422 allocs/op` | `564,752–647,970 ns/op`, `137,660–137,940 B/op`, `3,587 allocs/op` | `595,952–622,766 ns/op`, `137,700–137,974 B/op`, `3,587 allocs/op` |
| `BenchmarkHalfBlocks-64` | `24,647–34,493 ns/op`, `13,376 B/op`, `12 allocs/op` | `24,455–24,874 ns/op`, `13,376 B/op`, `12 allocs/op` | `24,600–32,081 ns/op`, `13,376 B/op`, `12 allocs/op` | `23,780–25,157 ns/op`, `13,376 B/op`, `12 allocs/op` |

Notice `BenchmarkRenderMessages60-64` adds `+11.3 KB/op` (`137,700` vs `126,336 B/op`) relative to Iteration 3 purely from building interactive `LinkSpan`, OSC-8 text URL ranges, reaction pills, and link preview metadata on cache miss, while steady-state scrolling (`BenchmarkScroll60Messages-64` and `BenchmarkScroll1000Messages-64`) stays constant at `80.5–82.3 KB/op` with `chatRenderCache` hits (`0 allocs/op` inside `hashChatMessages`).

### 4.3 Final package verification and live CLI RSS

Ran after the final code edit on Post-Audit Remediation:

| Check | Result |
|---|---|
| `gofmt -l .` | Clean (empty output) |
| `go mod verify` | `all modules verified` |
| `go vet ./...` | Clean |
| `go test -race -v -count=1 ./...` | `8` packages, `197` top-level tests passed, `0` skips, `0` failures (`cmd/messenger-tui` `6`, `giphy` `13`, `media` `29`, `meta` `34`, `session` `1`, `termimg` `21`, `tui` `88`, `vnime` `5`) |
| Installed binary (`~/.local/bin/messenger-tui`) | `32,953,840 B` (`./install.sh --no-setup`, `-ldflags="-s -w" -trimpath`) |
| Read-only `--help` max RSS | `28,424 KB` (`0:00.04` elapsed, vs `25,588 KB` on `v0.0.2`) |
| Read-only 12 s `watch` max RSS | `50,092 KB` (`0:12.41` elapsed, vs `47,792 KB` over `12.39 s` on `v0.0.2`) |

## 5. Comprehensive security, concurrency, graphics, and IME audit ledger

### 5.1 Security, backend, and media decoders (resolved in Post-Audit Remediation)

1. **`OpenExternalURL` vs `safeLocalPath` URL corruption (High)**: `commands.go` `openURL` now validates `u.Hostname() != ""` and zero control/whitespace runes, calling `media.OpenExternalURL` directly (`xdg-open`) without passing `https://...` through `safeLocalPath` (which previously prefixed `./` before colons). Proven by `TestOpenExternalURL` and `openURL("https://:80")`.
2. **WebP 4 GiB RIFF `chunkLen` bomb & `decodeANMFFrame` pixel bomb (High)**: `termimg.DecodeWebPReaderWithLimits` bounds `fccANIM` to a fixed 6-byte stack array, rejects `uint64(chunkLen) > uint64(len(data))` before `make([]byte, chunkLen)`, validates canvas bounds and `maxWebPInputFrames = 2000` on pass 1, runs `webp.DecodeConfig` + `CheckImageConfig` + `cfg.Width <= fw && cfg.Height <= fh` inside `decodeANMFFrame`, and fixes 32-bit slice arithmetic (`sz > len(sub)-off`). Proven by `TestWebPPixelBombAndFrameLimit`.
3. **Animated WebP multi-frame peak RAM blowup & static WebP resolution regression (High/Low)**: Refactored `DecodeWebPReaderWithLimits` into two-pass streaming so at most one full-resolution `ANMF` frame and the compositing canvas live in memory at once, stopping decode at `lastKept`, and keeping static WebP photos at `maxPhotoSide` (`320` inline / `1280` viewer) while animated WebPs stay bounded at `maxGIFSide` (`200` / `360`).
4. **E2EE `Client.React` `c.e2ee` race / nil deref & `RestoreEncryptedHistory` nil guard (High/Medium)**: `Client.React` now snapshots `cli := c.e2eeClient()` and fails cleanly when nil. `RestoreEncryptedHistory` checks `c.device == nil || c.device.IdentityKey == nil` under `c.e2eeMu` and initializes `c.state` if nil. Proven by `TestClientReactWhenE2EENilDoesNotPanic`.
5. **Zero-click terminal escape injection via reactions & E2EE fallback URLs (High/Medium)**: `cleanReactionText` in `meta/reactions.go` strips `unicode.IsControl(r)` (both C0 and C1 `U+0080–U+009F`) and caps reactions to 32 runes. `meta/links.go` checks `unicode.IsControl(r)` in `hasControlChars`, validates `TargetID`/`TargetUsername` via `safeURLSegment` (disallowing controls, `/`, `\`, `?`, `#`, whitespace) before constructing Facebook/Instagram fallback URLs, and passes constructed URLs through `cleanShareURL`. In `tui/format.go`, `sanitize` filters `unicode.IsControl(r)`, `aggregateReactions` sanitizes `r.Emoji`, `renderLinkCard` validates `sanitizeLinkHref(lp.URL)` before emitting `ansi.SetHyperlink`, and `model.go` sanitizes `msg.emoji` in `m.notice`. Proven by `TestE2EELinkAndFacebookPostExtraction` and `TestPostMergeLinkPreviewThumbnailDeadlockAndSanitization`.
6. **XMA thumbnail fallback, `/safe_image.php` key collisions, and `ChatsEvent` suppression (Low)**: `plainXMAsOf` prefers allowlisted `checkAttachmentURL` thumbnail URLs and records a secondary candidate in `md.fallbackURL`. `plainMedia` hashes `/safe_image.php?...` query URLs to prevent proxy thumbnail collisions. `meta/client.go` no longer suppresses `ChatsEvent{}` when `len(reactions) > 0`.
7. **Config secret scrubbing (Low)**: Updated `giphyKeyAssignRe` for escaped quotes inside `giphy_api_key` and extracted raw key tokens from config bytes via `extractRawGiphyKeys` so even `redact = false` writes (`Theme`, `VideoPlayer`, `VietnameseInput`) and `LoadConfig` redact leaked key fragments in parse errors.

### 5.2 TUI, graphics, IME, and layout fixes (resolved in Post-Audit Remediation)

1. **`LinkPreview` thumbnail Catch-22 deadlock (High)**: `renderLinkCard` (`format.go`) now emits a `MediaSpan` whenever `thumbStart >= 0 && thumbLines > 0` even while `imgCols == 0 && imgRows == 0`, so unloaded and LRU-evicted link preview thumbnails enter `visibleMedia()` and auto-download via `afterUpdate()`, while `placements()` skips nil images and `ModeOff` continues suppressing thumbnail fetches cleanly. Proven by `TestPostMergeLinkPreviewThumbnailDeadlockAndSanitization`.
2. **External IME `KeyExtended` word commits triggering shortcuts or `bubbles` keymaps (High)**: Added `isExternalTextCommit(msg)` (`palette.go`), guarded top-level and overlay `switch k` statements across `model.go`, `gifsearch.go`, `reactions.go`, and `commands.go`, wired `handlePickerKeyMsg` through `m.picker.handleKey`, and routed `isExternalTextCommit` inside `routeVNKey` as `tea.PasteMsg` so committing `"enter"`, `"esc"`, `"tab"`, `"f2"`, `"ctrl+c"`, or `"up"` from an external IME inserts literal text instead of sending drafts, moving selection, or triggering hotkeys. Proven by `TestPostMergeIMEKeyExtendedAndOverlayStacking`.
3. **Stale `kittyEncodedMsg` leak & `kittyPayloads` byte cap (Medium)**: `handleKittyEncoded` now ignores completions whose ID is no longer active in `m.gfx.kittyEncoding`, enforces `maxKittyPayloadBytes = 8 MiB` alongside `maxKittyPayloadCache = 24`, `kittyEncodeCmd` updates `e.byteSize` on PNG clear, and `handleMediaReady` clears `e.err`, `sixelCrop`, `sixing*`, `kittyEncoding`, and calls `freeEntryKitty(e)` when replacing `e.img`. Proven by `TestPostMergeKittyBudgetCacheAndAttachWidths`.
4. **Popup z-order, stacking locks, and `ModeKitty`/`ModeSixel` GIF cache isolation (Medium/Low)**: Reordered `handleClick` (`pal > picker > gif > vrec > react`) to match `popup()`, cleared mutually exclusive popups across `openReactionPicker`, `startVoice`, `openPicker`, `openGifSearch`, `runCommand("search")`, and `activate`, added `m.react != nil` to `blocksMediaAutoAction`, added `shift+backspace`/`ctrl+h`, 16-rune cap, `renderScrolledInput`, and error cursor suppression to `reactions.go` + `activeCursor()`, fixed `attachBarSegments` `cw >= 74` and `cw >= 64` thresholds (verified overflow-free across `60..130`), called `m.compose.CursorEnd()` + `m.syncComposeHeight()` on failed multiline restores, clamped `renderGifSearch` `top` against `itemSlots`, aligned `nextRenderExpiry` to `time.Local`, and restricted `hashChatMessages` `frameIdx` mixing to `ModeBlocks` so Kitty/Sixel GIF ticks do not invalidate chat layout cache.

### 5.3 Honest scope limits and remaining tradeoffs

- **Live account and Konsole TTY check**: Automated verification never sent messages or ran interactive `setup`, `login`, or `restore-history`. Live `fcitx5-unikey` preedit alignment, smooth Kitty cropped image scrolling, `xdg-open` browser launch on real XMA/link cards, and one real download per attachment kind (photo, WebP, GIF, video, sticker, file, link preview) should be spot-checked interactively inside Konsole.
- **Residual architectural tradeoffs**:
  - Standard library `gif.DecodeAll` still materializes GIF frames before `DecodeGIFReaderWithLimit` subsamples them.
  - `attachmentHTTP` uses Go's default transport instead of `NewSafeHTTPClient` (gated strictly to `https://` Meta CDN suffixes).
  - `e2eeMu` wraps `RegisterE2EE`/`Connect`/`Disconnect`, rapid back-to-back reaction toggles on one message do not serialize failures, and `Custom emoji` backspace deletes one rune per press rather than a multi-codepoint ZWJ grapheme cluster.
  - Viewing an uncompressed `1280 px` photo or `360 px` / `60`-frame GIF in the full-screen viewer temporarily uses dedicated memory outside the `16 MiB` inline budget until closed.

## 6. Step-by-step debugging procedures

### 6.1 Scroll latency, chat cache misses, and `ModeKitty` animation ticks

1. Run the scroll cache, zero-alloc hash, expiry, and Kitty frame cache isolation suite:
   ```sh
   go test -v -run 'TestScrollHitsChatRenderCache|TestHashChatMessagesZeroAllocs|TestExactRenderExpiryTransitions|TestPostMergeKittyBudgetCacheAndAttachWidths' ./internal/tui
   ```
2. Verify `renderCalls` increments only on real state transitions (`selMsg`, message append, timestamp expiration, width, theme) and stays constant during scroll and during `ModeKitty` / `ModeSixel` GIF ticks.
3. Measure scroll throughput across 60-message and 1,000-message chats:
   ```sh
   go test -bench='BenchmarkScroll' -benchmem -run='^$' -count=3 ./internal/tui
   ```
4. Capture a CPU or allocation profile outside `/tmp` (using disk-backed NVMe scratch) if stutter appears:
   ```sh
   mkdir -p ~/.cache/agent-scratch/mt-prof
   go test -bench=BenchmarkScroll1000Messages -benchtime=3s -cpuprofile="$HOME/.cache/agent-scratch/mt-prof/scroll.cpu" ./internal/tui
   go tool pprof -top "$HOME/.cache/agent-scratch/mt-prof/scroll.cpu"
   rm -rf ~/.cache/agent-scratch/mt-prof
   ```

### 6.2 Memory growth, WebP/GIF bounds, and cache eviction

1. Check LRU budget, WebP chunk/frame bombs, stale payload drops, and Kitty ID reclamation tests:
   ```sh
   go test -v -run 'TestMediaEntryAndPreviewLRUEviction|TestQuitPointerSyncAndModeOffPlaceholder|TestWebP|TestPostMergeKittyBudgetCacheAndAttachWidths' ./internal/tui ./internal/termimg
   ```
2. Measure idle process RSS and GC pacing at runtime without printing chat content:
   ```sh
   GODEBUG=gctrace=1 timeout -s INT 12s ~/.local/bin/messenger-tui watch >/dev/null
   ```
3. Check on-disk cache usage and recent files:
   ```sh
   du -sh ~/.cache/messenger-tui/media
   ls -lt ~/.cache/messenger-tui/media | head -n 20
   ```

### 6.3 Terminal graphics (Kitty, Sixel, HalfBlocks, ModeOff)

1. Test terminal capability detection and standalone media rendering:
   ```sh
   messenger-tui imgtest /path/to/photo.png
   MESSENGER_TUI_IMAGES=kitty messenger-tui imgtest /path/to/anim.gif
   MESSENGER_TUI_IMAGES=sixel messenger-tui imgtest /path/to/anim.webp
   MESSENGER_TUI_IMAGES=blocks messenger-tui imgtest /path/to/photo.png
   ```
2. Capture visual terminal layout under `tmux` (half-blocks mode):
   ```sh
   tmux new -d -s mt -x 100 -y 30 "$HOME/.local/bin/messenger-tui"
   sleep 2
   tmux capture-pane -t mt -p
   tmux kill-session -t mt
   ```
3. Run cropped placement, non-starving scroll throttle, and link-preview thumbnail tests:
   ```sh
   go test -v -run 'TestScrollCrop|TestKitty|TestGifSearch.*Graphics|TestPickerPopupKitty|TestInlineVideo|TestPostMergeLinkPreviewThumbnailDeadlockAndSanitization' ./internal/tui ./internal/termimg
   ```

### 6.4 Built-in Vietnamese (`vnime`), Unikey (`fcitx5`), cursor geometry, and popups

1. Verify hardware cursor positioning, Telex/VNI rules, `KeyExtended` safety, and overlay stacking:
   ```sh
   go test -race -v -run 'TestHardwareCursor|TestIMEMultiRune|TestIMEUX|TestBuiltInVietnameseInput|TestVietnameseConfig|TestPostMergeIMEKeyExtendedAndOverlayStacking' ./internal/tui ./internal/vnime
   ```
2. When `fcitx5` intercepts `Ctrl+Space` in Konsole, press `F2` to toggle the command palette cleanly, or use `Ctrl+\` to toggle built-in Telex/VNI vs EN (`Ctrl+Space l` cycles `off` / `telex` / `vni` and persists to `config.toml`).
3. Inspect key/IME events locally with debug logging (remove the log immediately after inspecting):
   ```sh
   MESSENGER_TUI_DEBUG=1 messenger-tui
   tail -n 50 ~/.config/messenger-tui/debug.log
   rm -f ~/.config/messenger-tui/debug.log
   ```

### 6.5 E2EE, reactions, link previews, downloads, and external tools

1. Verify runtime dependencies:
   ```sh
   command -v google-chrome ffmpeg ffprobe ffplay mpv pw-play pw-record wl-copy qdbus6 xdg-open
   ```
2. Run read-only CLI checks (safe against live Meta state, never use `send` during diagnostics):
   ```sh
   messenger-tui whoami
   messenger-tui chats --more 1
   messenger-tui history "<chat-name>" --limit 10
   ```
3. Run backend concurrency, reaction sanitization, WebP, SSRF, and attachment host tests:
   ```sh
   go test -race -v ./internal/meta ./internal/media ./internal/giphy ./internal/termimg
   ```
4. If Meta introduces a new legitimate CDN suffix and an attachment fails with `refusing attachment from unexpected host`, confirm ownership of the hostname, add its suffix to `attachmentHostSuffixes` in `internal/meta/media.go`, re-run tests, and rebuild.

## 7. Manual commands quick reference

Build, verify, benchmark, and install:

```sh
gofmt -w .
go mod verify
go vet ./...
go test -race -count=1 ./...
go test -bench=. -benchmem -run='^$' -count=3 ./internal/tui ./internal/termimg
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

Keybindings and mouse reference:

- `Ctrl+Space` or `F2`: open/close command palette (`Backspace` keeps search open until empty, click executes row).
- `Ctrl+\` / `Ctrl+Space l` / attach-bar `EN`/`TELEX`/`VNI` badge: toggle or cycle built-in Vietnamese Telex/VNI mode.
- `Messages`: `[` `]` select message, `{` `}` jump attachments/links, `e` or right-click message to react, `1-9` preset / `0` remove / `Tab` custom emoji, click reaction pill to toggle, click link/card/URL to open via `xdg-open`, `Enter`/`o` view/play, `O` pop out externally.
- `Compose`: `Enter` send, `Alt+Enter` newline, height grows automatically (`2..5` rows), per-chat drafts persist automatically (`Draft · ...`).
- `Photo / GIF Viewer`: `←` / `→` (`h` / `l`) navigate chat visuals (`i/N` header counter), `Space` pause/resume GIF, `O` external viewer, `Esc` close.
- `File Picker` and `GIPHY Search`: left-click selects row, `Enter` sends, filter/path inputs scroll horizontally keeping bar cursor aligned.

Upstream sync, multi-remote push, and rollback:

```sh
# Preview upstream changes
git fetch origin
git log --oneline main..origin/main

# Fast-forward clean upstream base and merge onto customization
git switch main
git merge --ff-only origin/main
git switch feature/ttnguyen-customization
git merge main

# Push customization branch to upstream and personal remotes
git push -u origin feature/ttnguyen-customization
git push personal feature/ttnguyen-customization

# Roll back installed binary to clean upstream main
git switch main && ./install.sh --no-setup
```
