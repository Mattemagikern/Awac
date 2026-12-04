package state

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Mattemagikern/awac/internal/config"
	"github.com/Mattemagikern/awac/internal/github"
)

const review = config.ModeReviewRequested

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Load(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func basePR() github.PR {
	return github.PR{ID: "P1", Repo: "o/r", Number: 5, Title: "Fix", Author: "alice", State: "OPEN", Comments: 1, HeadOID: "a"}
}

func mention(id string, at int64) github.Notification {
	return github.Notification{ID: id, Reason: "mention", Repo: "o/r", URL: "https://github.com/o/r/pull/5#issuecomment-1", UpdatedAt: time.Unix(at, 0)}
}

func input(pr github.PR, notifs ...github.Notification) Input {
	return Input{Viewer: "me", Pulls: map[string][]github.PR{review: {pr}}, Notifications: notifs}
}

func item(t *testing.T, s *Store, mode string) Item {
	t.Helper()
	items := s.Items(mode)
	if len(items) != 1 {
		t.Fatalf("%s: want 1 item, got %d", mode, len(items))
	}
	return items[0]
}

func TestFirstScanIsSilent(t *testing.T) {
	s := newStore(t)
	must(t, s.Update(input(basePR(), mention("N1", 100))))
	if item(t, s, review).Unread {
		t.Fatal("first scan should mark PRs seen")
	}
	if !s.Initialized() {
		t.Fatal("store should be initialized after a full scan")
	}
}

func TestChangesAndMarkRead(t *testing.T) {
	s := newStore(t)
	pr := basePR()
	must(t, s.Update(input(pr)))
	pr.Comments, pr.LastCommentBy = 3, "bob"
	must(t, s.Update(input(pr)))
	it := item(t, s, review)
	if !it.Unread || !slices.Equal(it.Changes, []string{"+2 comments (latest bob)"}) {
		t.Fatalf("got %+v", it)
	}
	_, threads, err := s.MarkRead(it.Key)
	must(t, err)
	if len(threads) != 0 || item(t, s, review).Unread {
		t.Fatal("mark read failed")
	}
	must(t, s.Update(input(pr)))
	if item(t, s, review).Unread {
		t.Fatal("read state lost on rescan")
	}
}

func TestOwnActivityIsIgnored(t *testing.T) {
	s := newStore(t)
	pr := basePR()
	must(t, s.Update(input(pr)))
	pr.Comments, pr.LastCommentBy = 2, "me"
	must(t, s.Update(input(pr)))
	if item(t, s, review).Unread {
		t.Fatal("own comment marked unread")
	}
}

func TestMentionSuppressionAndUndo(t *testing.T) {
	s := newStore(t)
	pr := basePR()
	must(t, s.Update(input(pr)))
	pr.Comments = 2
	in := input(pr, mention("N1", 100))
	must(t, s.Update(in))
	if m := item(t, s, config.ModeMentions); m.Number != 5 {
		t.Fatalf("mention should carry the PR number: %+v", m)
	}

	threads, n, err := s.MarkModeRead(review, config.ModeMentions)
	must(t, err)
	if n != 2 || !slices.Equal(threads, []string{"N1"}) {
		t.Fatalf("n=%d threads=%v", n, threads)
	}
	must(t, s.Update(in))
	if len(s.Items(config.ModeMentions)) != 0 {
		t.Fatal("mention read locally should stay hidden until GitHub catches up")
	}
	if item(t, s, review).Unread {
		t.Fatal("PR should stay read")
	}

	label, err := s.Undo()
	must(t, err)
	if label != "marked 2 read" {
		t.Fatalf("label %q", label)
	}
	must(t, s.Update(in))
	if len(s.Items(config.ModeMentions)) != 1 || !item(t, s, review).Unread {
		t.Fatal("undo did not restore unread state")
	}
	if _, err := s.Undo(); err == nil {
		t.Fatal("second undo should fail")
	}
}

func TestMentionReappearsOnNewActivity(t *testing.T) {
	s := newStore(t)
	pr := basePR()
	must(t, s.Update(input(pr)))
	must(t, s.Update(input(pr, mention("N1", 100))))
	_, _, err := s.MarkRead(item(t, s, config.ModeMentions).Key)
	must(t, err)
	must(t, s.Update(input(pr, mention("N1", 200))))
	if len(s.Items(config.ModeMentions)) != 1 {
		t.Fatal("newer activity on a read thread should show again")
	}
}

func TestUndoExpires(t *testing.T) {
	s := newStore(t)
	pr := basePR()
	must(t, s.Update(input(pr)))
	pr.Comments = 2
	must(t, s.Update(input(pr)))
	_, _, err := s.MarkModeRead(review)
	must(t, err)
	s.undo.at = time.Now().Add(-UndoWindow - time.Second)
	if s.UndoLabel() != "" {
		t.Fatal("undo label should expire")
	}
	if _, err := s.Undo(); err == nil {
		t.Fatal("expired undo should fail")
	}
}

func TestMarkUnreadSurvivesRescan(t *testing.T) {
	s := newStore(t)
	pr := basePR()
	must(t, s.Update(input(pr)))
	must(t, s.MarkUnread(item(t, s, review).Key))
	must(t, s.Update(input(pr)))
	if it := item(t, s, review); !slices.Equal(it.Changes, []string{"marked unread"}) {
		t.Fatalf("got %v", it.Changes)
	}
	_, _, err := s.MarkRead(item(t, s, review).Key)
	must(t, err)
	if item(t, s, review).Unread {
		t.Fatal("mark read should clear forced unread")
	}
}

func TestPins(t *testing.T) {
	s := newStore(t)
	pr := basePR()
	must(t, s.Update(input(pr)))
	ref, err := github.ParseRef("https://github.com/O/R/pull/5/files")
	must(t, err)
	added, err := s.Pin(ref, nil)
	must(t, err)
	if !added || !item(t, s, review).Pinned {
		t.Fatal("tracked item should show as pinned")
	}
	if added, _ := s.Pin(ref, nil); added {
		t.Fatal("pinning twice should not add")
	}

	pins, extra := s.PinItems()
	if len(pins) != 1 || pins[0].Title != "Fix" || pins[0].Unread || extra != 0 {
		t.Fatalf("pins=%+v extra=%d", pins, extra)
	}

	must(t, s.UpdatePin(ref, github.Issue{Title: "Fix", State: "OPEN", Comments: 1}))
	must(t, s.UpdatePin(ref, github.Issue{Title: "Fix", State: "OPEN", Comments: 2}))
	pins, extra = s.PinItems()
	if !pins[0].Unread || extra != 1 {
		t.Fatalf("pin-only change should count once: %+v extra=%d", pins[0], extra)
	}

	pr.Comments, pr.LastCommentBy = 2, "bob"
	must(t, s.Update(input(pr)))
	pins, extra = s.PinItems()
	if extra != 0 || !slices.Contains(pins[0].Changes, "+1 comment (bob)") {
		t.Fatalf("tracked change should be shared, not double counted: %+v extra=%d", pins[0], extra)
	}

	_, _, err = s.MarkRead(pins[0].Key)
	must(t, err)
	pins, _ = s.PinItems()
	if pins[0].Unread || item(t, s, review).Unread {
		t.Fatal("reading a pin should read the tracked PR too")
	}

	other, _ := github.ParseRef("o/r#9")
	note := "later"
	_, err = s.Pin(other, &note)
	must(t, err)
	must(t, s.MovePin(other, -5))
	if got := s.Pins(); got[0].Number != 9 || got[0].Note != "later" {
		t.Fatalf("move: %+v", got)
	}
	must(t, s.Unpin(other))
	_, err = s.Undo()
	must(t, err)
	if len(s.Pins()) != 2 {
		t.Fatal("undo should restore the unpinned item")
	}

	reloaded, err := Load(s.path)
	must(t, err)
	if len(reloaded.Pins()) != 2 {
		t.Fatal("pins not persisted")
	}
}

func TestStateFileIsPrivate(t *testing.T) {
	s := newStore(t)
	must(t, s.Update(input(basePR())))
	fi, err := os.Stat(s.path)
	must(t, err)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
}

func TestDiff(t *testing.T) {
	seen := Snapshot{State: "OPEN", HeadOID: "a", Comments: 1, Reviews: 1, CIState: "PENDING", CIHead: "a"}
	cases := []struct {
		name string
		cur  func(*Snapshot)
		want []string
	}{
		{"nothing", func(*Snapshot) {}, nil},
		{"merged", func(c *Snapshot) { c.State, c.MergedBy = "MERGED", "carol" }, []string{"merged (carol)"}},
		{"commits", func(c *Snapshot) { c.HeadOID, c.CIHead, c.HeadAuthor = "b", "b", "dave" }, []string{"new commits (dave)"}},
		{"approval", func(c *Snapshot) { c.Reviews, c.ReviewDecision, c.LastReviewBy = 2, "APPROVED", "erin" }, []string{"approved (erin)"}},
		{"two reviews", func(c *Snapshot) { c.Reviews, c.ReviewDecision, c.LastReviewBy = 3, "CHANGES_REQUESTED", "erin" }, []string{"+2 reviews (latest erin)", "changes requested (erin)"}},
		{"comment", func(c *Snapshot) { c.Comments, c.LastCommentBy = 2, "bob" }, []string{"+1 comment (bob)"}},
		{"ci passed", func(c *Snapshot) { c.CIState = "SUCCESS" }, []string{"CI passed"}},
		{"ci failed", func(c *Snapshot) { c.CIState = "FAILURE" }, []string{"CI failed"}},
		{"ci pending", func(c *Snapshot) { c.CIState = "PENDING" }, nil},
	}
	for _, tc := range cases {
		cur := seen
		tc.cur(&cur)
		s := seen
		if got := diff(config.ModeAuthored, &s, cur); !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
	if got := diff(review, nil, seen); !slices.Equal(got, []string{"review requested"}) {
		t.Errorf("new review request: %v", got)
	}
}

func issueInput(at int64, issues ...github.TrackedIssue) Input {
	return Input{Viewer: "me", Issues: issues, IssuesAt: time.Unix(at, 0)}
}

func baseIssue(id string) github.TrackedIssue {
	return github.TrackedIssue{ID: id, Repo: "o/r", Number: 7, Title: "Crash", Author: "alice", State: "OPEN", Comments: 1, Reason: github.ReasonInvolved, CreatedAt: time.Unix(50, 0)}
}

func issueChanges(t *testing.T, s *Store) []string {
	t.Helper()
	return item(t, s, config.ModeIssues).Changes
}

func TestIssues(t *testing.T) {
	s := newStore(t)
	is := baseIssue("I1")
	must(t, s.Update(issueInput(100, is)))
	if item(t, s, config.ModeIssues).Unread {
		t.Fatal("first issue scan should be silent")
	}

	is.Comments, is.LastCommentBy = 2, "bob"
	must(t, s.Update(issueInput(200, is)))
	if got := issueChanges(t, s); !slices.Equal(got, []string{"+1 comment (bob)"}) {
		t.Fatalf("comment: %v", got)
	}
	_, _, err := s.MarkRead(item(t, s, config.ModeIssues).Key)
	must(t, err)

	is.Assigned, is.Reason = true, github.ReasonAssigned
	must(t, s.Update(issueInput(300, is)))
	it := item(t, s, config.ModeIssues)
	if !slices.Equal(it.Changes, []string{"assigned to you"}) || it.Reason != github.ReasonAssigned {
		t.Fatalf("assign: %+v", it)
	}
	_, _, err = s.MarkRead(it.Key)
	must(t, err)

	is.State, is.ClosedBy, is.Comments, is.LastCommentBy = "CLOSED", "me", 3, "me"
	must(t, s.Update(issueInput(400, is)))
	if item(t, s, config.ModeIssues).Unread {
		t.Fatal("own comment and close should be ignored")
	}
	is.State = "OPEN"
	must(t, s.Update(issueInput(500, is)))
	if got := issueChanges(t, s); !slices.Equal(got, []string{"reopened"}) {
		t.Fatalf("reopen: %v", got)
	}
	_, _, err = s.MarkRead(item(t, s, config.ModeIssues).Key)
	must(t, err)
	is.State, is.ClosedBy = "CLOSED", "carol"
	must(t, s.Update(issueInput(600, is)))
	if got := issueChanges(t, s); !slices.Equal(got, []string{"closed (carol)"}) {
		t.Fatalf("close: %v", got)
	}
}

func TestNewIssues(t *testing.T) {
	s := newStore(t)
	must(t, s.Update(issueInput(100)))

	old := baseIssue("I1")
	old.Label, old.Reason = "area: BT", "area: BT"
	fresh := baseIssue("I2")
	fresh.Label, fresh.Reason, fresh.CreatedAt = "area: BT", "area: BT", time.Unix(150, 0)
	assigned := baseIssue("I3")
	assigned.Assigned, assigned.Reason = true, github.ReasonAssigned
	involved := baseIssue("I4")
	involved.CreatedAt = time.Unix(150, 0)
	must(t, s.Update(issueInput(200, old, fresh, assigned, involved)))

	got := map[string][]string{}
	for _, it := range s.Items(config.ModeIssues) {
		got[it.NodeID] = it.Changes
	}
	want := map[string][]string{"I1": nil, "I2": {"new"}, "I3": {"assigned to you"}, "I4": nil}
	for id, w := range want {
		if !slices.Equal(got[id], w) {
			t.Errorf("%s: got %v, want %v", id, got[id], w)
		}
	}
}

func TestIssuesFirstEnabledIsSilent(t *testing.T) {
	s := newStore(t)
	must(t, s.Update(input(basePR())))
	is := baseIssue("I1")
	is.Assigned, is.Reason = true, github.ReasonAssigned
	must(t, s.Update(Input{Viewer: "me", Pulls: map[string][]github.PR{review: {basePR()}}, Issues: []github.TrackedIssue{is}, IssuesAt: time.Unix(100, 0)}))
	if item(t, s, config.ModeIssues).Unread {
		t.Fatal("enabling issues should not flag existing assignments")
	}
}
