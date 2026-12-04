package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

const baseURL = "http://awac"

type Client struct {
	http *http.Client
}

func NewClient(socket string) *Client {
	return &Client{http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
	}}}
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, baseURL+path, body)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		if msg = bytes.TrimSpace(msg); len(msg) > 0 {
			return errors.New(string(msg))
		}
		return fmt.Errorf("awac daemon: %s", resp.Status)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func (c *Client) Snapshot(ctx context.Context) (Snapshot, error) {
	var s Snapshot
	err := c.do(ctx, http.MethodGet, "/v1/snapshot", nil, &s)
	return s, err
}

type ReadRequest struct {
	Key string `json:"key"`
}

type ReadResponse struct {
	URL string `json:"url"`
}

func (c *Client) Read(ctx context.Context, key string) (string, error) {
	var out ReadResponse
	err := c.do(ctx, http.MethodPost, "/v1/read", ReadRequest{Key: key}, &out)
	return out.URL, err
}

type ReadSectionsRequest struct {
	Modes []string `json:"modes"`
}

func (c *Client) ReadSections(ctx context.Context, modes ...string) error {
	return c.do(ctx, http.MethodPost, "/v1/read-sections", ReadSectionsRequest{Modes: modes}, nil)
}

func (c *Client) Scan(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/v1/scan", nil, nil)
}

func (c *Client) TogglePause(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/v1/pause/toggle", nil, nil)
}

type PauseRequest struct {
	Until time.Time `json:"until,omitzero"`
}

func (c *Client) Pause(ctx context.Context, until time.Time) error {
	return c.do(ctx, http.MethodPost, "/v1/pause", PauseRequest{Until: until}, nil)
}

func (c *Client) Resume(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/v1/resume", nil, nil)
}

func (c *Client) Unread(ctx context.Context, key string) error {
	return c.do(ctx, http.MethodPost, "/v1/unread", ReadRequest{Key: key}, nil)
}

func (c *Client) Undo(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/v1/undo", nil, nil)
}

type PinRequest struct {
	Ref   string  `json:"ref"`
	Note  *string `json:"note,omitempty"`
	Delta int     `json:"delta,omitempty"`
}

func (c *Client) Pin(ctx context.Context, ref string, note *string) error {
	return c.do(ctx, http.MethodPost, "/v1/pin", PinRequest{Ref: ref, Note: note}, nil)
}

func (c *Client) Unpin(ctx context.Context, ref string) error {
	return c.do(ctx, http.MethodPost, "/v1/unpin", PinRequest{Ref: ref}, nil)
}

func (c *Client) MovePin(ctx context.Context, ref string, delta int) error {
	return c.do(ctx, http.MethodPost, "/v1/pin/move", PinRequest{Ref: ref, Delta: delta}, nil)
}

func (c *Client) TogglePin(ctx context.Context, it Item) error {
	if it.Pinned {
		return c.Unpin(ctx, it.Ref())
	}
	return c.Pin(ctx, it.Ref(), nil)
}

func (c *Client) ToggleRead(ctx context.Context, it Item) error {
	if it.Unread {
		_, err := c.Read(ctx, it.Key)
		return err
	}
	return c.Unread(ctx, it.Key)
}

func (c *Client) Subscribe(ctx context.Context, fn func(Snapshot)) {
	for ctx.Err() == nil {
		err := c.stream(ctx, fn)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			fn(OfflineSnapshot())
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}

func (c *Client) stream(ctx context.Context, fn func(Snapshot)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/v1/events", nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("awac daemon: %s", resp.Status)
	}
	dec := json.NewDecoder(resp.Body)
	for {
		var s Snapshot
		if err := dec.Decode(&s); err != nil {
			return err
		}
		fn(s)
	}
}
