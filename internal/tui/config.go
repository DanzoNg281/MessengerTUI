package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
)

// Category is a user-defined sidebar group.
type Category struct {
	Name  string   `toml:"name"`
	Chats []string `toml:"chats"` // chat IDs or exact chat names (case-insensitive)
}

const (
	VideoPlayerTerminal = "terminal"
	VideoPlayerFFplay   = "ffplay"

	VietnameseInputOff   = "off"
	VietnameseInputTelex = "telex"
	VietnameseInputVNI   = "vni"
)

// Config is ~/.config/messenger-tui/config.toml.
type Config struct {
	Theme           string            `toml:"theme"`
	RecentCount     int               `toml:"recent_count"`
	GiphyAPIKey     string            `toml:"giphy_api_key"`
	VideoPlayer     string            `toml:"video_player"`
	VietnameseInput string            `toml:"vietnamese_input"`
	Notifications   string            `toml:"notifications"`
	ManualRead      bool              `toml:"manual_read"`
	Compact         bool              `toml:"compact_sidebar"`
	Pinned          []int64           `toml:"pinned"`
	Muted           []int64           `toml:"muted"`
	Shortcuts       map[string]string `toml:"shortcuts"`
	Categories      []Category        `toml:"category"`
}

// EffectiveVideoPlayer returns the active video playback mode ("terminal" or "ffplay").
func (c Config) EffectiveVideoPlayer() string {
	if strings.EqualFold(strings.TrimSpace(c.VideoPlayer), VideoPlayerFFplay) {
		return VideoPlayerFFplay
	}
	return VideoPlayerTerminal
}

// EffectiveVietnameseInput returns the active built-in Vietnamese input mode ("off", "telex", or "vni").
func (c Config) EffectiveVietnameseInput() string {
	switch strings.ToLower(strings.TrimSpace(c.VietnameseInput)) {
	case VietnameseInputTelex:
		return VietnameseInputTelex
	case VietnameseInputVNI:
		return VietnameseInputVNI
	default:
		return VietnameseInputOff
	}
}

// DefaultConfig is used when the file is missing or a key is left out.
func DefaultConfig() Config { return Config{RecentCount: 10, Notifications: "off"} }

const exampleConfig = `# messenger-tui configuration
#
# Lines starting with # are comments. Remove the # to use a setting.

# Color theme: "messenger" (dark, default), "light" or "dracula".
# Ctrl+Space then t switches themes and saves the choice here.
# theme = "messenger"

# How many chats the "Recent" section shows (0 hides it). Default: 10.
# recent_count = 10
# compact_sidebar = false
# notifications = "off"  # off, private, sender, preview
# manual_read = false
# pinned = []
# muted = []
# shortcuts = { "alt+s" = "settings", "alt+f" = "find" }

# GIPHY API key for live GIF search (Ctrl+Space g or Ctrl+G).
# Get a free key at https://developers.giphy.com/ or set GIPHY_API_KEY instead.
# giphy_api_key = ""

# Video playback mode: "terminal" (in-terminal player, default) or "ffplay" (pop-out window).
# Ctrl+Space then p switches modes and saves the choice here.
# video_player = "terminal"

# Built-in Vietnamese input method: "off" (default), "telex", or "vni".
# Ctrl+\ toggles Vietnamese/English typing, and Ctrl+Space then l cycles modes and saves here.
# vietnamese_input = "off"

# Custom sidebar categories. Match chats by their numeric ID (see
# "messenger-tui chats") or by their exact name (not case-sensitive).
# A chat listed here moves out of "People"/"Groups" into this category.
# Categories appear in the order written here.
#
# [[category]]
# name = "Family"
# chats = ["Mom", "Dad", "100001234567890"]
#
# [[category]]
# name = "Work"
# chats = ["Project team"]
`

// ParseConfig parses config.toml contents.
func ParseConfig(data []byte) (Config, error) {
	cfg := DefaultConfig()
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return DefaultConfig(), err
	}
	if undec := md.Undecoded(); len(undec) > 0 {
		keys := make([]string, len(undec))
		for i, k := range undec {
			keys[i] = k.String()
		}
		sort.Strings(keys)
		return DefaultConfig(), fmt.Errorf("unknown setting(s): %s", strings.Join(keys, ", "))
	}
	if cfg.RecentCount < 0 {
		cfg.RecentCount = 0
	}
	switch cfg.Notifications {
	case "off", "private", "sender", "preview":
	default:
		return DefaultConfig(), errors.New("notifications must be off, private, sender, or preview")
	}
	for k, id := range cfg.Shortcuts {
		if !validShortcut(k, id) {
			return DefaultConfig(), fmt.Errorf("invalid shortcut %q for %q", k, id)
		}
	}
	vp := strings.ToLower(strings.TrimSpace(cfg.VideoPlayer))
	switch vp {
	case "", VideoPlayerTerminal, VideoPlayerFFplay:
		cfg.VideoPlayer = vp
	default:
		return DefaultConfig(), fmt.Errorf("invalid video_player %q (want %q or %q)", cfg.VideoPlayer, VideoPlayerTerminal, VideoPlayerFFplay)
	}
	vn := strings.ToLower(strings.TrimSpace(cfg.VietnameseInput))
	switch vn {
	case "", VietnameseInputOff, VietnameseInputTelex, VietnameseInputVNI:
		cfg.VietnameseInput = vn
	default:
		return DefaultConfig(), fmt.Errorf("invalid vietnamese_input %q (want %q, %q, or %q)", cfg.VietnameseInput, VietnameseInputOff, VietnameseInputTelex, VietnameseInputVNI)
	}
	for i := range cfg.Categories {
		cat := &cfg.Categories[i]
		cat.Name = strings.TrimSpace(cat.Name)
		if cat.Name == "" {
			return DefaultConfig(), fmt.Errorf("category #%d has no name", i+1)
		}
		refs := cat.Chats[:0]
		for _, r := range cat.Chats {
			if r = strings.TrimSpace(r); r != "" {
				refs = append(refs, r)
			}
		}
		cat.Chats = refs
	}
	return cfg, nil
}

// LoadConfig reads the config file, creating a commented example the first
// time. created reports whether the example was just written.
func LoadConfig(path string) (cfg Config, created bool, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return DefaultConfig(), false, err
		}
		if err := os.WriteFile(path, []byte(exampleConfig), 0o600); err != nil {
			return DefaultConfig(), false, err
		}
		return DefaultConfig(), true, nil
	} else if err != nil {
		return DefaultConfig(), false, err
	}
	cfg, err = ParseConfig(data)
	if err != nil {
		return cfg, false, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, false, nil
}

var (
	activeGiphyKeyLine    = regexp.MustCompile(`(?m)^[ \t]*giphy_api_key[ \t]*=.*$`)
	commentedGiphyKeyLine = regexp.MustCompile(`(?m)^[ \t]*#[ \t]*giphy_api_key[ \t]*=.*$`)
	tomlTableHeaderLine   = regexp.MustCompile(`(?m)^[ \t]*\[`)
)

// WriteGiphyAPIKey writes or updates giphy_api_key in config.toml atomically
// with 0600 permissions (creating the parent directory with 0700 and seeding
// from exampleConfig when the file does not exist yet). Existing settings and
// categories are preserved, and the result is validated with ParseConfig
// before touching disk.
func WriteGiphyAPIKey(path, key string) error {
	key = strings.TrimSpace(key)
	for _, r := range key {
		if unicode.IsControl(r) {
			return errors.New("invalid GIPHY API key: contains control characters")
		}
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		data = []byte(exampleConfig)
	} else if err != nil {
		return err
	}

	line := "giphy_api_key = " + strconv.Quote(key)
	s := string(data)
	preambleEnd := len(s)
	if loc := tomlTableHeaderLine.FindStringIndex(s); loc != nil {
		preambleEnd = loc[0]
	}

	if loc := activeGiphyKeyLine.FindStringIndex(s[:preambleEnd]); loc != nil {
		s = s[:loc[0]] + line + s[loc[1]:]
	} else if loc := commentedGiphyKeyLine.FindStringIndex(s[:preambleEnd]); loc != nil {
		s = s[:loc[0]] + line + s[loc[1]:]
	} else if strings.HasSuffix(s[:preambleEnd], "\n") || preambleEnd == 0 {
		if preambleEnd == 0 {
			s = line + "\n\n" + s
		} else {
			s = line + "\n" + s
		}
	} else {
		s = line + "\n" + s
	}
	if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}

	parsed, err := ParseConfig([]byte(s))
	if err != nil {
		msg := err.Error()
		if key != "" {
			msg = strings.ReplaceAll(msg, strconv.Quote(key), `"[REDACTED]"`)
			msg = strings.ReplaceAll(msg, key, "[REDACTED]")
		}
		return fmt.Errorf("validating updated config: %s", msg)
	}
	if parsed.GiphyAPIKey != key {
		return errors.New("validating updated config: giphy_api_key round-trip mismatch")
	}

	dir := filepath.Dir(path)
	_, dirStatErr := os.Stat(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if errors.Is(dirStatErr, os.ErrNotExist) {
		_ = os.Chmod(dir, 0o700)
	}

	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.WriteString(s); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
