package tui

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"

	"github.com/Mattemagikern/awac/internal/api"
	"github.com/Mattemagikern/awac/internal/desktop"
)

type rowKind int

const (
	rowHeader rowKind = iota
	rowItem
	rowEmpty
	rowMore
)

type row struct {
	kind rowKind
	sec  int
	item int
}

type inputMode int

const (
	inputNone inputMode = iota
	inputFilter
	inputNote
	inputPause
)

type snapshotMsg api.Snapshot

type flashMsg string

type tickMsg struct{}

var (
	accent  = lipgloss.Color("#f0883e")
	dim     = lipgloss.NewStyle().Foreground(lipgloss.Color("#8b949e"))
	bold    = lipgloss.NewStyle().Bold(true)
	unread  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#ffffff"))
	changes = lipgloss.NewStyle().Foreground(accent)
	link    = lipgloss.NewStyle().Foreground(lipgloss.Color("#58a6ff"))
	empty   = dim.Italic(true)
	cursor  = lipgloss.NewStyle().Foreground(accent).Bold(true)
	plain   = lipgloss.NewStyle()
	selBg   = lipgloss.CompleteColor{TrueColor: "#3a4350", ANSI256: "238", ANSI: "8"}
	warn    = lipgloss.NewStyle().Foreground(lipgloss.Color("#f85149"))
	star    = lipgloss.NewStyle().Foreground(lipgloss.Color("#e3b341"))
	note    = lipgloss.NewStyle().Foreground(lipgloss.Color("#d2a8ff")).Italic(true)
	prompt  = lipgloss.NewStyle().Foreground(lipgloss.Color("#58a6ff")).Bold(true)
)

var fullHelp = []string{
	"↑↓ jk move · ←→ hl fold · space fold · g/G top/bottom · ctrl+u/d page",
	"enter/o open · O open, keep unread · r toggle read · u undo",
	"f pin/unpin · n note · J/K move pin · / filter · esc clear filter",
	"m read section · M read all · s scan · p pause/resume · c config · ? close help · q quit",
}

type model struct {
	ctx       context.Context
	client    *api.Client
	cfgPath   string
	snap      api.Snapshot
	collapsed map[string]bool
	rows      []row
	cursor    int
	offset    int
	width     int
	height    int
	flash     string
	filter    string
	input     inputMode
	buf       string
	noteKey   string
	showHelp  bool
}

func Run(ctx context.Context, client *api.Client, cfgPath string) error {
	if !term.IsTerminal(os.Stdin.Fd()) || !term.IsTerminal(os.Stdout.Fd()) {
		return errors.New("awac tui needs a terminal (use `awac run` for daemon + tray)")
	}
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	m := &model{
		ctx:       ctx,
		client:    client,
		cfgPath:   cfgPath,
		snap:      api.Snapshot{Status: "connecting…"},
		collapsed: map[string]bool{},
	}
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithContext(ctx))
	go client.Subscribe(ctx, func(s api.Snapshot) { p.Send(snapshotMsg(s)) })
	_, err := p.Run()
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func tick() tea.Cmd {
	return tea.Tick(15*time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m *model) Init() tea.Cmd { return tick() }

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case snapshotMsg:
		m.applySnapshot(api.Snapshot(msg))
	case flashMsg:
		m.flash = string(msg)
	case tickMsg:
		cmd = tick()
	case tea.KeyMsg:
		if m.input != inputNone {
			cmd = m.typing(msg)
		} else {
			cmd = m.key(msg.String())
		}
	}
	m.scroll()
	return m, cmd
}

func (m *model) typing(msg tea.KeyMsg) tea.Cmd {
	if m.input == inputPause {
		m.input = inputNone
		c, ok := map[string]string{"1": "1h", "2": "tomorrow", "3": ""}[msg.String()]
		if !ok {
			return nil
		}
		until := api.PauseFor(c)
		return m.call("pause", func(ctx context.Context) error { return m.client.Pause(ctx, until) })
	}
	switch msg.Type {
	case tea.KeyEsc:
		if m.input == inputFilter {
			m.filter = ""
			m.rebuild()
		}
		m.input = inputNone
	case tea.KeyEnter:
		mode := m.input
		m.input = inputNone
		if mode == inputNote {
			text, ref := strings.TrimSpace(m.buf), m.noteKey
			return m.call("note", func(ctx context.Context) error { return m.client.Pin(ctx, ref, &text) })
		}
	case tea.KeyBackspace:
		if r := []rune(m.buf); len(r) > 0 {
			m.buf = string(r[:len(r)-1])
		}
	case tea.KeyCtrlU:
		m.buf = ""
	case tea.KeySpace:
		m.buf += " "
	case tea.KeyRunes:
		m.buf += string(msg.Runes)
	case tea.KeyCtrlC:
		return tea.Quit
	}
	if m.input == inputFilter {
		m.filter = m.buf
		m.rebuild()
	}
	return nil
}

func (m *model) key(k string) tea.Cmd {
	m.flash = ""
	online := !m.snap.Offline
	switch k {
	case "q", "ctrl+c":
		return tea.Quit
	case "esc":
		switch {
		case m.showHelp:
			m.showHelp = false
		case m.filter != "":
			m.filter = ""
			m.rebuild()
		}
	case "?":
		m.showHelp = !m.showHelp
	case "/":
		m.input, m.buf = inputFilter, m.filter
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "pgup", "ctrl+u":
		m.move(-m.listHeight() / 2)
	case "pgdown", "ctrl+d":
		m.move(m.listHeight() / 2)
	case "home", "g":
		m.cursor = 0
	case "end", "G":
		m.cursor = max(len(m.rows)-1, 0)
	case "left", "h":
		m.setCollapsed(true)
	case "right", "l":
		m.setCollapsed(false)
	case " ", "tab":
		if r, ok := m.current(); ok {
			m.setCollapsed(!m.collapsed[m.snap.Sections[r.sec].Mode])
		}
	case "enter", "o":
		return m.activate(true)
	case "O":
		return m.activate(false)
	case "r":
		if it := m.selectedItem(); it != nil && online {
			item := *it
			return m.call("mark", func(ctx context.Context) error { return m.client.ToggleRead(ctx, item) })
		}
	case "f":
		if it := m.selectedItem(); it != nil && online {
			if !it.Pinnable() {
				m.flash = "only PRs and issues can be pinned"
				return nil
			}
			item := *it
			return m.call("pin", func(ctx context.Context) error { return m.client.TogglePin(ctx, item) })
		}
	case "n":
		if it := m.selectedItem(); it != nil && online {
			if !it.Pinnable() {
				m.flash = "only PRs and issues can have notes"
				return nil
			}
			m.input, m.buf, m.noteKey = inputNote, it.Note, it.Ref()
		}
	case "J", "K", "shift+down", "shift+up":
		if it := m.selectedItem(); it != nil && online && m.inPriority() {
			delta := 1
			if k == "K" || k == "shift+up" {
				delta = -1
			}
			ref := it.Ref()
			return m.call("move", func(ctx context.Context) error { return m.client.MovePin(ctx, ref, delta) })
		}
	case "u":
		if online {
			return m.call("undo", m.client.Undo)
		}
	case "m":
		if r, ok := m.current(); ok && online {
			mode := m.snap.Sections[r.sec].Mode
			return m.call("mark read", func(ctx context.Context) error { return m.client.ReadSections(ctx, mode) })
		}
	case "M":
		if online {
			return m.call("mark all read", func(ctx context.Context) error { return m.client.ReadSections(ctx) })
		}
	case "s":
		if online {
			return m.call("scan", m.client.Scan)
		}
	case "p":
		if !online {
			break
		}
		if m.snap.Paused {
			return m.call("resume", m.client.Resume)
		}
		m.input = inputPause
	case "c":
		return m.call("open config", func(context.Context) error { return desktop.Open(m.cfgPath) })
	}
	return nil
}

func (m *model) call(name string, fn func(context.Context) error) tea.Cmd {
	return func() tea.Msg {
		if err := fn(m.ctx); err != nil {
			return flashMsg("⚠ " + name + ": " + err.Error())
		}
		return nil
	}
}

func (m *model) activate(markRead bool) tea.Cmd {
	r, ok := m.current()
	if !ok {
		return nil
	}
	sec := m.snap.Sections[r.sec]
	switch r.kind {
	case rowHeader:
		m.setCollapsed(!m.collapsed[sec.Mode])
	case rowMore:
		return m.call("open", func(context.Context) error { return desktop.Open(sec.SearchURL) })
	case rowItem:
		it := sec.Items[r.item]
		return m.call("open", func(ctx context.Context) error { return desktop.OpenItem(ctx, m.client, it, markRead) })
	}
	return nil
}

func (m *model) current() (row, bool) {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return row{}, false
	}
	return m.rows[m.cursor], true
}

func (m *model) inPriority() bool {
	r, ok := m.current()
	return ok && m.snap.Sections[r.sec].Mode == api.ModePriority
}

func (m *model) move(d int) {
	m.cursor = min(max(m.cursor+d, 0), max(len(m.rows)-1, 0))
}

func (m *model) setCollapsed(c bool) {
	r, ok := m.current()
	if !ok {
		return
	}
	m.collapsed[m.snap.Sections[r.sec].Mode] = c
	m.buildRows()
	for i, x := range m.rows {
		if x.kind == rowHeader && x.sec == r.sec {
			if c || r.kind == rowHeader {
				m.cursor = i
			}
			break
		}
	}
}

func (m *model) rebuild() {
	a := m.anchor()
	m.buildRows()
	m.restore(a)
}

func (m *model) applySnapshot(s api.Snapshot) {
	a := m.anchor()
	m.snap = s
	m.buildRows()
	m.restore(a)
}

type anchor struct {
	mode string
	key  string
	kind rowKind
}

func (m *model) anchor() anchor {
	r, ok := m.current()
	if !ok {
		return anchor{}
	}
	sec := m.snap.Sections[r.sec]
	a := anchor{mode: sec.Mode, kind: r.kind}
	if r.kind == rowItem {
		a.key = sec.Items[r.item].Key
	}
	return a
}

func (m *model) restore(a anchor) {
	fallback := -1
	for i, r := range m.rows {
		sec := m.snap.Sections[r.sec]
		if sec.Mode != a.mode {
			continue
		}
		if fallback < 0 {
			fallback = i
		}
		if r.kind == a.kind && (r.kind != rowItem || sec.Items[r.item].Key == a.key) {
			m.cursor = i
			return
		}
	}
	if fallback >= 0 {
		m.cursor = fallback
	}
	m.move(0)
}

func (m *model) matches(it api.Item) bool {
	if m.filter == "" {
		return true
	}
	hay := strings.ToLower(strings.Join([]string{it.Ref(), it.Title, it.Author, it.Note, strings.Join(it.Changes, " ")}, " "))
	for _, word := range strings.Fields(strings.ToLower(m.filter)) {
		if !strings.Contains(hay, word) {
			return false
		}
	}
	return true
}

func (m *model) buildRows() {
	m.rows = m.rows[:0]
	for si, sec := range m.snap.Sections {
		m.rows = append(m.rows, row{kind: rowHeader, sec: si})
		if m.collapsed[sec.Mode] {
			continue
		}
		n := 0
		for ii, it := range sec.Items {
			if m.matches(it) {
				m.rows = append(m.rows, row{kind: rowItem, sec: si, item: ii})
				n++
			}
		}
		if n == 0 {
			m.rows = append(m.rows, row{kind: rowEmpty, sec: si})
		}
		if sec.Capped && m.filter == "" {
			m.rows = append(m.rows, row{kind: rowMore, sec: si})
		}
	}
}

func (m *model) helpLines() []string {
	if m.showHelp {
		return fullHelp
	}
	h := "? help · enter open · r read/unread · f pin · / filter · p pause · q quit"
	if m.snap.Undo != "" {
		h = "u undo (" + m.snap.Undo + ") · " + h
	}
	return []string{h}
}

func (m *model) listHeight() int {
	return max(m.height-3-len(m.helpLines()), 1)
}

func (m *model) scroll() {
	h := m.listHeight()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+h {
		m.offset = m.cursor - h + 1
	}
	m.offset = min(m.offset, max(len(m.rows)-h, 0))
}

func (m *model) View() string {
	if m.width == 0 {
		return ""
	}
	var b strings.Builder
	status := bold.Render(m.snap.Status)
	if k := m.snap.Kind(); k == api.KindError || k == api.KindOffline {
		status = warn.Render(m.snap.Status)
	}
	header := status + dim.Render("  "+m.snap.ScanLabel())
	if m.snap.Offline {
		header = status + dim.Render("  start it with: awac daemon (or awac run for daemon + tray)")
	}
	if m.filter != "" && m.input != inputFilter {
		header += prompt.Render("  filter: ") + m.filter
	}
	b.WriteString(m.fit(header))
	b.WriteString("\n\n")

	h := m.listHeight()
	end := min(m.offset+h, len(m.rows))
	for i := m.offset; i < end; i++ {
		b.WriteString(m.renderLine(m.rows[i], i == m.cursor) + "\n")
	}
	b.WriteString(strings.Repeat("\n", h-(end-m.offset)))

	b.WriteString(m.fit(m.footer()))
	for _, l := range m.helpLines() {
		b.WriteString("\n" + m.fit(dim.Render(l)))
	}
	return b.String()
}

func (m *model) footer() string {
	switch {
	case m.input == inputFilter:
		return prompt.Render("/") + m.buf + cursor.Render("█") + dim.Render("  enter keep · esc clear")
	case m.input == inputNote:
		return prompt.Render("note: ") + m.buf + cursor.Render("█") + dim.Render("  enter save (empty clears) · esc cancel")
	case m.input == inputPause:
		return prompt.Render("pause scanning: ") + "1 for 1 hour · 2 until tomorrow 09:00 · 3 until resumed" + dim.Render(" · any other key cancels")
	case m.flash != "":
		if strings.HasPrefix(m.flash, "⚠") {
			return warn.Render(m.flash)
		}
		return changes.Render(m.flash)
	case m.snap.Notice != "" && m.snap.NoticeError:
		return warn.Render(m.snap.Notice)
	case m.snap.Notice != "":
		return changes.Render(m.snap.Notice)
	case m.selectedItem() != nil:
		return dim.Render(m.selectedItem().Tooltip())
	}
	return ""
}

func (m *model) selectedItem() *api.Item {
	r, ok := m.current()
	if !ok || r.kind != rowItem {
		return nil
	}
	return &m.snap.Sections[r.sec].Items[r.item]
}

func (m *model) fit(s string) string {
	return ansi.Truncate(s, m.width, "…")
}

func (m *model) renderLine(r row, sel bool) string {
	paint := func(st lipgloss.Style, text string) string {
		if sel {
			st = st.Background(selBg)
		}
		return st.Render(text)
	}
	gutter := "  "
	if sel {
		gutter = paint(cursor, "▌") + paint(plain, " ")
	}
	line := m.fit(gutter + m.renderRow(r, paint))
	if pad := m.width - ansi.StringWidth(line); sel && pad > 0 {
		line += paint(plain, strings.Repeat(" ", pad))
	}
	return line
}

func (m *model) renderRow(r row, paint func(lipgloss.Style, string) string) string {
	sec := m.snap.Sections[r.sec]
	switch r.kind {
	case rowHeader:
		arrow := "▾ "
		if m.collapsed[sec.Mode] {
			arrow = "▸ "
		}
		return paint(bold, arrow+sec.Title)
	case rowEmpty:
		if len(sec.Items) > 0 {
			return paint(plain, "  ") + paint(empty, "no matches for “"+m.filter+"”")
		}
		return paint(plain, "  ") + paint(empty, sec.Empty)
	case rowMore:
		return paint(plain, "  ") + paint(link, sec.MoreLabel())
	}
	it := sec.Items[r.item]
	pin := ""
	if it.Pinned && sec.Mode != api.ModePriority {
		pin = paint(star, "★") + paint(plain, " ")
	}
	label := strings.TrimPrefix(it.Tags(), "★ ") + it.ShortRef() + " " + it.Title
	suffix := ""
	if it.Note != "" {
		suffix = paint(note, "  ✎ "+it.Note)
	}
	if !it.Unread {
		return paint(plain, "    ") + pin + paint(plain, label) + suffix
	}
	return paint(plain, "  ") + paint(changes, "●") + paint(plain, " ") + pin + paint(unread, label) + paint(changes, " — "+strings.Join(it.Changes, ", ")) + suffix
}
