package meeting

import "time"

// Guest models an invited participant in an invitation-based meeting.
type Guest struct {
	ID      string     `json:"guestId"`
	Name    string     `json:"name"`
	State   GuestState `json:"state"`
	Muted   bool       `json:"muted"`
	Pending bool       `json:"mediaPending"`
}

// Invitation is a one-time guest invitation secret issued for a session.
type Invitation struct {
	GuestID   string    `json:"guestId"`
	Secret    string    `json:"invitation"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// GuestRedemption is returned when a guest redeems an invitation.
type GuestRedemption struct {
	GuestID    string     `json:"guestId"`
	SessionID  string     `json:"sessionId"`
	Credential string     `json:"credential"`
	State      GuestState `json:"state"`
}

// GuestControl is the result of a guest admission or moderation command.
type GuestControl struct {
	State   GuestState `json:"state"`
	Muted   *bool      `json:"muted,omitempty"`
	Pending *bool      `json:"mediaPending,omitempty"`
}

// MediaIdentity returns the guest's prefixed media node identity.
func (g Guest) MediaIdentity() string {
	return "g-" + g.ID
}

// EffectiveMuted reports whether the guest's microphone must be muted taking
// both individual and room-wide bans into account.
func (g Guest) EffectiveMuted(sessionAllMuted bool) bool {
	return g.Muted || sessionAllMuted
}

// DecideAdmission transitions a waiting guest to admitted or denied.
// It returns whether the state changed and the resulting GuestControl.
func (g *Guest) DecideAdmission(action GuestAction, session Session, occupiedGuestSeats int) (changed bool, ctrl GuestControl, err error) {
	var target GuestState
	switch action {
	case GuestActionAdmit:
		target = GuestAdmitted
	case GuestActionDeny:
		target = GuestDenied
	default:
		return false, GuestControl{}, ErrNotFound
	}
	if g.State != target {
		if g.State != GuestWaiting {
			return false, GuestControl{}, ErrConflict
		}
		if target == GuestAdmitted {
			if err := session.HasGuestSeat(occupiedGuestSeats); err != nil {
				return false, GuestControl{}, err
			}
		}
		g.State = target
		changed = true
	}
	return changed, GuestControl{State: g.State}, nil
}

// Moderate applies a remove, leave, mute, or unmute transition to g.
func (g *Guest) Moderate(action GuestAction) (GuestControl, error) {
	state := g.State
	muted := g.Muted
	pending := g.Pending
	switch action {
	case GuestActionRemove:
		if state != GuestRemoving && state != GuestRemoved {
			if state != GuestAdmitted && state != GuestReleasing {
				return GuestControl{}, ErrConflict
			}
			state = GuestRemoving
			pending = true
		}
	case GuestActionLeave:
		if state != GuestWaiting && state != GuestReleasing {
			if state != GuestAdmitted {
				return GuestControl{}, ErrForbidden
			}
			state = GuestReleasing
			pending = true
		}
	case GuestActionMute, GuestActionUnmute:
		if state != GuestAdmitted {
			return GuestControl{}, ErrConflict
		}
		if want := action == GuestActionMute; want != muted {
			muted = want
			pending = true
		}
	default:
		return GuestControl{}, ErrInvalidArgument
	}
	g.State = state
	g.Muted = muted
	g.Pending = pending
	return GuestControl{State: state, Muted: &muted, Pending: &pending}, nil
}

// TicketDecision describes how the control plane should answer a guest's ticket poll.
type TicketDecision string

const (
	TicketWaiting TicketDecision = "waiting"
	TicketSyncing TicketDecision = "syncing"
	TicketIssue   TicketDecision = "issue"
)

// EvaluateTicket decides whether the guest receives a waiting/syncing state,
// a fresh media ticket, or a permission refusal.
func (g Guest) EvaluateTicket() (TicketDecision, error) {
	switch g.State {
	case GuestReleasing, GuestWaiting:
		return TicketWaiting, nil
	case GuestAdmitted:
		if g.Pending {
			return TicketSyncing, nil
		}
		return TicketIssue, nil
	default:
		return "", ErrForbidden
	}
}

// GuestMediaOperation is the media node effect required to converge a guest's state.
type GuestMediaOperation int

const (
	GuestMediaOpNone GuestMediaOperation = iota
	GuestMediaOpSetMuted
	GuestMediaOpRemove
)

// GuestMediaPlan describes the media call and post-success state transition
// for a pending guest control.
type GuestMediaPlan struct {
	Operation GuestMediaOperation
	Muted     bool
	NextState GuestState
}

// PlanMediaApply determines the media operation and resulting guest state for
// a guest with a pending control.
func (g Guest) PlanMediaApply(sessionAllMuted bool) (GuestMediaPlan, error) {
	switch g.State {
	case GuestAdmitted:
		return GuestMediaPlan{
			Operation: GuestMediaOpSetMuted,
			Muted:     g.EffectiveMuted(sessionAllMuted),
			NextState: GuestAdmitted,
		}, nil
	case GuestRemoved, GuestRemoving, GuestReleasing, GuestWaiting, GuestDenied, GuestInvited:
		next := g.State
		if g.State == GuestRemoving {
			next = GuestRemoved
		} else if g.State == GuestReleasing {
			next = GuestWaiting
		}
		return GuestMediaPlan{
			Operation: GuestMediaOpRemove,
			NextState: next,
		}, nil
	default:
		return GuestMediaPlan{}, ErrConflict
	}
}
