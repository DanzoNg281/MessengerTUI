package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/session"
	"github.com/truong/messenger-tui/internal/tui"
)

type fakeSetupClient struct {
	me            meta.Me
	chats         []meta.Chat
	connectErr    error
	connectCalls  int
	connectEnc    bool
	hasHistory    bool
	backupExists  bool
	backupErr     error
	restoreFn     func(pin []byte) error
	restoreCalls  int
	restoredPINs  []string
	closed        bool
}

func (f *fakeSetupClient) Me() meta.Me        { return f.me }
func (f *fakeSetupClient) Chats() []meta.Chat { return f.chats }
func (f *fakeSetupClient) Connect(_ context.Context, withEncryption bool) error {
	f.connectCalls++
	f.connectEnc = withEncryption
	return f.connectErr
}
func (f *fakeSetupClient) HasEncryptedHistory() bool { return f.hasHistory }
func (f *fakeSetupClient) HistoryBackupExists(_ context.Context) (bool, error) {
	return f.backupExists, f.backupErr
}
func (f *fakeSetupClient) RestoreEncryptedHistory(_ context.Context, pin []byte) error {
	f.restoreCalls++
	f.restoredPINs = append(f.restoredPINs, string(pin))
	if f.restoreFn != nil {
		return f.restoreFn(pin)
	}
	f.hasHistory = true
	return nil
}
func (f *fakeSetupClient) Close() { f.closed = true }

func testPaths(t *testing.T) session.Paths {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "messenger-tui")
	return session.Paths{
		Dir:         dir,
		SessionFile: filepath.Join(dir, "session.json"),
		ProfileDir:  filepath.Join(dir, "browser-profile"),
		E2EEDB:      filepath.Join(dir, "e2ee.db"),
		StateFile:   filepath.Join(dir, "state.json"),
	}
}

func fakeSession() *session.Session {
	return &session.Session{
		Platform: "facebook",
		Cookies: map[string]string{
			"c_user": "999888777",
			"xs":     "secret-xs-cookie-val",
			"datr":   "secret-datr-cookie-val",
		},
		SavedAt: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
	}
}

func assertAllZero(t *testing.T, label string, buf []byte) {
	t.Helper()
	for i, b := range buf {
		if b != 0 {
			t.Fatalf("%s byte[%d] = %q (0x%02x), expected buffer to be zeroed", label, i, b, b)
		}
	}
}

func TestSetupFullWizardLoginPINValidationZeroingAndGiphyKey(t *testing.T) {
	paths := testPaths(t)
	var stdout, stderr bytes.Buffer

	// Allocate mutable buffers so we can verify clear() zeroes every single one.
	typoPIN := []byte("12ab56")
	wrongPIN := []byte("111111")
	validPIN := []byte("654321")
	badGiphy := []byte("bad\x1bkey")
	goodGiphy := []byte("  my-live-giphy-key-42  ")
	pwQueue := [][]byte{typoPIN, wrongPIN, validPIN, badGiphy, goodGiphy}

	rem := 4
	fc := &fakeSetupClient{
		me:           meta.Me{Name: "Alex Rivera", FBID: 999888777},
		chats:        []meta.Chat{{ID: 1, Name: "Sam"}},
		backupExists: true,
		restoreFn: func(pin []byte) error {
			if string(pin) == "111111" {
				return &meta.PINError{AttemptsRemaining: &rem, Err: errors.New("wrong pin")}
			}
			return nil
		},
	}

	loginCalls := 0
	deps := setupDeps{
		stdin:       strings.NewReader("\n"), // default Yes to browser login
		stdout:      &stdout,
		stderr:      &stderr,
		isStdinTTY:  func() bool { return true },
		isStdoutTTY: func() bool { return true },
		readPassword: func() ([]byte, error) {
			if len(pwQueue) == 0 {
				return nil, io.EOF
			}
			next := pwQueue[0]
			pwQueue = pwQueue[1:]
			return next, nil
		},
		browserLogin: func(_ context.Context, _ session.Paths, status func(string)) (*session.Session, error) {
			loginCalls++
			status("Browser sign-in succeeded.")
			return fakeSession(), nil
		},
		openClient: func(_ context.Context, _ *session.Session, _ session.Paths, _ func(string)) (setupClient, error) {
			return fc, nil
		},
		getenv: func(string) string { return "" },
	}

	if err := runSetup(context.Background(), paths, setupOptions{}, deps); err != nil {
		t.Fatalf("runSetup: %v", err)
	}

	if loginCalls != 1 {
		t.Fatalf("browserLogin calls = %d, want 1", loginCalls)
	}
	if !fc.closed {
		t.Fatal("expected setup client to be closed")
	}
	if fc.connectCalls != 1 || !fc.connectEnc {
		t.Fatalf("Connect calls=%d enc=%v, want 1 and true", fc.connectCalls, fc.connectEnc)
	}
	// Typo "12ab56" must NOT hit RestoreEncryptedHistory; only "111111" and "654321" should.
	if fc.restoreCalls != 2 || fc.restoredPINs[0] != "111111" || fc.restoredPINs[1] != "654321" {
		t.Fatalf("restoredPINs = %v (calls=%d), want [111111 654321]", fc.restoredPINs, fc.restoreCalls)
	}

	// Verify all secret buffers were wiped in memory.
	assertAllZero(t, "typoPIN", typoPIN)
	assertAllZero(t, "wrongPIN", wrongPIN)
	assertAllZero(t, "validPIN", validPIN)
	assertAllZero(t, "badGiphy", badGiphy)
	assertAllZero(t, "goodGiphy", goodGiphy)

	// Verify output greets user by name and NEVER leaks cookies, FBID, PINs, or GIPHY key.
	combinedOut := stdout.String() + stderr.String()
	if !strings.Contains(combinedOut, "Alex Rivera") {
		t.Fatalf("expected greeting with user name, got:\n%s", combinedOut)
	}
	if !strings.Contains(combinedOut, "4 attempts remaining") {
		t.Fatalf("expected remaining PIN attempts warning, got:\n%s", combinedOut)
	}
	for _, secret := range []string{"999888777", "secret-xs-cookie-val", "secret-datr-cookie-val", "654321", "111111", "my-live-giphy-key-42"} {
		if strings.Contains(combinedOut, secret) {
			t.Fatalf("output leaked sensitive value %q:\n%s", secret, combinedOut)
		}
	}

	// Verify PIN is NEVER written anywhere on disk, and files have 0700/0600 modes.
	entries, err := os.ReadDir(paths.Dir)
	if err != nil {
		t.Fatalf("readdir %s: %v", paths.Dir, err)
	}
	for _, ent := range entries {
		p := filepath.Join(paths.Dir, ent.Name())
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("%s mode = %04o, want 0600", ent.Name(), got)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		if strings.Contains(string(raw), "654321") || strings.Contains(string(raw), "111111") {
			t.Fatalf("PIN was written to disk in %s!", ent.Name())
		}
	}

	cfg, _, err := tui.LoadConfig(filepath.Join(paths.Dir, "config.toml"))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if cfg.GiphyAPIKey != "my-live-giphy-key-42" {
		t.Fatalf("saved GiphyAPIKey = %q, want my-live-giphy-key-42", cfg.GiphyAPIKey)
	}
}

func TestSetupSkipPINAndSkipGiphyWhenAlreadySignedIn(t *testing.T) {
	paths := testPaths(t)
	if err := session.Save(paths, fakeSession()); err != nil {
		t.Fatalf("seed session: %v", err)
	}

	var stdout, stderr bytes.Buffer
	fc := &fakeSetupClient{
		me:           meta.Me{Name: "Jordan Lee", FBID: 999888777},
		backupExists: true,
	}

	pwQueue := [][]byte{
		{}, // Enter to skip PIN
		{}, // Enter to skip GIPHY key
	}
	loginCalled := false
	deps := setupDeps{
		stdin:       strings.NewReader(""),
		stdout:      &stdout,
		stderr:      &stderr,
		isStdinTTY:  func() bool { return true },
		isStdoutTTY: func() bool { return true },
		readPassword: func() ([]byte, error) {
			next := pwQueue[0]
			pwQueue = pwQueue[1:]
			return next, nil
		},
		browserLogin: func(_ context.Context, _ session.Paths, _ func(string)) (*session.Session, error) {
			loginCalled = true
			return fakeSession(), nil
		},
		openClient: func(_ context.Context, _ *session.Session, _ session.Paths, _ func(string)) (setupClient, error) {
			return fc, nil
		},
		getenv: func(string) string { return "" },
	}

	if err := runSetup(context.Background(), paths, setupOptions{}, deps); err != nil {
		t.Fatalf("runSetup: %v", err)
	}
	if loginCalled {
		t.Fatal("browserLogin should not run when valid session exists and --relogin is false")
	}
	if fc.restoreCalls != 0 {
		t.Fatalf("RestoreEncryptedHistory should not run on skip, got %d calls", fc.restoreCalls)
	}
	if !strings.Contains(stdout.String(), "Already signed in as Jordan Lee.") {
		t.Fatalf("expected existing-session greeting, got:\n%s", stdout.String())
	}
}

func TestSetupExpiredSessionAndRelogin(t *testing.T) {
	paths := testPaths(t)
	if err := session.Save(paths, fakeSession()); err != nil {
		t.Fatalf("seed session: %v", err)
	}

	var stdout, stderr bytes.Buffer
	fc := &fakeSetupClient{
		me:         meta.Me{Name: "Taylor", FBID: 999888777},
		hasHistory: true, // already unlocked
	}

	openCalls := 0
	loginCalls := 0
	deps := setupDeps{
		stdin:        strings.NewReader("y\n"),
		stdout:       &stdout,
		stderr:       &stderr,
		isStdinTTY:   func() bool { return true },
		isStdoutTTY:  func() bool { return true },
		readPassword: func() ([]byte, error) { return nil, nil },
		browserLogin: func(_ context.Context, _ session.Paths, _ func(string)) (*session.Session, error) {
			loginCalls++
			return fakeSession(), nil
		},
		openClient: func(_ context.Context, _ *session.Session, _ session.Paths, _ func(string)) (setupClient, error) {
			openCalls++
			if openCalls == 1 {
				return nil, meta.ErrSessionExpired
			}
			return fc, nil
		},
		getenv: func(k string) string {
			if k == "GIPHY_API_KEY" {
				return "env-giphy-key"
			}
			return ""
		},
	}

	if err := runSetup(context.Background(), paths, setupOptions{}, deps); err != nil {
		t.Fatalf("runSetup expired recovery: %v", err)
	}
	if loginCalls != 1 || openCalls != 2 {
		t.Fatalf("loginCalls=%d openCalls=%d, want 1 and 2", loginCalls, openCalls)
	}

	// Now test --relogin forces browserLogin even when openClient would succeed.
	deps.stdin = strings.NewReader("y\n")
	if err := runSetup(context.Background(), paths, setupOptions{relogin: true}, deps); err != nil {
		t.Fatalf("runSetup --relogin: %v", err)
	}
	if loginCalls != 2 {
		t.Fatalf("loginCalls after --relogin = %d, want 2", loginCalls)
	}
}

func TestEnsureSignedInForTUIFirstRunAndNonTTYFallback(t *testing.T) {
	paths := testPaths(t)
	var stdout, stderr bytes.Buffer

	// 1. Non-TTY must return ErrNotSignedIn immediately without prompting.
	nonTTY := setupDeps{
		stdin:       strings.NewReader("y\n"),
		stdout:      &stdout,
		stderr:      &stderr,
		isStdinTTY:  func() bool { return false },
		isStdoutTTY: func() bool { return true },
	}
	ready, err := ensureSignedInForTUI(context.Background(), paths, nonTTY)
	if ready || !errors.Is(err, session.ErrNotSignedIn) {
		t.Fatalf("non-TTY ensureSignedInForTUI: ready=%v err=%v, want false and ErrNotSignedIn", ready, err)
	}

	// 2. Interactive TTY when user declines ("n") exits cleanly with ready=false, err=nil.
	declined := setupDeps{
		stdin:       strings.NewReader("n\n"),
		stdout:      &stdout,
		stderr:      &stderr,
		isStdinTTY:  func() bool { return true },
		isStdoutTTY: func() bool { return true },
	}
	ready, err = ensureSignedInForTUI(context.Background(), paths, declined)
	if ready || err != nil {
		t.Fatalf("declined ensureSignedInForTUI: ready=%v err=%v, want false and nil", ready, err)
	}

	// 3. Interactive TTY when user accepts runs setup and returns ready=true.
	fc := &fakeSetupClient{
		me:           meta.Me{Name: "Casey", FBID: 999888777},
		backupExists: false,
	}
	accepted := setupDeps{
		stdin:        strings.NewReader("Y\n"),
		stdout:       &stdout,
		stderr:       &stderr,
		isStdinTTY:   func() bool { return true },
		isStdoutTTY:  func() bool { return true },
		readPassword: func() ([]byte, error) { return []byte{}, nil },
		browserLogin: func(_ context.Context, _ session.Paths, _ func(string)) (*session.Session, error) {
			return fakeSession(), nil
		},
		openClient: func(_ context.Context, _ *session.Session, _ session.Paths, _ func(string)) (setupClient, error) {
			return fc, nil
		},
		getenv: func(string) string { return "" },
	}
	ready, err = ensureSignedInForTUI(context.Background(), paths, accepted)
	if !ready || err != nil {
		t.Fatalf("accepted ensureSignedInForTUI: ready=%v err=%v, want true and nil", ready, err)
	}

	// 4. Subsequent launch sees saved session and returns ready=true even without TTY.
	ready, err = ensureSignedInForTUI(context.Background(), paths, nonTTY)
	if !ready || err != nil {
		t.Fatalf("signed-in ensureSignedInForTUI: ready=%v err=%v, want true and nil", ready, err)
	}
}

func TestRunLoginOffersPINWhenInteractiveOnly(t *testing.T) {
	paths := testPaths(t)
	var stdout, stderr bytes.Buffer
	pinBuf := []byte("246810")

	fc := &fakeSetupClient{
		me:           meta.Me{Name: "Morgan", FBID: 999888777},
		backupExists: true,
	}
	deps := setupDeps{
		stdin:        strings.NewReader(""),
		stdout:       &stdout,
		stderr:       &stderr,
		isStdinTTY:   func() bool { return true },
		isStdoutTTY:  func() bool { return true },
		readPassword: func() ([]byte, error) { return pinBuf, nil },
		browserLogin: func(_ context.Context, _ session.Paths, _ func(string)) (*session.Session, error) {
			return fakeSession(), nil
		},
		openClient: func(_ context.Context, _ *session.Session, _ session.Paths, _ func(string)) (setupClient, error) {
			return fc, nil
		},
		getenv: func(string) string { return "" },
	}

	if err := runLogin(context.Background(), paths, deps); err != nil {
		t.Fatalf("runLogin interactive: %v", err)
	}
	assertAllZero(t, "login PIN", pinBuf)
	if fc.restoreCalls != 1 || fc.restoredPINs[0] != "246810" {
		t.Fatalf("expected interactive login to unlock PIN, calls=%d pins=%v", fc.restoreCalls, fc.restoredPINs)
	}

	// Non-interactive login saves session and skips PIN prompt.
	fc2 := &fakeSetupClient{
		me:           meta.Me{Name: "Morgan", FBID: 999888777},
		backupExists: true,
	}
	deps.isStdinTTY = func() bool { return false }
	deps.openClient = func(_ context.Context, _ *session.Session, _ session.Paths, _ func(string)) (setupClient, error) {
		return fc2, nil
	}
	if err := runLogin(context.Background(), paths, deps); err != nil {
		t.Fatalf("runLogin non-interactive: %v", err)
	}
	if fc2.connectCalls != 0 || fc2.restoreCalls != 0 {
		t.Fatalf("non-interactive login should skip E2EE PIN prompt, connectCalls=%d restoreCalls=%d", fc2.connectCalls, fc2.restoreCalls)
	}
}

func TestSetupErrorPaths(t *testing.T) {
	paths := testPaths(t)
	var stdout, stderr bytes.Buffer

	// Non-interactive setup must fail cleanly.
	err := runSetup(context.Background(), paths, setupOptions{}, setupDeps{
		stdin:       strings.NewReader(""),
		stdout:      &stdout,
		stderr:      &stderr,
		isStdinTTY:  func() bool { return false },
		isStdoutTTY: func() bool { return true },
	})
	if err == nil || !strings.Contains(err.Error(), "interactive terminal") {
		t.Fatalf("expected interactive terminal error, got %v", err)
	}

	// Browser login failure propagates cleanly.
	wantLoginErr := errors.New("browser closed early")
	err = runSetup(context.Background(), paths, setupOptions{}, setupDeps{
		stdin:       strings.NewReader("y\n"),
		stdout:      &stdout,
		stderr:      &stderr,
		isStdinTTY:  func() bool { return true },
		isStdoutTTY: func() bool { return true },
		browserLogin: func(_ context.Context, _ session.Paths, _ func(string)) (*session.Session, error) {
			return nil, wantLoginErr
		},
	})
	if !errors.Is(err, wantLoginErr) {
		t.Fatalf("expected browserLogin error, got %v", err)
	}

	// Connect failure closes the client and propagates error.
	wantConnErr := errors.New("socket timeout")
	fc := &fakeSetupClient{
		me:         meta.Me{Name: "Riley", FBID: 123},
		connectErr: wantConnErr,
	}
	err = runSetup(context.Background(), paths, setupOptions{}, setupDeps{
		stdin:       strings.NewReader("y\n"),
		stdout:      &stdout,
		stderr:      &stderr,
		isStdinTTY:  func() bool { return true },
		isStdoutTTY: func() bool { return true },
		browserLogin: func(_ context.Context, _ session.Paths, _ func(string)) (*session.Session, error) {
			return fakeSession(), nil
		},
		openClient: func(_ context.Context, _ *session.Session, _ session.Paths, _ func(string)) (setupClient, error) {
			return fc, nil
		},
	})
	if !errors.Is(err, wantConnErr) {
		t.Fatalf("expected Connect error, got %v", err)
	}
	if !fc.closed {
		t.Fatal("expected client to be closed when Connect fails")
	}
}
