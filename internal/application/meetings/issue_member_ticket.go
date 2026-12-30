package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/parley/internal/media"
)

// IssueMemberTicketCmd admits or renews an application-authorized member and
// issues a managed media ticket.
type IssueMemberTicketCmd struct {
	AppID       string
	SessionID   string
	UserID      string
	DisplayName string
}

// Validate checks session ID and user fields.
func (c IssueMemberTicketCmd) Validate() error {
	if !meeting.ValidUUID(c.SessionID) {
		return meeting.ErrNotFound
	}
	return nil
}

type issueMemberTicketHandler struct{ c *Commands }

func (h issueMemberTicketHandler) Handle(ctx context.Context, in IssueMemberTicketCmd) (media.Ticket, error) {
	sid, err := meeting.ParseUUID(in.SessionID)
	if err != nil {
		return media.Ticket{}, meeting.ErrNotFound
	}
	ticket, issued, err := h.c.issueTicket(ctx, in.AppID, sid, func(ctx context.Context, ss meeting.Session) (meeting.JoinIntent, bool, error) {
		intent, err := h.plan(ctx, ss, in)
		return intent, err == nil, err
	}, func(ctx context.Context, ss meeting.Session, intent meeting.JoinIntent) error {
		// The seat is taken only once the node has signed, so a failed call
		// leaves no member behind. For an active member this changes nothing.
		if err := h.c.Store.ActivateMember(ctx, ss.ID, in.UserID, intent.Generation); err != nil {
			return err
		}
		return h.c.Store.RenewManagedSession(ctx, ss.ID)
	})
	if err != nil {
		return media.Ticket{}, err
	}
	if !issued {
		return media.Ticket{}, meeting.ErrMediaUnavailable
	}
	return ticket, nil
}

// plan admits or refuses the member and names the generation the ticket is for.
func (h issueMemberTicketHandler) plan(ctx context.Context, ss meeting.Session, in IssueMemberTicketCmd) (meeting.JoinIntent, error) {
	if err := ss.EnsureOpenManaged(); err != nil {
		return meeting.JoinIntent{}, err
	}
	if !meeting.ValidText(in.UserID, 128) {
		return meeting.JoinIntent{}, meeting.ErrInvalidArgument
	}
	name := in.DisplayName
	if name == "" {
		name = in.UserID
	} else if !meeting.ValidText(name, 128) {
		return meeting.JoinIntent{}, meeting.ErrInvalidArgument
	}
	member, found, err := h.c.Store.Member(ctx, ss.ID, in.UserID)
	if err != nil {
		return meeting.JoinIntent{}, err
	}
	if found {
		if err := member.CanIssueTicket(); err != nil {
			return meeting.JoinIntent{}, err
		}
	}
	generation := member.Generation
	if !found || member.NeedsActivation() {
		if in.UserID != ss.OwnerID {
			occupied, err := h.c.Store.CountOccupiedNonOwnerMembers(ctx, ss.ID, ss.OwnerID)
			if err != nil {
				return meeting.JoinIntent{}, err
			}
			if err := ss.HasMemberSeat(in.UserID, occupied); err != nil {
				return meeting.JoinIntent{}, err
			}
		}
		generation++
	}
	return ss.MemberJoinIntent(in.UserID, name, generation), nil
}

// IssueMemberTicket runs the IssueMemberTicket command.
func (c *Commands) IssueMemberTicket(ctx context.Context, cmd IssueMemberTicketCmd) (media.Ticket, error) {
	return c.init().issueMemberTicket.Handle(ctx, cmd)
}
