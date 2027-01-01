package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
)

// CreateMeetingCmd creates a meeting session idempotently per (AppID, RequestID).
type CreateMeetingCmd struct {
	AppID     string
	RequestID string
	OwnerID   string
	Title     string
	Capacity  int
	MediaKind meeting.MediaKind
}

// Validate checks static creation inputs.
func (c CreateMeetingCmd) Validate() error {
	if !c.MediaKind.Valid() {
		return meeting.ErrInvalidArgument
	}
	return nil
}

type createMeetingHandler struct{ c *Commands }

func (h createMeetingHandler) Handle(ctx context.Context, in CreateMeetingCmd) (meeting.Session, error) {
	spec, err := meeting.CreateSessionSpec{
		RequestID: in.RequestID,
		OwnerID:   in.OwnerID,
		Title:     in.Title,
		Capacity:  in.Capacity,
		MediaKind: in.MediaKind,
	}.NormalizeAndValidate(h.c.MaxCapacity)
	if err != nil {
		return meeting.Session{}, err
	}
	if spec.MediaKind.IsManaged() && h.c.Media == nil {
		return meeting.Session{}, meeting.ErrMediaUnavailable
	}
	var out meeting.Session
	err = h.c.Store.Tx(ctx, func(ctx context.Context) error {
		app, err := h.c.Store.LockApp(ctx, in.AppID)
		if err != nil {
			return err
		}
		existing, found, err := h.c.Store.FindSessionByRequest(ctx, in.AppID, spec.RequestID)
		if err != nil {
			return err
		}
		if found {
			if !existing.MatchesCreateSpec(spec) {
				return meeting.ErrConflict
			}
			out = existing
			return nil
		}
		// Only new rooms: one that exists keeps its capacity when the limit is
		// lowered, and a retry still finds it.
		spec, err := spec.Within(app.AppSettings)
		if err != nil {
			return err
		}
		openCount, err := h.c.Store.CountOpenSessions(ctx, in.AppID)
		if err != nil {
			return err
		}
		if openCount >= app.MaxOpen {
			return meeting.ErrQuotaExceeded
		}
		node, err := h.c.Store.PlaceRoom(ctx, h.c.nodes(), spec.Capacity, nil)
		if err != nil {
			return err
		}
		out, err = h.c.Store.InsertSession(ctx, in.AppID, spec, node)
		return err
	})
	return out, err
}

// CreateMeeting runs the CreateMeeting command.
func (c *Commands) CreateMeeting(ctx context.Context, cmd CreateMeetingCmd) (meeting.Session, error) {
	return c.init().createMeeting.Handle(ctx, cmd)
}
