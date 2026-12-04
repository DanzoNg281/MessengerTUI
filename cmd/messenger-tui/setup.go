package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/session"
	"github.com/truong/messenger-tui/internal/tui"
)

// errSetupDeclined indicates the user chose not to sign in right now.
var errSetupDeclined = errors.New("setup cancelled")

// setupClient is the subset of *meta.Client used during interactive setup and
// post-login encrypted history unlock, allowing full offline unit tests.
type setupClient interface {
	Me() meta.Me
	Chats() []meta.Chat
	Connect(ctx context.Context, withEncryption bool) error
	HasEncryptedHistory() bool
	HistoryBackupExists(ctx context.Context) (bool, error)
	RestoreEncryptedHistory(ctx context.Context, pin []byte) error
	Close()
}

// setupDeps bundles external I/O and network operations so tests can exercise
// every setup path without opening a real browser or talking to Meta.
type setupDeps struct {
	stdin        io.Reader
	stdout       io.Writer
	stderr       io.Writer
	isStdinTTY   func() bool
	isStdoutTTY  func() bool
	readPassword func() ([]byte, error)
	browserLogin func(ctx context.Context, paths session.Paths, status func(string)) (*session.Session, error)
	openClient   func(ctx context.Context, sess *session.Session, paths session.Paths, status func(string)) (setupClient, error)
	getenv       func(string) string
}

func defaultSetupDeps() setupDeps {
	return setupDeps{
		stdin:       os.Stdin,
		stdout:      os.Stdout,
		stderr:      os.Stderr,
		isStdinTTY:  func() bool { return term.IsTerminal(int(os.Stdin.Fd())) },
		isStdoutTTY: func() bool { return term.IsTerminal(int(os.Stdout.Fd())) },
		readPassword: func() ([]byte, error) {
			return term.ReadPassword(int(os.Stdin.Fd()))
		},
		browserLogin: session.BrowserLogin,
		openClient: func(ctx context.Context, sess *session.Session, paths session.Paths, status func(string)) (setupClient, error) {
			return meta.Open(ctx, sess, paths, meta.Options{Status: status})
		},
		getenv: os.Getenv,
	}
}

func (d setupDeps) isInteractive() bool {
	return d.isStdinTTY != nil && d.isStdoutTTY != nil && d.isStdinTTY() && d.isStdoutTTY()
}

type setupOptions struct {
	relogin      bool
	launchingTUI bool
}

func cmdSetup(ctx context.Context, paths session.Paths, args []string) {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	relogin := fs.Bool("relogin", false, "sign in again in a browser window even if a session already exists")
	parseInterleaved(fs, args)

	deps := defaultSetupDeps()
	if err := runSetup(ctx, paths, setupOptions{relogin: *relogin}, deps); err != nil {
		if errors.Is(err, errSetupDeclined) {
			fmt.Fprintln(deps.stdout, "No problem. Run `messenger-tui setup` whenever you are ready.")
			return
		}
		fatal(err)
	}
}

// ensureSignedInForTUI checks whether a valid session exists before launching
// the full-screen app. When no session is saved and both stdin and stdout are
// interactive terminals, it runs the guided first-time setup automatically.
func ensureSignedInForTUI(ctx context.Context, paths session.Paths, deps setupDeps) (ready bool, err error) {
	if _, err := session.Load(paths); err == nil {
		return true, nil
	} else if !errors.Is(err, session.ErrNotSignedIn) {
		return false, err
	}
	if !deps.isInteractive() {
		return false, session.ErrNotSignedIn
	}
	fmt.Fprintln(deps.stdout, "Welcome to messenger-tui! Let's set up your Messenger account on this computer.")
	fmt.Fprintln(deps.stdout)
	if err := runSetup(ctx, paths, setupOptions{launchingTUI: true}, deps); err != nil {
		if errors.Is(err, errSetupDeclined) {
			fmt.Fprintln(deps.stdout, "Run `messenger-tui setup` whenever you are ready.")
			return false, nil
		}
		return false, err
	}
	fmt.Fprintln(deps.stdout)
	return true, nil
}

// runLogin executes `messenger-tui login` and, when running interactively with
// encrypted history still locked, offers the optional one-time 6-digit PIN step.
func runLogin(ctx context.Context, paths session.Paths, deps setupDeps) error {
	fmt.Fprintln(deps.stdout, "Opening a browser window to sign in to Facebook...")
	s, err := deps.browserLogin(ctx, paths, func(m string) { fmt.Fprintln(deps.stdout, m) })
	if err != nil {
		return fmt.Errorf("sign-in failed: %w", err)
	}
	if err := session.Save(paths, s); err != nil {
		return fmt.Errorf("saving session: %w", err)
	}
	fmt.Fprintln(deps.stdout, "Signed in. Session saved to", paths.SessionFile)

	c, err := deps.openClient(ctx, s, paths, func(m string) { fmt.Fprintln(deps.stderr, m) })
	if err != nil {
		return err
	}
	defer c.Close()

	me := c.Me()
	fmt.Fprintf(deps.stdout, "Welcome, %s! Initial sync returned %d chats.\n", me.Name, len(c.Chats()))

	if deps.isInteractive() && !c.HasEncryptedHistory() {
		fmt.Fprintln(deps.stdout)
		if err := offerEncryptedHistoryUnlock(ctx, c, deps); err != nil {
			return err
		}
	}
	return nil
}

// runSetup runs the 3-step per-user onboarding wizard:
//  1. Browser sign-in (if not yet signed in, expired, or --relogin)
//  2. E2EE device connection + optional 6-digit Messenger PIN history unlock
//  3. Optional GIPHY API key saved with 0600 permissions
func runSetup(ctx context.Context, paths session.Paths, opts setupOptions, deps setupDeps) error {
	if !deps.isInteractive() {
		return errors.New("messenger-tui setup needs an interactive terminal")
	}
	reader := bufio.NewReader(deps.stdin)
	statusOut := func(m string) { fmt.Fprintln(deps.stdout, m) }

	// Step 1: Sign in to Messenger
	fmt.Fprintln(deps.stdout, "== Step 1 of 3: Sign in to Messenger ==")
	var (
		sess   *session.Session
		client setupClient
		err    error
	)
	if !opts.relogin {
		sess, err = session.Load(paths)
		if err != nil && !errors.Is(err, session.ErrNotSignedIn) {
			return err
		}
	}
	if sess != nil {
		client, err = deps.openClient(ctx, sess, paths, statusOut)
		if errors.Is(err, meta.ErrSessionExpired) {
			fmt.Fprintln(deps.stdout, "Your saved Messenger session has expired.")
			sess = nil
			client = nil
		} else if err != nil {
			return err
		} else {
			fmt.Fprintf(deps.stdout, "Already signed in as %s.\n", client.Me().Name)
		}
	}

	if client == nil {
		ok, err := promptYesNo(reader, deps.stdout, "Sign in to Facebook Messenger in a browser window now? [Y/n] ", true)
		if err != nil {
			return err
		}
		if !ok {
			return errSetupDeclined
		}
		sess, err = deps.browserLogin(ctx, paths, statusOut)
		if err != nil {
			return fmt.Errorf("sign-in failed: %w", err)
		}
		if err := session.Save(paths, sess); err != nil {
			return fmt.Errorf("saving session: %w", err)
		}
		client, err = deps.openClient(ctx, sess, paths, statusOut)
		if err != nil {
			return err
		}
		fmt.Fprintf(deps.stdout, "Welcome, %s! Session saved to %s.\n", client.Me().Name, paths.SessionFile)
	}
	defer client.Close()

	// Step 2: Unlock End-to-End Encrypted History (6-digit PIN, never stored)
	fmt.Fprintln(deps.stdout)
	fmt.Fprintln(deps.stdout, "== Step 2 of 3: End-to-End Encrypted Chats ==")
	if err := offerEncryptedHistoryUnlock(ctx, client, deps); err != nil {
		return err
	}

	// Step 3: Optional GIPHY API Key
	fmt.Fprintln(deps.stdout)
	fmt.Fprintln(deps.stdout, "== Step 3 of 3: Optional Live GIF Search ==")
	if err := offerGiphyKeySetup(paths, deps); err != nil {
		return err
	}

	fmt.Fprintln(deps.stdout)
	if opts.launchingTUI {
		fmt.Fprintln(deps.stdout, "Setup is complete! Opening messenger-tui...")
	} else {
		fmt.Fprintln(deps.stdout, "Setup is complete! Run `messenger-tui` anytime to open your chats.")
	}
	return nil
}

func offerEncryptedHistoryUnlock(ctx context.Context, c setupClient, deps setupDeps) error {
	fmt.Fprintln(deps.stdout, "Connecting to Messenger's encrypted transport...")
	if err := c.Connect(ctx, true); err != nil {
		return fmt.Errorf("connecting to encrypted chats: %w", err)
	}
	if c.HasEncryptedHistory() {
		fmt.Fprintln(deps.stdout, "Encrypted chat history is already unlocked on this computer.")
		return nil
	}
	exists, err := c.HistoryBackupExists(ctx)
	if err != nil {
		return fmt.Errorf("checking for an encrypted history backup: %w", err)
	}
	if !exists {
		fmt.Fprintln(deps.stdout, "No PIN-protected history backup was found on this account. Live encrypted chats are ready.")
		return nil
	}

	fmt.Fprintln(deps.stdout, "Your account has an encrypted message backup protected by your 6-digit Messenger PIN.")
	fmt.Fprintln(deps.stdout, "Entering your PIN once enrolls this computer so older encrypted messages can load.")
	fmt.Fprintln(deps.stdout, "Your PIN is zeroed from memory immediately after use and is never saved on disk.")
	fmt.Fprintln(deps.stdout, "Careful: Messenger only allows a few wrong attempts before temporarily locking the backup.")

	for {
		done, err := attemptPINUnlockOnce(ctx, c, deps)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
}

// attemptPINUnlockOnce reads a single hidden PIN attempt and zeroes the buffer
// via defer clear(pin) before returning on every code path.
func attemptPINUnlockOnce(ctx context.Context, c setupClient, deps setupDeps) (done bool, err error) {
	fmt.Fprint(deps.stdout, "Enter 6-digit Messenger PIN to unlock encrypted history (or press Enter to skip): ")
	pin, err := deps.readPassword()
	fmt.Fprintln(deps.stdout)
	defer clear(pin)
	if err != nil {
		return false, fmt.Errorf("reading PIN: %w", err)
	}
	if len(pin) == 0 {
		fmt.Fprintln(deps.stdout, "Skipped encrypted history unlock for now. Run `messenger-tui restore-history` anytime to unlock it later.")
		return true, nil
	}
	if !isSixDigits(pin) {
		fmt.Fprintln(deps.stdout, "The PIN must be 6 digits (0-9). Nothing was sent to Messenger. Try again, or press Enter to skip.")
		return false, nil
	}
	if err := c.RestoreEncryptedHistory(ctx, pin); err != nil {
		var pinErr *meta.PINError
		if errors.As(err, &pinErr) {
			fmt.Fprintln(deps.stdout, pinErr.Error())
			fmt.Fprintln(deps.stdout, "Try again carefully, or press Enter to skip for now.")
			return false, nil
		}
		if errors.Is(err, meta.ErrNoHistoryBackup) {
			fmt.Fprintln(deps.stdout, "No PIN-protected history backup was found on this account.")
			return true, nil
		}
		return false, err
	}
	fmt.Fprintln(deps.stdout, "Encrypted chat history is now unlocked on this computer.")
	return true, nil
}

func offerGiphyKeySetup(paths session.Paths, deps setupDeps) error {
	cfgPath := filepath.Join(paths.Dir, "config.toml")
	cfg, _, err := tui.LoadConfig(cfgPath)
	if err != nil {
		fmt.Fprintf(deps.stdout, "Skipping GIPHY setup because %s has an error: %v\n", cfgPath, err)
		return nil
	}
	if strings.TrimSpace(deps.getenv("GIPHY_API_KEY")) != "" || strings.TrimSpace(cfg.GiphyAPIKey) != "" {
		fmt.Fprintln(deps.stdout, "GIPHY API key is already configured.")
		return nil
	}

	for {
		done, err := attemptGiphyKeyOnce(cfgPath, deps)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
}

func attemptGiphyKeyOnce(cfgPath string, deps setupDeps) (done bool, err error) {
	fmt.Fprint(deps.stdout, "Optional: paste a free GIPHY API key from https://developers.giphy.com for live GIF search (press Enter to skip): ")
	rawKey, err := deps.readPassword()
	fmt.Fprintln(deps.stdout)
	defer clear(rawKey)
	if err != nil {
		return false, fmt.Errorf("reading GIPHY API key: %w", err)
	}
	trimmed := bytes.TrimSpace(rawKey)
	if len(trimmed) == 0 {
		fmt.Fprintln(deps.stdout, "Skipped GIPHY API key. Pasting giphy.com links and sending local .gif files still work without a key.")
		return true, nil
	}
	if hasControlBytes(trimmed) {
		fmt.Fprintln(deps.stdout, "That input contained control characters and was not saved. Paste the key again, or press Enter to skip.")
		return false, nil
	}
	if err := tui.WriteGiphyAPIKey(cfgPath, string(trimmed)); err != nil {
		return false, err
	}
	fmt.Fprintf(deps.stdout, "Saved GIPHY API key to %s.\n", cfgPath)
	return true, nil
}

func promptYesNo(r *bufio.Reader, out io.Writer, prompt string, defaultYes bool) (bool, error) {
	for {
		fmt.Fprint(out, prompt)
		line, err := r.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		ans := strings.ToLower(strings.TrimSpace(line))
		if ans == "" {
			if errors.Is(err, io.EOF) && line == "" {
				return false, nil
			}
			return defaultYes, nil
		}
		switch ans {
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		fmt.Fprintln(out, "Please answer y or n.")
	}
}

// isSixDigits checks for 6 ASCII digits without allocating a string copy.
func isSixDigits(b []byte) bool {
	if len(b) != 6 {
		return false
	}
	for _, c := range b {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func hasControlBytes(b []byte) bool {
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		if unicode.IsControl(r) {
			return true
		}
		b = b[size:]
	}
	return false
}
