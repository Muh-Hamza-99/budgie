package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"budgie/internal/config"
	"budgie/internal/daemon"
	"budgie/internal/tui"
)

const Version = "0.1.0-dev"

// GlobalFlags holds parsed top-level CLI options.
type GlobalFlags struct {
	JSON       bool
	NoColor    bool
	DBPath     string
	SocketPath string
	ShowHelp   bool
	ShowVer    bool
}

// ParseGlobalFlags extracts global options anywhere before the command or interspersed
// for known global flags, returning the remaining positional/subcommand args.
func ParseGlobalFlags(args []string) (GlobalFlags, []string, error) {
	var gf GlobalFlags
	rem := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			rem = append(rem, args[i:]...)
			break
		}
		switch {
		case arg == "--json":
			gf.JSON = true
		case arg == "--no-color":
			gf.NoColor = true
		case arg == "--version" || arg == "-v":
			gf.ShowVer = true
		case arg == "--help" || arg == "-h":
			// Only consume top-level help if no subcommand has been seen yet.
			if len(rem) == 0 {
				gf.ShowHelp = true
			} else {
				rem = append(rem, arg)
			}
		case arg == "--db":
			if i+1 >= len(args) {
				return gf, nil, errors.New("--db requires a value")
			}
			i++
			gf.DBPath = args[i]
		case strings.HasPrefix(arg, "--db="):
			gf.DBPath = strings.TrimPrefix(arg, "--db=")
		case arg == "--socket":
			if i+1 >= len(args) {
				return gf, nil, errors.New("--socket requires a value")
			}
			i++
			gf.SocketPath = args[i]
		case strings.HasPrefix(arg, "--socket="):
			gf.SocketPath = strings.TrimPrefix(arg, "--socket=")
		default:
			rem = append(rem, arg)
		}
	}
	return gf, rem, nil
}

// Run is the main CLI entry point, returning a Unix exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	gf, rest, err := ParseGlobalFlags(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "budgie: %v\n", err)
		return 2
	}

	out := NewOutput(stdout, stderr, gf.JSON, gf.NoColor)
	if gf.ShowVer {
		if gf.JSON {
			_ = out.WriteJSON(map[string]string{"version": Version})
		} else {
			out.Printf("budgie %s\n", Version)
		}
		return 0
	}
	if gf.ShowHelp {
		printRootUsage(out)
		return 0
	}

	cfg, err := config.Load(config.Overrides{
		DBPath:     gf.DBPath,
		SocketPath: gf.SocketPath,
	})
	if err != nil {
		out.Errorf("budgie: %v\n", err)
		return 1
	}

	ctx := context.Background()
	if len(rest) == 0 {
		return runTUI(ctx, out, cfg)
	}

	cmd, subArgs := rest[0], rest[1:]
	switch cmd {
	case "help":
		printRootUsage(out)
		return 0
	case "auth":
		return runAuth(ctx, out, cfg, subArgs)
	case "daemon":
		return runDaemon(ctx, out, cfg, subArgs)
	case "chats":
		return runChats(ctx, out, cfg, subArgs)
	case "messages":
		return runMessages(ctx, out, cfg, subArgs)
	case "search":
		return runSearch(ctx, out, cfg, subArgs)
	case "tail":
		return runTail(ctx, out, cfg, subArgs)
	case "send":
		return runSend(ctx, out, cfg, stdin, subArgs)
	case "react":
		return runReact(ctx, out, cfg, subArgs)
	case "reply":
		return runReply(ctx, out, cfg, subArgs)
	case "read":
		return runRead(ctx, out, cfg, subArgs)
	case "tui":
		return runTUI(ctx, out, cfg)
	default:
		out.Errorf("budgie: unknown command %q (run 'budgie --help' for usage)\n", cmd)
		return 2
	}
}

func runTUI(ctx context.Context, out *Output, cfg config.Config) int {
	if err := daemon.EnsureRunning(ctx, cfg); err != nil {
		out.Errorf("budgie tui: %v\n", err)
		return 1
	}
	tctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ds := tui.NewIPCDataSource(cfg.SocketPath)
	if err := tui.Run(tctx, ds); err != nil {
		out.Errorf("budgie tui: %v\n", err)
		return 1
	}
	return 0
}

func printRootUsage(out *Output) {
	out.Printf(`%s — local-first, daemonized WhatsApp CLI and TUI

Usage:
  budgie [global flags]                 Launch interactive TUI
  budgie [global flags] <command> ...   Run a CLI command

Commands:
  auth      login | status | logout
  daemon    start | stop | status | logs | install
  chats     list [--unread] [--limit N]
  messages  list <chat-query> [--limit N] [--since <duration>]
  search    <query> [--chat <name>] [--limit N]
  tail      [--chat <name>]
  send      <chat-query> "<message>" | --file <path> [--caption "..."]
  react     <message-id> <emoji>
  reply     <message-id> "<text>"
  read      <chat-query>
  tui       Launch interactive TUI

Global Flags:
  --json              Emit structured JSON output
  --no-color          Disable ANSI styling
  --db <path>         Override SQLite database path
  --socket <path>     Override daemon Unix socket path
  -v, --version       Print version
  -h, --help          Show this help
`, out.Bold("budgie"))
}
