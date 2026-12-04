package session

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSaveLoadAndRemovePermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "messenger-tui")
	paths := Paths{
		Dir:         dir,
		SessionFile: filepath.Join(dir, "session.json"),
		ProfileDir:  filepath.Join(dir, "browser-profile"),
		E2EEDB:      filepath.Join(dir, "e2ee.db"),
		StateFile:   filepath.Join(dir, "state.json"),
	}

	if _, err := Load(paths); !errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("Load missing file: got %v, want ErrNotSignedIn", err)
	}

	want := &Session{
		Platform: "facebook",
		Cookies: map[string]string{
			"c_user": "12345",
			"xs":     "test-xs",
			"datr":   "test-datr",
		},
		SavedAt: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
	}
	if err := Save(paths, want); err != nil {
		t.Fatalf("Save: %v", err)
	}

	dirInfo, err := os.Stat(paths.Dir)
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("dir mode = %04o, want 0700", got)
	}

	fileInfo, err := os.Stat(paths.SessionFile)
	if err != nil {
		t.Fatalf("stat session.json: %v", err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("session.json mode = %04o, want 0600", got)
	}

	got, err := Load(paths)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got.UserID() != "12345" || got.Cookies["xs"] != "test-xs" {
		t.Fatalf("Load round-trip mismatch: %+v", got)
	}

	// Incomplete cookies should return ErrNotSignedIn.
	incomplete := &Session{
		Platform: "facebook",
		Cookies:  map[string]string{"c_user": "12345"},
	}
	if err := Save(paths, incomplete); err != nil {
		t.Fatalf("Save incomplete: %v", err)
	}
	if _, err := Load(paths); !errors.Is(err, ErrNotSignedIn) {
		t.Fatalf("Load incomplete: got %v, want ErrNotSignedIn", err)
	}

	// Populate state, db, and profile files to verify Remove cleans them all.
	for _, f := range []string{paths.StateFile, paths.E2EEDB, paths.E2EEDB + "-wal", paths.E2EEDB + "-shm"} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatalf("seed %s: %v", f, err)
		}
	}
	if err := os.MkdirAll(filepath.Join(paths.ProfileDir, "Default"), 0o700); err != nil {
		t.Fatalf("seed profile dir: %v", err)
	}

	if err := Remove(paths); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	for _, f := range []string{paths.SessionFile, paths.StateFile, paths.E2EEDB, paths.E2EEDB + "-wal", paths.E2EEDB + "-shm", paths.ProfileDir} {
		if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s removed, stat err = %v", f, err)
		}
	}
}
