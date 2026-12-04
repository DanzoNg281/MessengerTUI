#!/usr/bin/env bash
# install.sh - Build and install messenger-tui from clean source.
# Never copies or bundles any personal session, key, config, or cache files.

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PREFIX="${HOME}/.local"
NO_SETUP=0
UNINSTALL=0

if [[ -t 1 && -z "${NO_COLOR:-}" ]]; then
	C_BOLD=$'\033[1m'
	C_BLUE=$'\033[34m'
	C_GREEN=$'\033[32m'
	C_YELLOW=$'\033[33m'
	C_RED=$'\033[31m'
	C_RESET=$'\033[0m'
else
	C_BOLD=""
	C_BLUE=""
	C_GREEN=""
	C_YELLOW=""
	C_RED=""
	C_RESET=""
fi

info()  { printf '%s==>%s %s\n' "${C_BLUE}${C_BOLD}" "${C_RESET}" "$*"; }
ok()    { printf '%s  ✓%s %s\n' "${C_GREEN}${C_BOLD}" "${C_RESET}" "$*"; }
warn()  { printf '%s  !%s %s\n' "${C_YELLOW}${C_BOLD}" "${C_RESET}" "$*"; }
err()   { printf '%serror:%s %s\n' "${C_RED}${C_BOLD}" "${C_RESET}" "$*" >&2; }

usage() {
	cat <<'EOF'
messenger-tui installer

Builds messenger-tui from source and installs the binary into <prefix>/bin.
Personal credentials, encryption keys, and config files are never copied.

Usage:
  ./install.sh [options]

Options:
  --prefix DIR    Install prefix (default: ~/.local, binary goes in DIR/bin)
  --no-setup      Build and install only, skipping interactive first-time setup
  --uninstall     Remove the installed binary and optionally delete local data
  -h, --help      Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
	case "$1" in
		--prefix)
			if [[ $# -lt 2 || -z "${2:-}" ]]; then
				err "--prefix requires a directory argument"
				exit 2
			fi
			PREFIX="$2"
			shift 2
			;;
		--prefix=*)
			PREFIX="${1#*=}"
			if [[ -z "$PREFIX" ]]; then
				err "--prefix requires a non-empty directory argument"
				exit 2
			fi
			shift
			;;
		--no-setup)
			NO_SETUP=1
			shift
			;;
		--uninstall)
			UNINSTALL=1
			shift
			;;
		-h|--help)
			usage
			exit 0
			;;
		*)
			err "unknown option: $1"
			usage >&2
			exit 2
			;;
	esac
done

BINDIR="${PREFIX}/bin"
BIN="${BINDIR}/messenger-tui"

uninstall_app() {
	info "Uninstalling messenger-tui"
	if [[ -e "$BIN" ]]; then
		rm -f "$BIN"
		ok "Removed ${BIN}"
	else
		warn "No binary found at ${BIN}"
	fi

	local data_dirs=()
	local xdg_cfg="${XDG_CONFIG_HOME:-${HOME}/.config}/messenger-tui"
	local xdg_cache="${XDG_CACHE_HOME:-${HOME}/.cache}/messenger-tui"
	[[ -d "$xdg_cfg" ]] && data_dirs+=("$xdg_cfg")
	[[ -d "$xdg_cache" ]] && data_dirs+=("$xdg_cache")

	if [[ "$(uname -s)" == "Darwin" ]]; then
		local mac_cfg="${HOME}/Library/Application Support/messenger-tui"
		local mac_cache="${HOME}/Library/Caches/messenger-tui"
		[[ -d "$mac_cfg" ]] && data_dirs+=("$mac_cfg")
		[[ -d "$mac_cache" ]] && data_dirs+=("$mac_cache")
	fi

	if [[ ${#data_dirs[@]} -eq 0 ]]; then
		ok "No local config or cache directories found"
		return 0
	fi

	printf '\nLocal messenger-tui data directories on this computer:\n'
	for d in "${data_dirs[@]}"; do
		printf '  - %s\n' "$d"
	done

	if [[ -t 0 && -t 1 ]]; then
		local reply=""
		printf 'Delete these local session, encryption key, config, and cache directories too? [y/N] '
		read -r reply || true
		case "$reply" in
			[yY]|[yY][eE][sS])
				for d in "${data_dirs[@]}"; do
					rm -rf "$d"
					ok "Removed ${d}"
				done
				;;
			*)
				info "Kept local config and cache directories"
				;;
		esac
	else
		info "Non-interactive shell detected, keeping local config and cache directories"
	fi
}

if [[ "$UNINSTALL" -eq 1 ]]; then
	uninstall_app
	exit 0
fi

print_missing_build_deps() {
	cat >&2 <<'EOF'

messenger-tui needs Go 1.26+ and a C compiler (used by go-sqlite3 for local
end-to-end encryption key storage).

Install them with your package manager:
  Ubuntu / Debian:  sudo apt update && sudo apt install -y golang-go build-essential
                    (if your distro packages Go < 1.26, install from https://go.dev/dl/)
  Fedora:           sudo dnf install -y golang gcc
  Arch Linux:       sudo pacman -S --needed go gcc
  openSUSE:         sudo zypper install -y go gcc
  macOS (Homebrew): brew install go && xcode-select --install
EOF
}

check_build_tools() {
	info "Checking build requirements"
	local missing=0

	if ! command -v go >/dev/null 2>&1; then
		err "Go is not installed (need Go >= 1.26)"
		missing=1
	else
		local raw_ver=""
		raw_ver="$(go env GOVERSION 2>/dev/null || go version)"
		if [[ "$raw_ver" =~ go([0-9]+)\.([0-9]+) ]]; then
			local major="${BASH_REMATCH[1]}"
			local minor="${BASH_REMATCH[2]}"
			if (( major < 1 || (major == 1 && minor < 26) )); then
				err "Found ${raw_ver}, but messenger-tui requires Go >= 1.26"
				missing=1
			else
				ok "Go toolchain: ${raw_ver}"
			fi
		else
			warn "Could not parse Go version (${raw_ver}), continuing"
		fi
	fi

	local cc_bin=""
	if [[ -n "${CC:-}" ]] && command -v "$CC" >/dev/null 2>&1; then
		cc_bin="$CC"
	elif command -v gcc >/dev/null 2>&1; then
		cc_bin="gcc"
	elif command -v cc >/dev/null 2>&1; then
		cc_bin="cc"
	elif command -v clang >/dev/null 2>&1; then
		cc_bin="clang"
	fi

	if [[ -z "$cc_bin" ]]; then
		err "No C compiler found (gcc or cc is required by go-sqlite3 for E2EE)"
		missing=1
	else
		ok "C compiler: ${cc_bin}"
	fi

	if [[ "$missing" -ne 0 ]]; then
		print_missing_build_deps
		exit 1
	fi
}

check_runtime_tools() {
	info "Checking browser and optional media tools"

	local browser_found=""
	if [[ -n "${MESSENGER_TUI_BROWSER:-}" ]]; then
		if [[ -x "${MESSENGER_TUI_BROWSER}" ]] || command -v "${MESSENGER_TUI_BROWSER}" >/dev/null 2>&1; then
			browser_found="${MESSENGER_TUI_BROWSER} (from MESSENGER_TUI_BROWSER)"
		else
			warn "MESSENGER_TUI_BROWSER is set to '${MESSENGER_TUI_BROWSER}', which was not found"
		fi
	fi

	if [[ -z "$browser_found" ]]; then
		for candidate in google-chrome google-chrome-stable chromium chromium-browser brave-browser; do
			if command -v "$candidate" >/dev/null 2>&1; then
				browser_found="$candidate"
				break
			fi
		done
	fi

	if [[ -z "$browser_found" && "$(uname -s)" == "Darwin" ]]; then
		for app_bin in \
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" \
			"/Applications/Chromium.app/Contents/MacOS/Chromium" \
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser"; do
			if [[ -x "$app_bin" ]]; then
				browser_found="$app_bin"
				break
			fi
		done
	fi

	if [[ -n "$browser_found" ]]; then
		ok "Browser for sign-in: ${browser_found}"
	else
		warn "No Chrome, Chromium, or Brave browser detected yet"
		printf '    Install Google Chrome or Chromium before running sign-in, or set MESSENGER_TUI_BROWSER.\n'
	fi

	local have_ffmpeg=0
	local have_ffplay=0
	command -v ffmpeg >/dev/null 2>&1 && have_ffmpeg=1
	command -v ffplay >/dev/null 2>&1 && have_ffplay=1

	if [[ "$have_ffmpeg" -eq 1 && "$have_ffplay" -eq 1 ]]; then
		ok "Media tools: ffmpeg + ffplay installed (video thumbnails, video playback, and voice clips ready)"
	elif [[ "$have_ffmpeg" -eq 1 ]]; then
		warn "ffmpeg is installed, while ffplay is missing (pop-out video player needs ffplay)"
	else
		warn "Optional: install ffmpeg (with ffplay) for video thumbnails, video playback, and voice recording"
	fi

	local audio_tools=()
	for tool in pw-play pw-record paplay parecord arecord afplay; do
		if command -v "$tool" >/dev/null 2>&1; then
			audio_tools+=("$tool")
		fi
	done
	if [[ ${#audio_tools[@]} -gt 0 ]]; then
		ok "Audio helpers detected: ${audio_tools[*]}"
	else
		warn "Optional: install pipewire-utils (pw-play/pw-record) or pulseaudio-utils (paplay/parecord) for voice notes"
	fi
}

build_and_install() {
	info "Building messenger-tui from clean source"
	mkdir -p "$BINDIR"
	rm -f "$BIN"
	(
		cd "$SCRIPT_DIR"
		CGO_ENABLED=1 go build -trimpath -o "$BIN" ./cmd/messenger-tui
	)
	chmod 0755 "$BIN"
	ok "Installed ${BIN}"
}

check_path_hint() {
	case ":${PATH}:" in
		*":${BINDIR}:"*)
			;;
		*)
			printf '\n'
			warn "${BINDIR} is not in your PATH yet"
			local shell_name
			shell_name="$(basename "${SHELL:-sh}")"
			case "$shell_name" in
				zsh)
					printf '    Add this line to ~/.zshrc and open a new terminal:\n'
					printf '      export PATH="%s:$PATH"\n' "$BINDIR"
					;;
				fish)
					printf '    Run this once in fish:\n'
					printf '      fish_add_path "%s"\n' "$BINDIR"
					;;
				*)
					printf '    Add this line to ~/.bashrc (or ~/.profile) and open a new terminal:\n'
					printf '      export PATH="%s:$PATH"\n' "$BINDIR"
					;;
			esac
			;;
	esac
}

maybe_run_setup() {
	if [[ "$NO_SETUP" -eq 1 ]]; then
		printf '\n'
		info "Build complete (--no-setup). Run '${BIN} setup' when you are ready to sign in."
		return 0
	fi

	if [[ ! -t 0 || ! -t 1 ]]; then
		printf '\n'
		info "Build complete. Run '${BIN} setup' in an interactive terminal to sign in."
		return 0
	fi

	printf '\n'
	local reply=""
	printf 'Start first-time setup (browser login + encrypted chat PIN) now? [Y/n] '
	read -r reply || true
	case "$reply" in
		""|[yY]|[yY][eE][sS])
			printf '\n'
			"$BIN" setup
			;;
		*)
			info "Skipped setup for now. Run '${BIN} setup' or '${BIN}' whenever you are ready."
			;;
	esac
}

check_build_tools
check_runtime_tools
build_and_install
check_path_hint
maybe_run_setup
