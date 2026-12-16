package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteGiphyAPIKeyCreatesFromExampleWithStrictPerms(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "messenger-tui")
	cfgPath := filepath.Join(dir, "config.toml")

	if err := WriteGiphyAPIKey(cfgPath, "  test-giphy-key-123  "); err != nil {
		t.Fatalf("WriteGiphyAPIKey: %v", err)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat config dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("config dir mode = %04o, want 0700", got)
	}

	fileInfo, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("stat config.toml: %v", err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("config.toml mode = %04o, want 0600", got)
	}

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config.toml: %v", err)
	}
	if !strings.Contains(string(raw), "# messenger-tui configuration") {
		t.Fatalf("expected file seeded from exampleConfig, got:\n%s", raw)
	}
	if strings.Count(string(raw), "giphy_api_key =") != 1 {
		t.Fatalf("expected single giphy_api_key entry, got:\n%s", raw)
	}

	cfg, err := ParseConfig(raw)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.GiphyAPIKey != "test-giphy-key-123" {
		t.Fatalf("GiphyAPIKey = %q, want %q", cfg.GiphyAPIKey, "test-giphy-key-123")
	}
	if cfg.RecentCount != 10 {
		t.Fatalf("RecentCount = %d, want default 10", cfg.RecentCount)
	}
}

func TestWriteGiphyAPIKeyPreservesExistingSettingsAndCategories(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	initial := `# Custom config
theme = "dracula"
recent_count = 25
# giphy_api_key = ""
video_player = "ffplay"

[[category]]
name = "Family"
chats = ["Mom", "Dad"]

[[category]]
name = "Work"
chats = ["Team"]
`
	if err := os.WriteFile(cfgPath, []byte(initial), 0o644); err != nil {
		t.Fatalf("write initial: %v", err)
	}

	if err := WriteGiphyAPIKey(cfgPath, "first-key"); err != nil {
		t.Fatalf("first WriteGiphyAPIKey: %v", err)
	}
	// Updating a second time replaces the active key cleanly without duplicating lines.
	if err := WriteGiphyAPIKey(cfgPath, `second"key\with-special`); err != nil {
		t.Fatalf("second WriteGiphyAPIKey: %v", err)
	}

	info, err := os.Stat(cfgPath)
	if err != nil {
		t.Fatalf("stat config.toml: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("config.toml mode = %04o, want 0600 after atomic rewrite", got)
	}

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config.toml: %v", err)
	}
	if strings.Count(string(raw), "giphy_api_key") != 1 {
		t.Fatalf("expected single giphy_api_key line, got:\n%s", raw)
	}

	cfg, err := ParseConfig(raw)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if cfg.GiphyAPIKey != `second"key\with-special` {
		t.Fatalf("GiphyAPIKey = %q, want %q", cfg.GiphyAPIKey, `second"key\with-special`)
	}
	if cfg.Theme != "dracula" {
		t.Fatalf("Theme = %q, want dracula", cfg.Theme)
	}
	if cfg.RecentCount != 25 {
		t.Fatalf("RecentCount = %d, want 25", cfg.RecentCount)
	}
	if cfg.VideoPlayer != VideoPlayerFFplay {
		t.Fatalf("VideoPlayer = %q, want %q", cfg.VideoPlayer, VideoPlayerFFplay)
	}
	if len(cfg.Categories) != 2 || cfg.Categories[0].Name != "Family" || cfg.Categories[1].Name != "Work" {
		t.Fatalf("Categories clobbered: %+v", cfg.Categories)
	}
}

func TestWriteGiphyAPIKeyInsertsBeforeCategoryTableWhenMissing(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	// File starts immediately with [[category]] and has a misleading comment after it.
	initial := `[[category]]
name = "Friends"
chats = ["Alex"]
# giphy_api_key = "inside-table-comment"
`
	if err := os.WriteFile(cfgPath, []byte(initial), 0o600); err != nil {
		t.Fatalf("write initial: %v", err)
	}

	if err := WriteGiphyAPIKey(cfgPath, "root-level-key"); err != nil {
		t.Fatalf("WriteGiphyAPIKey: %v", err)
	}

	cfg, _, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.GiphyAPIKey != "root-level-key" {
		t.Fatalf("GiphyAPIKey = %q, want root-level-key", cfg.GiphyAPIKey)
	}
	if len(cfg.Categories) != 1 || cfg.Categories[0].Name != "Friends" {
		t.Fatalf("Categories = %+v", cfg.Categories)
	}
}

func TestWriteGiphyAPIKeyRejectsBrokenExistingConfigWithoutLeakingKey(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	broken := "video_player = \"vlc\"\n"
	if err := os.WriteFile(cfgPath, []byte(broken), 0o600); err != nil {
		t.Fatalf("write broken: %v", err)
	}

	const secret = "top-secret-giphy-token-999"
	err := WriteGiphyAPIKey(cfgPath, secret)
	if err == nil {
		t.Fatal("expected error when existing config fails ParseConfig")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked secret key: %v", err)
	}

	got, readErr := os.ReadFile(cfgPath)
	if readErr != nil {
		t.Fatalf("read config.toml: %v", readErr)
	}
	if string(got) != broken {
		t.Fatalf("broken config should remain untouched on validation failure, got:\n%s", got)
	}
}

func TestWriteGiphyAPIKeyRejectsControlCharsWithoutLeaking(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	secret := "key-with\x1b-escape"
	err := WriteGiphyAPIKey(cfgPath, secret)
	if err == nil {
		t.Fatal("expected error for control character in key")
	}
	if strings.Contains(err.Error(), "key-with") {
		t.Fatalf("error leaked key fragment: %v", err)
	}
}

func TestSaveThemeAndVideoPlayerPreserveCategoriesAndValidate(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	initial := "recent_count = 5\n\n[[category]]\nname = \"Work\"\nchats = [\"theme = inside-table\"]\n"
	if err := os.WriteFile(cfgPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := saveThemeSetting(cfgPath, "dracula"); err != nil {
		t.Fatalf("saveThemeSetting: %v", err)
	}
	if err := WriteVideoPlayer(cfgPath, "ffplay"); err != nil {
		t.Fatalf("WriteVideoPlayer: %v", err)
	}

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfig(raw)
	if err != nil {
		t.Fatalf("ParseConfig: %v\n%s", err, raw)
	}
	if cfg.Theme != "dracula" || cfg.EffectiveVideoPlayer() != VideoPlayerFFplay || cfg.RecentCount != 5 {
		t.Fatalf("unexpected parsed config: %+v", cfg)
	}
	if len(cfg.Categories) != 1 || cfg.Categories[0].Name != "Work" || cfg.Categories[0].Chats[0] != "theme = inside-table" {
		t.Fatalf("categories altered: %+v", cfg.Categories)
	}

	if err := WriteVideoPlayer(cfgPath, "vlc"); err == nil {
		t.Fatal("expected WriteVideoPlayer to reject unsupported mode")
	}
	if err := saveThemeSetting(cfgPath, "bad\ntheme"); err == nil {
		t.Fatal("expected saveThemeSetting to reject control character")
	}
	after, _ := os.ReadFile(cfgPath)
	if string(after) != string(raw) {
		t.Fatal("failed validation modified config.toml on disk")
	}
}
