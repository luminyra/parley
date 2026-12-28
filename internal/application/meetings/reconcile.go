package meetings

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/luminyra/parley/internal/domain/meeting"
)

// ReconcileSessionCmd reconciles one open session against the media node snapshot.
type ReconcileSessionCmd struct {
	AppID     string
	SessionID string
}

type reconcileSessionHandler struct{ c *Commands }

func (h reconcileSessionHandler) Handle(ctx context.Context, in ReconcileSessionCmd) (struct{}, error) {
	err := h.c.withSession(ctx, in.AppID, in.SessionID, func(ctx context.Context, ss meeting.Session) error {
		if ss.Closed {
			return nil
		}
		if h.c.Media == nil {
			return meeting.ErrMediaUnavailable
		}
		snap, err := h.c.Media.Snapshot(ctx, ss.ID)
		if err != nil {
			return err
		}
		at := time.Now().UTC()
		domSnap := toDomainSnapshot(snap)
		if ss.IsManaged() {
			known, err := h.c.Store.ListSessionMembers(ctx, ss.ID)
			if err != nil {
				return err
			}
			plan := meeting.PlanMemberReconcile(ss, known, domSnap, at)
			for _, uid := range plan.DisconnectUserIDs {
				if err := h.c.Store.QueueMemberDisconnect(ctx, ss.ID, uid, meeting.MemberLeft); err != nil {
					return err
				}
			}
			return h.c.Store.SyncPresences(ctx, ss.ID, plan.Presences, at)
		}
		guests, err := h.c.Store.ListSessionGuests(ctx, ss.ID)
		if err != nil {
			return err
		}
		plan := meeting.PlanGuestReconcile(ss, guests, domSnap, at)
		return h.c.Store.ApplyGuestReconcile(ctx, ss.ID, plan, at)
	})
	return struct{}{}, err
}

// ApplyGuestControlCmd executes one pending media control for an invitation guest.
type ApplyGuestControlCmd struct {
	AppID     string
	SessionID string
	GuestID   string
}

type applyGuestControlHandler struct{ c *Commands }

func (h applyGuestControlHandler) Handle(ctx context.Context, in ApplyGuestControlCmd) (struct{}, error) {
	err := h.c.withSession(ctx, in.AppID, in.SessionID, func(ctx context.Context, ss meeting.Session) error {
		if ss.Closed {
			return nil
		}
		g, pending, err := h.c.Store.PendingGuestControl(ctx, ss.ID, in.GuestID)
		if err != nil || !pending {
			return err
		}
		plan, err := g.PlanMediaApply(ss.AllMuted)
		if err != nil {
			return err
		}
		if h.c.Media == nil {
			return meeting.ErrMediaUnavailable
		}
		var wait time.Duration
		switch plan.Operation {
		case meeting.GuestMediaOpSetMuted:
			wait, err = h.c.Media.SetGuestMuted(ctx, ss.ID, g.MediaIdentity(), plan.Muted)
		case meeting.GuestMediaOpRemove:
			wait, err = h.c.Media.Remove(ctx, ss.ID, g.MediaIdentity())
		default:
			return meeting.ErrConflict
		}
		if err != nil {
			return err
		}
		return h.c.Store.CompleteGuestControl(ctx, g.ID, plan.NextState, wait)
	})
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
	err := h.c.withSession(ctx, in.AppID, in.SessionID, func(ctx context.Context, ss meeting.Session) error {
		if ss.Closed {
			return nil
		}
		return h.c.applyMemberDisconnectLocked(ctx, ss, in.UserID)
	})
	return struct{}{}, err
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

// RunRoomChecks claims due session checks and reconciles each under its session lock.
func (c *Commands) RunRoomChecks(ctx context.Context) error {
	jobs, err := c.Store.ClaimSessionChecks(ctx, 32)
	if err != nil {
		return err
	}
	var first error
	for _, j := range jobs {
		op, cancel := context.WithTimeout(ctx, 6*time.Second)
		err := c.ReconcileSession(op, j.AppID, j.SessionID)
		cancel()
		if err != nil && first == nil {
			first = fmt.Errorf("session %s: %w", j.SessionID, err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return first
}

// RunGuestControls claims due guest control jobs and applies each under its session lock.
func (c *Commands) RunGuestControls(ctx context.Context) error {
	jobs, err := c.Store.ClaimGuestControls(ctx, 64)
	if err != nil {
		return err
	}
	var first error
	for _, j := range jobs {
		op, cancel := context.WithTimeout(ctx, 6*time.Second)
		err := c.ApplyGuestControl(op, j.AppID, j.SessionID, j.TargetID)
		cancel()
		if err != nil && first == nil {
			first = fmt.Errorf("session %s: %w", j.SessionID, err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return first
}

// RunMemberControls claims due member disconnect jobs and applies each under its session lock.
func (c *Commands) RunMemberControls(ctx context.Context) error {
	jobs, err := c.Store.ClaimMemberControls(ctx, 64)
	if err != nil {
		return err
	}
	var first error
	for _, j := range jobs {
		op, cancel := context.WithTimeout(ctx, 6*time.Second)
		err := c.ApplyMemberDisconnect(op, j.AppID, j.SessionID, j.TargetID)
		cancel()
		if err != nil && first == nil {
			first = err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return first
}

// Reconcile runs one pass of room checks, guest controls, and member controls.
func (c *Commands) Reconcile(ctx context.Context) error {
	return errors.Join(c.RunRoomChecks(ctx), c.RunGuestControls(ctx), c.RunMemberControls(ctx))
}
