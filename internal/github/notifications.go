package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

var mentionReasons = map[string]bool{
	"mention":      true,
	"team_mention": true,
	"comment":      true,
}

type Notification struct {
	ID        string
	Reason    string
	Type      string
	Title     string
	Repo      string
	URL       string
	UpdatedAt time.Time
}

type apiNotification struct {
	ID        string    `json:"id"`
	Reason    string    `json:"reason"`
	Unread    bool      `json:"unread"`
	UpdatedAt time.Time `json:"updated_at"`
	Subject   struct {
		Title            string `json:"title"`
		URL              string `json:"url"`
		LatestCommentURL string `json:"latest_comment_url"`
		Type             string `json:"type"`
	} `json:"subject"`
	Repository struct {
		FullName string `json:"full_name"`
		HTMLURL  string `json:"html_url"`
	} `json:"repository"`
}

func htmlURL(n apiNotification) string {
	u := n.Subject.URL
	if u == "" || !strings.HasPrefix(u, apiURL+"/repos/") {
		return n.Repository.HTMLURL
	}
	u = "https://github.com/" + strings.TrimPrefix(u, apiURL+"/repos/")
	u = strings.Replace(u, "/pulls/", "/pull/", 1)
	u = strings.Replace(u, "/commits/", "/commit/", 1)
	c := n.Subject.LatestCommentURL
	if i := strings.LastIndex(c, "/"); i >= 0 && c != n.Subject.URL {
		id := c[i+1:]
		switch {
		case strings.Contains(c, "/issues/comments/"):
			u += "#issuecomment-" + id
		case strings.Contains(c, "/pulls/comments/"):
			u += "#discussion_r" + id
		}
	}
	return u
}

func (c *Client) Notifications(ctx context.Context) ([]Notification, error) {
	c.mu.Lock()
	modified := c.notifModified
	c.mu.Unlock()

	req, err := c.newRequest(ctx, http.MethodGet, apiURL+"/notifications?participating=true&per_page=50", nil)
	if err != nil {
		return nil, err
	}
	if modified != "" {
		req.Header.Set("If-Modified-Since", modified)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	c.mu.Lock()
	defer c.mu.Unlock()
	if secs, err := strconv.Atoi(resp.Header.Get("X-Poll-Interval")); err == nil && secs > 0 {
		c.notifMinInterval = time.Duration(secs) * time.Second
	}
	switch resp.StatusCode {
	case http.StatusNotModified:
		return append([]Notification(nil), c.notifCache...), nil
	case http.StatusOK:
	default:
		return nil, apiError(resp)
	}

	var raw []apiNotification
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}
	out := make([]Notification, 0, len(raw))
	for _, n := range raw {
		if !n.Unread || !mentionReasons[n.Reason] {
			continue
		}
		out = append(out, Notification{
			ID:        n.ID,
			Reason:    n.Reason,
			Type:      n.Subject.Type,
			Title:     n.Subject.Title,
			Repo:      n.Repository.FullName,
			URL:       htmlURL(n),
			UpdatedAt: n.UpdatedAt,
		})
	}
	c.notifModified = resp.Header.Get("Last-Modified")
	c.notifCache = out
	return append([]Notification(nil), out...), nil
}

func (c *Client) MarkThreadRead(ctx context.Context, id string) error {
	req, err := c.newRequest(ctx, http.MethodPatch, apiURL+"/notifications/threads/"+id, nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusResetContent && resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return fmt.Errorf("mark thread %s read: %w", id, apiError(resp))
	}
	c.mu.Lock()
	for i, n := range c.notifCache {
		if n.ID == id {
			c.notifCache = append(c.notifCache[:i:i], c.notifCache[i+1:]...)
			break
		}
	}
	c.mu.Unlock()
	return nil
}
