package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
)

// EndSessionCmd terminates a meeting session and, for managed rooms, closes the
// underlying media room in a second phase after committing the end state.
type EndSessionCmd struct {
	AppID     string
	SessionID string
}

// Validate checks the session identifier.
func (c EndSessionCmd) Validate() error {
	if !meeting.ValidUUID(c.SessionID) {
		return meeting.ErrNotFound
	}
	return nil
}

// EndSessionResult confirms that the session has ended.
type EndSessionResult struct {
	Ended bool `json:"ended"`
}

type endSessionHandler struct{ c *Commands }

func (h endSessionHandler) Handle(ctx context.Context, in EndSessionCmd) (EndSessionResult, error) {
	sid, err := meeting.ParseUUID(in.SessionID)
	if err != nil {
		return EndSessionResult{}, meeting.ErrNotFound
	}
	var managed bool
	err = h.c.withSession(ctx, in.AppID, sid, func(ctx context.Context, ss meeting.Session) error {
		managed = ss.IsManaged()
		return h.c.Store.MarkSessionEnded(ctx, ss.ID)
	})
	if err != nil {
		return EndSessionResult{}, err
	}
	if managed {
		err = h.c.withSession(ctx, in.AppID, sid, func(ctx context.Context, ss meeting.Session) error {
			cleaned, err := h.c.Store.IsSessionCleaned(ctx, ss.ID)
			if err != nil || cleaned {
				return err
			}
			if h.c.Media == nil || h.c.Media.Close(ctx, ss.ID) != nil {
				return meeting.ErrMediaUnavailable
			}
			return h.c.Store.MarkSessionCleaned(ctx, ss.ID)
		})
		if err != nil {
			return EndSessionResult{}, err
		}
	}
	return EndSessionResult{Ended: true}, nil
}

// EndSession runs the EndSession command.
func (c *Commands) EndSession(ctx context.Context, appID, sessionID string) (EndSessionResult, error) {
	return c.init().endSession.Handle(ctx, EndSessionCmd{AppID: appID, SessionID: sessionID})
}
