package meetings

import (
	"context"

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
	view, err := h.c.observeRoom(ctx, in.AppID, sid, meeting.Session.EnsureOpenManaged)
	if err != nil {
		return out, err
	}
	err = h.c.withSession(ctx, in.AppID, sid, func(ctx context.Context, ss meeting.Session) error {
		if err := ss.EnsureOpenManaged(); err != nil {
			return err
		}
		if ss.Epoch != view.session.Epoch {
			return meeting.ErrMediaUnavailable // Moved: the snapshot shows the old node.
		}
		known, err := h.c.Store.ListSessionMembers(ctx, ss.ID)
		if err != nil {
			return err
		}
		plan, err := meeting.PlanMemberPresence(ss, known, view.snapshot, view.at)
		if err != nil {
			return err
		}
		if err := h.c.queueDisconnects(ctx, view, known, plan.DisconnectUserIDs); err != nil {
			return err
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
