package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/session"
)

const usage = `messenger-tui: Facebook Messenger in your terminal (unofficial)

Usage:
  messenger-tui login    sign in to Facebook in a browser window (2FA supported)
  messenger-tui whoami   show the signed-in user and how many chats loaded
  messenger-tui logout   delete the saved session and sign-in browser profile

Environment:
  MESSENGER_TUI_BROWSER  path to Chrome/Chromium if it isn't found automatically
  MESSENGER_TUI_DEBUG    set to 1 to print library logs to stderr
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	paths, err := session.DefaultPaths()
	if err != nil {
		fatal(err)
	}

	switch os.Args[1] {
	case "login":
		fmt.Println("Opening a browser window to sign in to Facebook...")
		s, err := session.BrowserLogin(ctx, paths, func(m string) { fmt.Println(m) })
		if err != nil {
			fatal(fmt.Errorf("sign-in failed: %w", err))
		}
		if err := session.Save(paths, s); err != nil {
			fatal(fmt.Errorf("saving session: %w", err))
		}
		fmt.Println("Signed in. Session saved to", paths.SessionFile)
		whoami(ctx, paths)
	case "whoami":
		whoami(ctx, paths)
	case "logout":
		if err := session.Remove(paths); err != nil {
			fatal(err)
		}
		fmt.Println("Signed out: deleted the saved session and sign-in browser profile.")
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}

func whoami(ctx context.Context, paths session.Paths) {
	s, err := session.Load(paths)
	if err != nil {
		fatal(err)
	}
	me, threads, err := meta.New(s).Load(ctx)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("Signed in as %s (Facebook ID %d)\n", me.Name, me.FBID)
	fmt.Printf("Initial sync returned %d chats.\n", len(threads))
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
