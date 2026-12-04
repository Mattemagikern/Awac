package api

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const OfflineStatus = "awac daemon not running"

const ModePriority = "priority"

type Item struct {
	Key       string    `json:"key"`
	Repo      string    `json:"repo"`
	Number    int       `json:"number,omitempty"`
	Title     string    `json:"title"`
	URL       string    `json:"url"`
	Author    string    `json:"author,omitempty"`
	State     string    `json:"state,omitempty"`
	Draft     bool      `json:"draft,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	Changes   []string  `json:"changes,omitempty"`
	Unread    bool      `json:"unread"`
	Pinned    bool      `json:"pinned,omitempty"`
	Note      string    `json:"note,omitempty"`
	Reason    string    `json:"reason,omitempty"`
}

type Section struct {
	Mode      string `json:"mode"`
	Title     string `json:"title"`
	Empty     string `json:"empty"`
	Open      int    `json:"open"`
	Unread    int    `json:"unread"`
	Total     int    `json:"total"`
	Capped    bool   `json:"capped"`
	SearchURL string `json:"search_url,omitempty"`
	Items     []Item `json:"items"`
}

type Snapshot struct {
	Status      string    `json:"status"`
	Scanning    bool      `json:"scanning"`
	Paused      bool      `json:"paused"`
	PausedUntil time.Time `json:"paused_until,omitzero"`
	Offline     bool      `json:"offline,omitempty"`
	LastScan    time.Time `json:"last_scan"`
	NextScan    time.Time `json:"next_scan,omitzero"`
	Error       string    `json:"error,omitempty"`
	ConfigError string    `json:"config_error,omitempty"`
	Notice      string    `json:"notice,omitempty"`
	NoticeError bool      `json:"notice_error,omitempty"`
	Undo        string    `json:"undo,omitempty"`
	Unread      int       `json:"unread"`
	Sections    []Section `json:"sections"`
}

const (
	KindOffline = "offline"
	KindError   = "error"
	KindPaused  = "paused"
	KindUnread  = "unread"
	KindIdle    = "idle"
)

func (s Snapshot) Kind() string {
	switch {
	case s.Offline:
		return KindOffline
	case s.Error != "" || s.ConfigError != "":
		return KindError
	case s.Paused:
		return KindPaused
	case s.Unread > 0:
		return KindUnread
	default:
		return KindIdle
	}
}

func OfflineSnapshot() Snapshot {
	return Snapshot{Status: OfflineStatus, Offline: true}
}

func SocketPath() string {
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(dir, "awac.sock")
	}
	return filepath.Join(os.TempDir(), "awac-"+strconv.Itoa(os.Getuid())+".sock")
}

func Truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func (it Item) Ref() string {
	if it.Number > 0 {
		return fmt.Sprintf("%s#%d", it.Repo, it.Number)
	}
	return it.Repo
}

func (it Item) ShortRef() string {
	_, name, ok := strings.Cut(it.Repo, "/")
	if !ok {
		name = it.Repo
	}
	if it.Number > 0 {
		return fmt.Sprintf("%s#%d", name, it.Number)
	}
	return name
}

func (it Item) Pinnable() bool {
	return it.Number > 0
}

func (it Item) Tags() string {
	var tags []string
	if it.Pinned {
		tags = append(tags, "★")
	}
	switch it.State {
	case "MERGED":
		tags = append(tags, "[merged]")
	case "CLOSED":
		tags = append(tags, "[closed]")
	}
	if it.Draft {
		tags = append(tags, "[draft]")
	}
	if it.Reason != "" {
		tags = append(tags, "["+it.Reason+"]")
	}
	if len(tags) == 0 {
		return ""
	}
	return strings.Join(tags, " ") + " "
}

func (it Item) Label(n int) string {
	label := Truncate(it.Tags()+it.ShortRef()+" "+it.Title, n)
	if it.Unread {
		return "● " + label + " — " + strings.Join(it.Changes, ", ")
	}
	return "    " + label
}

func (it Item) Tooltip() string {
	parts := []string{it.Ref(), it.Title}
	if it.Author != "" {
		parts = append(parts, "by "+it.Author)
	}
	if !it.UpdatedAt.IsZero() {
		parts = append(parts, "updated "+Ago(it.UpdatedAt))
	}
	if it.Note != "" {
		parts = append(parts, "note: "+it.Note)
	}
	return strings.Join(parts, " · ")
}

func (s Section) MoreLabel() string {
	return fmt.Sprintf("Showing latest %d of %d — view all on GitHub…", s.Open, s.Total)
}

func Ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

func In(t time.Time) string {
	d := time.Until(t)
	switch {
	case d < 30*time.Second:
		return "in <1m"
	case d < time.Hour:
		return fmt.Sprintf("in %dm", int(d.Minutes()+0.5))
	default:
		return fmt.Sprintf("in %dh", int(d.Hours()+0.5))
	}
}

func Clock(t time.Time) string {
	t = t.Local()
	now := time.Now()
	if y, m, d := t.Date(); y == now.Year() && m == now.Month() && d == now.Day() {
		return t.Format("15:04")
	}
	return t.Format("Mon 15:04")
}

func (s Snapshot) ScanLabel() string {
	if s.Scanning {
		return "Scanning…"
	}
	var parts []string
	if !s.LastScan.IsZero() {
		parts = append(parts, "last "+Ago(s.LastScan))
	}
	if !s.NextScan.IsZero() && !s.Paused {
		parts = append(parts, "next "+In(s.NextScan))
	}
	if len(parts) == 0 {
		return "Scan now"
	}
	return "Scan now (" + strings.Join(parts, " · ") + ")"
}

func (s Snapshot) Line() string {
	if s.Notice != "" {
		return s.Notice
	}
	return s.Status
}

func PauseFor(choice string) time.Time {
	now := time.Now()
	switch choice {
	case "1h":
		return now.Add(time.Hour)
	case "tomorrow":
		y, m, d := now.AddDate(0, 0, 1).Date()
		return time.Date(y, m, d, 9, 0, 0, 0, now.Location())
	}
	return time.Time{}
}
