// Package session captures Facebook session cookies from a real browser
// sign-in and stores them on disk with owner-only permissions.
package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ErrNotSignedIn means there is no saved session.
var ErrNotSignedIn = errors.New("not signed in (run `messenger-tui setup` or `messenger-tui login`)")

// RequiredCookies must all be present for messagix to log in with Facebook.
var RequiredCookies = []string{"c_user", "xs", "datr"}

// OptionalCookies are kept when present because Facebook's web client sends them.
var OptionalCookies = []string{"sb", "fr", "wd", "dpr", "presence", "oo"}

// Session is what we persist after sign-in.
type Session struct {
	Platform string            `json:"platform"` // "facebook"
	Cookies  map[string]string `json:"cookies"`
	SavedAt  time.Time         `json:"saved_at"`
}

// UserID returns the Facebook user ID (the c_user cookie).
func (s *Session) UserID() string { return s.Cookies["c_user"] }

// Missing lists required cookies that are absent.
func (s *Session) Missing() []string {
	var out []string
	for _, n := range RequiredCookies {
		if s.Cookies[n] == "" {
			out = append(out, n)
		}
	}
	return out
}

// Paths holds where the app keeps its files.
type Paths struct {
	Dir         string // <config dir>/messenger-tui
	SessionFile string
	ProfileDir  string // dedicated browser profile for sign-in
	E2EEDB      string // SQLite store for end-to-end encryption keys
	StateFile   string // device IDs and the encrypted-history enrollment
}

func DefaultPaths() (Paths, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return Paths{}, err
	}
	dir := filepath.Join(base, "messenger-tui")
	return Paths{
		Dir:         dir,
		SessionFile: filepath.Join(dir, "session.json"),
		ProfileDir:  filepath.Join(dir, "browser-profile"),
		E2EEDB:      filepath.Join(dir, "e2ee.db"),
		StateFile:   filepath.Join(dir, "state.json"),
	}, nil
}

// Load reads the saved session.
func Load(p Paths) (*Session, error) {
	data, err := os.ReadFile(p.SessionFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotSignedIn
	}
	if err != nil {
		return nil, err
	}
	var s Session
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("reading %s: %w", p.SessionFile, err)
	}
	if m := s.Missing(); len(m) > 0 {
		return nil, fmt.Errorf("%w (saved session is missing %v)", ErrNotSignedIn, m)
	}
	return &s, nil
}

// Save writes the session atomically with 0600 permissions (dir 0700).
func Save(p Paths, s *Session) error {
	_, dirStatErr := os.Stat(p.Dir)
	if err := os.MkdirAll(p.Dir, 0o700); err != nil {
		return err
	}
	if errors.Is(dirStatErr, os.ErrNotExist) {
		_ = os.Chmod(p.Dir, 0o700)
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(p.Dir, ".session-*.tmp")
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
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, p.SessionFile); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// Remove deletes the session, the sign-in browser profile and the local
// encryption keys.
func Remove(p Paths) error {
	for _, f := range []string{p.SessionFile, p.StateFile, p.E2EEDB, p.E2EEDB + "-wal", p.E2EEDB + "-shm"} {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return os.RemoveAll(p.ProfileDir)
}
