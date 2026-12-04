package github

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

const issueFragment = `fragment item on Issue {
  id
  number
  title
  url
  state
  createdAt
  updatedAt
  closedAt
  repository { nameWithOwner }
  author { login }
  assignees(first: 20) { nodes { login } }
  labels(first: 30) { nodes { name } }
  comments(last: 1) { totalCount nodes { author { login } } }
  timelineItems(last: 1, itemTypes: [CLOSED_EVENT]) { nodes { ... on ClosedEvent { actor { login } } } }
}`

const (
	ReasonAssigned = "assigned"
	ReasonOpened   = "opened"
	ReasonInvolved = "involved"
)

type Label struct {
	Repo string
	Name string
}

type TrackedIssue struct {
	ID            string
	Repo          string
	Number        int
	Title         string
	URL           string
	Author        string
	State         string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	Assigned      bool
	Reason        string
	Label         string
	Comments      int
	LastCommentBy string
	ClosedBy      string
}

type IssueList struct {
	Viewer        string
	Issues        []TrackedIssue
	Err           error
	Total         int
	Capped        bool
	SearchURL     string
	RateRemaining int
	RateReset     time.Time
}

type gqlIssue struct {
	ID         string     `json:"id"`
	Number     int        `json:"number"`
	Title      string     `json:"title"`
	URL        string     `json:"url"`
	State      string     `json:"state"`
	CreatedAt  time.Time  `json:"createdAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
	ClosedAt   *time.Time `json:"closedAt"`
	Repository struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	Author    *login `json:"author"`
	Assignees struct {
		Nodes []login `json:"nodes"`
	} `json:"assignees"`
	Labels struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	Comments struct {
		TotalCount int `json:"totalCount"`
		Nodes      []struct {
			Author *login `json:"author"`
		} `json:"nodes"`
	} `json:"comments"`
	TimelineItems struct {
		Nodes []struct {
			Actor *login `json:"actor"`
		} `json:"nodes"`
	} `json:"timelineItems"`
}

func (g gqlIssue) labelled(watch []Label) string {
	for _, w := range watch {
		if !strings.EqualFold(w.Repo, g.Repository.NameWithOwner) {
			continue
		}
		for _, l := range g.Labels.Nodes {
			if strings.EqualFold(l.Name, w.Name) {
				return l.Name
			}
		}
	}
	return ""
}

func (g gqlIssue) toIssue(viewer string, watch []Label) TrackedIssue {
	is := TrackedIssue{
		ID:        g.ID,
		Repo:      g.Repository.NameWithOwner,
		Number:    g.Number,
		Title:     g.Title,
		URL:       g.URL,
		Author:    name(g.Author),
		State:     g.State,
		CreatedAt: g.CreatedAt,
		UpdatedAt: g.UpdatedAt,
		Assigned:  slices.ContainsFunc(g.Assignees.Nodes, func(l login) bool { return l.Login == viewer }),
		Comments:  g.Comments.TotalCount,
	}
	if n := g.Comments.Nodes; len(n) > 0 {
		is.LastCommentBy = name(n[len(n)-1].Author)
	}
	if n := g.TimelineItems.Nodes; len(n) > 0 {
		is.ClosedBy = name(n[len(n)-1].Actor)
	}
	is.Label = g.labelled(watch)
	switch {
	case is.Assigned:
		is.Reason = ReasonAssigned
	case is.Author == viewer:
		is.Reason = ReasonOpened
	case is.Label != "":
		is.Reason = is.Label
	default:
		is.Reason = ReasonInvolved
	}
	return is
}

func labelQuery(l Label) string {
	return fmt.Sprintf("is:issue is:open archived:false sort:updated-desc repo:%s label:%q", l.Repo, l.Name)
}

func (c *Client) TrackedIssues(ctx context.Context, watch []Label) *IssueList {
	since := time.Now().Add(-closedWindow)
	queries := []string{
		"is:issue is:open involves:@me archived:false sort:updated-desc",
		"is:issue is:open assignee:@me archived:false sort:updated-desc",
		"is:issue is:open author:@me archived:false sort:updated-desc",
		"is:issue is:closed involves:@me archived:false sort:updated-desc closed:>=" + since.UTC().Format("2006-01-02"),
	}
	const assigned, authored, closed = 1, 2, 3
	for _, l := range watch {
		queries = append(queries, labelQuery(l))
	}

	pages, errs, r := searchAll[gqlIssue](ctx, c, issueFragment, queries)
	out := &IssueList{
		Viewer:        r.viewer,
		RateRemaining: r.remaining,
		RateReset:     r.reset,
		SearchURL:     "https://github.com/issues?q=" + url.QueryEscape(queries[0]),
	}
	if err := errors.Join(errs...); err != nil {
		out.Err = err
		return out
	}
	seen := map[string]bool{}
	for i, pg := range pages {
		if i != assigned && i != authored && i != closed {
			out.Total += pg.total
		}
		out.Capped = out.Capped || (i != closed && pg.capped())
		for _, n := range pg.nodes {
			if n.ID == "" || seen[n.ID] || (i == closed && (n.ClosedAt == nil || !n.ClosedAt.After(since))) {
				continue
			}
			seen[n.ID] = true
			out.Issues = append(out.Issues, n.toIssue(r.viewer, watch))
		}
	}
	return out
}
