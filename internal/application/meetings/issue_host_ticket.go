package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/parley/internal/media"
)

// IssueHostTicketCmd issues a host join ticket for an open invitation session.
type IssueHostTicketCmd struct {
	AppID     string
	SessionID string
}

// Validate checks the session identifier.
func (c IssueHostTicketCmd) Validate() error {
	if !meeting.ValidUUID(c.SessionID) {
		return meeting.ErrNotFound
	}
	return nil
}

type issueHostTicketHandler struct{ c *Commands }

func (h issueHostTicketHandler) Handle(ctx context.Context, in IssueHostTicketCmd) (media.Ticket, error) {
	sid, err := meeting.ParseUUID(in.SessionID)
	if err != nil {
		return media.Ticket{}, meeting.ErrNotFound
	}
	ticket, issued, err := h.c.issueTicket(ctx, in.AppID, sid, func(_ context.Context, ss meeting.Session) (meeting.JoinIntent, bool, error) {
		if err := ss.EnsureOpenInvitation(); err != nil {
			return meeting.JoinIntent{}, false, err
		}
		return ss.HostJoinIntent(), true, nil
	}, nil)
	if err == nil && !issued {
		err = meeting.ErrMediaUnavailable
	}
	return ticket, err
}

// IssueHostTicket runs the IssueHostTicket command.
func (c *Commands) IssueHostTicket(ctx context.Context, appID, sessionID string) (media.Ticket, error) {
	return c.init().issueHostTicket.Handle(ctx, IssueHostTicketCmd{AppID: appID, SessionID: sessionID})
}
