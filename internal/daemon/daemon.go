package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Mattemagikern/awac/internal/api"
	"github.com/Mattemagikern/awac/internal/config"
	"github.com/Mattemagikern/awac/internal/github"
	"github.com/Mattemagikern/awac/internal/state"
)

const (
	maxStatus        = 80
	fullRefreshEvery = 10
	lowRateLimit     = 50
	noticeTTL        = 8 * time.Second
)

var retryDelays = []time.Duration{3 * time.Second, 10 * time.Second, 30 * time.Second}

var sectionTitles = map[string]string{
	api.ModePriority:           "Selected",
	config.ModeAuthored:        "My PRs",
	config.ModeAssigned:        "Assigned",
	config.ModeReviewRequested: "Review requested",
	config.ModeMentions:        "Mentions & replies",
	config.ModeIssues:          "Issues",
}

var sectionEmpty = map[string]string{
	api.ModePriority:           "Nothing pinned — ☆ an item, press f in awac tui, or run awac pin <url>",
	config.ModeAuthored:        "No open PRs",
	config.ModeAssigned:        "Nothing assigned",
	config.ModeReviewRequested: "No review requests",
	config.ModeMentions:        "No unread mentions",
	config.ModeIssues:          "No open issues assigned to, opened by or involving you",
}

type Daemon struct {
	cfgPath    string
	gh         *github.Client
	store      *state.Store
	scan       chan struct{}
	reschedule chan struct{}

	mu          sync.Mutex
	cfg         *config.Config
	paused      bool
	pausedUntil time.Time
	scanning    bool
	lastScan    time.Time
	nextScan    time.Time
	lastErr     string
	cfgErr      string
	transient   bool
	failures    int
	pollCount   int
	waitUntil   time.Time
	lists       map[string]github.List
	firstRun    bool
	notice      string
	noticeErr   bool
	noticeSeq   int

	undoMu    sync.Mutex
	pending   []string
	undoSeq   int
	undoTimer *time.Timer

	subsMu sync.Mutex
	subs   map[chan api.Snapshot]struct{}
}

func New(cfgPath string, cfg *config.Config, gh *github.Client, store *state.Store) *Daemon {
	return &Daemon{
		cfgPath:    cfgPath,
		cfg:        cfg,
		gh:         gh,
		store:      store,
		scan:       make(chan struct{}, 1),
		reschedule: make(chan struct{}, 1),
		lists:      map[string]github.List{},
		firstRun:   !store.Initialized(),
		subs:       map[chan api.Snapshot]struct{}{},
	}
}

func (d *Daemon) Run(ctx context.Context, socket string) error {
	srv, err := d.listen(ctx, socket)
	if err != nil {
		return err
	}
	defer os.Remove(socket)
	go d.loop(ctx)
	<-ctx.Done()
	d.flushPending()
	shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return srv.Shutdown(shutdown)
}

func (d *Daemon) config() *config.Config {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cfg
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (d *Daemon) RequestScan() {
	d.gh.ForceFullNotificationRefresh()
	signal(d.scan)
}

func (d *Daemon) Pause(until time.Time) {
	d.mu.Lock()
	d.paused = true
	d.pausedUntil = until
	d.mu.Unlock()
	signal(d.reschedule)
	d.publish()
}

func (d *Daemon) Resume() {
	d.mu.Lock()
	d.paused = false
	d.pausedUntil = time.Time{}
	d.mu.Unlock()
	d.RequestScan()
	d.publish()
}

func (d *Daemon) TogglePause() {
	d.mu.Lock()
	paused := d.paused
	d.mu.Unlock()
	if paused {
		d.Resume()
	} else {
		d.Pause(time.Time{})
	}
}

func (d *Daemon) nextDelay() time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.retrying() {
		return retryDelays[d.failures-1]
	}
	delay := max(d.cfg.Interval(), d.gh.MinPollInterval())
	if wait := time.Until(d.waitUntil); wait > delay {
		delay = wait
	}
	if d.paused && !d.pausedUntil.IsZero() {
		delay = min(delay, max(time.Until(d.pausedUntil), time.Second))
	}
	return delay
}

func (d *Daemon) retrying() bool {
	return d.transient && d.failures > 0 && d.failures <= len(retryDelays)
}

func (d *Daemon) loop(ctx context.Context) {
	d.poll(ctx, false)
	timer := time.NewTimer(d.schedule())
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-d.scan:
			d.poll(ctx, true)
		case <-d.reschedule:
		case <-timer.C:
			d.poll(ctx, false)
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(d.schedule())
	}
}

func (d *Daemon) schedule() time.Duration {
	delay := d.nextDelay()
	d.mu.Lock()
	d.nextScan = time.Now().Add(delay)
	d.mu.Unlock()
	d.publish()
	return delay
}

func (d *Daemon) poll(ctx context.Context, manual bool) {
	d.mu.Lock()
	if d.paused && !d.pausedUntil.IsZero() && !time.Now().Before(d.pausedUntil) {
		d.paused = false
		d.pausedUntil = time.Time{}
	}
	if (d.paused && !manual) || (!manual && time.Now().Before(d.waitUntil)) {
		d.mu.Unlock()
		return
	}
	d.scanning = true
	d.pollCount++
	if manual {
		d.failures = 0
	}
	if d.pollCount%fullRefreshEvery == 0 {
		d.gh.ForceFullNotificationRefresh()
	}
	d.mu.Unlock()
	d.publish()

	err := d.doPoll(ctx)

	d.mu.Lock()
	d.scanning = false
	if err != nil {
		log.Printf("scan: %v", err)
		d.lastErr = d.describe(err)
		d.transient = github.IsTransient(err)
		d.failures++
		var apiErr *github.APIError
		if errors.As(err, &apiErr) && apiErr.RateLimit {
			d.waitUntil = apiErr.RetryAfter
			d.transient = false
		}
	} else {
		d.lastErr = ""
		d.transient = false
		d.failures = 0
		d.lastScan = time.Now()
	}
	d.mu.Unlock()
	d.publish()
}

func (d *Daemon) describe(err error) string {
	if errors.Is(err, github.ErrNoToken) {
		return "not signed in to GitHub — run `gh auth login` or set GITHUB_TOKEN"
	}
	var apiErr *github.APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusUnauthorized {
		d.gh.SetToken("")
		return "GitHub rejected the token — run `gh auth login` or set GITHUB_TOKEN"
	}
	return strings.ReplaceAll(err.Error(), "\n", "; ")
}

func (d *Daemon) doPoll(ctx context.Context) error {
	cfg, err := config.Load(d.cfgPath)
	d.mu.Lock()
	if err != nil {
		log.Printf("config: %v", err)
		d.cfgErr = err.Error()
		cfg = d.cfg
	} else {
		d.cfgErr = ""
		d.cfg = cfg
	}
	d.mu.Unlock()

	if !d.gh.HasToken() {
		token, err := github.Token()
		if err != nil {
			return err
		}
		d.gh.SetToken(token)
	}

	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	in := state.Input{Pulls: map[string][]github.PR{}}
	var errs []error

	want := github.Want{
		Authored:        cfg.ModeEnabled(config.ModeAuthored),
		Assigned:        cfg.ModeEnabled(config.ModeAssigned),
		ReviewRequested: cfg.ModeEnabled(config.ModeReviewRequested),
	}
	if want.Authored || want.Assigned || want.ReviewRequested {
		pulls := d.gh.PullRequests(ctx, want)
		in.Viewer = pulls.Viewer
		d.checkRate(pulls.RateRemaining, pulls.RateReset)
		for mode, list := range map[string]github.List{
			config.ModeAuthored:        pulls.Authored,
			config.ModeAssigned:        pulls.Assigned,
			config.ModeReviewRequested: pulls.ReviewRequested,
		} {
			if !cfg.ModeEnabled(mode) {
				continue
			}
			if list.Err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", sectionTitles[mode], list.Err))
				in.Keep = append(in.Keep, mode)
				continue
			}
			d.mu.Lock()
			d.lists[mode] = github.List{Total: list.Total, Capped: list.Capped, SearchURL: list.SearchURL}
			d.mu.Unlock()
			for _, pr := range list.PRs {
				if !cfg.RepoAllowed(pr.Repo) {
					continue
				}
				if pr.Draft && !cfg.IncludeDrafts && mode != config.ModeAuthored {
					continue
				}
				in.Pulls[mode] = append(in.Pulls[mode], pr)
			}
		}
	}

	if cfg.ModeEnabled(config.ModeMentions) {
		notifs, err := d.gh.Notifications(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", sectionTitles[config.ModeMentions], err))
			in.Keep = append(in.Keep, config.ModeMentions)
		}
		for _, n := range notifs {
			if cfg.RepoAllowed(n.Repo) {
				in.Notifications = append(in.Notifications, n)
			}
		}
	}

	if cfg.ModeEnabled(config.ModeIssues) {
		var watch []github.Label
		for _, l := range cfg.Issues.Labels {
			watch = append(watch, github.Label{Repo: l.Repo, Name: l.Label})
		}
		at := time.Now()
		res := d.gh.TrackedIssues(ctx, watch)
		if in.Viewer == "" {
			in.Viewer = res.Viewer
		}
		d.checkRate(res.RateRemaining, res.RateReset)
		if res.Err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", sectionTitles[config.ModeIssues], res.Err))
			in.Keep = append(in.Keep, config.ModeIssues)
		} else {
			d.mu.Lock()
			d.lists[config.ModeIssues] = github.List{Total: res.Total, Capped: res.Capped, SearchURL: res.SearchURL}
			d.mu.Unlock()
			in.IssuesAt = at
			for _, is := range res.Issues {
				if cfg.RepoAllowed(is.Repo) {
					in.Issues = append(in.Issues, is)
				}
			}
		}
	}

	if err := d.store.Update(in); err != nil {
		errs = append(errs, err)
	}
	for _, p := range d.store.Pins() {
		if err := d.refreshPin(ctx, p.Ref()); err != nil {
			var apiErr *github.APIError
			if errors.As(err, &apiErr) && (apiErr.RateLimit || apiErr.Status == http.StatusUnauthorized) {
				errs = append(errs, err)
				break
			}
			log.Printf("pin: %v", err)
		}
	}
	return errors.Join(errs...)
}

func (d *Daemon) checkRate(remaining int, reset time.Time) {
	if remaining >= 0 && remaining < lowRateLimit {
		d.mu.Lock()
		d.waitUntil = reset
		d.mu.Unlock()
	}
}

func (d *Daemon) refreshPin(ctx context.Context, ref github.Ref) error {
	is, err := d.gh.Issue(ctx, ref)
	if err != nil {
		return err
	}
	return d.store.UpdatePin(ref, is)
}

func (d *Daemon) notify(msg string, isErr bool) {
	d.mu.Lock()
	d.notice, d.noticeErr = msg, isErr
	d.noticeSeq++
	seq := d.noticeSeq
	d.mu.Unlock()
	d.publish()
	time.AfterFunc(noticeTTL, func() {
		d.mu.Lock()
		if d.noticeSeq == seq {
			d.notice, d.noticeErr = "", false
		}
		d.mu.Unlock()
		d.publish()
	})
}

func (d *Daemon) afterChange(threads []string, notice string) {
	d.undoMu.Lock()
	prev := d.pending
	d.pending = threads
	d.undoSeq++
	seq := d.undoSeq
	if d.undoTimer != nil {
		d.undoTimer.Stop()
	}
	d.undoTimer = time.AfterFunc(state.UndoWindow, func() {
		d.undoMu.Lock()
		if d.undoSeq != seq {
			d.undoMu.Unlock()
			return
		}
		t := d.pending
		d.pending = nil
		d.undoMu.Unlock()
		d.markThreads(t)
		d.publish()
	})
	d.undoMu.Unlock()
	if len(prev) > 0 {
		go d.markThreads(prev)
	}
	if notice != "" {
		d.notify(notice, false)
	} else {
		d.publish()
	}
}

func (d *Daemon) flushPending() {
	d.undoMu.Lock()
	if d.undoTimer != nil {
		d.undoTimer.Stop()
	}
	t := d.pending
	d.pending = nil
	d.undoSeq++
	d.undoMu.Unlock()
	d.markThreads(t)
}

func (d *Daemon) Read(key string) (string, error) {
	it, threads, err := d.store.MarkRead(key)
	if err != nil {
		return "", err
	}
	d.afterChange(threads, "")
	return it.URL, nil
}

func (d *Daemon) Unread(key string) error {
	if err := d.store.MarkUnread(key); err != nil {
		return err
	}
	d.afterChange(nil, "")
	return nil
}

func (d *Daemon) ReadSections(modes ...string) error {
	if len(modes) == 0 {
		modes = append([]string{api.ModePriority}, d.config().Modes...)
	}
	threads, n, err := d.store.MarkModeRead(modes...)
	if n == 0 {
		d.notify("nothing unread", false)
		return err
	}
	d.afterChange(threads, fmt.Sprintf("marked %d read — undo available for %ds", n, int(state.UndoWindow.Seconds())))
	return err
}

func (d *Daemon) Undo() error {
	d.undoMu.Lock()
	if d.undoTimer != nil {
		d.undoTimer.Stop()
	}
	d.pending = nil
	d.undoSeq++
	d.undoMu.Unlock()
	label, err := d.store.Undo()
	if err != nil {
		return err
	}
	d.notify("undone: "+label, false)
	return nil
}

func (d *Daemon) Pin(raw string, note *string) error {
	ref, err := github.ParseRef(raw)
	if err != nil {
		return err
	}
	added, err := d.store.Pin(ref, note)
	if err != nil {
		return err
	}
	if !added {
		if note != nil {
			d.notify("updated note on "+ref.String(), false)
		} else {
			d.notify(ref.String()+" is already pinned", false)
		}
		return nil
	}
	d.notify("pinned "+ref.String(), false)
	if !d.gh.HasToken() {
		return nil
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := d.refreshPin(ctx, ref); err != nil {
			d.notify("⚠ couldn't fetch "+ref.String()+": "+api.Truncate(err.Error(), 60), true)
			return
		}
		d.publish()
	}()
	return nil
}

func (d *Daemon) Unpin(raw string) error {
	ref, err := github.ParseRef(raw)
	if err != nil {
		return err
	}
	if err := d.store.Unpin(ref); err != nil {
		return err
	}
	d.afterChange(nil, "unpinned "+ref.String())
	return nil
}

func (d *Daemon) MovePin(raw string, delta int) error {
	ref, err := github.ParseRef(raw)
	if err != nil {
		return err
	}
	if err := d.store.MovePin(ref, delta); err != nil {
		return err
	}
	d.publish()
	return nil
}

func (d *Daemon) markThreads(ids []string) {
	if len(ids) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	failed := 0
	for _, id := range ids {
		if err := d.gh.MarkThreadRead(ctx, id); err != nil {
			log.Printf("mark thread read: %v", err)
			failed++
		}
	}
	if failed > 0 {
		d.notify(fmt.Sprintf("⚠ couldn't mark %d mention(s) read on GitHub; they may come back", failed), true)
	}
}

func (d *Daemon) Snapshot() api.Snapshot {
	d.mu.Lock()
	cfg := d.cfg
	snap := api.Snapshot{
		Scanning:    d.scanning,
		Paused:      d.paused,
		PausedUntil: d.pausedUntil,
		LastScan:    d.lastScan,
		NextScan:    d.nextScan,
		Error:       d.lastErr,
		ConfigError: d.cfgErr,
		Notice:      d.notice,
		NoticeError: d.noticeErr,
	}
	retrying := d.retrying()
	lists := make(map[string]github.List, len(d.lists))
	for k, l := range d.lists {
		lists[k] = l
	}
	d.mu.Unlock()
	if snap.Paused {
		snap.NextScan = time.Time{}
	}
	snap.Undo = d.store.UndoLabel()

	pins, extra := d.store.PinItems()
	pri := api.Section{Mode: api.ModePriority, Empty: sectionEmpty[api.ModePriority], Open: len(pins), Total: len(pins)}
	for _, it := range pins {
		if it.Unread {
			pri.Unread++
		}
		pri.Items = append(pri.Items, apiItem(it))
	}
	switch {
	case len(pins) == 0:
		pri.Title = sectionTitles[api.ModePriority]
	case pri.Unread > 0:
		pri.Title = fmt.Sprintf("%s  (%d · %d new)", sectionTitles[api.ModePriority], len(pins), pri.Unread)
	default:
		pri.Title = fmt.Sprintf("%s  (%d)", sectionTitles[api.ModePriority], len(pins))
	}
	snap.Sections = append(snap.Sections, pri)
	snap.Unread += extra

	watching := map[string]bool{}
	for _, mode := range cfg.Modes {
		s := api.Section{Mode: mode, Empty: sectionEmpty[mode]}
		for _, it := range d.store.Items(mode) {
			if it.State != "" && it.State != "OPEN" && !it.Unread {
				continue
			}
			if it.State == "" || it.State == "OPEN" {
				s.Open++
			}
			if it.Unread {
				s.Unread++
			}
			if it.NodeID != "" {
				watching[it.NodeID] = true
			}
			s.Items = append(s.Items, apiItem(it))
		}
		s.Total = s.Open
		count := fmt.Sprintf("%d open", s.Open)
		if l := lists[mode]; l.Capped {
			s.Total = l.Total
			s.Capped = true
			s.SearchURL = l.SearchURL
			count = fmt.Sprintf("%d of %d open", s.Open, l.Total)
		}
		switch {
		case mode == config.ModeMentions && s.Unread > 0:
			s.Title = fmt.Sprintf("%s  (%d new)", sectionTitles[mode], s.Unread)
		case mode == config.ModeMentions:
			s.Title = sectionTitles[mode]
		case s.Unread > 0:
			s.Title = fmt.Sprintf("%s  (%s · %d new)", sectionTitles[mode], count, s.Unread)
		default:
			s.Title = fmt.Sprintf("%s  (%s)", sectionTitles[mode], count)
		}
		snap.Unread += s.Unread
		snap.Sections = append(snap.Sections, s)
	}

	d.mu.Lock()
	if snap.Unread > 0 {
		d.firstRun = false
	}
	firstRun := d.firstRun
	d.mu.Unlock()

	lastScan := ""
	if !snap.LastScan.IsZero() {
		lastScan = " (last scan " + api.Clock(snap.LastScan) + ")"
	}
	switch {
	case snap.Error != "" && retrying:
		snap.Status = "⚠ GitHub slow, rescanning…" + lastScan
	case snap.Error != "":
		snap.Status = "⚠ " + api.Truncate(snap.Error, maxStatus) + lastScan
	case snap.ConfigError != "":
		snap.Status = "⚠ config error, using previous settings: " + api.Truncate(snap.ConfigError, maxStatus)
	case snap.Paused && !snap.PausedUntil.IsZero():
		snap.Status = fmt.Sprintf("paused until %s · %d unread", api.Clock(snap.PausedUntil), snap.Unread)
	case snap.Paused:
		snap.Status = fmt.Sprintf("paused · %d unread", snap.Unread)
	case snap.Scanning:
		snap.Status = "scanning…"
	case firstRun && snap.LastScan.IsZero():
		snap.Status = "first scan…"
	case firstRun:
		snap.Status = fmt.Sprintf("watching %d PRs and issues — changes will show up here", len(watching))
	case snap.Unread == 0:
		snap.Status = "all caught up"
	default:
		snap.Status = fmt.Sprintf("%d unread", snap.Unread)
	}
	return snap
}

func apiItem(it state.Item) api.Item {
	return api.Item{
		Key:       it.Key,
		Repo:      it.Repo,
		Number:    it.Number,
		Title:     it.Title,
		URL:       it.URL,
		Author:    it.Author,
		State:     it.State,
		Draft:     it.Draft,
		UpdatedAt: it.UpdatedAt,
		Changes:   it.Changes,
		Unread:    it.Unread,
		Pinned:    it.Pinned,
		Note:      it.Note,
		Reason:    it.Reason,
	}
}

func (d *Daemon) subscribe() (chan api.Snapshot, func()) {
	ch := make(chan api.Snapshot, 1)
	d.subsMu.Lock()
	d.subs[ch] = struct{}{}
	d.subsMu.Unlock()
	ch <- d.Snapshot()
	return ch, func() {
		d.subsMu.Lock()
		delete(d.subs, ch)
		d.subsMu.Unlock()
	}
}

func (d *Daemon) publish() {
	snap := d.Snapshot()
	d.subsMu.Lock()
	defer d.subsMu.Unlock()
	for ch := range d.subs {
		select {
		case <-ch:
		default:
		}
		ch <- snap
	}
}
