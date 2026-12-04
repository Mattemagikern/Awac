package github

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"time"
)

const closedWindow = 24 * time.Hour

const pageSize = 25

const prFragment = `fragment item on PullRequest {
  id
  number
  title
  url
  isDraft
  state
  updatedAt
  closedAt
  reviewDecision
  repository { nameWithOwner }
  author { login }
  mergedBy { login }
  comments(last: 1) { totalCount nodes { author { login } } }
  reviews(last: 1) { totalCount nodes { author { login } } }
  commits(last: 1) { nodes { commit { oid author { user { login } } statusCheckRollup { state } } } }
}`

type PR struct {
	ID             string
	Repo           string
	Number         int
	Title          string
	URL            string
	Author         string
	Draft          bool
	State          string
	UpdatedAt      time.Time
	ReviewDecision string
	MergedBy       string
	HeadOID        string
	HeadAuthor     string
	CIState        string
	Comments       int
	LastCommentBy  string
	Reviews        int
	LastReviewBy   string
}

type List struct {
	PRs       []PR
	Err       error
	Total     int
	Capped    bool
	SearchURL string
}

type Want struct {
	Authored        bool
	Assigned        bool
	ReviewRequested bool
}

type Pulls struct {
	Viewer          string
	Authored        List
	Assigned        List
	ReviewRequested List
	RateRemaining   int
	RateReset       time.Time
}

type login struct {
	Login string `json:"login"`
}

type gqlPR struct {
	ID             string     `json:"id"`
	Number         int        `json:"number"`
	Title          string     `json:"title"`
	URL            string     `json:"url"`
	IsDraft        bool       `json:"isDraft"`
	State          string     `json:"state"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	ClosedAt       *time.Time `json:"closedAt"`
	ReviewDecision string     `json:"reviewDecision"`
	Repository     struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"repository"`
	Author   *login `json:"author"`
	MergedBy *login `json:"mergedBy"`
	Comments struct {
		TotalCount int `json:"totalCount"`
		Nodes      []struct {
			Author *login `json:"author"`
		} `json:"nodes"`
	} `json:"comments"`
	Reviews struct {
		TotalCount int `json:"totalCount"`
		Nodes      []struct {
			Author *login `json:"author"`
		} `json:"nodes"`
	} `json:"reviews"`
	Commits struct {
		Nodes []struct {
			Commit struct {
				Oid    string `json:"oid"`
				Author *struct {
					User *login `json:"user"`
				} `json:"author"`
				StatusCheckRollup *struct {
					State string `json:"state"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

func name(l *login) string {
	if l == nil {
		return ""
	}
	return l.Login
}

func (g gqlPR) toPR() PR {
	pr := PR{
		ID:             g.ID,
		Repo:           g.Repository.NameWithOwner,
		Number:         g.Number,
		Title:          g.Title,
		URL:            g.URL,
		Author:         name(g.Author),
		Draft:          g.IsDraft,
		State:          g.State,
		UpdatedAt:      g.UpdatedAt,
		ReviewDecision: g.ReviewDecision,
		MergedBy:       name(g.MergedBy),
		Comments:       g.Comments.TotalCount,
		Reviews:        g.Reviews.TotalCount,
	}
	if n := g.Comments.Nodes; len(n) > 0 {
		pr.LastCommentBy = name(n[len(n)-1].Author)
	}
	if n := g.Reviews.Nodes; len(n) > 0 {
		pr.LastReviewBy = name(n[len(n)-1].Author)
	}
	if n := g.Commits.Nodes; len(n) > 0 {
		c := n[len(n)-1].Commit
		pr.HeadOID = c.Oid
		if c.Author != nil {
			pr.HeadAuthor = name(c.Author.User)
		}
		if c.StatusCheckRollup != nil {
			pr.CIState = c.StatusCheckRollup.State
		}
	}
	return pr
}

func convert(nodes []gqlPR, keep func(gqlPR) bool) []PR {
	out := make([]PR, 0, len(nodes))
	for _, n := range nodes {
		if n.ID == "" || (keep != nil && !keep(n)) {
			continue
		}
		out = append(out, n.toPR())
	}
	return out
}

func (c *Client) PullRequests(ctx context.Context, want Want) *Pulls {
	since := time.Now().Add(-closedWindow)
	const (
		authoredOpen = iota
		authoredClosed
		assigned
		review
	)
	queries := make([]string, review+1)
	if want.Authored {
		queries[authoredOpen] = "is:pr is:open author:@me archived:false sort:updated-desc"
		queries[authoredClosed] = "is:pr is:closed author:@me archived:false sort:updated-desc closed:>=" + since.UTC().Format("2006-01-02")
	}
	if want.Assigned {
		queries[assigned] = "is:pr is:open assignee:@me archived:false sort:updated-desc"
	}
	if want.ReviewRequested {
		queries[review] = "is:pr is:open review-requested:@me archived:false sort:updated-desc"
	}

	pages, errs, r := searchAll[gqlPR](ctx, c, prFragment, queries)
	p := &Pulls{Viewer: r.viewer, RateRemaining: r.remaining, RateReset: r.reset}

	newList := func(i int, prs []PR) List {
		return List{
			PRs:       prs,
			Total:     pages[i].total,
			Capped:    pages[i].capped(),
			SearchURL: "https://github.com/pulls?q=" + url.QueryEscape(queries[i]),
		}
	}

	if want.Authored {
		if err := errors.Join(errs[authoredOpen], errs[authoredClosed]); err != nil {
			p.Authored.Err = err
		} else {
			p.Authored = newList(authoredOpen, append(convert(pages[authoredOpen].nodes, nil), convert(pages[authoredClosed].nodes, func(g gqlPR) bool {
				return g.ClosedAt != nil && g.ClosedAt.After(since)
			})...))
		}
	}
	if want.Assigned {
		if errs[assigned] != nil {
			p.Assigned.Err = errs[assigned]
		} else {
			p.Assigned = newList(assigned, convert(pages[assigned].nodes, nil))
		}
	}
	if want.ReviewRequested {
		if errs[review] != nil {
			p.ReviewRequested.Err = errs[review]
		} else {
			p.ReviewRequested = newList(review, convert(pages[review].nodes, nil))
		}
	}
	return p
}

func IsTransient(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return !apiErr.RateLimit && apiErr.Status >= 500
	}
	var gqlErr *GraphQLError
	if errors.As(err, &gqlErr) {
		return gqlErr.Transient
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF)
}
