package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"

	"github.com/Mattemagikern/awac/internal/api"
	"github.com/Mattemagikern/awac/internal/config"
	"github.com/Mattemagikern/awac/internal/daemon"
	"github.com/Mattemagikern/awac/internal/github"
	"github.com/Mattemagikern/awac/internal/state"
	"github.com/Mattemagikern/awac/internal/tray"
	"github.com/Mattemagikern/awac/internal/tui"
	"github.com/Mattemagikern/awac/internal/widget"
)

const usage = `Usage: awac [flags] <command> [args]

Commands:
  run                     daemon and tray in one process
  daemon                  scan GitHub and serve state to the tray and widget
  tray                    system tray icon (needs a running daemon)
  widget                  desktop widget behind your windows (Linux/Wayland, needs a running daemon)
  tui                     interactive terminal UI (default; needs a running daemon)
  status                  print the current state (--json, --waybar, --quiet, --follow)
  pin <url|repo#n> [note] add a PR or issue to Selected (again to change the note)
  unpin <url|repo#n>      remove it from Selected
  pins                    list Selected
  undo                    revert the last mark read / unread / unpin (within 30s)

Without a command, awac starts the TUI.

Flags:
`

type options struct {
	config  string
	state   string
	socket  string
	json    bool
	waybar  bool
	quiet   bool
	follow  bool
	version bool
}

func main() {
	log.SetFlags(0)

	cmd := ""
	args := os.Args[1:]
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}

	defaultCfg, err := config.DefaultPath()
	if err != nil {
		log.Fatal(err)
	}
	defaultState, err := config.StatePath()
	if err != nil {
		log.Fatal(err)
	}

	var opts options
	fs := flag.NewFlagSet("awac "+cmd, flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), usage)
		fs.PrintDefaults()
	}
	fs.StringVar(&opts.config, "config", defaultCfg, "path to config file")
	fs.StringVar(&opts.state, "state", defaultState, "path to state file")
	fs.StringVar(&opts.socket, "socket", api.SocketPath(), "path to the daemon socket")
	fs.BoolVar(&opts.json, "json", false, "status: print the full state as JSON")
	fs.BoolVar(&opts.waybar, "waybar", false, "status: print JSON for a waybar custom module")
	fs.BoolVar(&opts.follow, "follow", false, "status: with --waybar or --json, print one line on every change instead of exiting")
	fs.BoolVar(&opts.quiet, "quiet", false, "status: print nothing; exit 0 if caught up, 1 if unread, 2 if offline or failing")
	fs.BoolVar(&opts.version, "version", false, "print the git commit awac was built from")
	if err := fs.Parse(args); err != nil {
		log.Fatal(err)
	}
	if opts.version {
		fmt.Println("awac " + version())
		return
	}
	if cmd == "" {
		cmd = "tui"
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch cmd {
	case "run":
		err = runAll(ctx, opts)
	case "daemon":
		err = runDaemon(ctx, opts)
	case "tray":
		ctx, cancel := context.WithCancel(ctx)
		tray.Run(ctx, api.NewClient(opts.socket), opts.config, cancel)
	case "widget":
		err = widget.Run(ctx, api.NewClient(opts.socket), opts.config)
	case "tui":
		err = tui.Run(ctx, api.NewClient(opts.socket), opts.config)
	case "status":
		err = runStatus(ctx, opts)
	case "pin", "unpin":
		err = runPin(ctx, opts, cmd, fs.Args())
	case "pins":
		err = runPins(ctx, opts)
	case "undo":
		err = api.NewClient(opts.socket).Undo(ctx)
	case "help":
		fs.Usage()
	default:
		fs.Usage()
		os.Exit(2)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	rev, dirty := "unknown", false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if dirty {
		rev += "-dirty"
	}
	return rev
}

func newDaemon(opts options) (*daemon.Daemon, error) {
	cfg, err := config.Load(opts.config)
	if err != nil {
		log.Printf("%v (starting with default settings)", err)
		cfg = config.Defaults()
	}
	store, err := state.Load(opts.state)
	if err != nil {
		return nil, err
	}
	gh := github.New("")
	if token, err := github.Token(); err == nil {
		gh.SetToken(token)
	} else {
		log.Printf("%v (will retry every scan)", err)
	}
	return daemon.New(opts.config, cfg, gh, store), nil
}

func runDaemon(ctx context.Context, opts options) error {
	d, err := newDaemon(opts)
	if err != nil {
		return err
	}
	return d.Run(ctx, opts.socket)
}

func runAll(ctx context.Context, opts options) error {
	d, err := newDaemon(opts)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- d.Run(ctx, opts.socket)
		cancel()
	}()
	tray.Run(ctx, api.NewClient(opts.socket), opts.config, cancel)
	cancel()
	return <-done
}

func runStatus(ctx context.Context, opts options) error {
	if opts.follow {
		return followStatus(ctx, opts)
	}
	snap, err := api.NewClient(opts.socket).Snapshot(ctx)
	if err != nil {
		if !opts.json && !opts.waybar && !opts.quiet {
			return fmt.Errorf("%s: %w", api.OfflineStatus, err)
		}
		snap = api.OfflineSnapshot()
	}
	switch {
	case opts.quiet:
		switch snap.Kind() {
		case api.KindOffline, api.KindError:
			os.Exit(2)
		case api.KindUnread:
			os.Exit(1)
		case api.KindPaused:
			if snap.Unread > 0 {
				os.Exit(1)
			}
		}
		return nil
	case opts.json:
		return printJSON(snap)
	case opts.waybar:
		return printJSON(waybar(snap))
	}
	fmt.Println(snap.Line())
	for _, s := range snap.Sections {
		fmt.Println("  " + s.Title)
		for _, it := range s.Items {
			if it.Unread || s.Mode == api.ModePriority {
				fmt.Println("    " + it.Label(80))
			}
		}
	}
	return nil
}

func followStatus(ctx context.Context, opts options) error {
	if !opts.waybar && !opts.json {
		return errors.New("--follow needs --waybar or --json")
	}
	var last []byte
	api.NewClient(opts.socket).Subscribe(ctx, func(s api.Snapshot) {
		var v any = s
		if opts.waybar {
			v = waybar(s)
		}
		line, err := json.Marshal(v)
		if err != nil || bytes.Equal(line, last) {
			return
		}
		last = line
		os.Stdout.Write(append(line, '\n'))
	})
	return nil
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

type waybarOutput struct {
	Text    string `json:"text"`
	Alt     string `json:"alt"`
	Class   string `json:"class"`
	Tooltip string `json:"tooltip"`
}

func waybar(s api.Snapshot) waybarOutput {
	out := waybarOutput{Alt: s.Kind(), Class: s.Kind(), Tooltip: s.Status}
	switch {
	case s.Kind() == api.KindError:
		out.Text = "!"
	case s.Unread > 0:
		out.Text = strconv.Itoa(s.Unread)
	}
	for _, sec := range s.Sections {
		for _, it := range sec.Items {
			if it.Unread {
				out.Tooltip += "\n" + it.Label(80)
			}
		}
	}
	return out
}

func runPin(ctx context.Context, opts options, cmd string, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: awac %s <url|owner/repo#123>", cmd)
	}
	c := api.NewClient(opts.socket)
	if cmd == "unpin" {
		return c.Unpin(ctx, args[0])
	}
	var note *string
	if len(args) > 1 {
		text := strings.Join(args[1:], " ")
		note = &text
	}
	return c.Pin(ctx, args[0], note)
}

func runPins(ctx context.Context, opts options) error {
	snap, err := api.NewClient(opts.socket).Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("%s: %w", api.OfflineStatus, err)
	}
	for _, s := range snap.Sections {
		if s.Mode != api.ModePriority {
			continue
		}
		if len(s.Items) == 0 {
			fmt.Println(s.Empty)
		}
		for _, it := range s.Items {
			fmt.Println(it.Label(100))
			fmt.Println("      " + it.URL)
			if it.Note != "" {
				fmt.Println("      note: " + it.Note)
			}
		}
	}
	return nil
}
