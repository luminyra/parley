package parley

import (
	"context"
	"errors"
	"strings"
	"time"

	v1 "github.com/luminyra/parley/api/gen/go/parley/v1"
	"github.com/luminyra/trans/rpc"
	"google.golang.org/grpc"
)

// ClientConfig configures a connection for a single application.
type ClientConfig struct {
	Address  string `toml:"address" json:"address" env:"ADDRESS" required:"true" usage:"Parley gRPC address or disc:///parley"`
	Key      string `toml:"key" json:"key" env:"KEY" secret:"true" required:"true" usage:"Parley application backend key"`
	Insecure bool   `toml:"insecure" json:"insecure" env:"INSECURE" usage:"use plaintext only on a trusted private network"`
}

// Client is safe for concurrent use. Backend exposes the complete typed service.
type Client struct {
	conn    *grpc.ClientConn
	Backend v1.BackendServiceClient
}

// Dial connects lazily, using TLS by default, preserving server gRPC statuses.
func Dial(cfg ClientConfig, opts ...grpc.DialOption) (*Client, error) {
	return Connect(cfg, rpc.ClientOptions{DialOptions: opts, TrustStatus: true})
}

// Connect accepts the platform's discovery, TLS and observability options.
func Connect(cfg ClientConfig, opts rpc.ClientOptions) (*Client, error) {
	if strings.TrimSpace(cfg.Address) == "" {
		return nil, errors.New("parley: Address is required")
	}
	if !strings.HasPrefix(cfg.Key, "parley_sk_") || len(cfg.Key) != len("parley_sk_")+43 {
		return nil, errors.New("parley: a valid parley_sk_ application key is required")
	}
	conn, e := rpc.DialTLS(cfg.Address, cfg.Insecure, opts)
	if e != nil {
		return nil, e
	}
	return &Client{conn: conn, Backend: v1.NewBackendServiceClient(rpc.WithKey(conn, cfg.Key))}, nil
}

// Close releases the connection.
func (c *Client) Close() error { return c.conn.Close() }

// CreateMeeting is idempotent for the same app, request ID and input.
func (c *Client) CreateMeeting(ctx context.Context, req *v1.CreateMeetingRequest) (*v1.Session, error) {
	return c.Backend.CreateMeeting(ctx, req)
}

// HostTicket issues a sensitive media ticket; verify the end user is the host before calling.
func (c *Client) HostTicket(ctx context.Context, session string) (*v1.Ticket, error) {
	return c.Backend.IssueHostTicket(ctx, &v1.SessionRequest{SessionId: session})
}

// Invite creates a new single-use guest invitation; do not blindly retry on a lost response.
func (c *Client) Invite(ctx context.Context, session string) (*v1.Invitation, error) {
	return c.Backend.CreateInvitation(ctx, &v1.SessionRequest{SessionId: session})
}

// Guests lists the current guest roster, including pending media changes.
func (c *Client) Guests(ctx context.Context, session string) ([]*v1.Guest, error) {
	r, e := c.Backend.ListGuests(ctx, &v1.SessionRequest{SessionId: session})
	return r.GetGuests(), e
}

// ControlGuest applies a single moderation decision. Media changes may complete asynchronously.
func (c *Client) ControlGuest(ctx context.Context, session, id string, action v1.GuestAction) (*v1.GuestControl, error) {
	return c.Backend.ControlGuest(ctx, &v1.ControlGuestRequest{SessionId: session, GuestId: id, Action: action})
}

// MuteAll sets the session-wide microphone policy independently of individual bans.
func (c *Client) MuteAll(ctx context.Context, session string, muted bool) error {
	_, e := c.Backend.SetMicrophonePolicy(ctx, &v1.SetMicrophonePolicyRequest{SessionId: session, Muted: &muted})
	return e
}

// End stops admission immediately; physical room cleanup is asynchronous.
func (c *Client) End(ctx context.Context, session string) error {
	_, e := c.Backend.EndSession(ctx, &v1.SessionRequest{SessionId: session})
	return e
}

// Usage returns observed (not billable) totals for the UTC day containing when.
func (c *Client) Usage(ctx context.Context, when time.Time) (*v1.DailyUsage, error) {
	return c.Backend.GetUsage(ctx, &v1.GetUsageRequest{Day: when.UTC().Format(time.DateOnly)})
}
