package github

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
)

const searchHead = `query($q: String!, $first: Int!) {
  viewer { login }
  rateLimit { remaining resetAt }
  search(query: $q, type: ISSUE, first: $first) { issueCount nodes { ...item } }
}
`

type searchResponse[T any] struct {
	Data *struct {
		Viewer    login `json:"viewer"`
		RateLimit struct {
			Remaining int       `json:"remaining"`
			ResetAt   time.Time `json:"resetAt"`
		} `json:"rateLimit"`
		Search struct {
			IssueCount int `json:"issueCount"`
			Nodes      []T `json:"nodes"`
		} `json:"search"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

type GraphQLError struct {
	Messages  []string
	Transient bool
}

func (e *GraphQLError) Error() string {
	return "graphql: " + strings.Join(e.Messages, "; ")
}

type searchPage[T any] struct {
	viewer    string
	remaining int
	reset     time.Time
	total     int
	nodes     []T
}

func (p *searchPage[T]) capped() bool {
	return p.total > len(p.nodes)
}

type rate struct {
	viewer    string
	remaining int
	reset     time.Time
}

func search[T any](ctx context.Context, c *Client, fragment, q string) (*searchPage[T], error) {
	body, err := json.Marshal(map[string]any{
		"query":     searchHead + fragment,
		"variables": map[string]any{"q": q, "first": pageSize},
	})
	if err != nil {
		return nil, err
	}
	req, err := c.newRequest(ctx, http.MethodPost, graphqlURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, apiError(resp)
	}
	var out searchResponse[T]
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	if len(out.Errors) > 0 {
		gqlErr := &GraphQLError{}
		for _, e := range out.Errors {
			gqlErr.Messages = append(gqlErr.Messages, e.Message)
			m := strings.ToLower(e.Message)
			if strings.Contains(m, "timeout") || strings.Contains(m, "timed out") || strings.Contains(m, "something went wrong") {
				gqlErr.Transient = true
			}
		}
		return nil, gqlErr
	}
	if out.Data == nil {
		return nil, &GraphQLError{Messages: []string{"empty response"}, Transient: true}
	}
	return &searchPage[T]{
		viewer:    out.Data.Viewer.Login,
		remaining: out.Data.RateLimit.Remaining,
		reset:     out.Data.RateLimit.ResetAt,
		total:     out.Data.Search.IssueCount,
		nodes:     out.Data.Search.Nodes,
	}, nil
}

func searchAll[T any](ctx context.Context, c *Client, fragment string, queries []string) ([]*searchPage[T], []error, rate) {
	pages := make([]*searchPage[T], len(queries))
	errs := make([]error, len(queries))
	var wg sync.WaitGroup
	for i, q := range queries {
		if q == "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			pages[i], errs[i] = search[T](ctx, c, fragment, q)
		}()
	}
	wg.Wait()

	r := rate{remaining: -1}
	for _, pg := range pages {
		if pg == nil {
			continue
		}
		if r.viewer == "" {
			r.viewer = pg.viewer
		}
		if r.remaining < 0 || pg.remaining < r.remaining {
			r.remaining, r.reset = pg.remaining, pg.reset
		}
	}
	return pages, errs, r
}
