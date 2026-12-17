package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/apoindevster/TailShare/cli/internal/share"
	"github.com/spf13/pflag"
)

const usage = `TailShare • live read-only sharing

  tailshare [tui]                                 Manage shares interactively
  tailshare daemon                                Run in foreground
  tailshare ssh --authorized-keys FILE [--listen 127.0.0.1:2222]
                                                   Host the management TUI over SSH
  tailshare service install|uninstall|status
  tailshare service enable|disable [--now]
  tailshare service start|stop|restart
  tailshare config web-url [HTTPS_URL | --reset]   Show, save or reset the browser URL
  tailshare share PATH... [--name NAME] [--expires 24h] [--max-uses 1]
  tailshare list | transfers
  tailshare inspect ID
  tailshare links ID [--key]
  tailshare extend ID --by 1h
  tailshare pause|resume|revoke|remove ID

Expiry accepts 15m, 24h, 7d, 30d, RFC3339 or never. Limit 0 allows unlimited
visits. All share commands support --json. Share and links print secrets.
Live folders include future additions. Dotfiles and symlinks are excluded.
TAILSHARE_WEB_URL overrides the saved browser URL for this CLI or TUI.`

func webURLCommand(paths share.Paths, args []string) error {
	if len(args) < 1 || args[0] != "web-url" || len(args) > 2 {
		return errors.New("use tailshare config web-url [HTTPS_URL | --reset]")
	}
	if len(args) == 1 {
		base, err := paths.WebURL()
		if err == nil {
			fmt.Println(base)
		}
		return err
	}
	if args[1] == "--reset" {
		if err := paths.ResetWebURL(); err != nil {
			return err
		}
		fmt.Println("Removed the saved browser URL.")
	} else {
		base, err := paths.SaveWebURL(args[1])
		if err != nil {
			return err
		}
		fmt.Println("Saved browser URL", base)
	}
	if os.Getenv("TAILSHARE_WEB_URL") != "" {
		fmt.Fprintln(os.Stderr, "TAILSHARE_WEB_URL still overrides this setting.")
	}
	return nil
}

func parseTime(raw string) (duration, until int64, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "never" {
		return 0, 0, nil
	}
	if t, e := time.Parse(time.RFC3339, raw); e == nil && t.After(time.Now()) && t.Before(time.Now().Add(365*24*time.Hour)) {
		return 0, t.UnixMilli(), nil
	}
	if n, ok := strings.CutSuffix(raw, "d"); ok {
		if days, e := strconv.Atoi(n); e == nil && days > 0 && days <= 365 {
			return int64(days) * 86400000, 0, nil
		}
	}
	d, e := time.ParseDuration(raw)
	if e != nil || d < time.Second || d > 365*24*time.Hour {
		return 0, 0, errors.New("use 15m, 24h, 7d, a future RFC3339 time (up to 365 days) or never")
	}
	return d.Milliseconds(), 0, nil
}
func parse(args []string) (q share.Request, asJSON, keyOnly bool, err error) {
	if len(args) == 0 {
		err = errors.New("missing command")
		return
	}
	q.Action = args[0]
	f := pflag.NewFlagSet(q.Action, pflag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.BoolVar(&asJSON, "json", false, "machine-readable output")
	var expiry string
	switch q.Action {
	case "share":
		f.StringVar(&q.Name, "name", "", "share name")
		f.StringVar(&expiry, "expires", "24h", "lifetime")
		f.IntVar(&q.Limit, "max-uses", 1, "recipient visits")
	case "extend":
		f.StringVar(&expiry, "by", "", "extension")
	case "links":
		f.BoolVar(&keyOnly, "key", false, "print invitation key")
	case "list", "transfers", "inspect", "pause", "resume", "revoke", "remove":
	default:
		err = errors.New("unknown command. Run tailshare help")
		return
	}
	if err = f.Parse(args[1:]); err != nil {
		return
	}
	switch q.Action {
	case "share":
		if f.NArg() == 0 {
			err = errors.New("select files or folders to share")
			return
		}
		for _, p := range f.Args() {
			var path string
			path, err = filepath.Abs(p)
			if err != nil {
				return
			}
			q.Paths = append(q.Paths, path)
		}
	case "list", "transfers":
		if f.NArg() != 0 {
			err = errors.New("unexpected arguments")
		}
	default:
		if f.NArg() != 1 {
			err = errors.New("specify one share ID from tailshare list")
			return
		}
		q.ID = f.Arg(0)
	}
	if q.Action == "extend" || q.Action == "share" {
		q.Duration, q.Until, err = parseTime(expiry)
	}
	return
}
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return '�'
		}
		return r
	}, s)
}
func visit(s share.Summary) string {
	limit := "∞"
	if s.Limit > 0 {
		limit = strconv.Itoa(s.Limit)
	}
	return fmt.Sprintf("%d/%s", s.Uses, limit)
}
func when(ms int64) string {
	if ms == 0 {
		return "Never"
	}
	return time.UnixMilli(ms).Local().Format("2006-01-02 15:04:05 MST")
}
func bytesText(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	f := float64(n)
	for _, unit := range []string{"KiB", "MiB", "GiB", "TiB", "PiB"} {
		f /= 1024
		if f < 1024 {
			return fmt.Sprintf("%.1f %s", f, unit)
		}
	}
	return fmt.Sprintf("%d B", n)
}
func run(args []string) error {
	if len(args) == 0 {
		args = []string{"tui"}
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Println(usage)
		return nil
	case "service":
		msg, err := service(args[1:])
		if msg != "" {
			fmt.Println(cleanLines(msg))
		}
		return err
	}
	paths, err := share.UserPaths()
	if err != nil {
		return err
	}
	switch args[0] {
	case "ssh":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runSSH(ctx, paths, args[1:])
	case "config":
		return webURLCommand(paths, args[1:])
	case "daemon":
		if !daemonOptions(args[1:]) {
			return errors.New("daemon takes no arguments")
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return share.Run(ctx, paths)
	case "tui":
		if len(args) != 1 {
			return errors.New("tui takes no arguments")
		}
		_, err := tea.NewProgram(newUI(paths)).Run()
		return err
	}
	q, asJSON, keyOnly, err := parse(args)
	if err != nil {
		return err
	}
	out, err := share.Call(paths, q)
	if err != nil {
		return err
	}
	if q.Action == "list" {
		out.Transfers = nil
	}
	if asJSON {
		return json.NewEncoder(os.Stdout).Encode(out)
	}
	switch q.Action {
	case "share", "links":
		if q.Action == "share" {
			fmt.Fprintln(os.Stderr, "Live share", out.Shares[0].ID, "· Keep the daemon running. Treat the invitation as a secret.")
		}
		if keyOnly {
			fmt.Println(out.Key)
		} else {
			fmt.Println(out.Link)
		}
	case "transfers":
		for _, t := range out.Transfers {
			fmt.Printf("%s  %-12s %s / %s  %s\n", t.ShareID, t.State, bytesText(t.Bytes), bytesText(t.Size), clean(t.Path))
		}
	case "remove":
		fmt.Println("Removed from history.")
	default:
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 3, ' ', 0)
		fmt.Fprintln(w, "ID\tNAME\tSTATE\tVISITS\tEXPIRES")
		for _, s := range out.Shares {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", s.ID, clean(s.Name), s.State, visit(s), when(s.Expires))
		}
		w.Flush()
		if q.Action == "inspect" {
			s := out.Shares[0]
			fmt.Printf("%d files · %s\n", s.Files, bytesText(s.Size))
			for _, p := range s.Sources {
				fmt.Println(clean(p.Path))
			}
		}
	}
	return nil
}
func cleanLines(s string) string {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = clean(lines[i])
	}
	return strings.Join(lines, "\n")
}
func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "tailshare:", clean(err.Error()))
		os.Exit(1)
	}
}
