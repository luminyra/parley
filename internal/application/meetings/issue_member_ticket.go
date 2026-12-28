package meetings

import (
	"context"
	"time"

	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/parley/internal/media"
)

// IssueMemberTicketCmd admits or renews an application-authorized member and
// issues a v2 managed media ticket.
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
	var ticket media.Ticket
	err = h.c.withSession(ctx, in.AppID, sid, func(ctx context.Context, ss meeting.Session) error {
		if err := ss.EnsureOpenManaged(); err != nil {
			return err
		}
		if _, ok := h.c.memberMedia(); !ok {
			return meeting.ErrMediaUnavailable
		}
		if !meeting.ValidText(in.UserID, 128) {
			return meeting.ErrInvalidArgument
		}
		name := in.DisplayName
		if name == "" {
			name = in.UserID
		} else if !meeting.ValidText(name, 128) {
			return meeting.ErrInvalidArgument
		}
		member, found, err := h.c.Store.Member(ctx, ss.ID, in.UserID)
		if err != nil {
			return err
		}
		if found {
			if err := member.CanIssueTicket(); err != nil {
				return err
			}
		}
		generation := member.Generation
		if !found || member.NeedsActivation() {
			if in.UserID != ss.OwnerID {
				occupied, err := h.c.Store.CountOccupiedNonOwnerMembers(ctx, ss.ID, ss.OwnerID)
				if err != nil {
					return err
				}
				if err := ss.HasMemberSeat(in.UserID, occupied); err != nil {
					return err
				}
			}
			generation, err = h.c.Store.ActivateMember(ctx, ss.ID, in.UserID)
			if err != nil {
				return err
			}
		}
		t, err := h.c.signTicket(ctx, ss, ss.MemberJoinIntent(in.UserID, name, generation))
		if err != nil {
			return err
		}
		if t.Protocol != media.NativeV2Protocol || t.Role != string(ss.MemberRole(in.UserID)) || t.URL == "" || t.Token == "" || !t.ExpiresAt.After(time.Now()) {
			return meeting.ErrMediaUnavailable
		}
		ticket = t
		return h.c.Store.RenewManagedSession(ctx, ss.ID)
	})
	return ticket, err
}

// IssueMemberTicket runs the IssueMemberTicket command.
func (c *Commands) IssueMemberTicket(ctx context.Context, cmd IssueMemberTicketCmd) (media.Ticket, error) {
	return c.init().issueMemberTicket.Handle(ctx, cmd)
}
