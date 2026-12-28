package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
)

// GuestLeaveCmd transitions an admitted guest to releasing so their seat is freed.
type GuestLeaveCmd struct {
	Credential string
}

type guestLeaveHandler struct{ c *Commands }

func (h guestLeaveHandler) Handle(ctx context.Context, in GuestLeaveCmd) (meeting.GuestControl, error) {
	appID, sid, gid, err := h.c.Store.FindGuestSessionByCredential(ctx, meeting.HashSecret(in.Credential))
	if err != nil {
		return meeting.GuestControl{}, err
	}
	var ctrl meeting.GuestControl
	err = h.c.withSession(ctx, appID, sid, func(ctx context.Context, ss meeting.Session) error {
		if ss.Closed {
			return meeting.ErrSessionEnded
		}
		g, err := h.c.Store.GuestByID(ctx, ss.ID, gid)
		if err != nil {
			return err
		}
		res, err := g.Moderate(meeting.GuestActionLeave)
		if err != nil {
			return err
		}
		if err := h.c.Store.UpdateGuestModeration(ctx, g.ID, g.State, g.Muted, g.Pending); err != nil {
			return err
		}
		ctrl = res
		return nil
	})
	return ctrl, err
}

// GuestLeave runs the GuestLeave command.
func (c *Commands) GuestLeave(ctx context.Context, credential string) (meeting.GuestControl, error) {
	return c.init().guestLeave.Handle(ctx, GuestLeaveCmd{Credential: credential})
}
