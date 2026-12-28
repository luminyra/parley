package meeting

import (
	"context"
	"time"

	"github.com/luminyra/parley/internal/media"
)

// Media is the meeting service's media boundary. Methods take business session
// IDs. A successful control returns the minimum wait before issuing new tickets
// (zero if none); an error must not release a seat or acknowledge the control.
type Media interface {
	Issue(context.Context, media.Join) (media.Ticket, error)
	Snapshot(context.Context, string) (media.Snapshot, error)
	SetGuestMuted(ctx context.Context, sessionID, identity string, muted bool) (time.Duration, error)
	Remove(ctx context.Context, sessionID, identity string) (time.Duration, error)
	Close(ctx context.Context, sessionID string) error
}
