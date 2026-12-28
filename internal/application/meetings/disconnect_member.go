package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
)

// DisconnectMemberCmd commits a managed member's leave or removal before
// contacting the media node in a second locked phase.
type DisconnectMemberCmd struct {
	AppID     string
	SessionID string
	UserID    string
	State     meeting.MemberState
}

// Validate checks session ID, user ID, and disconnect target state.
func (c DisconnectMemberCmd) Validate() error {
	if !meeting.ValidUUID(c.SessionID) {
		return meeting.ErrNotFound
	}
	if !meeting.ValidText(c.UserID, 128) || !c.State.ValidDisconnect() {
		return meeting.ErrInvalidArgument
	}
	return nil
}

type disconnectMemberHandler struct{ c *Commands }

func (h disconnectMemberHandler) Handle(ctx context.Context, in DisconnectMemberCmd) (AppliedResult, error) {
	sid, err := meeting.ParseUUID(in.SessionID)
	if err != nil {
		return AppliedResult{}, meeting.ErrNotFound
	}
	// Phase 1: commit the business decision under the session lock.
	err = h.c.withSession(ctx, in.AppID, sid, func(ctx context.Context, ss meeting.Session) error {
		if err := ss.EnsureOpenManaged(); err != nil {
			return err
		}
		return h.c.Store.QueueMemberDisconnect(ctx, ss.ID, in.UserID, in.State)
	})
	if err != nil {
		return AppliedResult{}, err
	}
	// Phase 2: apply the disconnect on the media node under the same session lock.
	err = h.c.withSession(ctx, in.AppID, sid, func(ctx context.Context, ss meeting.Session) error {
		return h.c.applyMemberDisconnectLocked(ctx, ss, in.UserID)
	})
	if err != nil {
		return AppliedResult{}, err
	}
	return AppliedResult{Applied: true}, nil
}

func (c *Commands) applyMemberDisconnectLocked(ctx context.Context, ss meeting.Session, userID string) error {
	pending, err := c.Store.IsMemberDisconnectPending(ctx, ss.ID, userID)
	if err != nil || !pending {
		return err
	}
	m, ok := c.memberMedia()
	if !ok {
		return meeting.ErrMediaUnavailable
	}
	wait, err := m.RemoveMember(ctx, ss.ID, userID)
	if err != nil {
		return meeting.ErrMediaUnavailable
	}
	return c.Store.CompleteMemberDisconnect(ctx, ss.ID, userID, wait)
}

// DisconnectMember runs the DisconnectMember command.
func (c *Commands) DisconnectMember(ctx context.Context, cmd DisconnectMemberCmd) (AppliedResult, error) {
	return c.init().disconnectMember.Handle(ctx, cmd)
}
