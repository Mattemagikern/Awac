package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type Ref struct {
	Repo   string
	Number int
}

func (r Ref) String() string {
	return fmt.Sprintf("%s#%d", r.Repo, r.Number)
}

func (r Ref) Key() string {
	return strings.ToLower(r.String())
}

func (r Ref) URL() string {
	return fmt.Sprintf("https://github.com/%s/issues/%d", r.Repo, r.Number)
}

func ParseRef(s string) (Ref, error) {
	s = strings.TrimSpace(s)
	bad := fmt.Errorf("%q is not a GitHub PR or issue (use a URL or owner/repo#123)", s)
	if repo, num, ok := strings.Cut(s, "#"); ok && !strings.Contains(repo, ":") {
		n, err := strconv.Atoi(num)
		if err != nil || n <= 0 || strings.Count(repo, "/") != 1 {
			return Ref{}, bad
		}
		return Ref{Repo: repo, Number: n}, nil
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || !strings.HasSuffix(u.Host, "github.com") {
		return Ref{}, bad
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 4 || (parts[2] != "pull" && parts[2] != "issues") {
		return Ref{}, bad
	}
	n, err := strconv.Atoi(parts[3])
	if err != nil || n <= 0 {
		return Ref{}, bad
	}
	return Ref{Repo: parts[0] + "/" + parts[1], Number: n}, nil
}

type cachedIssue struct {
	etag  string
	issue Issue
}

type Issue struct {
	Title     string
	URL       string
	State     string
	Kind      string
	Author    string
	Comments  int
	UpdatedAt time.Time
}

func (c *Client) Issue(ctx context.Context, r Ref) (Issue, error) {
	req, err := c.newRequest(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/issues/%d", apiURL, r.Repo, r.Number), nil)
	if err != nil {
		return Issue{}, err
	}
	c.mu.Lock()
	cached, ok := c.issueCache[r.Key()]
	c.mu.Unlock()
	if ok {
		req.Header.Set("If-None-Match", cached.etag)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return Issue{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && ok {
		return cached.issue, nil
	}
	if resp.StatusCode != http.StatusOK {
		return Issue{}, fmt.Errorf("%s: %w", r, apiError(resp))
	}
	var raw struct {
		Title     string    `json:"title"`
		HTMLURL   string    `json:"html_url"`
		State     string    `json:"state"`
		Comments  int       `json:"comments"`
		UpdatedAt time.Time `json:"updated_at"`
		User      struct {
			Login string `json:"login"`
		} `json:"user"`
		PullRequest *struct {
			MergedAt *time.Time `json:"merged_at"`
		} `json:"pull_request"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return Issue{}, err
	}
	is := Issue{
		Title:     raw.Title,
		URL:       raw.HTMLURL,
		State:     strings.ToUpper(raw.State),
		Kind:      "issue",
		Author:    raw.User.Login,
		Comments:  raw.Comments,
		UpdatedAt: raw.UpdatedAt,
	}
	if raw.PullRequest != nil {
		is.Kind = "pr"
		if raw.PullRequest.MergedAt != nil {
			is.State = "MERGED"
		}
	}
	if etag := resp.Header.Get("ETag"); etag != "" {
		c.mu.Lock()
		if c.issueCache == nil {
			c.issueCache = map[string]cachedIssue{}
		}
		c.issueCache[r.Key()] = cachedIssue{etag: etag, issue: is}
		c.mu.Unlock()
	}
	return is, nil
}
