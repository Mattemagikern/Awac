#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")"

PREFIX="${PREFIX:-$HOME/.local}"
START=1
UNINSTALL=0
WIDGET=1

usage() {
	cat <<EOF
Usage: ./install.sh [--prefix DIR] [--no-start] [--no-widget] [--uninstall]

  --prefix DIR   install location on Linux (default: \$HOME/.local)
  --no-start     don't launch awac after installing
  --no-widget    build without the desktop widget (no GTK needed)
  --uninstall    remove awac, its service and autostart entries (config and state are kept)
EOF
}

while [[ $# -gt 0 ]]; do
	case "$1" in
		--prefix) PREFIX="$2"; shift 2 ;;
		--no-start) START=0; shift ;;
		--no-widget) WIDGET=0; shift ;;
		--uninstall) UNINSTALL=1; shift ;;
		-h|--help) usage; exit 0 ;;
		*) echo "unknown option: $1" >&2; usage; exit 1 ;;
	esac
done

info() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33mwarning:\033[0m %s\n' "$*" >&2; }
die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }

OS="$(uname -s)"
BIN="$PREFIX/bin/awac"
PLIST="$HOME/Library/LaunchAgents/com.mattemagikern.awac.plist"
UNIT_DIR="$HOME/.config/systemd/user"
UNIT="$UNIT_DIR/awac.service"
AUTOSTART="$HOME/.config/autostart/awac.desktop"
WIDGET_AUTOSTART="$HOME/.config/autostart/awac-widget.desktop"

has_systemd() {
	command -v systemctl >/dev/null && systemctl --user show-environment >/dev/null 2>&1
}

is_sway() {
	[[ -n "${SWAYSOCK:-}" ]] || pgrep -x sway >/dev/null 2>&1
}

is_hyprland() {
	[[ -n "${HYPRLAND_INSTANCE_SIGNATURE:-}" ]] || pgrep -x Hyprland >/dev/null 2>&1
}

is_river() {
	pgrep -x river >/dev/null 2>&1
}

is_gnome() {
	[[ "${XDG_CURRENT_DESKTOP:-}" == *GNOME* ]]
}

compositor_hint() {
	local name="$1" file="$2" prefix="$3"
	shift 3
	local missing=0 cmd
	if [[ " $* " == *" run "* ]] && grep -qsF "awac tray" "$file"; then
		warn "$file runs 'awac tray'; without systemd nothing starts the daemon, so replace it with 'awac run'"
	fi
	for cmd in "$@"; do
		grep -qsF "awac $cmd" "$file" || missing=1
	done
	[[ $missing -eq 1 ]] || return 0
	info "$name does not run XDG autostart entries. Add these lines to $file:"
	printf '\n'
	for cmd in "$@"; do
		printf '    %s %s %s\n' "$prefix" "$BIN" "$cmd"
	done
	printf '\n'
}

stop_running() {
	case "$OS" in
		Linux)
			if has_systemd; then
				systemctl --user stop awac.service 2>/dev/null || true
			fi
			pkill -x awac 2>/dev/null || true
			;;
		Darwin)
			launchctl unload "$PLIST" 2>/dev/null || true
			pkill -x awac 2>/dev/null || true
			;;
	esac
}

start_detached() {
	nohup "$@" >/dev/null 2>&1 &
	disown
}

if [[ $UNINSTALL -eq 1 ]]; then
	info "Stopping awac"
	stop_running
	case "$OS" in
		Linux)
			if has_systemd; then
				systemctl --user disable awac.service 2>/dev/null || true
			fi
			rm -f "$BIN" "$AUTOSTART" "$WIDGET_AUTOSTART" "$UNIT"
			if has_systemd; then
				systemctl --user daemon-reload
			fi
			if is_sway || is_hyprland || is_river; then
				warn "remove the awac lines from your compositor config"
			fi
			;;
		Darwin)
			rm -f "$PLIST"
			rm -rf /Applications/awac.app
			;;
	esac
	info "Uninstalled. Config and state were left in place."
	exit 0
fi

command -v go >/dev/null || die "Go is not installed (https://go.dev/dl/)"

case "$OS" in
	Linux)
		if [[ $WIDGET -eq 1 ]] && ! pkg-config --exists gtk+-3.0 gtk-layer-shell-0 2>/dev/null; then
			if command -v apt-get >/dev/null; then
				info "Installing widget build dependencies (libgtk-3-dev, libgtk-layer-shell-dev)"
				sudo apt-get install -y libgtk-3-dev libgtk-layer-shell-dev pkg-config \
					|| { warn "could not install the widget dependencies; building without the widget"; WIDGET=0; }
			elif command -v xbps-install >/dev/null; then
				info "Installing widget build dependencies (gtk+3-devel, gtk-layer-shell-devel)"
				sudo xbps-install -Sy pkgconf gtk+3-devel gtk-layer-shell-devel \
					|| { warn "xbps-install failed (on a version conflict, update first with: sudo xbps-install -Su); building without the widget"; WIDGET=0; }
			else
				warn "GTK 3 and gtk-layer-shell development files not found (pkg-config gtk+-3.0 gtk-layer-shell-0); building without the widget"
				WIDGET=0
			fi
		fi
		;;
	Darwin)
		xcode-select -p >/dev/null 2>&1 || die "Xcode Command Line Tools are required (run: xcode-select --install)"
		;;
	*)
		die "unsupported OS: $OS"
		;;
esac

if [[ -z "${GITHUB_TOKEN:-}${GH_TOKEN:-}" ]]; then
	if ! command -v gh >/dev/null; then
		warn "gh CLI not found and no GITHUB_TOKEN set; awac will not be able to authenticate"
	elif ! gh auth token >/dev/null 2>&1; then
		warn "gh is not logged in; run 'gh auth login' before starting awac"
	fi
fi

info "Fetching dependencies"
go mod download

BUILD_DIR="$(mktemp -d)"
trap 'rm -rf "$BUILD_DIR"' EXIT

if [[ "$OS" == Linux && $WIDGET -eq 0 ]]; then
	info "Building awac without the widget"
	CGO_ENABLED=0 go build -tags nowidget -o "$BUILD_DIR/awac" ./cmd/awac
else
	info "Building awac (the first build compiles GTK bindings and can take a few minutes)"
	CGO_ENABLED=1 go build -o "$BUILD_DIR/awac" ./cmd/awac
fi

info "Stopping any running instance"
stop_running

case "$OS" in
	Linux)
		info "Installing $BIN"
		install -Dm755 "$BUILD_DIR/awac" "$BIN"
		case ":$PATH:" in
			*":$PREFIX/bin:"*) ;;
			*) warn "$PREFIX/bin is not on your PATH" ;;
		esac

		TRAY_CMD=tray
		if has_systemd; then
			info "Installing systemd user service for the daemon"
			mkdir -p "$UNIT_DIR"
			sed "s|@BIN@|$BIN|" packaging/linux/awac.service > "$UNIT"
			systemctl --user daemon-reload
			systemctl --user enable awac.service >/dev/null
			if [[ $START -eq 1 ]]; then
				systemctl --user restart awac.service
			fi
		else
			info "No systemd user session; the tray will start the daemon itself (awac run)"
			TRAY_CMD=run
		fi

		mkdir -p "$(dirname "$AUTOSTART")"
		sed "s|@BIN@|$BIN|; s|@CMD@|$TRAY_CMD|" packaging/linux/awac.desktop > "$AUTOSTART"
		AUTOSTART_CMDS=("$TRAY_CMD")
		if [[ $WIDGET -eq 1 ]] && ! is_gnome; then
			sed "s|@BIN@|$BIN|" packaging/linux/awac-widget.desktop > "$WIDGET_AUTOSTART"
			AUTOSTART_CMDS+=(widget)
		else
			rm -f "$WIDGET_AUTOSTART"
		fi

		if is_gnome && command -v gnome-extensions >/dev/null; then
			if ! grep -qi appindicator <<<"$(gnome-extensions list --enabled 2>/dev/null)"; then
				warn "GNOME detected but the AppIndicator extension is not enabled; the tray icon will not be visible"
			fi
			warn "GNOME does not support layer-shell, so 'awac widget' will not work there"
		fi

		if [[ $START -eq 1 ]]; then
			info "Starting tray"
			start_detached "$BIN" "$TRAY_CMD"
			if [[ $WIDGET -eq 1 && -n "${WAYLAND_DISPLAY:-}" ]] && ! is_gnome; then
				info "Starting widget"
				start_detached "$BIN" widget
			fi
		fi

		CONFIG_HOME="${XDG_CONFIG_HOME:-$HOME/.config}"
		if is_sway; then
			compositor_hint sway "$CONFIG_HOME/sway/config" exec "${AUTOSTART_CMDS[@]}"
		fi
		if is_hyprland; then
			compositor_hint Hyprland "$CONFIG_HOME/hypr/hyprland.conf" "exec-once =" "${AUTOSTART_CMDS[@]}"
		fi
		if is_river; then
			compositor_hint river "$CONFIG_HOME/river/init" "riverctl spawn" "${AUTOSTART_CMDS[@]}"
		fi
		;;
	Darwin)
		info "Installing /Applications/awac.app"
		APP="$BUILD_DIR/awac.app"
		mkdir -p "$APP/Contents/MacOS"
		cp packaging/macos/Info.plist "$APP/Contents/Info.plist"
		cp "$BUILD_DIR/awac" "$APP/Contents/MacOS/awac"
		rm -rf /Applications/awac.app
		cp -R "$APP" /Applications/awac.app
		mkdir -p "$(dirname "$PLIST")"
		cp packaging/macos/com.mattemagikern.awac.plist "$PLIST"
		if [[ $START -eq 1 ]]; then
			info "Starting awac"
			launchctl load "$PLIST"
		fi
		;;
esac

info "Done."
