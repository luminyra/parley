package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
)

// AppliedResult confirms that a moderation or disconnect action was applied.
type AppliedResult struct {
	Applied bool `json:"applied"`
}

// MuteMemberCmd mutes an active member's microphone on the media node.
type MuteMemberCmd struct {
	AppID     string
	SessionID string
	UserID    string
}

// Validate checks the session identifier.
func (c MuteMemberCmd) Validate() error {
	if !meeting.ValidUUID(c.SessionID) {
		return meeting.ErrNotFound
	}
	return nil
}

type muteMemberHandler struct{ c *Commands }

func (h muteMemberHandler) Handle(ctx context.Context, in MuteMemberCmd) (AppliedResult, error) {
	sid, err := meeting.ParseUUID(in.SessionID)
	if err != nil {
		return AppliedResult{}, meeting.ErrNotFound
	}
	err = h.c.withSession(ctx, in.AppID, sid, func(ctx context.Context, ss meeting.Session) error {
		if err := ss.EnsureOpenManaged(); err != nil {
			return err
		}
		if !meeting.ValidText(in.UserID, 128) {
			return meeting.ErrInvalidArgument
		}
		active, err := h.c.Store.IsMemberActive(ctx, ss.ID, in.UserID)
		if err != nil {
			return err
		}
		if !active {
			return meeting.ErrForbidden
		}
		m, ok := h.c.memberMedia()
		if !ok || m.MuteMicrophone(ctx, ss.ID, in.UserID) != nil {
			return meeting.ErrMediaUnavailable
		}
		return nil
	})
	if err != nil {
		return AppliedResult{}, err
	}
	return AppliedResult{Applied: true}, nil
}

// MuteMember runs the MuteMember command.
func (c *Commands) MuteMember(ctx context.Context, appID, sessionID, userID string) (AppliedResult, error) {
	return c.init().muteMember.Handle(ctx, MuteMemberCmd{AppID: appID, SessionID: sessionID, UserID: userID})
}
