package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Mattemagikern/awac/internal/api"
	"github.com/Mattemagikern/awac/internal/config"
	"github.com/Mattemagikern/awac/internal/github"
)

type Snapshot struct {
	State          string `json:"state"`
	Draft          bool   `json:"draft"`
	HeadOID        string `json:"head_oid"`
	Comments       int    `json:"comments"`
	Reviews        int    `json:"reviews"`
	ReviewDecision string `json:"review_decision"`
	CIState        string `json:"ci_state"`
	CIHead         string `json:"ci_head"`
	Assigned       bool   `json:"assigned,omitempty"`
	LastCommentBy  string `json:"-"`
	LastReviewBy   string `json:"-"`
	HeadAuthor     string `json:"-"`
	MergedBy       string `json:"-"`
	ClosedBy       string `json:"-"`
}

type Item struct {
	Key            string
	Mode           string
	NodeID         string
	NotificationID string
	Repo           string
	Number         int
	Title          string
	URL            string
	Author         string
	State          string
	Draft          bool
	UpdatedAt      time.Time
	Changes        []string
	Unread         bool
	Pinned         bool
	Note           string
	Reason         string
}

func (it Item) ref() string {
	if it.Number == 0 {
		return ""
	}
	return github.Ref{Repo: it.Repo, Number: it.Number}.Key()
}

type Pin struct {
	Repo         string    `json:"repo"`
	Number       int       `json:"number"`
	Title        string    `json:"title,omitempty"`
	URL          string    `json:"url,omitempty"`
	Author       string    `json:"author,omitempty"`
	Note         string    `json:"note,omitempty"`
	PinnedAt     time.Time `json:"pinned_at"`
	Synced       bool      `json:"synced"`
	State        string    `json:"state,omitempty"`
	Comments     int       `json:"comments"`
	UpdatedAt    time.Time `json:"updated_at,omitzero"`
	SeenState    string    `json:"seen_state,omitempty"`
	SeenComments int       `json:"seen_comments"`
}

func (p Pin) Ref() github.Ref {
	return github.Ref{Repo: p.Repo, Number: p.Number}
}

func pinKey(ref string) string {
	return api.ModePriority + ":" + ref
}

type Input struct {
	Viewer        string
	Pulls         map[string][]github.PR
	Notifications []github.Notification
	Issues        []github.TrackedIssue
	IssuesAt      time.Time
	Keep          []string
}

type persisted struct {
	Initialized bool                 `json:"initialized"`
	Seen        map[string]*Snapshot `json:"seen"`
	Forced      map[string]bool      `json:"forced_unread,omitempty"`
	Pins        []Pin                `json:"pins,omitempty"`
	IssuesSince time.Time            `json:"issues_since,omitzero"`
}

const UndoWindow = 30 * time.Second

type undoState struct {
	label      string
	at         time.Time
	seen       map[string]*Snapshot
	forced     map[string]bool
	pins       []Pin
	items      map[string][]Item
	suppressed map[string]time.Time
}

type Store struct {
	mu         sync.Mutex
	path       string
	data       persisted
	items      map[string][]Item
	current    map[string]Snapshot
	suppressed map[string]time.Time
	undo       *undoState
}

func Load(path string) (*Store, error) {
	s := &Store{
		path:       path,
		data:       persisted{Seen: map[string]*Snapshot{}, Forced: map[string]bool{}},
		items:      map[string][]Item{},
		current:    map[string]Snapshot{},
		suppressed: map[string]time.Time{},
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &s.data); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if s.data.Seen == nil {
		s.data.Seen = map[string]*Snapshot{}
	}
	if s.data.Forced == nil {
		s.data.Forced = map[string]bool{}
	}
	return s, nil
}

func key(mode, id string) string {
	return mode + ":" + id
}

func snapshotOf(pr github.PR) Snapshot {
	return Snapshot{
		State:          pr.State,
		Draft:          pr.Draft,
		HeadOID:        pr.HeadOID,
		Comments:       pr.Comments,
		Reviews:        pr.Reviews,
		ReviewDecision: pr.ReviewDecision,
		CIState:        pr.CIState,
		CIHead:         pr.HeadOID,
		LastCommentBy:  pr.LastCommentBy,
		LastReviewBy:   pr.LastReviewBy,
		HeadAuthor:     pr.HeadAuthor,
		MergedBy:       pr.MergedBy,
	}
}

func by(change, who string) string {
	if who == "" {
		return change
	}
	return change + " (" + who + ")"
}

func countBy(n int, word, who string) string {
	if n > 1 && who != "" {
		return plural(n, word) + " (latest " + who + ")"
	}
	return by(plural(n, word), who)
}

func absorbOwn(mode, me, author string, seen *Snapshot, cur Snapshot) {
	if me == "" {
		return
	}
	if cur.Comments != seen.Comments && cur.LastCommentBy == me {
		seen.Comments = cur.Comments
	}
	if cur.Reviews != seen.Reviews && cur.LastReviewBy == me {
		seen.Reviews = cur.Reviews
		seen.ReviewDecision = cur.ReviewDecision
	}
	if cur.HeadOID != seen.HeadOID && cur.HeadAuthor == me {
		seen.HeadOID = cur.HeadOID
	}
	if cur.Draft != seen.Draft && author == me {
		seen.Draft = cur.Draft
	}
	if cur.State != seen.State && (cur.State == "MERGED" && cur.MergedBy == me || cur.State == "CLOSED" && cur.ClosedBy == me) {
		seen.State = cur.State
	}
	if mode != config.ModeAuthored {
		seen.CIState = cur.CIState
		seen.CIHead = cur.CIHead
	}
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("+1 %s", word)
	}
	return fmt.Sprintf("+%d %ss", n, word)
}

func terminalCI(s string) bool {
	return s == "SUCCESS" || s == "FAILURE" || s == "ERROR"
}

func diff(mode string, seen *Snapshot, cur Snapshot) []string {
	if seen == nil {
		switch mode {
		case config.ModeReviewRequested:
			return []string{"review requested"}
		case config.ModeAssigned:
			return []string{"assigned to you"}
		case config.ModeIssues:
			if cur.Assigned {
				return []string{"assigned to you"}
			}
			return []string{"new"}
		default:
			return []string{"new"}
		}
	}
	var out []string
	if cur.State != seen.State {
		switch cur.State {
		case "MERGED":
			out = append(out, by("merged", cur.MergedBy))
		case "CLOSED":
			out = append(out, by("closed", cur.ClosedBy))
		case "OPEN":
			out = append(out, "reopened")
		}
	}
	if cur.Assigned && !seen.Assigned {
		out = append(out, "assigned to you")
	}
	if seen.Draft && !cur.Draft {
		out = append(out, "ready for review")
	}
	if d := cur.Comments - seen.Comments; d > 0 {
		out = append(out, countBy(d, "comment", cur.LastCommentBy))
	}
	newReviews := cur.Reviews - seen.Reviews
	decided := cur.ReviewDecision != seen.ReviewDecision && (cur.ReviewDecision == "APPROVED" || cur.ReviewDecision == "CHANGES_REQUESTED")
	if newReviews > 1 || (newReviews == 1 && !decided) {
		out = append(out, countBy(newReviews, "review", cur.LastReviewBy))
	}
	if cur.HeadOID != seen.HeadOID {
		out = append(out, by("new commits", cur.HeadAuthor))
	}
	if decided {
		reviewer := ""
		if newReviews > 0 {
			reviewer = cur.LastReviewBy
		}
		switch cur.ReviewDecision {
		case "APPROVED":
			out = append(out, by("approved", reviewer))
		case "CHANGES_REQUESTED":
			out = append(out, by("changes requested", reviewer))
		}
	}
	if terminalCI(cur.CIState) && (cur.CIState != seen.CIState || cur.CIHead != seen.CIHead) {
		if cur.CIState == "SUCCESS" {
			out = append(out, "CI passed")
		} else {
			out = append(out, "CI failed")
		}
	}
	return out
}

var reasonLabels = map[string]string{
	"mention":      "mentioned you",
	"team_mention": "mentioned your team",
	"comment":      "new reply",
}

func (s *Store) Initialized() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data.Initialized
}

func (s *Store) changes(mode, k string) []string {
	if !s.data.Initialized {
		return nil
	}
	cur, ok := s.current[k]
	if !ok {
		return nil
	}
	out := diff(mode, s.data.Seen[k], cur)
	if len(out) == 0 && s.data.Forced[k] {
		out = []string{"marked unread"}
	}
	return out
}

func (s *Store) Update(in Input) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	items := map[string][]Item{}
	current := map[string]Snapshot{}
	present := map[string]bool{}
	kept := map[string]bool{}

	for _, mode := range in.Keep {
		kept[mode] = true
		for _, it := range s.items[mode] {
			items[mode] = append(items[mode], it)
			present[it.Key] = true
			if cur, ok := s.current[it.Key]; ok {
				current[it.Key] = cur
			}
		}
	}

	for mode, prs := range in.Pulls {
		if kept[mode] {
			continue
		}
		for _, pr := range prs {
			k := key(mode, pr.ID)
			if present[k] {
				continue
			}
			present[k] = true
			cur := snapshotOf(pr)
			current[k] = cur
			seen := s.data.Seen[k]
			if seen == nil && (!s.data.Initialized || mode == config.ModeAuthored || pr.Author == in.Viewer) {
				c := cur
				seen = &c
				s.data.Seen[k] = seen
			}
			if seen != nil {
				absorbOwn(mode, in.Viewer, pr.Author, seen, cur)
			}
			items[mode] = append(items[mode], Item{
				Key:       k,
				Mode:      mode,
				NodeID:    pr.ID,
				Repo:      pr.Repo,
				Number:    pr.Number,
				Title:     pr.Title,
				URL:       pr.URL,
				Author:    pr.Author,
				State:     pr.State,
				Draft:     pr.Draft,
				UpdatedAt: pr.UpdatedAt,
			})
		}
	}
	if !kept[config.ModeIssues] && !in.IssuesAt.IsZero() {
		s.trackIssues(in, items, current, present)
	}
	s.current = current
	for mode, list := range items {
		if kept[mode] {
			continue
		}
		for i := range list {
			list[i].Changes = s.changes(mode, list[i].Key)
			list[i].Unread = len(list[i].Changes) > 0
		}
	}

	if !kept[config.ModeMentions] {
		live := map[string]bool{}
		for _, n := range in.Notifications {
			live[n.ID] = true
			if at, ok := s.suppressed[n.ID]; ok && !n.UpdatedAt.After(at) {
				continue
			}
			delete(s.suppressed, n.ID)
			label := reasonLabels[n.Reason]
			if label == "" {
				label = n.Reason
			}
			it := Item{
				Key:            key(config.ModeMentions, n.ID),
				Mode:           config.ModeMentions,
				NotificationID: n.ID,
				Repo:           n.Repo,
				Title:          n.Title,
				URL:            n.URL,
				UpdatedAt:      n.UpdatedAt,
				Changes:        []string{label},
				Unread:         true,
			}
			if ref, err := github.ParseRef(n.URL); err == nil {
				it.Number = ref.Number
			}
			items[config.ModeMentions] = append(items[config.ModeMentions], it)
		}
		for id := range s.suppressed {
			if !live[id] {
				delete(s.suppressed, id)
			}
		}
	}

	for k := range s.data.Seen {
		if present[k] {
			continue
		}
		mode, _, _ := strings.Cut(k, ":")
		if !kept[mode] {
			delete(s.data.Seen, k)
		}
	}
	for k := range s.data.Forced {
		mode, _, _ := strings.Cut(k, ":")
		if !present[k] && mode != api.ModePriority && !kept[mode] {
			delete(s.data.Forced, k)
		}
	}
	for mode := range items {
		sortItems(items[mode])
	}

	if len(in.Keep) == 0 {
		s.data.Initialized = true
	}
	s.items = items
	return s.save()
}

func (s *Store) trackIssues(in Input, items map[string][]Item, current map[string]Snapshot, present map[string]bool) {
	seed := !s.data.Initialized || s.data.IssuesSince.IsZero()
	for _, is := range in.Issues {
		k := key(config.ModeIssues, is.ID)
		if present[k] {
			continue
		}
		present[k] = true
		cur := Snapshot{
			State:         is.State,
			Comments:      is.Comments,
			Assigned:      is.Assigned,
			LastCommentBy: is.LastCommentBy,
			ClosedBy:      is.ClosedBy,
		}
		current[k] = cur
		fresh := is.Assigned || (is.Label != "" && is.CreatedAt.After(s.data.IssuesSince))
		seen := s.data.Seen[k]
		if seen == nil && (seed || !fresh || is.Author == in.Viewer) {
			c := cur
			seen = &c
			s.data.Seen[k] = seen
		}
		if seen != nil {
			absorbOwn(config.ModeIssues, in.Viewer, is.Author, seen, cur)
		}
		items[config.ModeIssues] = append(items[config.ModeIssues], Item{
			Key:       k,
			Mode:      config.ModeIssues,
			NodeID:    is.ID,
			Repo:      is.Repo,
			Number:    is.Number,
			Title:     is.Title,
			URL:       is.URL,
			Author:    is.Author,
			State:     is.State,
			UpdatedAt: is.UpdatedAt,
			Reason:    is.Reason,
		})
	}
	s.data.IssuesSince = in.IssuesAt
}

func sortItems(list []Item) {
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Unread != list[j].Unread {
			return list[i].Unread
		}
		return list[i].UpdatedAt.After(list[j].UpdatedAt)
	})
}

func (s *Store) pinned() map[string]*Pin {
	out := map[string]*Pin{}
	for i := range s.data.Pins {
		out[s.data.Pins[i].Ref().Key()] = &s.data.Pins[i]
	}
	return out
}

func (s *Store) Items(mode string) []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	pins := s.pinned()
	out := append([]Item(nil), s.items[mode]...)
	for i := range out {
		if p, ok := pins[out[i].ref()]; ok {
			out[i].Pinned = true
			out[i].Note = p.Note
		}
	}
	return out
}

func plainPinChanges(p Pin) []string {
	if !p.Synced {
		return nil
	}
	var out []string
	if p.State != p.SeenState {
		switch p.State {
		case "MERGED":
			out = append(out, "merged")
		case "CLOSED":
			out = append(out, "closed")
		case "OPEN":
			out = append(out, "reopened")
		}
	}
	if d := p.Comments - p.SeenComments; d > 0 {
		out = append(out, plural(d, "comment"))
	}
	return out
}

func (s *Store) pinChanges(p Pin) []string {
	out := plainPinChanges(p)
	if len(out) == 0 && s.data.Forced[pinKey(p.Ref().Key())] {
		out = []string{"marked unread"}
	}
	return out
}

func (s *Store) PinItems() ([]Item, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Item
	extra := 0
	for _, p := range s.data.Pins {
		ref := p.Ref()
		it := Item{
			Key:       pinKey(ref.Key()),
			Mode:      api.ModePriority,
			Repo:      p.Repo,
			Number:    p.Number,
			Title:     p.Title,
			URL:       p.URL,
			Author:    p.Author,
			State:     p.State,
			UpdatedAt: p.UpdatedAt,
			Pinned:    true,
			Note:      p.Note,
		}
		own := s.pinChanges(p)
		changes := append([]string(nil), own...)
		trackedUnread := false
		for _, list := range s.items {
			for _, t := range list {
				if t.ref() != ref.Key() {
					continue
				}
				if it.Title == "" {
					it.Title = t.Title
				}
				if it.URL == "" {
					it.URL = t.URL
				}
				if t.State != "" {
					it.State = t.State
				}
				it.Draft = t.Draft
				if t.UpdatedAt.After(it.UpdatedAt) {
					it.UpdatedAt = t.UpdatedAt
				}
				if t.Unread {
					trackedUnread = true
					for _, c := range t.Changes {
						if !slices.Contains(changes, c) {
							changes = append(changes, c)
						}
					}
				}
			}
		}
		if it.Title == "" {
			it.Title = "(title not fetched yet)"
		}
		if it.URL == "" {
			it.URL = ref.URL()
		}
		it.Changes = changes
		it.Unread = len(changes) > 0
		if len(own) > 0 && !trackedUnread {
			extra++
		}
		out = append(out, it)
	}
	return out, extra
}

func (s *Store) syncPin(ref string) {
	for i := range s.data.Pins {
		p := &s.data.Pins[i]
		if p.Ref().Key() == ref {
			p.SeenState = p.State
			p.SeenComments = p.Comments
		}
	}
	delete(s.data.Forced, pinKey(ref))
}

func (s *Store) markLocked(it Item) []string {
	var threads []string
	ref := it.ref()
	if ref != "" {
		s.syncPin(ref)
	}
	for mode, list := range s.items {
		changed := false
		for i := 0; i < len(list); i++ {
			t := list[i]
			match := t.Key == it.Key || (it.NodeID != "" && t.NodeID == it.NodeID) || (it.Mode == api.ModePriority && t.ref() == ref)
			if !match || !t.Unread && t.NotificationID == "" {
				continue
			}
			changed = true
			if t.NotificationID != "" {
				threads = append(threads, t.NotificationID)
				s.suppressed[t.NotificationID] = t.UpdatedAt
				list = append(list[:i:i], list[i+1:]...)
				i--
				continue
			}
			if cur, ok := s.current[t.Key]; ok {
				c := cur
				s.data.Seen[t.Key] = &c
			}
			delete(s.data.Forced, t.Key)
			list[i].Changes = nil
			list[i].Unread = false
		}
		if changed {
			sortItems(list)
			s.items[mode] = list
		}
	}
	return threads
}

func (s *Store) find(k string) (Item, bool) {
	if mode, ref, ok := strings.Cut(k, ":"); ok && mode == api.ModePriority {
		for _, p := range s.data.Pins {
			if p.Ref().Key() == ref {
				return Item{Key: k, Mode: mode, Repo: p.Repo, Number: p.Number, URL: p.URL}, true
			}
		}
		return Item{}, false
	}
	for _, list := range s.items {
		for _, it := range list {
			if it.Key == k {
				return it, true
			}
		}
	}
	return Item{}, false
}

func (s *Store) remember(label string) {
	u := &undoState{
		label:      label,
		at:         time.Now(),
		seen:       map[string]*Snapshot{},
		forced:     maps.Clone(s.data.Forced),
		pins:       slices.Clone(s.data.Pins),
		items:      map[string][]Item{},
		suppressed: maps.Clone(s.suppressed),
	}
	for k, v := range s.data.Seen {
		c := *v
		u.seen[k] = &c
	}
	for mode, list := range s.items {
		u.items[mode] = slices.Clone(list)
	}
	s.undo = u
}

func (s *Store) MarkRead(k string) (Item, []string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.find(k)
	if !ok {
		return Item{}, nil, fmt.Errorf("unknown item %q", k)
	}
	s.remember("marked read")
	threads := s.markLocked(it)
	return it, threads, s.save()
}

func (s *Store) MarkUnread(k string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.find(k)
	if !ok {
		return fmt.Errorf("unknown item %q", k)
	}
	if it.NotificationID != "" {
		return errors.New("mentions are already unread")
	}
	s.remember("marked unread")
	s.data.Forced[k] = true
	if it.Mode != api.ModePriority {
		for mode, list := range s.items {
			for i := range list {
				if list[i].Key == k {
					list[i].Changes = s.changes(mode, k)
					list[i].Unread = len(list[i].Changes) > 0
				}
			}
			sortItems(list)
		}
	}
	return s.save()
}

func (s *Store) MarkModeRead(modes ...string) ([]string, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.remember("")
	var threads []string
	n := 0
	for _, mode := range modes {
		if mode == api.ModePriority {
			for _, p := range s.data.Pins {
				ref := p.Ref().Key()
				unread := len(s.pinChanges(p)) > 0
				for _, list := range s.items {
					for _, t := range list {
						unread = unread || (t.Unread && t.ref() == ref)
					}
				}
				if unread {
					n++
					threads = append(threads, s.markLocked(Item{Key: pinKey(ref), Mode: api.ModePriority, Repo: p.Repo, Number: p.Number})...)
				}
			}
			continue
		}
		for _, it := range append([]Item(nil), s.items[mode]...) {
			if !it.Unread {
				continue
			}
			n++
			threads = append(threads, s.markLocked(it)...)
		}
	}
	s.undo.label = fmt.Sprintf("marked %d read", n)
	if n == 0 {
		s.undo = nil
	}
	return threads, n, s.save()
}

func (s *Store) UndoLabel() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.undo == nil || time.Since(s.undo.at) > UndoWindow {
		return ""
	}
	return s.undo.label
}

func (s *Store) Undo() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.undo
	if u == nil || time.Since(u.at) > UndoWindow {
		return "", errors.New("nothing to undo")
	}
	s.undo = nil
	s.data.Seen = u.seen
	s.data.Forced = u.forced
	s.data.Pins = u.pins
	s.suppressed = u.suppressed
	s.items = u.items
	for mode, list := range s.items {
		for i := range list {
			if list[i].NodeID == "" {
				continue
			}
			list[i].Changes = s.changes(mode, list[i].Key)
			list[i].Unread = len(list[i].Changes) > 0
		}
		sortItems(list)
	}
	return u.label, s.save()
}

func (s *Store) Pin(ref github.Ref, note *string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.pinned()[ref.Key()]; ok {
		if note != nil {
			p.Note = *note
		}
		return false, s.save()
	}
	p := Pin{Repo: ref.Repo, Number: ref.Number, PinnedAt: time.Now()}
	if note != nil {
		p.Note = *note
	}
	for _, list := range s.items {
		for _, t := range list {
			if t.ref() == ref.Key() && t.NodeID != "" {
				p.Repo, p.Title, p.URL, p.Author = t.Repo, t.Title, t.URL, t.Author
			}
		}
	}
	s.data.Pins = append(s.data.Pins, p)
	return true, s.save()
}

func (s *Store) Unpin(ref github.Ref) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.data.Pins, func(p Pin) bool { return p.Ref().Key() == ref.Key() })
	if i < 0 {
		return fmt.Errorf("%s is not pinned", ref)
	}
	s.remember("unpinned " + s.data.Pins[i].Ref().String())
	s.data.Pins = slices.Delete(s.data.Pins, i, i+1)
	delete(s.data.Forced, pinKey(ref.Key()))
	return s.save()
}

func (s *Store) MovePin(ref github.Ref, delta int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.data.Pins, func(p Pin) bool { return p.Ref().Key() == ref.Key() })
	if i < 0 {
		return fmt.Errorf("%s is not pinned", ref)
	}
	j := min(max(i+delta, 0), len(s.data.Pins)-1)
	p := s.data.Pins[i]
	s.data.Pins = slices.Insert(slices.Delete(s.data.Pins, i, i+1), j, p)
	return s.save()
}

func (s *Store) Pins() []Pin {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.data.Pins)
}

func (s *Store) UpdatePin(ref github.Ref, is github.Issue) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pinned()[ref.Key()]
	if !ok {
		return nil
	}
	p.Title, p.URL, p.Author = is.Title, is.URL, is.Author
	p.State, p.Comments, p.UpdatedAt = is.State, is.Comments, is.UpdatedAt
	if !p.Synced {
		p.Synced = true
		p.SeenState, p.SeenComments = p.State, p.Comments
	}
	return s.save()
}

func (s *Store) save() error {
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	os.Remove(tmp)
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
