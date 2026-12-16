package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

const loginURL = "https://www.facebook.com/login"

// LoginTimeout is how long we wait for the user to finish signing in.
var LoginTimeout = 10 * time.Minute

// ErrBrowserClosed means the window was closed before sign-in finished.
var ErrBrowserClosed = errors.New("browser window closed before sign-in finished")

// BrowserLogin opens a visible Chrome/Chromium window with a dedicated
// profile at the Facebook login page, waits until the session cookies exist,
// then closes the window and returns them. Cookie values are never printed.
func BrowserLogin(ctx context.Context, p Paths, status func(string)) (*Session, error) {
	if err := os.MkdirAll(p.ProfileDir, 0o700); err != nil {
		return nil, err
	}
	opts := []chromedp.ExecAllocatorOption{
		chromedp.NoFirstRun,
		chromedp.NoDefaultBrowserCheck,
		chromedp.UserDataDir(p.ProfileDir),
		chromedp.VisibleWindow,
		chromedp.Flag("disable-component-update", true),
		chromedp.Flag("disable-background-networking", true),
		chromedp.Flag("disable-default-apps", true),
		chromedp.Flag("no-pings", true),
	}
	if exe := os.Getenv("MESSENGER_TUI_BROWSER"); exe != "" {
		opts = append(opts, chromedp.ExecPath(exe))
	}
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(ctx, opts...)
	defer cancelAlloc()
	bctx, cancelBrowser := chromedp.NewContext(allocCtx)
	defer cancelBrowser()

	if err := chromedp.Do(bctx, chromedp.Navigate(loginURL)); err != nil {
		return nil, fmt.Errorf("starting browser: %w (is Google Chrome or Chromium installed? set MESSENGER_TUI_BROWSER to its path)", err)
	}
	status("Sign in to Facebook in the browser window (2FA is fine). Waiting...")

	deadline := time.Now().Add(LoginTimeout)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		vals, err := facebookCookies(bctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, ErrBrowserClosed
		}
		s := &Session{Platform: "facebook", Cookies: vals, SavedAt: time.Now().UTC()}
		if len(s.Missing()) == 0 {
			// Give the page a moment to set the remaining cookies (wd, presence).
			time.Sleep(3 * time.Second)
			if v, err := facebookCookies(bctx); err == nil && len(v) >= len(vals) {
				s.Cookies = v
			}
			_ = chromedp.Cancel(bctx) // closes the browser window
			return s, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out after %s waiting for sign-in", LoginTimeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-bctx.Done():
			return nil, ErrBrowserClosed
		case <-ticker.C:
		}
	}
}

func facebookCookies(ctx context.Context) (map[string]string, error) {
	res, err := chromedp.Call(ctx, network.GetCookies,
		network.GetCookiesParams{URLs: []string{"https://www.facebook.com/"}})
	if err != nil {
		return nil, err
	}
	keep := map[string]bool{}
	for _, n := range RequiredCookies {
		keep[n] = true
	}
	for _, n := range OptionalCookies {
		keep[n] = true
	}
	out := map[string]string{}
	for _, c := range res.Cookies {
		if keep[c.Name] && c.Value != "" {
			out[c.Name] = c.Value
		}
	}
	return out, nil
}
