package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
)

// RedeemInvitationCmd exchanges a one-time invitation secret for a waiting guest credential.
type RedeemInvitationCmd struct {
	InvitationSecret string
	DisplayName      string
}

// Validate checks the guest display name.
func (c RedeemInvitationCmd) Validate() error {
	if !meeting.ValidText(c.DisplayName, 96) {
		return meeting.ErrInvalidArgument
	}
	return nil
}

type redeemInvitationHandler struct{ c *Commands }

func (h redeemInvitationHandler) Handle(ctx context.Context, in RedeemInvitationCmd) (meeting.GuestRedemption, error) {
	cred := meeting.NewSecret(meeting.GuestCredentialPrefix)
	gid, sid, err := h.c.Store.RedeemGuestInvitation(ctx, meeting.HashSecret(in.InvitationSecret), meeting.HashSecret(cred), in.DisplayName)
	if err != nil {
		return meeting.GuestRedemption{}, err
	}
	return meeting.GuestRedemption{
		GuestID:    gid,
		SessionID:  sid,
		Credential: cred,
		State:      meeting.GuestWaiting,
	}, nil
}

// RedeemInvitation runs the RedeemInvitation command.
func (c *Commands) RedeemInvitation(ctx context.Context, invitationSecret, displayName string) (meeting.GuestRedemption, error) {
	return c.init().redeemInvitation.Handle(ctx, RedeemInvitationCmd{
		InvitationSecret: invitationSecret,
		DisplayName:      displayName,
	})
}
