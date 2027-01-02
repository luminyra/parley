package meetings

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/parley/internal/media"
)

// ReconcileSessionCmd reconciles one open session against the media node snapshot.
type ReconcileSessionCmd struct {
	AppID     string
	SessionID string
}

type reconcileSessionHandler struct{ c *Commands }

func (h reconcileSessionHandler) Handle(ctx context.Context, in ReconcileSessionCmd) (struct{}, error) {
	open := func(ss meeting.Session) error {
		if ss.Closed {
			return meeting.ErrSessionEnded
		}
		return nil
	}
	view, err := h.c.observeRoom(ctx, in.AppID, in.SessionID, open)
	if err == nil {
		err = h.c.withSession(ctx, in.AppID, in.SessionID, func(ctx context.Context, ss meeting.Session) error {
			if err := open(ss); err != nil {
				return err
			}
			return h.c.applyRoomView(ctx, ss, view)
		})
	}
	if err == nil && view.session.NeedsSpeech(view.snapshot.Speech) {
		err = h.c.applySpeech(ctx, in.AppID, mediaRoom(view.session), view.session.Speech)
	}
	if errors.Is(err, meeting.ErrSessionEnded) {
		return struct{}{}, nil
	}
	return struct{}{}, err
}

// roomView is a snapshot of the node together with the grants that were in force
// when it was requested. A grant that changed since then says nothing about the
// snapshot, so the next check judges it instead.
type roomView struct {
	session  meeting.Session
	members  map[string]meeting.Member
	guests   map[string]meeting.Guest
	snapshot meeting.MediaSnapshot
	at       time.Time
}

// observeRoom reads the grants in one transaction, then asks the node outside it.
func (c *Commands) observeRoom(ctx context.Context, appID, sessionID string, ensure func(meeting.Session) error) (roomView, error) {
	var view roomView
	err := c.withSession(ctx, appID, sessionID, func(ctx context.Context, ss meeting.Session) (err error) {
		if err := ensure(ss); err != nil {
			return err
		}
		view.session = ss
		if ss.IsManaged() {
			view.members, err = c.Store.ListSessionMembers(ctx, ss.ID)
			return err
		}
		guests, err := c.Store.ListSessionGuests(ctx, ss.ID)
		view.guests = make(map[string]meeting.Guest, len(guests))
		for _, g := range guests {
			view.guests[g.ID] = g
		}
		return err
	})
	if err != nil {
		return roomView{}, err
	}
	if c.Media == nil {
		return roomView{}, meeting.ErrMediaUnavailable
	}
	view.at = time.Now().UTC()
	snap, err := c.Media.Snapshot(ctx, mediaRoom(view.session))
	if err != nil {
		return roomView{}, meeting.ErrMediaUnavailable
	}
	view.snapshot = toDomainSnapshot(snap)
	return view, nil
}

func (c *Commands) applyRoomView(ctx context.Context, ss meeting.Session, view roomView) error {
	if ss.Epoch != view.session.Epoch {
		return nil // Moved to another node: the snapshot shows the old one.
	}
	if ss.IsManaged() {
		known, err := c.Store.ListSessionMembers(ctx, ss.ID)
		if err != nil {
			return err
		}
		plan := meeting.PlanMemberReconcile(ss, known, view.snapshot, view.at)
		if err := c.queueDisconnects(ctx, view, known, plan.DisconnectUserIDs); err != nil {
			return err
		}
		return c.Store.SyncPresences(ctx, ss.ID, plan.Presences, view.at)
	}
	guests, err := c.Store.ListSessionGuests(ctx, ss.ID)
	if err != nil {
		return err
	}
	plan := meeting.PlanGuestReconcile(ss, guests, view.snapshot, view.at)
	current := make(map[string]meeting.Guest, len(guests))
	for _, g := range guests {
		current[g.ID] = g
	}
	plan.DirtyGuestIDs = slices.DeleteFunc(plan.DirtyGuestIDs, func(id string) bool {
		return ss.AllMuted != view.session.AllMuted || current[id] != view.guests[id]
	})
	return c.Store.ApplyGuestReconcile(ctx, ss.ID, plan, view.session.ReadAt, view.at)
}

// queueDisconnects queues the members whose grant is still the one in view.
func (c *Commands) queueDisconnects(ctx context.Context, view roomView, known map[string]meeting.Member, userIDs []string) error {
	for _, uid := range userIDs {
		if known[uid] != view.members[uid] {
			continue
		}
		var observed int64
		for _, conn := range view.snapshot.Connections {
			if conn.Identity == uid {
				observed = max(observed, conn.Generation)
			}
		}
		if err := c.Store.QueueMemberDisconnect(ctx, view.session.ID, uid, meeting.MemberLeft, observed); err != nil {
			return err
		}
	}
	return nil
}

// ApplyGuestControlCmd executes one pending media control for an invitation guest.
type ApplyGuestControlCmd struct {
	AppID     string
	SessionID string
	GuestID   string
}

type applyGuestControlHandler struct{ c *Commands }

func (h applyGuestControlHandler) Handle(ctx context.Context, in ApplyGuestControlCmd) (struct{}, error) {
	if h.c.Media == nil {
		return struct{}{}, meeting.ErrMediaUnavailable
	}
	var guest meeting.Guest
	var plan meeting.GuestMediaPlan
	var lease time.Time
	var pending bool
	var room media.Room
	err := h.c.withSession(ctx, in.AppID, in.SessionID, func(ctx context.Context, ss meeting.Session) (err error) {
		if ss.Closed {
			return nil
		}
		room = mediaRoom(ss)
		guest, lease, pending, err = h.c.Store.LeaseGuestControl(ctx, ss.ID, in.GuestID)
		if err != nil || !pending {
			return err
		}
		plan, err = guest.PlanMediaApply(ss.AllMuted)
		return err
	})
	if err != nil || !pending {
		return struct{}{}, err
	}
	var wait time.Duration
	var applyErr error
	switch plan.Operation {
	case meeting.GuestMediaOpSetMuted:
		wait, applyErr = h.c.Media.Mute(ctx, room, guest.MediaIdentity(), plan.Muted)
	case meeting.GuestMediaOpRemove:
		wait, applyErr = h.c.Media.Remove(ctx, room, guest.MediaIdentity(), 0)
	default:
		return struct{}{}, meeting.ErrConflict
	}
	err = h.c.withSession(ctx, in.AppID, in.SessionID, func(ctx context.Context, ss meeting.Session) error {
		if applyErr == nil && mediaRoom(ss) == room {
			done, err := h.c.Store.CompleteGuestControl(ctx, guest.ID, lease, plan.NextState, wait)
			if err != nil || done {
				return err
			}
		}
		// This call may have reached the node after one that already completed
		// a newer control. Apply the current state once more.
		return h.c.Store.RequeueGuestControl(ctx, guest.ID)
	})
	if applyErr != nil {
		return struct{}{}, applyErr
	}
	return struct{}{}, err
}

// ApplyMemberDisconnectCmd executes one pending media disconnect for a managed member.
type ApplyMemberDisconnectCmd struct {
	AppID     string
	SessionID string
	UserID    string
}

type applyMemberDisconnectHandler struct{ c *Commands }

func (h applyMemberDisconnectHandler) Handle(ctx context.Context, in ApplyMemberDisconnectCmd) (struct{}, error) {
	return struct{}{}, h.c.applyMemberDisconnect(ctx, in.AppID, in.SessionID, in.UserID)
}

// ReconcileSession runs the ReconcileSession command.
func (c *Commands) ReconcileSession(ctx context.Context, appID, sessionID string) error {
	_, err := c.init().reconcileSession.Handle(ctx, ReconcileSessionCmd{AppID: appID, SessionID: sessionID})
	return err
}

// ApplyGuestControl runs the ApplyGuestControl command.
func (c *Commands) ApplyGuestControl(ctx context.Context, appID, sessionID, guestID string) error {
	_, err := c.init().applyGuestControl.Handle(ctx, ApplyGuestControlCmd{AppID: appID, SessionID: sessionID, GuestID: guestID})
	return err
}

// ApplyMemberDisconnect runs the ApplyMemberDisconnect command.
func (c *Commands) ApplyMemberDisconnect(ctx context.Context, appID, sessionID, userID string) error {
	_, err := c.init().applyMemberDisconnect.Handle(ctx, ApplyMemberDisconnectCmd{AppID: appID, SessionID: sessionID, UserID: userID})
	return err
}
