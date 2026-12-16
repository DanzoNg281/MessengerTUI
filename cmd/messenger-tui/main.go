package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	_ "golang.org/x/image/webp"
	"golang.org/x/term"

	"github.com/truong/messenger-tui/internal/media"
	"github.com/truong/messenger-tui/internal/meta"
	"github.com/truong/messenger-tui/internal/session"
	"github.com/truong/messenger-tui/internal/termimg"
	"github.com/truong/messenger-tui/internal/tui"
)

const usage = `messenger-tui: Facebook Messenger in your terminal (unofficial)

Usage:
  messenger-tui                            open the full-screen chat app
  messenger-tui setup [--relogin]          guided sign-in, encrypted history unlock and optional GIPHY key
  messenger-tui login                      sign in to Facebook in a browser window (2FA supported)
  messenger-tui whoami                     show the signed-in user and how many chats loaded
  messenger-tui chats [--more N]           list chats (--more loads N extra pages of older chats)
  messenger-tui history <chat> [--limit N] [--before CURSOR]
                                           show recent messages, then older pages with --before
  messenger-tui watch                      stream incoming messages until Ctrl-C
  messenger-tui send <chat> <text...>      send a text message
  messenger-tui restore-history            unlock older encrypted messages with your backup PIN
  messenger-tui imgtest <image>            show how images draw in this terminal
  messenger-tui logout                     delete the saved session, keys and browser profile

<chat> is a chat ID from 'chats' or part of the chat's name.

Environment:
  MESSENGER_TUI_BROWSER  path to Chrome/Chromium if it isn't found automatically
  MESSENGER_TUI_IMAGES   force image drawing: kitty, sixel, blocks or off
  MESSENGER_TUI_DEBUG    set to 1 to print library logs (to debug.log in the TUI)
  GIPHY_API_KEY          optional free GIPHY key for live GIF search (overrides config.toml)
`

func main() {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(50)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	paths, err := session.DefaultPaths()
	if err != nil {
		fatal(err)
	}
	if len(os.Args) < 2 {
		runTUI(ctx, paths)
		return
	}
	args := os.Args[2:]

	switch os.Args[1] {
	case "setup":
		cmdSetup(ctx, paths, args)
	case "login":
		if err := runLogin(ctx, paths, defaultSetupDeps()); err != nil {
			fatal(err)
		}
	case "whoami":
		cmdWhoami(ctx, paths)
	case "chats":
		cmdChats(ctx, paths, args)
	case "history":
		cmdHistory(ctx, paths, args)
	case "watch":
		cmdWatch(ctx, paths)
	case "send":
		cmdSend(ctx, paths, args)
	case "restore-history":
		cmdRestoreHistory(ctx, paths)
	case "logout":
		if err := session.Remove(paths); err != nil {
			fatal(err)
		}
		if dir, err := media.CacheDir(); err == nil {
			_ = os.RemoveAll(dir) // downloaded photos and voice messages
		}
		fmt.Println("Signed out: deleted the saved session, encryption keys and sign-in browser profile.")
		fmt.Println("messenger-tui may still be listed as a device in Messenger's settings; you can remove it there.")
	case "imgtest":
		cmdImgTest(args)
	case "-h", "--help", "help":
		fmt.Print(usage)
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}

func runTUI(ctx context.Context, paths session.Paths) {
	ready, err := ensureSignedInForTUI(ctx, paths, defaultSetupDeps())
	if err != nil {
		fatal(err)
	}
	if !ready {
		return
	}
	opts := meta.Options{}
	if os.Getenv("MESSENGER_TUI_DEBUG") != "" {
		if err := os.MkdirAll(paths.Dir, 0o700); err != nil {
			fatal(err)
		}
		f, err := os.OpenFile(filepath.Join(paths.Dir, "debug.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			fatal(err)
		}
		defer f.Close()
		opts.LogOutput = f
	}
	if err := tui.Run(ctx, paths, opts); err != nil {
		fatal(err)
	}
}

func open(ctx context.Context, paths session.Paths) *meta.Client {
	s, err := session.Load(paths)
	if err != nil {
		fatal(err)
	}
	c, err := meta.Open(ctx, s, paths, meta.Options{Status: func(m string) { fmt.Fprintln(os.Stderr, m) }})
	if err != nil {
		fatal(err)
	}
	return c
}

func connect(ctx context.Context, c *meta.Client, withEncryption bool) {
	if err := c.Connect(ctx, withEncryption); err != nil {
		c.Close()
		fatal(err)
	}
}

// parseInterleaved lets flags appear before or after positional arguments.
func parseInterleaved(fs *flag.FlagSet, args []string) []string {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			os.Exit(2)
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

func cmdWhoami(ctx context.Context, paths session.Paths) {
	c := open(ctx, paths)
	defer c.Close()
	me := c.Me()
	fmt.Printf("Signed in as %s (Facebook ID %d)\n", me.Name, me.FBID)
	fmt.Printf("Initial sync returned %d chats.\n", len(c.Chats()))
}

func cmdChats(ctx context.Context, paths session.Paths, args []string) {
	fs := flag.NewFlagSet("chats", flag.ExitOnError)
	more := fs.Int("more", 0, "load this many extra pages of older chats")
	parseInterleaved(fs, args)

	c := open(ctx, paths)
	defer c.Close()
	if *more > 0 {
		connect(ctx, c, false)
		for i := 0; i < *more; i++ {
			ok, err := c.LoadMoreChats(ctx)
			if err != nil {
				fatal(fmt.Errorf("loading more chats: %w", err))
			}
			if !ok {
				break
			}
			time.Sleep(time.Second) // be gentle, like the web client
		}
	}
	chats := c.Chats()
	fmt.Printf("%-18s %-5s %-28s %-12s %s\n", "ID", "", "NAME", "LAST", "PREVIEW")
	for _, ch := range chats {
		lock, kind := "  ", "  "
		if ch.Encrypted {
			lock = "🔒"
		}
		if ch.Group {
			kind = "👥"
		}
		name := ch.Name
		if ch.UnreadCount > 99 {
			name = "(99+) " + name
		} else if ch.UnreadCount > 0 {
			name = fmt.Sprintf("(%d) %s", ch.UnreadCount, name)
		} else if ch.Unread {
			name = "* " + name
		}
		fmt.Printf("%-18d %s %s %-28s %-12s %s\n", ch.ID, lock, kind, trunc(name, 28), ago(ch.LastActivity), trunc(oneLine(ch.Snippet), 50))
	}
	fmt.Printf("\n%d chats (🔒 end-to-end encrypted, 👥 group, * or (N) unread)\n", len(chats))
}

func cmdHistory(ctx context.Context, paths session.Paths, args []string) {
	fs := flag.NewFlagSet("history", flag.ExitOnError)
	limit := fs.Int("limit", 20, "messages per page (encrypted chats)")
	before := fs.String("before", "", "cursor from the previous page")
	pos := parseInterleaved(fs, args)
	if len(pos) != 1 {
		fatal(errors.New("usage: messenger-tui history <chat> [--limit N] [--before CURSOR]"))
	}
	c := open(ctx, paths)
	defer c.Close()
	chat, err := c.ResolveChat(pos[0])
	if err != nil {
		fatal(err)
	}
	connect(ctx, c, false)
	page, err := c.History(ctx, chat, *before, *limit)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("── %s (%d)%s ──\n", chat.Name, chat.ID, lockSuffix(chat.Encrypted))
	if page.Note != "" {
		fmt.Println("note:", page.Note)
	}
	for _, m := range page.Messages {
		printMessage(m, "")
	}
	if len(page.Messages) == 0 {
		fmt.Println("(no messages)")
	}
	if page.HasMore {
		fmt.Printf("\nOlder messages: messenger-tui history %d --before '%s'\n", chat.ID, page.Cursor)
	}
}

func cmdWatch(ctx context.Context, paths session.Paths) {
	c := open(ctx, paths)
	defer c.Close()
	connect(ctx, c, true)
	fmt.Fprintln(os.Stderr, "Connected (plain + encrypted). Waiting for messages, Ctrl-C to stop.")
	names := map[int64]string{}
	refresh := func() {
		for _, ch := range c.Chats() {
			names[ch.ID] = ch.Name
		}
	}
	refresh()
	for {
		select {
		case <-ctx.Done():
			return
		case evt := <-c.Events():
			switch e := evt.(type) {
			case meta.MessageEvent:
				if _, ok := names[e.Message.ChatID]; !ok {
					refresh()
				}
				printMessage(e.Message, names[e.Message.ChatID])
			case meta.ReactionEvent:
				chatName := names[e.ChatID]
				if chatName == "" {
					refresh()
					chatName = names[e.ChatID]
				}
				who := e.SenderName
				if e.FromMe {
					who = "me"
				} else if who == "" {
					who = strconv.FormatInt(e.SenderID, 10)
				}
				action := "reacted " + e.Emoji
				if e.Emoji == "" {
					action = "removed reaction"
				}
				if chatName != "" {
					fmt.Printf("%s [%s] %s %s (%s)\n", e.Time.Local().Format("2006-01-02 15:04"), chatName, who, action, e.MessageID)
				} else {
					fmt.Printf("%s %s %s (%s)\n", e.Time.Local().Format("2006-01-02 15:04"), who, action, e.MessageID)
				}
			case meta.StatusEvent:
				if e.Err != nil {
					fmt.Fprintf(os.Stderr, "[%s] %v\n", e.Component, e.Err)
				} else if e.Connected {
					fmt.Fprintf(os.Stderr, "[%s] connected\n", e.Component)
				}
			}
		}
	}
}

func cmdSend(ctx context.Context, paths session.Paths, args []string) {
	if len(args) < 2 {
		fatal(errors.New("usage: messenger-tui send <chat> <text...>"))
	}
	text := strings.TrimSpace(strings.Join(args[1:], " "))
	c := open(ctx, paths)
	defer c.Close()
	chat, err := c.ResolveChat(args[0])
	if err != nil {
		fatal(err)
	}
	connect(ctx, c, chat.Encrypted)
	m, err := c.Send(ctx, chat, text)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("Sent to %s%s at %s\n", chat.Name, lockSuffix(chat.Encrypted), m.Time.Local().Format("15:04:05"))
}

func cmdRestoreHistory(ctx context.Context, paths session.Paths) {
	c := open(ctx, paths)
	defer c.Close()
	if c.HasEncryptedHistory() {
		fmt.Println("Encrypted history is already unlocked on this computer.")
		return
	}
	connect(ctx, c, true)
	ok, err := c.HistoryBackupExists(ctx)
	if err != nil {
		fatal(fmt.Errorf("checking for a history backup: %w", err))
	}
	if !ok {
		fatal(meta.ErrNoHistoryBackup)
	}
	fmt.Println("Your Messenger account has an encrypted history backup.")
	fmt.Println("Enter the 6-digit PIN you set in Messenger (it is used once and never saved).")
	fmt.Println("Careful: Messenger only allows a few wrong attempts before the backup is locked.")
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		fatal(errors.New("restore-history needs an interactive terminal to read the PIN"))
	}
	fmt.Print("PIN: ")
	pin, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	if err != nil {
		fatal(err)
	}
	defer clear(pin)
	if !isSixDigits(pin) {
		fatal(errors.New("the PIN must be 6 digits and nothing was sent"))
	}
	if err := c.RestoreEncryptedHistory(ctx, pin); err != nil {
		fatal(err)
	}
	fmt.Println("Done. `messenger-tui history <chat>` now shows older encrypted messages.")
}

func printMessage(m meta.Message, chatName string) {
	who := m.SenderName
	if m.FromMe {
		who = "me"
	}
	prefix := ""
	if chatName != "" {
		prefix = fmt.Sprintf("[%s%s] ", chatName, lockSuffix(m.Encrypted))
	}
	rx := formatCLIReactions(m.Reactions)
	fmt.Printf("%s %s%s: %s%s\n", m.Time.Local().Format("2006-01-02 15:04"), prefix, who, m.Text, rx)
}

func formatCLIReactions(reactions []meta.Reaction) string {
	if len(reactions) == 0 {
		return ""
	}
	counts := map[string]int{}
	var order []string
	for _, r := range reactions {
		if r.Emoji == "" {
			continue
		}
		if _, ok := counts[r.Emoji]; !ok {
			order = append(order, r.Emoji)
		}
		counts[r.Emoji]++
	}
	if len(order) == 0 {
		return ""
	}
	var parts []string
	for _, e := range order {
		if n := counts[e]; n > 1 {
			parts = append(parts, fmt.Sprintf("%s×%d", e, n))
		} else {
			parts = append(parts, e)
		}
	}
	return " [" + strings.Join(parts, " ") + "]"
}

func lockSuffix(enc bool) string {
	if enc {
		return " 🔒"
	}
	return ""
}

func ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
	return t.Local().Format("2006-01-02")
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func cmdImgTest(args []string) {
	if len(args) != 1 {
		fatal(errors.New("usage: messenger-tui imgtest <image file>"))
	}
	f, err := os.Open(args[0])
	if err != nil {
		fatal(err)
	}
	img, _, err := image.Decode(f)
	f.Close()
	if err != nil {
		fatal(err)
	}
	caps := termimg.Detect(os.Getenv("MESSENGER_TUI_IMAGES"))
	fmt.Printf("Image method: %s (cell %dx%d px)\n", caps.Mode, caps.CellW, caps.CellH)
	b := img.Bounds()
	cols, rows := termimg.Fit(b.Dx(), b.Dy(), 60, 12, caps.CellW, caps.CellH)
	switch caps.Mode {
	case termimg.ModeKitty:
		tx, err := termimg.KittyTransmit(1, termimg.Shrink(img, 1280))
		if err != nil {
			fatal(err)
		}
		fmt.Print(tx + strings.Repeat("\n", rows) + "\x1b[" + strconv.Itoa(rows) + "A")
		fmt.Printf("\x1b_Ga=p,i=1,c=%d,r=%d,q=2\x1b\\", cols, rows)
		fmt.Print(strings.Repeat("\n", rows))
		fmt.Print(termimg.KittyFreeAll)
	case termimg.ModeSixel:
		fmt.Println(termimg.Sixel(termimg.Scale(img, cols*caps.CellW, rows*caps.CellH)))
	case termimg.ModeOff:
		fmt.Println("(images are turned off)")
	default:
		for _, l := range termimg.HalfBlocks(img, cols, rows) {
			fmt.Println(l)
		}
	}
	fmt.Println("If the picture looks wrong, try MESSENGER_TUI_IMAGES=blocks (or kitty / sixel).")
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}
