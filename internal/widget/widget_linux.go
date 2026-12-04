//go:build linux && !nowidget

package widget

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"time"

	"github.com/gotk3/gotk3/gdk"
	"github.com/gotk3/gotk3/glib"
	"github.com/gotk3/gotk3/gtk"
	"github.com/gotk3/gotk3/pango"

	"github.com/Mattemagikern/awac/internal/api"
	"github.com/Mattemagikern/awac/internal/config"
	"github.com/Mattemagikern/awac/internal/desktop"
)

const cssTemplate = `
.awac-window { background-color: transparent; }
.awac-root {
  background-color: rgba(22, 24, 28, 0.92);
  border-radius: 12px;
  border: 1px solid rgba(255, 255, 255, 0.08);
  padding: 10px;
}
.awac-root.awac-idle {
  background-color: rgba(22, 24, 28, %.3f);
  border-color: rgba(255, 255, 255, %.3f);
}
.awac-root label { color: #e6e6e6; }
.awac-root button {
  background-image: none;
  background-color: transparent;
  border: none;
  box-shadow: none;
  text-shadow: none;
  padding: 2px 6px;
  min-height: 0;
  min-width: 0;
}
.awac-root button:hover { background-color: rgba(255, 255, 255, 0.07); }
.awac-root button.awac-row { padding: 4px 6px; border-radius: 6px; }
.awac-root .awac-status { font-weight: bold; }
.awac-root .awac-warn { color: #f85149; }
.awac-root .awac-section-title { font-weight: bold; }
.awac-root .awac-dot { color: #f0883e; }
.awac-root .awac-title { color: #c9d1d9; }
.awac-root .awac-unread .awac-title { color: #ffffff; font-weight: bold; }
.awac-root .awac-meta { color: #8b949e; font-size: smaller; }
.awac-root .awac-unread .awac-meta { color: #f0883e; }
.awac-root .awac-note { color: #d2a8ff; font-size: smaller; font-style: italic; }
.awac-root .awac-empty { color: #8b949e; font-style: italic; }
.awac-root .awac-link label { color: #58a6ff; font-size: smaller; }
.awac-root button.awac-star label { color: #8b949e; }
.awac-root button.awac-star.awac-pinned label { color: #e3b341; }
`

const flashTTL = 8 * time.Second

type ageLabel struct {
	label *gtk.Label
	item  api.Item
}

type Widget struct {
	ctx     context.Context
	client  *api.Client
	cfgPath string
	cfg     config.Widget
	cfgMod  time.Time

	win      *gtk.Window
	root     *gtk.Box
	css      *gtk.CssProvider
	status   *gtk.Label
	undoBtn  *gtk.Button
	pauseBtn *gtk.Button
	scanBtn  *gtk.Button
	readBtn  *gtk.Button
	holder   *gtk.Box
	content  *gtk.Box
	expanded map[string]bool
	ages     []ageLabel
	last     *api.Snapshot
	flash    string
	flashSeq int
}

func Run(ctx context.Context, client *api.Client, cfgPath string) error {
	cfg, cfgErr := config.Load(cfgPath)
	if cfgErr != nil {
		cfg = config.Defaults()
	}
	gtk.Init(nil)
	if !layerShellSupported() {
		return errors.New("this compositor does not support wlr-layer-shell (sway, Hyprland and KDE do; GNOME does not)")
	}
	w := &Widget{ctx: ctx, client: client, cfgPath: cfgPath, cfg: cfg.Widget, expanded: map[string]bool{}}
	if fi, err := os.Stat(cfgPath); err == nil {
		w.cfgMod = fi.ModTime()
	}
	if err := w.build(); err != nil {
		return err
	}
	if cfgErr != nil {
		w.showError("config, using defaults", cfgErr)
	}
	go client.Subscribe(ctx, func(s api.Snapshot) {
		glib.IdleAdd(func() { w.apply(s) })
	})
	glib.TimeoutAdd(30_000, func() bool {
		w.tick()
		return true
	})
	glib.TimeoutAdd(2_000, func() bool {
		w.reloadConfig()
		return true
	})
	go func() {
		<-ctx.Done()
		glib.IdleAdd(gtk.MainQuit)
	}()
	gtk.Main()
	return nil
}

type styled interface {
	GetStyleContext() (*gtk.StyleContext, error)
}

func addClass(w styled, classes ...string) {
	sc, err := w.GetStyleContext()
	if err != nil {
		return
	}
	for _, c := range classes {
		sc.AddClass(c)
	}
}

func setClass(w styled, class string, on bool) {
	sc, err := w.GetStyleContext()
	if err != nil {
		return
	}
	if on {
		sc.AddClass(class)
	} else {
		sc.RemoveClass(class)
	}
}

func newLabel(text string, classes ...string) (*gtk.Label, error) {
	l, err := gtk.LabelNew(text)
	if err != nil {
		return nil, err
	}
	l.SetXAlign(0)
	l.SetEllipsize(pango.ELLIPSIZE_END)
	addClass(l, classes...)
	return l, nil
}

func (w *Widget) maxChars() int {
	return max(20, (w.cfg.Width-100)/8)
}

func (w *Widget) iconButton(text, tip string, fn func()) (*gtk.Button, error) {
	b, err := gtk.ButtonNewWithLabel(text)
	if err != nil {
		return nil, err
	}
	b.SetRelief(gtk.RELIEF_NONE)
	b.SetTooltipText(tip)
	b.Connect("clicked", func(_ *gtk.Button) { fn() })
	return b, nil
}

func (w *Widget) build() error {
	win, err := gtk.WindowNew(gtk.WINDOW_TOPLEVEL)
	if err != nil {
		return err
	}
	w.win = win
	win.SetTitle("awac")
	addClass(win, "awac-window")
	layerInit(win)

	screen := win.GetScreen()
	if visual, err := screen.GetRGBAVisual(); err == nil && visual != nil {
		win.SetVisual(visual)
	}
	win.SetAppPaintable(true)

	if w.css, err = gtk.CssProviderNew(); err != nil {
		return err
	}
	gtk.AddProviderForScreen(screen, w.css, uint(gtk.STYLE_PROVIDER_PRIORITY_APPLICATION))
	w.place()

	win.AddEvents(int(gdk.ENTER_NOTIFY_MASK | gdk.LEAVE_NOTIFY_MASK))
	win.Connect("enter-notify-event", func(_ *gtk.Window, _ *gdk.Event) bool {
		w.setHover(true)
		return false
	})
	win.Connect("leave-notify-event", func(_ *gtk.Window, ev *gdk.Event) bool {
		if gdk.EventCrossingNewFromEvent(ev).Detail() == gdk.NOTIFY_INFERIOR {
			return false
		}
		w.setHover(false)
		return false
	})
	win.Connect("destroy", func(_ *gtk.Window) { gtk.MainQuit() })

	root, err := gtk.BoxNew(gtk.ORIENTATION_VERTICAL, 6)
	if err != nil {
		return err
	}
	w.root = root
	addClass(root, "awac-root")

	header, err := gtk.BoxNew(gtk.ORIENTATION_HORIZONTAL, 2)
	if err != nil {
		return err
	}
	if w.status, err = newLabel(api.OfflineStatus, "awac-status"); err != nil {
		return err
	}
	w.status.SetHExpand(true)
	header.PackStart(w.status, true, true, 0)

	if w.undoBtn, err = w.iconButton("↶", "Undo", func() { w.action("undo", w.client.Undo) }); err != nil {
		return err
	}
	if w.pauseBtn, err = w.iconButton("⏸", "Pause scanning", func() { w.action("pause", w.client.TogglePause) }); err != nil {
		return err
	}
	if w.scanBtn, err = w.iconButton("⟳", "Scan now", func() { w.action("scan", w.client.Scan) }); err != nil {
		return err
	}
	if w.readBtn, err = w.iconButton("✓", "Mark all read", func() {
		w.action("mark all read", func(ctx context.Context) error { return w.client.ReadSections(ctx) })
	}); err != nil {
		return err
	}
	for _, b := range []*gtk.Button{w.undoBtn, w.pauseBtn, w.scanBtn, w.readBtn} {
		header.PackStart(b, false, false, 0)
	}
	root.PackStart(header, false, false, 0)

	sep, err := gtk.SeparatorNew(gtk.ORIENTATION_HORIZONTAL)
	if err != nil {
		return err
	}
	root.PackStart(sep, false, false, 0)

	scroller, err := gtk.ScrolledWindowNew(nil, nil)
	if err != nil {
		return err
	}
	scroller.SetPolicy(gtk.POLICY_NEVER, gtk.POLICY_AUTOMATIC)
	scroller.SetVExpand(true)
	if w.holder, err = gtk.BoxNew(gtk.ORIENTATION_VERTICAL, 0); err != nil {
		return err
	}
	scroller.Add(w.holder)
	root.PackStart(scroller, true, true, 0)

	win.Add(root)
	w.setHover(false)
	win.ShowAll()
	w.apply(api.OfflineSnapshot())
	return nil
}

func (w *Widget) place() {
	layerReset(w.win)
	vertical, horizontal, _ := strings.Cut(w.cfg.Anchor, "-")
	if vertical == "bottom" {
		layerAnchor(w.win, edgeBottom, w.cfg.Margin)
	} else {
		layerAnchor(w.win, edgeTop, w.cfg.Margin)
	}
	if horizontal == "left" {
		layerAnchor(w.win, edgeLeft, w.cfg.Margin)
	} else {
		layerAnchor(w.win, edgeRight, w.cfg.Margin)
	}
	w.selectOutput()
	w.win.SetSizeRequest(w.cfg.Width, w.cfg.Height)
	w.win.Resize(w.cfg.Width, w.cfg.Height)
	idle := w.cfg.IdleOpacity
	if err := w.css.LoadFromData(fmt.Sprintf(cssTemplate, 0.92*idle, 0.08*idle)); err != nil {
		log.Printf("widget css: %v", err)
	}
}

func (w *Widget) reloadConfig() {
	fi, err := os.Stat(w.cfgPath)
	if err != nil || fi.ModTime().Equal(w.cfgMod) {
		return
	}
	w.cfgMod = fi.ModTime()
	cfg, err := config.Load(w.cfgPath)
	if err != nil {
		w.showError("config", err)
		return
	}
	if cfg.Widget == w.cfg {
		return
	}
	w.cfg = cfg.Widget
	w.place()
	if w.last != nil {
		w.rebuildLogged(*w.last)
	}
}

func (w *Widget) selectOutput() {
	if w.cfg.Output == "" {
		return
	}
	display, err := gdk.DisplayGetDefault()
	if err != nil {
		return
	}
	var names []string
	for i := 0; i < display.GetNMonitors(); i++ {
		m, err := display.GetMonitor(i)
		if err != nil || m == nil {
			continue
		}
		name := strings.TrimSpace(m.GetManufacturer() + " " + m.GetModel())
		names = append(names, name)
		if strings.Contains(strings.ToLower(name), strings.ToLower(w.cfg.Output)) {
			layerMonitor(w.win, m)
			return
		}
	}
	log.Printf("widget: no output matching %q (available: %s)", w.cfg.Output, strings.Join(names, ", "))
}

func (w *Widget) setHover(hover bool) {
	setClass(w.root, "awac-idle", !hover)
}

func (w *Widget) showError(name string, err error) {
	log.Printf("%s: %v", name, err)
	w.flash = "⚠ " + name + ": " + err.Error()
	w.flashSeq++
	seq := w.flashSeq
	w.updateStatus()
	glib.TimeoutAdd(uint(flashTTL.Milliseconds()), func() bool {
		if w.flashSeq == seq {
			w.flash = ""
			w.updateStatus()
		}
		return false
	})
}

func (w *Widget) action(name string, fn func(context.Context) error) {
	go func() {
		if err := fn(w.ctx); err != nil {
			glib.IdleAdd(func() { w.showError(name, err) })
		}
	}()
}

func (w *Widget) updateStatus() {
	s := api.OfflineSnapshot()
	if w.last != nil {
		s = *w.last
	}
	text := s.Line()
	warn := s.Kind() == api.KindError || s.Kind() == api.KindOffline || (s.Notice != "" && s.NoticeError)
	if w.flash != "" {
		text, warn = w.flash, true
	}
	w.status.SetText(text)
	w.status.SetTooltipText(text)
	setClass(w.status, "awac-warn", warn)
	w.scanBtn.SetTooltipText(s.ScanLabel())
}

func (w *Widget) tick() {
	w.updateStatus()
	for _, a := range w.ages {
		a.label.SetText(metaText(a.item))
	}
}

func (w *Widget) apply(s api.Snapshot) {
	prev := w.last
	w.last = &s
	w.updateStatus()
	w.scanBtn.SetSensitive(!s.Offline && !s.Scanning)
	w.readBtn.SetSensitive(!s.Offline && s.Unread > 0)
	w.pauseBtn.SetSensitive(!s.Offline)
	if s.Paused {
		w.pauseBtn.SetLabel("▶")
		w.pauseBtn.SetTooltipText("Resume scanning")
	} else {
		w.pauseBtn.SetLabel("⏸")
		w.pauseBtn.SetTooltipText("Pause scanning until resumed")
	}
	w.undoBtn.SetVisible(s.Undo != "")
	w.undoBtn.SetTooltipText("Undo: " + s.Undo)

	if prev != nil && prev.Offline == s.Offline && reflect.DeepEqual(prev.Sections, s.Sections) {
		return
	}
	w.rebuildLogged(s)
}

func (w *Widget) rebuildLogged(s api.Snapshot) {
	if err := w.rebuild(s); err != nil {
		log.Printf("widget: %v", err)
	}
}

func offlineHint() string {
	if _, err := exec.LookPath("systemctl"); err == nil {
		if _, err := os.Stat("/run/systemd/system"); err == nil {
			return "Start it with: systemctl --user start awac"
		}
	}
	return "Start it with: awac daemon"
}

func (w *Widget) rebuild(s api.Snapshot) error {
	if w.content != nil {
		w.holder.Remove(w.content)
		w.content.Destroy()
		w.content = nil
	}
	w.ages = nil
	content, err := gtk.BoxNew(gtk.ORIENTATION_VERTICAL, 6)
	if err != nil {
		return err
	}
	if s.Offline {
		hint, err := newLabel(offlineHint(), "awac-empty")
		if err != nil {
			return err
		}
		content.PackStart(hint, false, false, 0)
	}
	for _, sec := range s.Sections {
		box, err := w.section(sec)
		if err != nil {
			return err
		}
		content.PackStart(box, false, false, 0)
	}
	w.holder.PackStart(content, false, false, 0)
	content.ShowAll()
	w.content = content
	return nil
}

func (w *Widget) section(sec api.Section) (*gtk.Expander, error) {
	exp, err := gtk.ExpanderNew("")
	if err != nil {
		return nil, err
	}
	title, err := newLabel(sec.Title, "awac-section-title")
	if err != nil {
		return nil, err
	}
	exp.SetLabelWidget(title)
	expanded, ok := w.expanded[sec.Mode]
	if !ok {
		expanded = true
	}
	exp.SetExpanded(expanded)
	mode := sec.Mode
	exp.Connect("notify::expanded", func(e *gtk.Expander) {
		w.expanded[mode] = e.GetExpanded()
	})

	body, err := gtk.BoxNew(gtk.ORIENTATION_VERTICAL, 1)
	if err != nil {
		return nil, err
	}
	body.SetMarginStart(8)
	body.SetMarginTop(2)

	if sec.Unread > 0 {
		btn, err := w.linkButton("Mark all read", func() {
			w.action("mark read", func(ctx context.Context) error { return w.client.ReadSections(ctx, mode) })
		})
		if err != nil {
			return nil, err
		}
		body.PackStart(btn, false, false, 0)
	}
	if len(sec.Items) == 0 {
		empty, err := newLabel(sec.Empty, "awac-empty")
		if err != nil {
			return nil, err
		}
		empty.SetMarginStart(6)
		empty.SetTooltipText(sec.Empty)
		body.PackStart(empty, false, false, 0)
	}
	for _, it := range sec.Items {
		row, err := w.row(it, mode == api.ModePriority)
		if err != nil {
			return nil, err
		}
		body.PackStart(row, false, false, 0)
	}
	if sec.Capped {
		url := sec.SearchURL
		btn, err := w.linkButton(sec.MoreLabel(), func() {
			w.action("open", func(context.Context) error { return desktop.Open(url) })
		})
		if err != nil {
			return nil, err
		}
		body.PackStart(btn, false, false, 0)
	}
	exp.Add(body)
	return exp, nil
}

func (w *Widget) linkButton(text string, fn func()) (*gtk.Button, error) {
	btn, err := gtk.ButtonNew()
	if err != nil {
		return nil, err
	}
	btn.SetRelief(gtk.RELIEF_NONE)
	addClass(btn, "awac-link")
	label, err := newLabel(text)
	if err != nil {
		return nil, err
	}
	btn.Add(label)
	btn.Connect("clicked", func(_ *gtk.Button) { fn() })
	return btn, nil
}

func (w *Widget) row(it api.Item, priority bool) (*gtk.Box, error) {
	outer, err := gtk.BoxNew(gtk.ORIENTATION_HORIZONTAL, 0)
	if err != nil {
		return nil, err
	}
	btn, err := gtk.ButtonNew()
	if err != nil {
		return nil, err
	}
	btn.SetRelief(gtk.RELIEF_NONE)
	tip := it.Tooltip() + "\nClick: open · Middle-click: open, keep unread · Right-click: mark " + map[bool]string{true: "read", false: "unread"}[it.Unread]
	btn.SetTooltipText(tip)
	addClass(btn, "awac-row")
	if it.Unread {
		addClass(btn, "awac-unread")
	}

	hbox, err := gtk.BoxNew(gtk.ORIENTATION_HORIZONTAL, 6)
	if err != nil {
		return nil, err
	}
	dotText := " "
	if it.Unread {
		dotText = "●"
	}
	dot, err := gtk.LabelNew(dotText)
	if err != nil {
		return nil, err
	}
	addClass(dot, "awac-dot")
	dot.SetVAlign(gtk.ALIGN_START)
	hbox.PackStart(dot, false, false, 0)

	vbox, err := gtk.BoxNew(gtk.ORIENTATION_VERTICAL, 0)
	if err != nil {
		return nil, err
	}
	tags := it.Tags()
	if priority {
		tags = strings.TrimPrefix(tags, "★ ")
	}
	title, err := newLabel(tags+it.Title, "awac-title")
	if err != nil {
		return nil, err
	}
	title.SetMaxWidthChars(w.maxChars())
	meta, err := newLabel(metaText(it), "awac-meta")
	if err != nil {
		return nil, err
	}
	meta.SetMaxWidthChars(w.maxChars())
	w.ages = append(w.ages, ageLabel{meta, it})
	vbox.PackStart(title, false, false, 0)
	vbox.PackStart(meta, false, false, 0)
	if it.Note != "" {
		note, err := newLabel("✎ "+it.Note, "awac-note")
		if err != nil {
			return nil, err
		}
		note.SetMaxWidthChars(w.maxChars())
		vbox.PackStart(note, false, false, 0)
	}
	hbox.PackStart(vbox, true, true, 0)
	btn.Add(hbox)

	btn.Connect("clicked", func(_ *gtk.Button) {
		w.action("open", func(ctx context.Context) error { return desktop.OpenItem(ctx, w.client, it, true) })
	})
	btn.Connect("button-press-event", func(_ *gtk.Button, ev *gdk.Event) bool {
		switch gdk.EventButtonNewFromEvent(ev).Button() {
		case gdk.BUTTON_SECONDARY:
			w.action("mark", func(ctx context.Context) error { return w.client.ToggleRead(ctx, it) })
			return true
		case gdk.BUTTON_MIDDLE:
			w.action("open", func(ctx context.Context) error { return desktop.OpenItem(ctx, w.client, it, false) })
			return true
		}
		return false
	})
	outer.PackStart(btn, true, true, 0)

	if it.Pinnable() {
		star := "☆"
		starTip := "Pin to Selected"
		if it.Pinned {
			star, starTip = "★", "Unpin from Selected"
		}
		sb, err := w.iconButton(star, starTip, func() {
			w.action("pin", func(ctx context.Context) error { return w.client.TogglePin(ctx, it) })
		})
		if err != nil {
			return nil, err
		}
		addClass(sb, "awac-star")
		if it.Pinned {
			addClass(sb, "awac-pinned")
		}
		sb.SetVAlign(gtk.ALIGN_START)
		outer.PackStart(sb, false, false, 0)
	}
	return outer, nil
}

func metaText(it api.Item) string {
	parts := []string{it.ShortRef()}
	if it.Unread && len(it.Changes) > 0 {
		parts = append(parts, strings.Join(it.Changes, ", "))
	}
	if !it.UpdatedAt.IsZero() {
		parts = append(parts, api.Ago(it.UpdatedAt))
	}
	return strings.Join(parts, " · ")
}
