package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	apiURL     = "https://api.github.com"
	graphqlURL = "https://api.github.com/graphql"
)

type Client struct {
	http  *http.Client
	token string

	mu               sync.Mutex
	notifModified    string
	notifCache       []Notification
	notifMinInterval time.Duration
	issueCache       map[string]cachedIssue
}

var ErrNoToken = errors.New("no GitHub token")

func Token() (string, error) {
	for _, env := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		if t := strings.TrimSpace(os.Getenv(env)); t != "" {
			return t, nil
		}
	}
	out, err := exec.Command("gh", "auth", "token").Output()
	if err != nil {
		return "", fmt.Errorf("%w: no GITHUB_TOKEN set and `gh auth token` failed: %v", ErrNoToken, err)
	}
	t := strings.TrimSpace(string(out))
	if t == "" {
		return "", fmt.Errorf("%w: `gh auth token` returned an empty token", ErrNoToken)
	}
	return t, nil
}

func New(token string) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.HTTP2 = &http.HTTP2Config{
		SendPingTimeout: 10 * time.Second,
		PingTimeout:     5 * time.Second,
	}
	return &Client{
		http:  &http.Client{Timeout: 30 * time.Second, Transport: transport},
		token: token,
	}
}

func (c *Client) SetToken(token string) {
	c.mu.Lock()
	c.token = token
	c.mu.Unlock()
}

func (c *Client) HasToken() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token != ""
}

func (c *Client) MinPollInterval() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.notifMinInterval
}

func (c *Client) ForceFullNotificationRefresh() {
	c.mu.Lock()
	c.notifModified = ""
	c.mu.Unlock()
}

func (c *Client) newRequest(ctx context.Context, method, url string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	token := c.token
	c.mu.Unlock()
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "awac")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

type APIError struct {
	Status     int
	Message    string
	RateLimit  bool
	RetryAfter time.Time
}

func (e *APIError) Error() string {
	if e.RateLimit {
		return fmt.Sprintf("rate limited until %s", e.RetryAfter.Local().Format("15:04"))
	}
	return fmt.Sprintf("github: %d %s", e.Status, e.Message)
}

func apiError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	var parsed struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &parsed)
	e := &APIError{Status: resp.StatusCode, Message: parsed.Message}
	if e.Message == "" {
		e.Message = http.StatusText(resp.StatusCode)
	}
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		if resp.Header.Get("X-RateLimit-Remaining") == "0" {
			e.RateLimit = true
			var reset int64
			fmt.Sscan(resp.Header.Get("X-RateLimit-Reset"), &reset)
			e.RetryAfter = time.Unix(reset, 0)
		} else if ra := resp.Header.Get("Retry-After"); ra != "" {
			var secs int
			fmt.Sscan(ra, &secs)
			e.RateLimit = true
			e.RetryAfter = time.Now().Add(time.Duration(secs) * time.Second)
		}
	}
	return e
}
