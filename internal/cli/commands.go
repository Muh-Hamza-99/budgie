package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"budgie/internal/config"
	"budgie/internal/daemon"
	"budgie/internal/ipc"
	"budgie/internal/media"
	"budgie/internal/notify"
	"budgie/internal/qr"
	"budgie/internal/store"
)

func runAuth(ctx context.Context, out *Output, cfg config.Config, args []string) int {
	if len(args) == 0 {
		out.Errorf("usage: budgie auth <login|status|logout>\n")
		return 2
	}
	sub := args[0]
	switch sub {
	case "status":
		cli := ipc.NewClient(cfg.SocketPath)
		if !cli.Ping(ctx) {
			// Fast read-only fallback when daemon isn't running.
			if st, err := store.OpenReadOnly(ctx, cfg.DBPath); err == nil {
				defer st.Close()
				dev, derr := st.LoadDevice(ctx)
				res := ipc.AuthStatusResult{Paired: derr == nil && dev.JID != "", Connected: false, JID: dev.JID, LID: dev.LID, Platform: dev.Platform}
				return printAuthStatus(out, res)
			}
			return printAuthStatus(out, ipc.AuthStatusResult{})
		}
		var res ipc.AuthStatusResult
		if err := cli.Call(ctx, ipc.MethodAuthStatus, nil, &res); err != nil {
			out.Errorf("budgie auth status: %v\n", err)
			return 1
		}
		return printAuthStatus(out, res)

	case "logout":
		if err := daemon.EnsureRunning(ctx, cfg); err != nil {
			out.Errorf("budgie auth logout: %v\n", err)
			return 1
		}
		var res map[string]bool
		if err := ipc.NewClient(cfg.SocketPath).Call(ctx, ipc.MethodAuthLogout, nil, &res); err != nil {
			out.Errorf("budgie auth logout: %v\n", err)
			return 1
		}
		if out.JSONMode {
			_ = out.WriteJSON(map[string]any{"logged_out": true})
		} else {
			out.Printf("Logged out and cleared local session.\n")
		}
		return 0

	case "login":
		solidMode := false
		compactMode := false
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "--solid":
				solidMode = true
			case "--compact":
				compactMode = true
			}
		}
		if err := daemon.EnsureRunning(ctx, cfg); err != nil {
			out.Errorf("budgie auth login: %v\n", err)
			return 1
		}
		sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
		gfxProto := media.DetectGraphicsProto(nil)
		qrCount := 0
		err := ipc.NewClient(cfg.SocketPath).Stream(sigCtx, ipc.MethodAuthLogin, nil, func(evt ipc.Event) error {
			if out.JSONMode {
				return out.WriteJSON(evt)
			}
			switch evt.Type {
			case "qr":
				qrCount++
				if out.Color && qrCount > 1 {
					// Clear previous QR on TTY so only one active QR is shown at a time.
					out.Printf("\x1b[2J\x1b[H")
				}
				valid := ""
				if evt.Timeout > 0 {
					valid = fmt.Sprintf(" (valid %ds)", evt.Timeout)
				}
				code, err := qr.Encode(evt.QRCode)
				if err != nil {
					out.Printf("QR payload%s: %s\n", valid, evt.QRCode)
					return nil
				}
				out.Printf("Scan this QR code in WhatsApp -> Linked Devices%s:\n\n", valid)
				if out.Color && gfxProto == media.ProtoKitty && !solidMode && !compactMode {
					if pngBytes, perr := code.RenderPNG(6); perr == nil {
						out.Printf("%s\n", media.EncodeKittyPNG(pngBytes, 44, 22))
						return nil
					}
				}
				if out.Color {
					if solidMode {
						out.Printf("%s\n", code.RenderANSISolidBlocks())
					} else {
						// Default: gap-free ANSI background-colored half-blocks (fits standard terminal heights).
						// Use --solid for 2-space glyph-free blocks if your terminal font still shows half-block seams.
						out.Printf("%s\n", code.RenderANSIHalfBlocks())
					}
				} else {
					out.Printf("%s\n", code.RenderHalfBlocks())
				}
			case "pair_success":
				out.Printf("%s Paired device %s\n", out.Green("✓"), evt.JID)
			case "connected":
				out.Printf("%s Connected as %s\n", out.Green("✓"), evt.JID)
			case "pair_error":
				return errors.New(evt.Error)
			}
			return nil
		})
		if err != nil && !errors.Is(err, context.Canceled) {
			out.Errorf("budgie auth login: %v\n", err)
			return 1
		}
		return 0

	default:
		out.Errorf("unknown auth subcommand %q (expected login, status, logout)\n", sub)
		return 2
	}
}

func printAuthStatus(out *Output, res ipc.AuthStatusResult) int {
	if out.JSONMode {
		_ = out.WriteJSON(res)
		return 0
	}
	state := out.Red("unpaired")
	if res.Paired && res.Connected {
		state = out.Green("connected")
	} else if res.Paired {
		state = out.Yellow("paired (disconnected)")
	}
	out.Printf("Status: %s\n", state)
	if res.JID != "" {
		out.Printf("Device: %s\n", res.JID)
	}
	if res.Platform != "" {
		out.Printf("Platform: %s\n", res.Platform)
	}
	return 0
}

func runDaemon(ctx context.Context, out *Output, cfg config.Config, args []string) int {
	if len(args) == 0 {
		out.Errorf("usage: budgie daemon <start|stop|status|logs|install|run>\n")
		return 2
	}
	switch args[0] {
	case "run":
		sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
		notifier := notify.New(3 * time.Second)
		d, err := daemon.New(sigCtx, daemon.Options{
			Config: cfg,
			Logger: log.New(out.Err, "[budgied] ", log.LstdFlags),
			OnNotify: func(chat store.Chat, msg store.Message) {
				title := chat.Name
				if title == "" {
					title = chat.JID
				}
				body := msg.TextBody
				if body == "" && msg.MediaType != "" {
					body = "[" + msg.MediaType + "]"
				}
				notifier.Notify(chat.JID, title, body)
			},
		})
		if err != nil {
			out.Errorf("budgie daemon run: %v\n", err)
			return 1
		}
		if err := d.Start(sigCtx); err != nil {
			out.Errorf("budgie daemon run: %v\n", err)
			return 1
		}
		return 0

	case "start":
		if err := daemon.EnsureRunning(ctx, cfg); err != nil {
			out.Errorf("budgie daemon start: %v\n", err)
			return 1
		}
		var st ipc.DaemonStatusResult
		_ = ipc.NewClient(cfg.SocketPath).Call(ctx, ipc.MethodDaemonStatus, nil, &st)
		if out.JSONMode {
			_ = out.WriteJSON(st)
		} else {
			out.Printf("%s Budgie daemon running (pid %d, socket %s)\n", out.Green("✓"), st.PID, st.SocketPath)
		}
		return 0

	case "stop":
		cli := ipc.NewClient(cfg.SocketPath)
		if !cli.Ping(ctx) {
			if out.JSONMode {
				_ = out.WriteJSON(map[string]any{"stopped": true, "was_running": false})
			} else {
				out.Printf("Daemon is not running.\n")
			}
			return 0
		}
		var res map[string]bool
		if err := cli.Call(ctx, ipc.MethodDaemonShutdown, nil, &res); err != nil {
			out.Errorf("budgie daemon stop: %v\n", err)
			return 1
		}
		if out.JSONMode {
			_ = out.WriteJSON(map[string]any{"stopped": true, "was_running": true})
		} else {
			out.Printf("Daemon stopped.\n")
		}
		return 0

	case "status":
		cli := ipc.NewClient(cfg.SocketPath)
		if !cli.Ping(ctx) {
			res := ipc.DaemonStatusResult{Running: false, SocketPath: cfg.SocketPath, DBPath: cfg.DBPath}
			if out.JSONMode {
				_ = out.WriteJSON(res)
			} else {
				out.Printf("Daemon: %s\nSocket: %s\n", out.Red("stopped"), cfg.SocketPath)
			}
			return 0
		}
		var res ipc.DaemonStatusResult
		if err := cli.Call(ctx, ipc.MethodDaemonStatus, nil, &res); err != nil {
			out.Errorf("budgie daemon status: %v\n", err)
			return 1
		}
		if out.JSONMode {
			_ = out.WriteJSON(res)
			return 0
		}
		out.Printf("Daemon:    %s (pid %d, uptime %ds)\n", out.Green("running"), res.PID, res.UptimeSec)
		out.Printf("WhatsApp:  paired=%v connected=%v %s\n", res.Paired, res.Connected, res.DeviceJID)
		out.Printf("Socket:    %s\n", res.SocketPath)
		out.Printf("Database:  %s\n", res.DBPath)
		out.Printf("Queue:     %d pending\n", res.QueueDepth)
		return 0

	case "logs":
		lines := 50
		for i := 1; i < len(args); i++ {
			if args[i] == "-n" && i+1 < len(args) {
				i++
				if v, err := strconv.Atoi(args[i]); err == nil && v > 0 {
					lines = v
				}
			}
		}
		f, err := os.Open(cfg.LogPath)
		if err != nil {
			out.Errorf("budgie daemon logs: %v\n", err)
			return 1
		}
		defer f.Close()
		var all []string
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			all = append(all, sc.Text())
		}
		start := 0
		if len(all) > lines {
			start = len(all) - lines
		}
		for _, l := range all[start:] {
			out.Printf("%s\n", l)
		}
		return 0

	case "install":
		exe, err := os.Executable()
		if err != nil {
			out.Errorf("budgie daemon install: %v\n", err)
			return 1
		}
		p, err := daemon.InstallUserService(cfg, exe)
		if err != nil {
			out.Errorf("budgie daemon install: %v\n", err)
			return 1
		}
		if out.JSONMode {
			_ = out.WriteJSON(map[string]string{"service_file": p})
		} else {
			out.Printf("Installed user service at %s\n", p)
		}
		return 0

	default:
		out.Errorf("unknown daemon subcommand %q\n", args[0])
		return 2
	}
}

func runChats(ctx context.Context, out *Output, cfg config.Config, args []string) int {
	if len(args) == 0 || args[0] != "list" {
		out.Errorf("usage: budgie chats list [--unread] [--limit N] [--json]\n")
		return 2
	}
	unreadOnly := false
	limit := 50
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--unread":
			unreadOnly = true
		case "--limit":
			if i+1 < len(args) {
				i++
				if v, err := strconv.Atoi(args[i]); err == nil && v > 0 {
					limit = v
				}
			}
		}
	}

	var chats []store.Chat
	cli := ipc.NewClient(cfg.SocketPath)
	if cli.Ping(ctx) {
		if err := cli.Call(ctx, ipc.MethodChatsList, ipc.ChatsListParams{UnreadOnly: unreadOnly, Limit: limit}, &chats); err != nil {
			out.Errorf("budgie chats list: %v\n", err)
			return 1
		}
	} else {
		st, err := store.OpenReadOnly(ctx, cfg.DBPath)
		if err != nil {
			out.Errorf("budgie chats list: %v\n", err)
			return 1
		}
		defer st.Close()
		chats, err = st.ListChats(ctx, unreadOnly, limit)
		if err != nil {
			out.Errorf("budgie chats list: %v\n", err)
			return 1
		}
	}

	if out.JSONMode {
		if chats == nil {
			chats = []store.Chat{}
		}
		_ = out.WriteJSON(chats)
		return 0
	}
	if len(chats) == 0 {
		out.Printf("No chats found.\n")
		return 0
	}
	for _, c := range chats {
		name := c.Name
		if name == "" {
			name = c.JID
		}
		pin := " "
		if c.IsPinned {
			pin = "*"
		}
		badge := ""
		if c.UnreadCount > 0 {
			badge = " " + out.Green(fmt.Sprintf("(%d)", c.UnreadCount))
		}
		ts := formatShortTime(c.LastMessageTS)
		out.Printf("%s %-24s%s  %s  %s\n", pin, out.Bold(truncate(name, 24)), badge, out.Dim(ts), truncate(c.LastMessagePreview, 48))
	}
	return 0
}

func runMessages(ctx context.Context, out *Output, cfg config.Config, args []string) int {
	if len(args) < 2 || args[0] != "list" {
		out.Errorf("usage: budgie messages list <chat-query> [--limit N] [--since <duration>] [--json]\n")
		return 2
	}
	chatQuery := args[1]
	limit := 50
	var sinceTS int64
	for i := 2; i < len(args); i++ {
		switch args[i] {
		case "--limit":
			if i+1 < len(args) {
				i++
				if v, err := strconv.Atoi(args[i]); err == nil && v > 0 {
					limit = v
				}
			}
		case "--since":
			if i+1 < len(args) {
				i++
				ts, err := parseSince(args[i])
				if err != nil {
					out.Errorf("budgie messages list: invalid --since %q: %v\n", args[i], err)
					return 2
				}
				sinceTS = ts
			}
		}
	}

	var res ipc.MessagesListResult
	cli := ipc.NewClient(cfg.SocketPath)
	if cli.Ping(ctx) {
		if err := cli.Call(ctx, ipc.MethodMessagesList, ipc.MessagesListParams{ChatQuery: chatQuery, Limit: limit, SinceTS: sinceTS}, &res); err != nil {
			out.Errorf("budgie messages list: %v\n", err)
			return 1
		}
	} else {
		st, err := store.OpenReadOnly(ctx, cfg.DBPath)
		if err != nil {
			out.Errorf("budgie messages list: %v\n", err)
			return 1
		}
		defer st.Close()
		chat, err := st.ResolveChat(ctx, chatQuery)
		if err != nil {
			out.Errorf("budgie messages list: %v\n", err)
			return 1
		}
		msgs, err := st.ListMessages(ctx, chat.JID, limit, sinceTS)
		if err != nil {
			out.Errorf("budgie messages list: %v\n", err)
			return 1
		}
		res = ipc.MessagesListResult{Chat: chat, Messages: msgs}
	}

	if out.JSONMode {
		if res.Messages == nil {
			res.Messages = []store.Message{}
		}
		_ = out.WriteJSON(res)
		return 0
	}
	for _, m := range res.Messages {
		who := m.SenderName
		if who == "" {
			who = m.SenderJID
		}
		if m.IsFromMe {
			who = out.Cyan("you")
		} else if !res.Chat.IsGroup && res.Chat.Name != "" {
			who = out.Bold(res.Chat.Name)
		} else {
			who = out.Bold(who)
		}
		body := m.TextBody
		if m.MediaType != "" {
			tag := fmt.Sprintf("[%s]", m.MediaType)
			if body != "" {
				body = tag + " " + body
			} else {
				body = tag
			}
		}
		out.Printf("%s %s %s: %s\n", out.Dim(formatShortTime(m.Timestamp)), out.Dim(m.ID), who, body)
	}
	return 0
}

func runSearch(ctx context.Context, out *Output, cfg config.Config, args []string) int {
	if len(args) == 0 {
		out.Errorf("usage: budgie search <query> [--chat <name>] [--limit N] [--json]\n")
		return 2
	}
	var queryParts []string
	chatQuery := ""
	limit := 25
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--chat":
			if i+1 < len(args) {
				i++
				chatQuery = args[i]
			}
		case "--limit":
			if i+1 < len(args) {
				i++
				if v, err := strconv.Atoi(args[i]); err == nil && v > 0 {
					limit = v
				}
			}
		default:
			queryParts = append(queryParts, args[i])
		}
	}
	query := strings.Join(queryParts, " ")
	if query == "" {
		out.Errorf("budgie search: query cannot be empty\n")
		return 2
	}

	var hits []store.SearchResult
	cli := ipc.NewClient(cfg.SocketPath)
	if cli.Ping(ctx) {
		if err := cli.Call(ctx, ipc.MethodSearch, ipc.SearchParams{Query: query, ChatQuery: chatQuery, Limit: limit}, &hits); err != nil {
			out.Errorf("budgie search: %v\n", err)
			return 1
		}
	} else {
		st, err := store.OpenReadOnly(ctx, cfg.DBPath)
		if err != nil {
			out.Errorf("budgie search: %v\n", err)
			return 1
		}
		defer st.Close()
		chatJID := ""
		if chatQuery != "" {
			c, err := st.ResolveChat(ctx, chatQuery)
			if err != nil {
				out.Errorf("budgie search: %v\n", err)
				return 1
			}
			chatJID = c.JID
		}
		hits, err = st.SearchMessages(ctx, query, chatJID, limit)
		if err != nil {
			out.Errorf("budgie search: %v\n", err)
			return 1
		}
	}

	if out.JSONMode {
		if hits == nil {
			hits = []store.SearchResult{}
		}
		_ = out.WriteJSON(hits)
		return 0
	}
	if len(hits) == 0 {
		out.Printf("No matches.\n")
		return 0
	}
	for _, h := range hits {
		chatLabel := h.ChatName
		if chatLabel == "" {
			chatLabel = h.ChatJID
		}
		out.Printf("%s %s %s: %s\n", out.Dim(formatShortTime(h.Timestamp)), out.Cyan(chatLabel), out.Dim(h.MessageID), h.Snippet)
	}
	return 0
}

func runTail(ctx context.Context, out *Output, cfg config.Config, args []string) int {
	chatQuery := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "--chat" && i+1 < len(args) {
			i++
			chatQuery = args[i]
		}
	}
	if err := daemon.EnsureRunning(ctx, cfg); err != nil {
		out.Errorf("budgie tail: %v\n", err)
		return 1
	}
	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := ipc.NewClient(cfg.SocketPath).Stream(sigCtx, ipc.MethodEventsSubscribe, ipc.SubscribeParams{ChatQuery: chatQuery}, func(evt ipc.Event) error {
		if evt.Type != "message" {
			return nil
		}
		if out.JSONMode {
			return out.WriteJSON(evt)
		}
		chat := evt.ChatName
		if chat == "" {
			chat = evt.ChatJID
		}
		body := ""
		sender := ""
		if evt.Message != nil {
			body = evt.Message.TextBody
			if body == "" && evt.Message.MediaType != "" {
				body = "[" + evt.Message.MediaType + "]"
			}
			if strings.HasSuffix(evt.ChatJID, "@g.us") && evt.Message.SenderName != "" {
				sender = " (" + evt.Message.SenderName + ")"
			}
		}
		out.Printf("%s %s%s: %s\n", out.Dim(formatShortTime(evt.Timestamp)), out.Bold(chat), sender, body)
		return nil
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		out.Errorf("budgie tail: %v\n", err)
		return 1
	}
	return 0
}

func runSend(ctx context.Context, out *Output, cfg config.Config, stdin io.Reader, args []string) int {
	if len(args) == 0 {
		out.Errorf("usage: budgie send <chat-query> \"<message>\" | --file <path> [--caption \"...\"]\n")
		return 2
	}
	chatQuery := args[0]
	var textParts []string
	filePath := ""
	caption := ""
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--file":
			if i+1 < len(args) {
				i++
				filePath = args[i]
			}
		case "--caption":
			if i+1 < len(args) {
				i++
				caption = args[i]
			}
		default:
			textParts = append(textParts, args[i])
		}
	}
	text := strings.Join(textParts, " ")
	if filePath == "" && text == "" {
		// Read from stdin when piped (e.g. `echo "done" | budgie send "Mom"`).
		if stdin != nil {
			data, err := io.ReadAll(stdin)
			if err != nil {
				out.Errorf("budgie send: read stdin: %v\n", err)
				return 1
			}
			text = strings.TrimRight(string(data), "\r\n")
		}
	}
	if filePath == "" && text == "" {
		out.Errorf("budgie send: message text or --file is required\n")
		return 2
	}
	if err := daemon.EnsureRunning(ctx, cfg); err != nil {
		out.Errorf("budgie send: %v\n", err)
		return 1
	}
	var res ipc.SendResult
	if err := ipc.NewClient(cfg.SocketPath).Call(ctx, ipc.MethodSend, ipc.SendParams{
		ChatQuery: chatQuery,
		Text:      text,
		FilePath:  filePath,
		Caption:   caption,
	}, &res); err != nil {
		out.Errorf("budgie send: %v\n", err)
		return 1
	}
	if out.JSONMode {
		_ = out.WriteJSON(res)
	} else {
		out.Printf("%s Sent %s to %s\n", out.Green("✓"), res.MessageID, res.ChatJID)
	}
	return 0
}

func runReply(ctx context.Context, out *Output, cfg config.Config, args []string) int {
	if len(args) < 2 {
		out.Errorf("usage: budgie reply <message-id> \"<text>\"\n")
		return 2
	}
	if err := daemon.EnsureRunning(ctx, cfg); err != nil {
		out.Errorf("budgie reply: %v\n", err)
		return 1
	}
	var res ipc.SendResult
	if err := ipc.NewClient(cfg.SocketPath).Call(ctx, ipc.MethodReply, ipc.ReplyParams{
		MessageID: args[0],
		Text:      strings.Join(args[1:], " "),
	}, &res); err != nil {
		out.Errorf("budgie reply: %v\n", err)
		return 1
	}
	if out.JSONMode {
		_ = out.WriteJSON(res)
	} else {
		out.Printf("%s Replied with %s\n", out.Green("✓"), res.MessageID)
	}
	return 0
}

func runReact(ctx context.Context, out *Output, cfg config.Config, args []string) int {
	if len(args) < 2 {
		out.Errorf("usage: budgie react <message-id> <emoji>\n")
		return 2
	}
	if err := daemon.EnsureRunning(ctx, cfg); err != nil {
		out.Errorf("budgie react: %v\n", err)
		return 1
	}
	var res ipc.SendResult
	if err := ipc.NewClient(cfg.SocketPath).Call(ctx, ipc.MethodReact, ipc.ReactParams{
		MessageID: args[0],
		Emoji:     args[1],
	}, &res); err != nil {
		out.Errorf("budgie react: %v\n", err)
		return 1
	}
	if out.JSONMode {
		_ = out.WriteJSON(res)
	} else {
		out.Printf("%s Reacted %s to %s\n", out.Green("✓"), args[1], args[0])
	}
	return 0
}

func runRead(ctx context.Context, out *Output, cfg config.Config, args []string) int {
	if len(args) < 1 {
		out.Errorf("usage: budgie read <chat-query>\n")
		return 2
	}
	if err := daemon.EnsureRunning(ctx, cfg); err != nil {
		out.Errorf("budgie read: %v\n", err)
		return 1
	}
	var res map[string]any
	if err := ipc.NewClient(cfg.SocketPath).Call(ctx, ipc.MethodRead, ipc.ReadParams{ChatQuery: args[0]}, &res); err != nil {
		out.Errorf("budgie read: %v\n", err)
		return 1
	}
	if out.JSONMode {
		_ = out.WriteJSON(res)
	} else {
		out.Printf("%s Marked %v as read\n", out.Green("✓"), res["chat_jid"])
	}
	return 0
}

func parseSince(raw string) (int64, error) {
	if strings.HasSuffix(raw, "d") {
		days, err := strconv.Atoi(strings.TrimSuffix(raw, "d"))
		if err != nil {
			return 0, err
		}
		return time.Now().Add(-time.Duration(days) * 24 * time.Hour).Unix(), nil
	}
	if d, err := time.ParseDuration(raw); err == nil {
		return time.Now().Add(-d).Unix(), nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.Unix(), nil
	}
	if unix, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return unix, nil
	}
	return 0, fmt.Errorf("expected Go duration (e.g. 24h, 7d), RFC3339, or unix timestamp")
}

func formatShortTime(ts int64) string {
	if ts <= 0 {
		return "     "
	}
	t := time.Unix(ts, 0)
	if time.Since(t) < 24*time.Hour {
		return t.Format("15:04")
	}
	return t.Format("Jan02")
}

func truncate(s string, max int) string {
	r := []rune(strings.ReplaceAll(s, "\n", " "))
	if len(r) <= max {
		return string(r)
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}
