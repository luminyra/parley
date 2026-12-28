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
	var out GuestTicketResult
	err = h.c.withSession(ctx, appID, sid, func(ctx context.Context, ss meeting.Session) error {
		if ss.Closed {
			return meeting.ErrSessionEnded
		}
		g, err := h.c.Store.GuestByCredentialForTicket(ctx, ss.ID, credHash)
		if err != nil {
			return err
		}
		decision, err := g.EvaluateTicket()
		if err != nil {
			return err
		}
		switch decision {
		case meeting.TicketWaiting:
			out = GuestTicketResult{State: "waiting"}
			return nil
		case meeting.TicketSyncing:
			out = GuestTicketResult{State: "syncing"}
			return nil
		default:
			t, err := h.c.signTicket(ctx, ss, ss.GuestJoinIntent(g))
			if err != nil {
				return err
			}
			out = GuestTicketResult{Ticket: &t}
			return nil
		}
	})
	return out, err
}

// IssueGuestTicket runs the IssueGuestTicket command.
func (c *Commands) IssueGuestTicket(ctx context.Context, credential string) (GuestTicketResult, error) {
	return c.init().issueGuestTicket.Handle(ctx, IssueGuestTicketCmd{Credential: credential})
}
