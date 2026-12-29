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
	"github.com/luminyra/trans"
)

const (
	maxTicketBytes = 16 << 10
	// A snapshot can include 100 peers and up to 4096 media pipes.
	// Each subscription may repeat a JSON-escaped 128-byte publisher ID.
	maxSnapshotBytes = 4 << 20
)

type Client struct {
	base, key string
	http      *http.Client
	resolve func(context.Context, string) (string, error)
}

func New(base, key string) (*Client, error) {
	u, e := url.Parse(base)
	if e != nil || u.Hostname() == "" || u.ForceQuery || strings.Contains(base, "#") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") || len(key) < 32 {
		return nil, errors.New("private RTC URL and >=32 byte control key required")
	}
	return &Client{base: strings.TrimRight(base, "/"), key: key, http: &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (c *Client) call(ctx context.Context, id, path string, in, out any) error {
	base := c.base
	if c.resolve != nil {
		var err error
		base, err = c.resolve(ctx, id)
		if err != nil {
			return err
		}
	}
	b, e := json.Marshal(in)
	if e != nil {
		return e
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(b))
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
	if out == nil {
		return nil
	}
	body := trans.JSONBody{MaxBytes: maxTicketBytes}
	if path == "/v1/snapshot" {
		body.MaxBytes = maxSnapshotBytes
	}
	return body.Decode(resp.Body, out)
}
func (c *Client) Issue(ctx context.Context, j media.Join) (media.Ticket, error) {
	path, protocol, signal := "/v1/issue", media.NativeV1Protocol, "/rtc/v1"
	if j.Policy != "" {
		// A dedicated endpoint prevents older v1 nodes from interpreting a
		// managed host grant as an invitation ticket with different rights.
		if (j.Policy != media.PolicyAudio && j.Policy != media.PolicyVideo) || (j.Role != "member" && j.Role != "host") || j.Generation <= 0 {
			return media.Ticket{}, media.ErrUnavailable
		}
		path, protocol, signal = "/v2/issue", media.NativeV2Protocol, "/rtc/v2"
	} else if (j.Role != "host" && j.Role != "guest") || j.Generation != 0 {
		return media.Ticket{}, media.ErrUnavailable
	}
	var out *media.Ticket
	if err := c.call(ctx, j.SessionID, path, j, &out); err != nil {
		return media.Ticket{}, errors.Join(media.ErrUnavailable, err)
	}
	if out == nil {
		return media.Ticket{}, media.ErrUnavailable
	}
	u, err := url.Parse(out.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "ws" && u.Scheme != "wss") || u.EscapedPath() != signal ||
		out.Protocol != protocol || out.Role != j.Role || out.Token == "" || !out.ExpiresAt.After(time.Now()) {
		return media.Ticket{}, media.ErrUnavailable
	}
	return *out, nil
}

type Target struct {
	SessionID, Identity string
	Muted               bool
}

func (c *Client) Snapshot(ctx context.Context, id string) (media.Snapshot, error) {
	var out *media.Snapshot
	if err := c.call(ctx, id, "/v1/snapshot", Target{SessionID: id}, &out); err != nil {
		return media.Snapshot{}, err
	}
	if out == nil {
		return media.Snapshot{}, media.ErrUnavailable
	}
	return *out, nil
}
func (c *Client) Close(ctx context.Context, id string) error {
	return c.call(ctx, id, "/v1/close", Target{SessionID: id}, nil)
}
func (c *Client) Remove(ctx context.Context, id, identity string) (time.Duration, error) {
	return 0, c.call(ctx, id, "/v1/remove", Target{SessionID: id, Identity: identity}, nil)
}

func (c *Client) RemoveMember(ctx context.Context, id, identity string) (time.Duration, error) {
	// The native node discards both the unused ticket and the current peer.
	return c.Remove(ctx, id, identity)
}

func (c *Client) MuteMicrophone(ctx context.Context, id, identity string) error {
	return c.call(ctx, id, "/v1/mute-microphone", Target{SessionID: id, Identity: identity}, nil)
}

func (c *Client) SetGuestMuted(ctx context.Context, id, identity string, muted bool) (time.Duration, error) {
	return 0, c.call(ctx, id, "/v1/mute", Target{SessionID: id, Identity: identity, Muted: muted}, nil)
}
