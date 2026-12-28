package meetings

import (
	"context"
	"time"

	"github.com/luminyra/parley/internal/domain/meeting"
)

// ObserveMemberPresenceCmd snapshots live connections in a managed session,
// queues disconnects for grant mismatches, and renews the managed session.
type ObserveMemberPresenceCmd struct {
	AppID     string
	SessionID string
}

// Validate checks the session identifier.
func (c ObserveMemberPresenceCmd) Validate() error {
	if !meeting.ValidUUID(c.SessionID) {
		return meeting.ErrNotFound
	}
	return nil
}

type observeMemberPresenceHandler struct{ c *Commands }

func (h observeMemberPresenceHandler) Handle(ctx context.Context, in ObserveMemberPresenceCmd) (meeting.MemberPresenceSnapshot, error) {
	sid, err := meeting.ParseUUID(in.SessionID)
	if err != nil {
		return meeting.MemberPresenceSnapshot{}, meeting.ErrNotFound
	}
	var out meeting.MemberPresenceSnapshot
	err = h.c.withSession(ctx, in.AppID, sid, func(ctx context.Context, ss meeting.Session) error {
		if err := ss.EnsureOpenManaged(); err != nil {
			return err
		}
		if h.c.Media == nil {
			return meeting.ErrMediaUnavailable
		}
		at := time.Now().UTC()
		snap, err := h.c.Media.Snapshot(ctx, ss.ID)
		if err != nil {
			return meeting.ErrMediaUnavailable
		}
		known, err := h.c.Store.ListSessionMembers(ctx, ss.ID)
		if err != nil {
			return err
		}
		plan, err := meeting.PlanMemberPresence(ss, known, toDomainSnapshot(snap), at)
		if err != nil {
			return err
		}
		for _, uid := range plan.DisconnectUserIDs {
			if err := h.c.Store.QueueMemberDisconnect(ctx, ss.ID, uid, meeting.MemberLeft); err != nil {
				return err
			}
		}
		out = plan.Snapshot
		return h.c.Store.RenewManagedSession(ctx, ss.ID)
	})
	return out, err
}

// ObserveMemberPresence runs the ObserveMemberPresence command.
func (c *Commands) ObserveMemberPresence(ctx context.Context, appID, sessionID string) (meeting.MemberPresenceSnapshot, error) {
	return c.init().observeMemberPresence.Handle(ctx, ObserveMemberPresenceCmd{AppID: appID, SessionID: sessionID})
}
