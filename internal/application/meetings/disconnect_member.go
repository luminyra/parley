package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/parley/internal/media"
)

// DisconnectMemberCmd commits a managed member's leave or removal before
// contacting the media node.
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
		return h.c.Store.QueueMemberDisconnect(ctx, ss.ID, in.UserID, in.State, 0)
	})
	if err != nil {
		return AppliedResult{}, err
	}
	// Phase 2: apply it on the media node. The worker retries after a failure.
	if err := h.c.applyMemberDisconnect(ctx, in.AppID, sid, in.UserID); err != nil {
		return AppliedResult{}, err
	}
	return AppliedResult{Applied: true}, nil
}

// applyMemberDisconnect removes a member up to the generation that was disconnected.
// Repeating it is harmless: the node keeps a newer connection of the same member.
func (c *Commands) applyMemberDisconnect(ctx context.Context, appID, sessionID, userID string) error {
	if c.Media == nil {
		return meeting.ErrMediaUnavailable
	}
	var room media.Room
	var generation int64
	var pending bool
	err := c.withSession(ctx, appID, sessionID, func(ctx context.Context, ss meeting.Session) (err error) {
		if ss.Closed {
			return nil
		}
		room = mediaRoom(ss)
		generation, pending, err = c.Store.LeaseMemberDisconnect(ctx, ss.ID, userID)
		return err
	})
	if err != nil || !pending {
		return err
	}
	wait, err := c.Media.Remove(ctx, room, userID, generation)
	if err != nil {
		return meeting.ErrMediaUnavailable
	}
	return c.withSession(ctx, appID, sessionID, func(ctx context.Context, ss meeting.Session) error {
		if mediaRoom(ss) != room {
			return meeting.ErrMediaUnavailable // Moved: disconnect it there too.
		}
		return c.Store.CompleteMemberDisconnect(ctx, ss.ID, userID, generation, wait)
	})
}

// DisconnectMember runs the DisconnectMember command.
func (c *Commands) DisconnectMember(ctx context.Context, cmd DisconnectMemberCmd) (AppliedResult, error) {
	return c.init().disconnectMember.Handle(ctx, cmd)
}
