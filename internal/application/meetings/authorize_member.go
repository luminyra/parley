package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
)

// AuthorizeMemberCmd verifies an active member generation and renews the managed session.
type AuthorizeMemberCmd struct {
	AppID      string
	SessionID  string
	UserID     string
	Generation int64
}

// Validate checks the session identifier.
func (c AuthorizeMemberCmd) Validate() error {
	if !meeting.ValidUUID(c.SessionID) {
		return meeting.ErrNotFound
	}
	return nil
}

// AuthorizeMemberResult confirms active member authorization.
type AuthorizeMemberResult struct {
	Authorized bool `json:"authorized"`
}

type authorizeMemberHandler struct{ c *Commands }

func (h authorizeMemberHandler) Handle(ctx context.Context, in AuthorizeMemberCmd) (AuthorizeMemberResult, error) {
	sid, err := meeting.ParseUUID(in.SessionID)
	if err != nil {
		return AuthorizeMemberResult{}, meeting.ErrNotFound
	}
	err = h.c.withSession(ctx, in.AppID, sid, func(ctx context.Context, ss meeting.Session) error {
		if err := ss.EnsureOpenManaged(); err != nil {
			return err
		}
		if !meeting.ValidText(in.UserID, 128) || in.Generation < 1 {
			return meeting.ErrInvalidArgument
		}
		active, err := h.c.Store.IsMemberAuthorized(ctx, ss.ID, in.UserID, in.Generation)
		if err != nil {
			return err
		}
		if !active {
			return meeting.ErrForbidden
		}
		return h.c.Store.RenewManagedSession(ctx, ss.ID)
	})
	if err != nil {
		return AuthorizeMemberResult{}, err
	}
	return AuthorizeMemberResult{Authorized: true}, nil
}

// AuthorizeMember runs the AuthorizeMember command.
func (c *Commands) AuthorizeMember(ctx context.Context, cmd AuthorizeMemberCmd) (AuthorizeMemberResult, error) {
	return c.init().authorizeMember.Handle(ctx, cmd)
}
