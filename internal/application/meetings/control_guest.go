package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
)

// ControlGuestCmd applies an admission or moderation action to a guest.
type ControlGuestCmd struct {
	AppID     string
	SessionID string
	GuestID   string
	Action    meeting.GuestAction
}

// Validate checks the session identifier.
func (c ControlGuestCmd) Validate() error {
	if !meeting.ValidUUID(c.SessionID) {
		return meeting.ErrNotFound
	}
	return nil
}

type controlGuestHandler struct{ c *Commands }

func (h controlGuestHandler) Handle(ctx context.Context, in ControlGuestCmd) (meeting.GuestControl, error) {
	sid, err := meeting.ParseUUID(in.SessionID)
	if err != nil {
		return meeting.GuestControl{}, meeting.ErrNotFound
	}
	var ctrl meeting.GuestControl
	err = h.c.withSession(ctx, in.AppID, sid, func(ctx context.Context, ss meeting.Session) error {
		if err := ss.EnsureOpenInvitation(); err != nil {
			return err
		}
		gid, err := meeting.ParseUUID(in.GuestID)
		if err != nil {
			return meeting.ErrNotFound
		}
		switch in.Action {
		case meeting.GuestActionRemove, meeting.GuestActionMute, meeting.GuestActionUnmute:
			g, err := h.c.Store.GuestByID(ctx, ss.ID, gid)
			if err != nil {
				return err
			}
			res, err := g.Moderate(in.Action)
			if err != nil {
				return err
			}
			if err := h.c.Store.UpdateGuestModeration(ctx, g.ID, g.State, g.Muted, g.Pending); err != nil {
				return err
			}
			ctrl = res
			return nil
		case meeting.GuestActionAdmit, meeting.GuestActionDeny:
			g, err := h.c.Store.GuestByID(ctx, ss.ID, gid)
			if err != nil {
				return err
			}
			occupied := 0
			if in.Action == meeting.GuestActionAdmit && g.State != meeting.GuestAdmitted && g.State == meeting.GuestWaiting {
				occupied, err = h.c.Store.CountOccupiedGuestSeats(ctx, ss.ID)
				if err != nil {
					return err
				}
			}
			changed, res, err := g.DecideAdmission(in.Action, ss, occupied)
			if err != nil {
				return err
			}
			if changed {
				if err := h.c.Store.UpdateGuestAdmission(ctx, g.ID, g.State); err != nil {
					return err
				}
			}
			ctrl = res
			return nil
		default:
			return meeting.ErrNotFound
		}
	})
	return ctrl, err
}

// ControlGuest runs the ControlGuest command.
func (c *Commands) ControlGuest(ctx context.Context, cmd ControlGuestCmd) (meeting.GuestControl, error) {
	return c.init().controlGuest.Handle(ctx, cmd)
}
