package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
)

// CreateInvitationCmd mints a single-use guest invitation for an open invitation session.
type CreateInvitationCmd struct {
	AppID     string
	SessionID string
}

// Validate checks the session identifier.
func (c CreateInvitationCmd) Validate() error {
	if !meeting.ValidUUID(c.SessionID) {
		return meeting.ErrNotFound
	}
	return nil
}

type createInvitationHandler struct{ c *Commands }

func (h createInvitationHandler) Handle(ctx context.Context, in CreateInvitationCmd) (meeting.Invitation, error) {
	sid, err := meeting.ParseUUID(in.SessionID)
	if err != nil {
		return meeting.Invitation{}, meeting.ErrNotFound
	}
	var inv meeting.Invitation
	err = h.c.withSession(ctx, in.AppID, sid, func(ctx context.Context, ss meeting.Session) error {
		if err := ss.EnsureOpenInvitation(); err != nil {
			return err
		}
		count, err := h.c.Store.CountSessionGuests(ctx, ss.ID)
		if err != nil {
			return err
		}
		app, err := h.c.Store.AppSettings(ctx, in.AppID)
		if err != nil {
			return err
		}
		if err := ss.CanInvite(count, app); err != nil {
			return err
		}
		secret := meeting.NewSecret(meeting.InvitationPrefix)
		gid, exp, err := h.c.Store.InsertGuestInvitation(ctx, ss.ID, meeting.HashSecret(secret))
		if err != nil {
			return err
		}
		inv = meeting.Invitation{GuestID: gid, Secret: secret, ExpiresAt: exp}
		return nil
	})
	return inv, err
}

// CreateInvitation runs the CreateInvitation command.
func (c *Commands) CreateInvitation(ctx context.Context, appID, sessionID string) (meeting.Invitation, error) {
	return c.init().createInvitation.Handle(ctx, CreateInvitationCmd{AppID: appID, SessionID: sessionID})
}
