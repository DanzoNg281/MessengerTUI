# Local customization: audit, changes, evidence, and runbook

Branch: `feature/ttnguyen-customization` (based on upstream `main` at 49e892d).
Upstream is a teammate's project. `main` is kept untouched so upstream changes can be compared and merged cleanly.
Nothing here was pushed. `origin` still points at the teammate's repository, so do not push this branch there.

Audit date: 2026-12-15. Vulnerability data is from the Go vulnerability database on that date.

## 1. What the project is

A Go terminal client for personal Facebook Messenger, including end-to-end encrypted chats.
It uses the unofficial, reverse-engineered `mautrix-meta` library, which breaks Meta's terms of service.
The account could be checked or locked, and the library can break whenever Meta changes things.
The library is AGPL-3.0, so any distribution of this code must also be AGPL-3.0.

## 2. Complete stack

Language and build:

- Go 1.27 (pinned here to toolchain go1.27.5), cgo enabled, gcc required (go-sqlite3).

Direct libraries:

| Purpose | Module |
|---|---|
| TUI framework | `charm.land/bubbletea/v2`, `bubbles/v2`, `lipgloss/v2`, `charmbracelet/x/ansi` |
| Facebook Messenger (plain chats) | `go.mau.fi/mautrix-meta` (`pkg/messagix`), pinned to an unreleased snapshot |
| Encrypted chats | `go.mau.fi/whatsmeow`, `go.mau.fi/libsignal`, `mattn/go-sqlite3` (key store) |
| Browser sign-in | `chromedp/chromedp`, `chromedp/cdproto` (drives your installed Chrome) |
| HTTP, TLS fingerprint, QUIC | `beeper/req/v3` (a fork, set by `replace` in go.mod), `refraction-networking/utls`, `quic-go` |
| Misc | `BurntSushi/toml`, `rs/zerolog`, `sahilm/fuzzy`, `golang.org/x/{image,term,text,net,crypto}` |

External programs found at runtime:

- `google-chrome` for sign-in (own profile directory, not your daily profile).
- `ffmpeg`, `ffprobe`, `ffplay` for posters, inline video, voice conversion, pop-out playback.
- `pw-play`, `pw-record` (or paplay, aplay) for voice notes.
- `wl-copy`, `qdbus6` (Klipper), `xdg-open` for clipboard and opening attachments.

Network destinations in the project's own code: `facebook.com` (sign-in), `giphy.com`, `api.giphy.com`, `media1.giphy.com`.
All other traffic is made by `mautrix-meta` and `whatsmeow` to Meta. There is no telemetry or analytics code.

Files on disk (all 0700 directories, 0600 files):

| Path | Contents | Sensitivity |
|---|---|---|
| `~/.config/messenger-tui/session.json` | Facebook cookies `c_user`, `xs`, `datr` | Equivalent to being logged in as you |
| `~/.config/messenger-tui/e2ee.db` | Encryption keys | High |
| `~/.config/messenger-tui/state.json` | Device ID, history enrollment | Medium |
| `~/.config/messenger-tui/config.toml` | Theme, categories, optional GIPHY key | Low to medium |
| `~/.config/messenger-tui/browser-profile/` | Chrome profile used for sign-in | High |
| `~/.config/messenger-tui/debug.log` | Only with `MESSENGER_TUI_DEBUG=1` | May contain chat metadata |
| `~/.cache/messenger-tui/media/` | Downloaded attachments | Private chat content |

Keep `~/.config/messenger-tui` out of backups and sync folders. The 6-digit PIN is used once and is never stored.

## 3. Original audit findings (before any change)

| # | Finding | Severity | Status on this branch |
|---|---|---|---|
| 1 | Repo and notes belong to another person, remote points at theirs | Process | Branch created, remote left alone |
| 2 | Holds a full Facebook session by design | Inherent | Mitigated by file modes, documented, nothing stored yet |
| 3 | Six reachable vulnerabilities (CPU, memory, panic types, no code execution) | Medium | Fixed |
| 4 | Attachment URLs fetched from any host the server names | Low to medium | Restricted to Meta hosts over HTTPS |
| 5 | ffmpeg run on untrusted media with its default protocol list | Low | Whitelisted to `file,pipe` (defense in depth) |
| 6 | CI actions pinned to floating tags | Low | Pinned by commit SHA |
| 7 | `AGENTS.md` tracked although listed in `.gitignore` | Hygiene | Untracked, file kept on disk |

Not found: telemetry, shell injection (arguments are passed as arrays), `InsecureSkipVerify`, `unsafe`, secrets in git history, tracked credentials.

## 4. Changes (one commit plus this document)

1. `go.mod`, `go.sum`: `x/net` 0.62.0 to 0.64.0, `brotli` 1.2.4 to 1.2.7, `klauspost/compress` 1.20.0 to 1.20.2, `x/crypto` 0.59.0 to 0.60.0 (pulled in by x/net). Added `toolchain go1.27.5`.
2. `internal/media/media.go`, `internal/media/video.go`: `-protocol_whitelist file,pipe` before every ffmpeg and ffprobe input.
3. `internal/meta/media.go`: `checkAttachmentURL` allows only `https` and hosts ending in `fbcdn.net`, `facebook.com`, `fbsbx.com`, `messenger.com`, `cdninstagram.com`, `fb.com`. A separate HTTP client applies the same check to every redirect and caps redirects at 5. User-pasted GIF links (`FetchURL`) still use the original client and are unaffected.
4. `internal/meta/media_host_test.go`: unit test for the URL check and a behavioral test with a real local server.
5. `.github/workflows/*.yml`: actions pinned by SHA (tag kept in a comment).
6. `AGENTS.md`: removed from git tracking only.

## 5. Evidence: is it better than `main`

All numbers come from the commands in section 7. Same machine, same day.

| Metric | `main` | Branch | Result |
|---|---|---|---|
| Reachable vulnerabilities (govulncheck) | 6 | 0 | Better |
| `go mod verify` | all verified | all verified | Same |
| Tests passing, `-race` | 165 | 167 | Better (2 new, 0 failed) |
| `go vet` | clean | clean | Same |
| Binary size | 43,869,624 B (go1.27.4) | 43,923,976 B (go1.27.5) | +54 KB (+0.12 percent) |
| Package count in build | 744 | 745 | +1 |
| Startup, `--help`, 50 runs | 7 ms | 7 ms | Same |
| `--help` output | hash 5d3d7e879e84 | hash 5d3d7e879e84 | Identical |
| Fetch from a local HTTP server via attachment URL | server hit once | server hit 0 times, refused | Better |
| ffmpeg poster, rawvideo stream, ffprobe JSON, AAC convert output | hashes `07da0c2a…`, `333f59a2…`, `c4992acd…`, 2.0 s | identical hashes and duration | No behavior change |

Honest limits of the evidence:

- The ffmpeg flag adds little today. FFmpeg 8.0.1 already blocks playlist-based network and local-file tricks by default (`Protocol 'http' not on whitelist`, `Unsafe file name`). The flag only changes the outcome when a network URL reaches `-i` directly (measured: 1 server hit without, 0 with) and on older ffmpeg builds. Treat it as defense in depth, not a measured fix.
- The attachment allowlist was verified against a local server and a unit test, not against live Meta traffic. The reverse-engineered library takes attachment URLs from server responses and does not hard-code hosts.
- Nothing was tested against a real signed-in account, and the TUI has not been viewed in a real Konsole by an agent (upstream note, still true).
- CI workflows were edited but could not be run here.

## 6. Regression review

| Area | Risk | Assessment |
|---|---|---|
| Attachment host allowlist | A legitimate attachment on an unlisted Meta host is refused | Possible. The error names the host. Add its suffix to `attachmentHostSuffixes` in `internal/meta/media.go`. Photos, videos, files and stickers all pass through this check, so test one of each after first sign-in. |
| Sent media with `url = "local"` | Previously failed on a cache miss, now fails with a refusal message | No behavior regression, only a different error. The normal path returns the cached file before any download. |
| E2EE attachments | Use `transport`, not `url` | Not affected by the allowlist. |
| ffmpeg whitelist | Local files or pipes only | Output hashes are identical in tests. `ffplay` playback paths were not changed. |
| Dependency bumps | Patch-level releases of x/net, brotli, compress, x/crypto | All tests pass with `-race`. No API change. |
| `toolchain go1.27.5` | Anyone with an older Go needs network once to fetch it | `install.sh` only checks for Go 1.27 or newer, so it still works. Offline machines with go1.27.4 will fail until Go is updated. |
| `AGENTS.md` untracked | Merging upstream later can raise a modify/delete conflict | Resolve with `git rm --cached AGENTS.md` and keep the file. |
| CI SHA pins | Pins go stale | Update deliberately, see section 8. |

No regression was found in the tests, build, startup time, help output, or ffmpeg output. The one genuine risk is a false refusal of an unlisted Meta host, which cannot be ruled out without live traffic.

## 7. Reproduce the comparison

Run from the project directory. Use a scratch directory outside the repo for the baseline.

```sh
SCR=~/.cache/agent-scratch/<your-session>/cmp          # any disk-backed scratch path
mkdir -p $SCR/base && git archive main | tar -x -C $SCR/base

# supply chain
go mod verify
GOBIN=$SCR/bin go install golang.org/x/vuln/cmd/govulncheck@latest
(cd $SCR/base && GOTOOLCHAIN=go1.27.4 $SCR/bin/govulncheck ./...)     # main: 6 findings
GOTOOLCHAIN=go1.27.5 $SCR/bin/govulncheck ./...                       # branch: none

# tests, counts and race detector
go vet ./... && go test -race -count=1 ./...

# binaries, same flags as install.sh
(cd $SCR/base && go build -trimpath -o $SCR/bin/mt_main ./cmd/messenger-tui)
go build -trimpath -o $SCR/bin/mt_branch ./cmd/messenger-tui
ls -l $SCR/bin/mt_*; $SCR/bin/mt_main --help | sha256sum; $SCR/bin/mt_branch --help | sha256sum

# diffs
git diff --stat main
git diff main -- go.mod
```

Allowlist behavior: `go test -run 'CheckAttachmentURL|RefusesNonMeta' -v ./internal/meta`.
To see the old behavior, copy that test into the `main` copy under `$SCR/base/internal/meta/`, remove the `refusing` assertion, and log the server hit count (it is 1).

ffmpeg behavior: generate a clip with `ffmpeg -f lavfi -i testsrc=duration=3:size=320x240:rate=15 -pix_fmt yuv420p t.mp4`.
Run the poster, rawvideo, ffprobe and convert commands from `internal/media/video.go` once without and once with `-protocol_whitelist file,pipe` and compare `sha256sum` of the output.
In zsh, put the flag in an array (`W=(-protocol_whitelist file,pipe)` then `$W`), because zsh does not split unquoted variables.

## 8. Operations runbook

Build, install, uninstall:

```sh
./install.sh --no-setup            # builds to ~/.local/bin/messenger-tui, copies no personal files
./install.sh --uninstall           # removes binary, asks before deleting config and cache
messenger-tui setup                # YOU run this: Chrome sign-in with 2FA, PIN, optional GIPHY key
messenger-tui setup --relogin      # refresh an expired session
messenger-tui logout               # removes session, browser profile, media cache
```

Read-only checks after sign-in (these never send anything): `messenger-tui whoami`, `chats`, `history <chat> --limit 5`, `watch`.
Do not use `send` while testing.

Debugging:

1. `MESSENGER_TUI_DEBUG=1 messenger-tui` writes `~/.config/messenger-tui/debug.log` (0600). Delete it afterwards, it can hold chat metadata.
2. Images look wrong: try `MESSENGER_TUI_IMAGES=blocks` (or `kitty`, `sixel`, `off`).
3. Colors: `NO_COLOR=1`. Theme: Ctrl+Space then `t`.
4. Visual check without a real terminal: `tmux new -d -s mt -x 130 -y 40 messenger-tui`, then `tmux capture-pane -t mt -p`. Tmux shows half-block images only.
5. "refusing attachment from unexpected host X": confirm X is Meta-owned, then add its suffix to `attachmentHostSuffixes`, rebuild, rerun the tests.
6. Encrypted chats empty: older encrypted history needs `restore-history` with the PIN.
7. Session expired or checkpoint: run `setup --relogin`. If Facebook shows a security checkpoint, resolve it in a normal browser first.
8. Tool missing messages: check `command -v ffmpeg ffprobe ffplay pw-play pw-record wl-copy xdg-open`.
9. Build fails on sqlite: confirm `gcc --version` and `CGO_ENABLED=1`.
10. Avoid rapid polling or scripted loops against Meta. That risks flagging the account.

Staying current with upstream (read-only until you decide):

```sh
git fetch origin                       # read-only
git log --oneline main..origin/main    # what the teammate changed
git switch main && git merge --ff-only origin/main
git switch feature/ttnguyen-customization && git rebase main   # or merge, resolve AGENTS.md as noted above
go mod verify && go vet ./... && go test -race -count=1 ./... && govulncheck ./...
./install.sh --no-setup                # reinstall the binary
```

Updating CI pins: `gh api repos/actions/checkout/git/ref/tags/<tag> --jq .object.sha`, paste the SHA, keep `# <tag>` after it.

Rollback: `git switch main && ./install.sh --no-setup` installs the original code. The branch stays intact.

## 9. Open items

- Test one photo, one video, one file and one sticker after sign-in to confirm the allowlist.
- Move to a tagged `mautrix-meta` release when one exists and re-run the audit.
- Decide whether to send the vulnerability bumps and the allowlist to the teammate upstream.
- Re-run `govulncheck` periodically. New findings appear as the database updates.
