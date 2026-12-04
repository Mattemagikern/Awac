# awac

A quiet GitHub PR scanner. It scans in the background and never pops up — a tray icon gets a dot when something changed, and a desktop widget sitting behind your windows lists what. Pin the PRs and issues you want to come back to and they stay at the top in a Selected section.

## Components

| Command | What it does |
|---|---|
| `awac daemon` | Scans GitHub, keeps read/unread state, serves it on `$XDG_RUNTIME_DIR/awac.sock` |
| `awac tray` | Tray icon + menu |
| `awac widget` | Floating panel on the desktop, behind your windows (Linux/Wayland, layer-shell). Translucent until hovered. Click opens, middle-click opens without marking read, right-click toggles read, ☆ pins |
| `awac tui` | Interactive terminal UI: browse, filter, open, mark read/unread, pin, undo, scan, pause |
| `awac status [--json\|--waybar\|--quiet] [--follow]` | Print the current state and unread items; `--follow` streams a line per change |
| `awac pin <url\|owner/repo#n> [note]` | Add a PR or issue to Selected; run again to change the note |
| `awac unpin <url\|owner/repo#n>` | Remove it from Selected |
| `awac pins` | List Selected |
| `awac undo` | Revert the last mark read / mark unread / unpin (within 30 seconds) |
| `awac run` | Daemon and tray in one process (used on macOS) |
| `awac --version` | Print the git commit awac was built from (`-dirty` if built with uncommitted changes) |

Plain `awac` starts the TUI.

The tray, widget and TUI are clients of the daemon. Anything you do in one — open an item, mark a section read, pin, scan, pause — is reflected in the others immediately.

## Sections

| Section | What it tracks |
|---|---|
| Selected | PRs and issues you pinned, in the order you chose. Shows new comments and state changes, plus anything the other sections report for the same PR. Always first |
| My PRs | Your open PRs (plus ones merged/closed in the last 24h): new comments, reviews, commits, approval / changes requested, CI result, merged/closed |
| Assigned | Open PRs assigned to you |
| Review requested | Open PRs requesting your (or your team's) review: new requests, new commits, comments |
| Mentions & replies | Unread GitHub notifications where you were `@mentioned`, your team was mentioned, or someone replied in a thread you're in |
| Issues | Open issues assigned to you, opened by you, involving you (commented, mentioned) or carrying a watched label, plus ones closed in the last 24h. Each row is tagged with why it's there: `[assigned]`, `[opened]`, `[involved]` or the label name. Reports new issues under watched labels, newly assigned, new comments, closed (by whom) / reopened |

Your own comments, reviews, pushes and merges never mark anything unread. On first start everything is treated as already seen.

Changes name who caused them where GitHub tells us: `+1 comment (alice)`, `+3 comments (latest bob)`, `approved (carol)`, `new commits (dave)`, `merged (erin)`.

Clicking an entry opens it in the browser and marks it read (only if the browser actually launched). For mentions this also marks the notification read on GitHub, 30 seconds later so it can still be undone; PR read state is local only.

Marking read is reversible: "Undo" shows up in the tray menu, the widget header (↶), the TUI (`u`) and `awac undo` for 30 seconds after a mark read, mark unread or unpin. You can also mark a single item unread again (TUI `r`, widget right-click).

Pausing can be for an hour, until 09:00 tomorrow, or until you resume. Scanning resumes automatically when the time is up.

## Selected

Pin anything worth coming back to:

- TUI: `f` on an item pins/unpins it, `n` adds a note, `J`/`K` reorder pins
- Widget: the ☆ next to each item
- CLI: `awac pin https://github.com/org/repo/issues/42 "ask about the migration"`

Pins can be any PR or issue, tracked or not. awac fetches each pin's title, state and comment count every scan, so a pinned issue lights up when someone comments or it gets closed. Items that are pinned show a ★ in the other sections too.

## Status indicators

The tray icon and `awac status --waybar` distinguish:

| State | Tray icon | waybar class |
|---|---|---|
| All caught up | plain | `idle` |
| Something new | orange dot (and the count next to it) | `unread` |
| Paused | hollow ring | `paused` |
| Scan failing (auth, network, rate limit) or config error | red dot, `!` | `error` |
| Daemon not running | faded | `offline` |

If you are not signed in, the daemon keeps running and says so ("not signed in to GitHub — run `gh auth login`"), and picks up the token on the next scan.

waybar module (updates the moment something changes):

```json
"custom/awac": {
  "exec": "awac status --waybar --follow",
  "return-type": "json",
  "on-click": "foot awac tui"
}
```

`awac status --quiet` prints nothing and exits 0 when caught up, 1 when something is unread and 2 when the daemon is down or failing, for shell prompts and scripts.

## TUI keys

| Key | Action |
|---|---|
| `↑↓` / `jk`, `g` / `G`, `ctrl+u` / `ctrl+d` | Move |
| `←→` / `hl`, `space` | Fold sections |
| `enter` / `o` | Open and mark read |
| `O` | Open, keep unread |
| `r` | Toggle read / unread |
| `f`, `n`, `J` / `K` | Pin / unpin, edit note, move pin |
| `/` | Filter (all words must match title, repo, author, note or changes); `esc` clears |
| `u` | Undo |
| `m`, `M` | Mark section / everything read |
| `s`, `p` | Scan now, pause / resume |
| `c`, `?`, `q` | Open config, help, quit |

Each list tracks the 25 most recently updated PRs (Issues: 25 per query: involving you, assigned, opened, and each watched label). When there are more, the section shows e.g. `25 of 113 open` and a link to the full list on GitHub.

## Auth

Uses `GITHUB_TOKEN` / `GH_TOKEN` if set, otherwise `gh auth token`.

## Config

Created on first run at `~/.config/awac/config.yaml` (macOS: `~/Library/Application Support/awac/config.yaml`). The daemon re-reads it every scan, and the widget applies its settings within a couple of seconds of saving. If the file has a mistake, awac keeps using the last good settings and shows the error (red tray dot, status line) until you fix it.

```yaml
poll_interval: 3m
modes: [authored, assigned, review_requested, mentions, issues]
repos:
  allow: ["myorg/*", "Mattemagikern/*"]
  deny: ["myorg/legacy-*"]
include_drafts: false
issues:
  labels:               # new issues with these labels show up in Issues
    - repo: zephyrproject-rtos/zephyr
      label: "area: Bluetooth"
widget:
  anchor: top-right     # top-left, top-right, bottom-left, bottom-right
  margin: 24
  width: 440
  height: 560
  idle_opacity: 0.45    # background opacity when the mouse is not over it; text stays readable
  output: ""            # monitor make/model substring; empty = compositor default
```

- `repos.allow`: empty means everything. A bare owner (`myorg`) means `myorg/*`. Deny wins over allow.
- `include_drafts`: applies to Assigned / Review requested; your own drafts are always shown.
- Minimum poll interval is 1 minute, and GitHub's `X-Poll-Interval` is respected.

State (read markers and pins) lives in `~/.local/state/awac/state.json` (macOS: next to the config), readable only by you.

## Install

```sh
./install.sh                     # build, install, enable and start everything
./install.sh --no-start          # same, but don't launch now
./install.sh --no-widget         # skip the widget; no GTK or C compiler needed
./install.sh --prefix /usr/local # Linux install location (default: ~/.local)
./install.sh --uninstall         # keeps config and state
```

Requires Go. The Linux widget also needs the GTK 3 and gtk-layer-shell development packages; on apt and xbps systems the script installs them (asks for sudo). If they can't be installed, awac is built without the widget and everything else works.

On Linux it installs:

- `~/.local/bin/awac`
- with systemd: a user service `awac.service` running the daemon (`journalctl --user -u awac` for logs)
- XDG autostart entries for the tray and the widget. Without systemd, the tray entry runs `awac run` so the daemon starts with it

sway, Hyprland and river don't run XDG autostart entries; the installer prints the lines to add, e.g. for sway without systemd:

```
exec ~/.local/bin/awac run
exec ~/.local/bin/awac widget
```

With systemd use `awac tray` instead of `awac run` (the service already runs the daemon).

To build by hand: `go build ./cmd/awac`, or `CGO_ENABLED=0 go build -tags nowidget ./cmd/awac` without the widget.

On macOS it installs `/Applications/awac.app` plus a LaunchAgent running `awac run` (daemon + tray; no widget). It must be run on a Mac with the Xcode Command Line Tools installed.

### Desktop support

- Tray: StatusNotifierItem. KDE, Xfce, Cinnamon, waybar/swaybar etc. work out of the box. On GNOME install the "AppIndicator and KStatusNotifierItem Support" extension.
- Widget: needs wlr-layer-shell (sway, Hyprland, river, KDE Plasma). It sits on the layer below normal windows, so it is visible on empty workspaces and in gaps. GNOME is not supported.

## License

MIT, see [LICENSE](LICENSE).
