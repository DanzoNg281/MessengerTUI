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

	"github.com/truong/messenger-tui/internal/media"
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
	Theme           string     `toml:"theme"`
	RecentCount     int        `toml:"recent_count"`
	GiphyAPIKey     string     `toml:"giphy_api_key"`
	VideoPlayer     string     `toml:"video_player"`
	VietnameseInput string     `toml:"vietnamese_input"`
	Categories      []Category `toml:"category"`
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
func DefaultConfig() Config { return Config{RecentCount: 10} }

const exampleConfig = `# messenger-tui configuration
#
# Lines starting with # are comments. Remove the # to use a setting.

# Color theme: "messenger" (dark, default), "light" or "dracula".
# Ctrl+Space then t switches themes and saves the choice here.
# theme = "messenger"

# How many chats the "Recent" section shows (0 hides it). Default: 10.
# recent_count = 10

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
	raw := strings.TrimPrefix(string(data), "\xef\xbb\xbf")
	cfg := DefaultConfig()
	md, err := toml.Decode(raw, &cfg)
	if err != nil {
		return DefaultConfig(), errors.New(scrubConfigSecrets(err.Error()))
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
		return cfg, false, fmt.Errorf("%s: %s", path, scrubConfigSecrets(err.Error(), extractRawGiphyKeys(data)...))
	}
	return cfg, false, nil
}

var (
	tomlTableHeaderLine = regexp.MustCompile(`(?m)^[ \t]*\[`)
	giphyKeyAssignRe    = regexp.MustCompile(`(?im)(giphy_api_key\s*=\s*)(?:"(?:\\.|[^"\\\n])*"|'[^'\n]*'|[^\s#\n]+)`)
)

func extractRawGiphyKeys(data []byte) []string {
	var out []string
	for _, m := range giphyKeyAssignRe.FindAllStringSubmatch(string(data), -1) {
		if len(m) < 2 {
			continue
		}
		rawVal := strings.TrimSpace(strings.TrimPrefix(m[0], m[1]))
		if len(rawVal) >= 2 && ((rawVal[0] == '"' && rawVal[len(rawVal)-1] == '"') || (rawVal[0] == '\'' && rawVal[len(rawVal)-1] == '\'')) {
			if uq, err := strconv.Unquote(rawVal); err == nil && uq != "" {
				out = append(out, uq)
			}
			rawVal = rawVal[1 : len(rawVal)-1]
		}
		if rawVal != "" {
			out = append(out, rawVal)
		}
	}
	return out
}

func scrubConfigSecrets(msg string, secrets ...string) string {
	for _, s := range secrets {
		if s == "" {
			continue
		}
		msg = strings.ReplaceAll(msg, strconv.Quote(s), `"[REDACTED]"`)
		msg = strings.ReplaceAll(msg, s, "[REDACTED]")
	}
	return giphyKeyAssignRe.ReplaceAllString(msg, `${1}"[REDACTED]"`)
}

// extractTOMLInlineComment returns any trailing whitespace+comment (starting at
// an unquoted '#') on an active TOML key-value line.
func extractTOMLInlineComment(line string) string {
	idx := strings.IndexByte(line, '=')
	if idx < 0 {
		return ""
	}
	inDouble := false
	inSingle := false
	escaped := false
	commentStart := -1
	for i := idx + 1; i < len(line); i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if inDouble {
			if c == '\\' {
				escaped = true
			} else if c == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '#':
			commentStart = i
			i = len(line)
		}
	}
	if commentStart < 0 {
		return ""
	}
	wsStart := commentStart
	for wsStart > idx+1 && (line[wsStart-1] == ' ' || line[wsStart-1] == '\t') {
		wsStart--
	}
	return line[wsStart:]
}

// WriteGiphyAPIKey writes or updates giphy_api_key in config.toml atomically
// with 0600 permissions (creating the parent directory with 0700 and seeding
// from exampleConfig when the file does not exist yet). Existing settings and
// categories are preserved, and the result is validated with ParseConfig
// before touching disk.
func WriteGiphyAPIKey(path, key string) error {
	return writeConfigStringSetting(path, "giphy_api_key", strings.TrimSpace(key), true, func(c Config) string {
		return c.GiphyAPIKey
	})
}

// saveThemeSetting writes `theme = "name"` into config.toml atomically.
func saveThemeSetting(path, name string) error {
	return writeConfigStringSetting(path, "theme", strings.TrimSpace(name), false, func(c Config) string {
		return c.Theme
	})
}

// WriteVideoPlayer writes `video_player = "mode"` into config.toml atomically.
func WriteVideoPlayer(path, mode string) error {
	v := strings.ToLower(strings.TrimSpace(mode))
	return writeConfigStringSetting(path, "video_player", v, false, func(c Config) string {
		return c.VideoPlayer
	})
}

// WriteVietnameseInput writes `vietnamese_input = "mode"` into config.toml atomically.
func WriteVietnameseInput(path, mode string) error {
	v := strings.ToLower(strings.TrimSpace(mode))
	return writeConfigStringSetting(path, "vietnamese_input", v, false, func(c Config) string {
		return c.VietnameseInput
	})
}

func writeConfigStringSetting(path, key, value string, redact bool, readBack func(Config) string) error {
	for _, r := range value {
		if unicode.IsControl(r) {
			return fmt.Errorf("invalid %s: contains control characters", key)
		}
	}
	savePath := path
	if info, lerr := os.Lstat(path); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
		if resolved, rerr := filepath.EvalSymlinks(path); rerr == nil {
			savePath = resolved
		}
	}
	data, err := os.ReadFile(savePath)
	if errors.Is(err, os.ErrNotExist) {
		data = []byte(exampleConfig)
	} else if err != nil {
		return err
	}

	const utf8BOM = "\xef\xbb\xbf"
	s := string(data)
	hasBOM := strings.HasPrefix(s, utf8BOM)
	if hasBOM {
		s = strings.TrimPrefix(s, utf8BOM)
	}

	line := key + " = " + strconv.Quote(value)
	preambleEnd := len(s)
	if loc := tomlTableHeaderLine.FindStringIndex(s); loc != nil {
		preambleEnd = loc[0]
	}

	activeRe := regexp.MustCompile(`(?m)^[ \t]*` + regexp.QuoteMeta(key) + `[ \t]*=.*$`)
	commentedRe := regexp.MustCompile(`(?m)^[ \t]*#[ \t]*` + regexp.QuoteMeta(key) + `[ \t]*=.*$`)
	if loc := activeRe.FindStringIndex(s[:preambleEnd]); loc != nil {
		origLine := s[loc[0]:loc[1]]
		s = s[:loc[0]] + line + extractTOMLInlineComment(origLine) + s[loc[1]:]
	} else if loc := commentedRe.FindStringIndex(s[:preambleEnd]); loc != nil {
		s = s[:loc[0]] + line + s[loc[1]:]
	} else {
		s = line + "\n" + s
	}
	if !strings.HasSuffix(s, "\n") {
		s += "\n"
	}

	secrets := extractRawGiphyKeys([]byte(s))
	if redact && value != "" {
		secrets = append(secrets, value)
	}
	parsed, err := ParseConfig([]byte(s))
	if err != nil {
		return fmt.Errorf("validating updated config: %s", scrubConfigSecrets(err.Error(), secrets...))
	}
	if readBack(parsed) != value {
		return fmt.Errorf("validating updated config: %s round-trip mismatch", key)
	}

	out := s
	if hasBOM {
		out = utf8BOM + out
	}

	dir := filepath.Dir(savePath)
	_, dirStatErr := os.Stat(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if errors.Is(dirStatErr, os.ErrNotExist) {
		_ = os.Chmod(dir, 0o700)
	}
	return media.WriteFileAtomic(savePath, []byte(out))
}
