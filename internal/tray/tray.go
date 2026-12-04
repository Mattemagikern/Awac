package tray

import (
	"context"
	"log"
	"reflect"
	"strconv"
	"sync"
	"time"

	"fyne.io/systray"

	"github.com/Mattemagikern/awac/internal/api"
	"github.com/Mattemagikern/awac/internal/desktop"
)

const (
	maxLabel = 80
	flashTTL = 8 * time.Second
)

type Tray struct {
	ctx     context.Context
	client  *api.Client
	cfgPath string
	quit    func()

	mu       sync.Mutex
	stop     chan struct{}
	last     *api.Snapshot
	icon     string
	title    string
	flash    string
	flashSeq int
	status   *systray.MenuItem
	scan     *systray.MenuItem
}

func Run(ctx context.Context, client *api.Client, cfgPath string, quit func()) {
	t := &Tray{ctx: ctx, client: client, cfgPath: cfgPath, quit: quit}
	systray.Run(func() {
		t.render(api.OfflineSnapshot())
		go client.Subscribe(ctx, t.render)
		go t.tick()
		go func() {
			<-ctx.Done()
			systray.Quit()
		}()
	}, func() {})
}

func (t *Tray) tick() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-t.ctx.Done():
			return
		case <-ticker.C:
			t.mu.Lock()
			t.refresh()
			t.mu.Unlock()
		}
	}
}

func (t *Tray) showError(name string, err error) {
	log.Printf("%s: %v", name, err)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.flash = "⚠ " + name + ": " + api.Truncate(err.Error(), maxLabel)
	t.flashSeq++
	seq := t.flashSeq
	t.refresh()
	time.AfterFunc(flashTTL, func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.flashSeq == seq {
			t.flash = ""
			t.refresh()
		}
	})
}

func (t *Tray) action(name string, fn func(context.Context) error) {
	go func() {
		if err := fn(t.ctx); err != nil {
			t.showError(name, err)
		}
	}()
}

func (t *Tray) line(s api.Snapshot) string {
	if t.flash != "" {
		return t.flash
	}
	return s.Line()
}

func (t *Tray) setIcon(s api.Snapshot) {
	kind := s.Kind()
	if kind != t.icon {
		t.icon = kind
		ic := icons[kind]
		systray.SetTemplateIcon(ic.template, ic.color)
	}
	title := ""
	switch {
	case kind == api.KindError:
		title = "!"
	case s.Unread > 0:
		title = strconv.Itoa(s.Unread)
	}
	if title != t.title {
		t.title = title
		systray.SetTitle(title)
	}
	systray.SetTooltip("awac — " + t.line(s))
}

func sameStructure(a, b api.Snapshot) bool {
	return reflect.DeepEqual(a.Sections, b.Sections) &&
		(a.Unread == 0) == (b.Unread == 0) &&
		a.Offline == b.Offline &&
		a.Paused == b.Paused &&
		(a.Undo == "") == (b.Undo == "")
}

func (t *Tray) refresh() {
	if t.last == nil || t.status == nil {
		return
	}
	s := *t.last
	t.setIcon(s)
	t.status.SetTitle(api.Truncate(t.line(s), maxLabel))
	t.scan.SetTitle(s.ScanLabel())
}

func (t *Tray) render(s api.Snapshot) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.last != nil && t.status != nil && sameStructure(*t.last, s) {
		t.last = &s
		t.refresh()
		return
	}
	t.last = &s

	if t.stop != nil {
		close(t.stop)
	}
	t.stop = make(chan struct{})
	systray.ResetMenu()

	t.status = systray.AddMenuItem("", "")
	t.status.Disable()
	if s.Undo != "" {
		t.on(systray.AddMenuItem("Undo: "+s.Undo, "Revert the last mark read / unread / unpin"), func() {
			t.action("undo", t.client.Undo)
		})
	}
	systray.AddSeparator()

	for _, sec := range s.Sections {
		parent := systray.AddMenuItem(sec.Title, "")
		if len(sec.Items) == 0 {
			empty := parent.AddSubMenuItem(sec.Empty, "")
			empty.Disable()
			continue
		}
		if sec.Unread > 0 {
			mode := sec.Mode
			t.on(parent.AddSubMenuItem("Mark all read", ""), func() {
				t.action("mark read", func(ctx context.Context) error { return t.client.ReadSections(ctx, mode) })
			})
			parent.AddSeparator()
		}
		for _, it := range sec.Items {
			t.on(parent.AddSubMenuItem(it.Label(maxLabel), it.Tooltip()), func() {
				t.action("open", func(ctx context.Context) error { return desktop.OpenItem(ctx, t.client, it, true) })
			})
		}
		if sec.Capped {
			parent.AddSeparator()
			url := sec.SearchURL
			t.on(parent.AddSubMenuItem(sec.MoreLabel(), "Only the most recently updated PRs are tracked"), func() {
				t.action("open", func(context.Context) error { return desktop.Open(url) })
			})
		}
	}

	systray.AddSeparator()
	markAll := systray.AddMenuItem("Mark all read", "")
	if s.Unread == 0 {
		markAll.Disable()
	}
	t.on(markAll, func() {
		t.action("mark all read", func(ctx context.Context) error { return t.client.ReadSections(ctx) })
	})
	t.scan = systray.AddMenuItem("", "")
	t.on(t.scan, func() { t.action("scan", t.client.Scan) })

	var pauseItems []*systray.MenuItem
	if s.Paused {
		resume := systray.AddMenuItem("Resume scanning", "")
		t.on(resume, func() { t.action("resume", t.client.Resume) })
		pauseItems = append(pauseItems, resume)
	} else {
		pause := systray.AddMenuItem("Pause scanning", "")
		for _, c := range []struct{ label, choice string }{
			{"For 1 hour", "1h"},
			{"Until tomorrow 09:00", "tomorrow"},
			{"Until I resume", ""},
		} {
			t.on(pause.AddSubMenuItem(c.label, ""), func() {
				t.action("pause", func(ctx context.Context) error { return t.client.Pause(ctx, api.PauseFor(c.choice)) })
			})
		}
		pauseItems = append(pauseItems, pause)
	}
	if s.Offline {
		markAll.Disable()
		t.scan.Disable()
		for _, p := range pauseItems {
			p.Disable()
		}
	}
	systray.AddSeparator()
	t.on(systray.AddMenuItem("Open config", ""), func() {
		t.action("open config", func(context.Context) error { return desktop.Open(t.cfgPath) })
	})
	t.on(systray.AddMenuItem("Quit", ""), t.quit)
	t.refresh()
}

func (t *Tray) on(item *systray.MenuItem, fn func()) {
	stop := t.stop
	go func() {
		for {
			select {
			case _, ok := <-item.ClickedCh:
				if !ok {
					return
				}
				fn()
			case <-stop:
				return
			}
		}
	}()
}
