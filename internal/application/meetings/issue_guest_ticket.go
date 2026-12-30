package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/parley/internal/media"
)

// IssueGuestTicketCmd polls or issues a media join ticket for an authenticated guest.
type IssueGuestTicketCmd struct {
	Credential string
}

// GuestTicketResult carries either a waiting/syncing state or a media ticket.
type GuestTicketResult struct {
	State  string
	Ticket *media.Ticket
}

type issueGuestTicketHandler struct{ c *Commands }

func (h issueGuestTicketHandler) Handle(ctx context.Context, in IssueGuestTicketCmd) (GuestTicketResult, error) {
	credHash := meeting.HashSecret(in.Credential)
	appID, sid, _, err := h.c.Store.FindGuestSessionByCredential(ctx, credHash)
	if err != nil {
		return GuestTicketResult{}, err
	}
	// A microphone ban that changed while the node signed also reads as syncing.
	state := "syncing"
	ticket, issued, err := h.c.issueTicket(ctx, appID, sid, func(ctx context.Context, ss meeting.Session) (meeting.JoinIntent, bool, error) {
		if ss.Closed {
			return meeting.JoinIntent{}, false, meeting.ErrSessionEnded
		}
		g, err := h.c.Store.GuestByCredentialForTicket(ctx, ss.ID, credHash)
		if err != nil {
			return meeting.JoinIntent{}, false, err
		}
		decision, err := g.EvaluateTicket()
		if err != nil {
			return meeting.JoinIntent{}, false, err
		}
		if decision == meeting.TicketWaiting {
			state = "waiting"
		}
		return ss.GuestJoinIntent(g), decision == meeting.TicketIssue, nil
	}, nil)
	if err != nil {
		return GuestTicketResult{}, err
	}
	if !issued {
		return GuestTicketResult{State: state}, nil
	}
	return GuestTicketResult{Ticket: &ticket}, nil
}

// IssueGuestTicket runs the IssueGuestTicket command.
func (c *Commands) IssueGuestTicket(ctx context.Context, credential string) (GuestTicketResult, error) {
	return c.init().issueGuestTicket.Handle(ctx, IssueGuestTicketCmd{Credential: credential})
}
