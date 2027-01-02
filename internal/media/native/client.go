// Package native connects the meeting service to a private parley-rtc listener.
package native

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/resil"
	"github.com/luminyra/trans"
)

const (
	maxTicketBytes = 16 << 10
	// A snapshot can include 100 peers and up to 4096 media pipes.
	// Each subscription may repeat a JSON-escaped 128-byte publisher ID.
	maxSnapshotBytes = 4 << 20
)

// node is one configured parley-rtc process. Its breaker is shared by every
// caller, so a node that hangs costs a few timeouts instead of one per request.
type node struct {
	name, base, key string
	http            *http.Client
	breaker         *resil.Breaker
}

// Client reaches the nodes of a cluster, or the single default one.
type Client struct {
	nodes map[string]*node
}

// statusError is an answer from a node, as opposed to a failure to get one.
type statusError struct {
	path string
	code int
}

func (e *statusError) Error() string { return fmt.Sprintf("RTC %s: HTTP %d", e.path, e.code) }

func newNode(name, base, key string, allowPublicHTTP bool) (*node, error) {
	u, e := url.Parse(base)
	if e != nil || u.Hostname() == "" || u.ForceQuery || strings.Contains(base, "#") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") || len(key) < 32 {
		return nil, errors.New("private RTC URL and >=32 byte control key required")
	}
	if !allowPublicHTTP && publicHTTP(u) {
		return nil, errPublicHTTP
	}
	client := newHTTPClient(nil)
	if u.Scheme == "http" && !allowPublicHTTP {
		client.Transport = privateTransport()
	}
	breaker, err := resil.NewBreaker(resil.BreakerConfig{
		Cooldown: 5 * time.Second,
		IsFailure: func(err error) bool {
			answer, ok := errors.AsType[*statusError](err)
			return !ok || answer.code >= 500
		},
		OnStateChange: func(_, to resil.State) {
			switch to {
			case resil.Open:
				slog.Warn("RTC node failing, calls suspended", "node", name)
			case resil.Closed:
				slog.Info("RTC node answering again", "node", name)
			}
		},
	})
	if err != nil {
		return nil, err
	}
	return &node{name: name, base: strings.TrimRight(base, "/"), key: key, http: client, breaker: breaker}, nil
}

// New returns a client for a single node.
func New(base, key string) (*Client, error) {
	client, _, err := NewCluster(Config{AdminURL: base, Key: key})
	return client, err
}

// call reaches the node a room is assigned to, and never falls back to another.
func (c *Client) call(ctx context.Context, name, path string, in, out any) error {
	n := c.nodes[cmp.Or(name, defaultNode)]
	if n == nil {
		return media.ErrUnavailable
	}
	return n.breaker.Do(ctx, func(ctx context.Context) error { return c.send(ctx, n, path, in, out) })
}

// Ready implements meetings.NodeHealth. A suspended node is probed once its
// cooldown has passed.
func (c *Client) Ready(ctx context.Context, name string) error {
	n := c.nodes[name]
	if n == nil {
		return media.ErrUnavailable
	}
	if n.breaker.State() == resil.Closed {
		return nil
	}
	return n.breaker.Do(ctx, func(ctx context.Context) error { return c.probe(ctx, n) })
}

func (c *Client) send(ctx context.Context, n *node, path string, in, out any) error {
	b, e := json.Marshal(in)
	if e != nil {
		return e
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, n.base+path, bytes.NewReader(b))
	if e != nil {
		return e
	}
	req.Header.Set("Authorization", "Bearer "+n.key)
	req.Header.Set("Content-Type", "application/json")
	resp, e := n.http.Do(req)
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return &statusError{path, resp.StatusCode}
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
	if err := c.call(ctx, j.Node, path, j, &out); err != nil {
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

// Target is the body of every request about an existing room. Nodes ignore the
// fields they do not know: Generation, Epoch and Moved came after 0.3.0, Speech
// after 0.5.0.
type Target struct {
	SessionID, Identity string
	Muted               bool
	// Generation limits a removal to managed grants up to this one. Zero
	// removes any.
	Generation int64 `json:",omitempty"`
	// Epoch names the assignment the request is for. Zero skips the check.
	Epoch int64 `json:",omitempty"`
	// Moved closes a room without telling its participants that it is over.
	Moved bool `json:",omitempty"`
	// Speech is what /v1/speech asks for.
	Speech *media.Speech `json:",omitempty"`
}

func target(r media.Room) Target { return Target{SessionID: r.SessionID, Epoch: r.Epoch} }

func (c *Client) Snapshot(ctx context.Context, r media.Room) (media.Snapshot, error) {
	var out *media.Snapshot
	if err := c.call(ctx, r.Node, "/v1/snapshot", target(r), &out); err != nil {
		return media.Snapshot{}, err
	}
	if out == nil {
		return media.Snapshot{}, media.ErrUnavailable
	}
	return *out, nil
}

func (c *Client) Close(ctx context.Context, r media.Room) error {
	return c.call(ctx, r.Node, "/v1/close", target(r), nil)
}

func (c *Client) Leave(ctx context.Context, r media.Room) error {
	t := target(r)
	t.Moved = true
	return c.call(ctx, r.Node, "/v1/close", t, nil)
}

// Remove discards both the unused ticket and the current peer, so no ticket
// outlives it.
func (c *Client) Remove(ctx context.Context, r media.Room, identity string, generation int64) (time.Duration, error) {
	t := target(r)
	t.Identity, t.Generation = identity, generation
	return 0, c.call(ctx, r.Node, "/v1/remove", t, nil)
}

func (c *Client) Mute(ctx context.Context, r media.Room, identity string, muted bool) (time.Duration, error) {
	t, path := target(r), "/v1/mute"
	t.Identity, t.Muted = identity, muted
	if r.Managed {
		if !muted {
			return 0, media.ErrUnavailable
		}
		t.Muted, path = false, "/v1/mute-microphone"
	}
	return 0, c.call(ctx, r.Node, path, t, nil)
}

// Speech turns the delivery of what is said in a managed room on or off.
func (c *Client) Speech(ctx context.Context, r media.Room, want media.Speech) error {
	t := target(r)
	t.Speech = &want
	err := c.call(ctx, r.Node, "/v1/speech", t, nil)
	if answer, ok := errors.AsType[*statusError](err); ok && answer.code == http.StatusNotFound {
		return media.ErrSpeechUnsupported
	}
	return err
}

// Status asks the node itself, even while calls to it are suspended. A refusal is
// an answer too: nodes up to 0.3.0 do not know the request.
func (c *Client) Status(ctx context.Context, name string) (media.NodeStatus, error) {
	n := c.nodes[name]
	if n == nil {
		return media.NodeStatus{}, media.ErrUnavailable
	}
	var out media.NodeStatus
	err := c.send(ctx, n, "/v1/status", struct{}{}, &out)
	if answer, ok := errors.AsType[*statusError](err); ok && answer.code < 500 {
		return media.NodeStatus{}, nil
	}
	return out, err
}

// probe asks for a room that cannot exist, which every version answers.
func (c *Client) probe(ctx context.Context, n *node) error {
	return c.send(ctx, n, "/v1/snapshot", Target{SessionID: uuid.Nil.String()}, nil)
}
