// Package native connects the meeting service to a private parley-rtc listener.
package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/luminyra/parley/internal/media"
)

type Client struct {
	base, key string
	http      *http.Client
}

func New(base, key string) (*Client, error) {
	u, e := url.Parse(base)
	if e != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") || len(key) < 32 {
		return nil, errors.New("private RTC URL and >=32 byte control key required")
	}
	return &Client{strings.TrimRight(base, "/"), key, &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (c *Client) call(ctx context.Context, path string, in, out any) error {
	b, e := json.Marshal(in)
	if e != nil {
		return e
	}
	req, e := http.NewRequestWithContext(ctx, "POST", c.base+"/v1/"+path, bytes.NewReader(b))
	if e != nil {
		return e
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	resp, e := c.http.Do(req)
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("RTC %s: HTTP %d", path, resp.StatusCode)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}
func (c *Client) Issue(ctx context.Context, j media.Join) (out media.Ticket, e error) {
	e = c.call(ctx, "issue", j, &out)
	if e != nil {
		e = errors.Join(media.ErrUnavailable, e)
	}
	return
}

type Target struct {
	SessionID, Identity string
	Muted               bool
}

func (c *Client) Snapshot(ctx context.Context, id string) (out media.Snapshot, e error) {
	e = c.call(ctx, "snapshot", Target{SessionID: id}, &out)
	return
}
func (c *Client) Close(ctx context.Context, id string) error {
	return c.call(ctx, "close", Target{SessionID: id}, nil)
}
func (c *Client) Remove(ctx context.Context, id, identity string) (time.Duration, error) {
	return 0, c.call(ctx, "remove", Target{SessionID: id, Identity: identity}, nil)
}
func (c *Client) SetGuestMuted(ctx context.Context, id, identity string, muted bool) (time.Duration, error) {
	return 0, c.call(ctx, "mute", Target{SessionID: id, Identity: identity, Muted: muted}, nil)
}
