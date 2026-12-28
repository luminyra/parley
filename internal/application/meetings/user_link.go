package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
)

// UserLinkResult confirms whether an application identity is linked to a Ward user.
type UserLinkResult struct {
	Linked bool `json:"linked"`
}

// LinkUserCmd links a room participant's application identity to a verified Ward user.
type LinkUserCmd struct {
	AppID      string
	SessionID  string
	Identity   string
	WardUserID string
	AuthHeader string
}

// Validate checks session ID, identity, and Ward user UUID.
func (c LinkUserCmd) Validate() error {
	if !meeting.ValidUUID(c.SessionID) || !meeting.ValidText(c.Identity, 128) || !meeting.ValidUUID(c.WardUserID) {
		return meeting.ErrInvalidArgument
	}
	return nil
}

type linkUserHandler struct{ c *Commands }

func (h linkUserHandler) Handle(ctx context.Context, in LinkUserCmd) (UserLinkResult, error) {
	found, err := h.c.Store.SessionHasPerson(ctx, in.AppID, in.SessionID, in.Identity)
	if err != nil {
		return UserLinkResult{}, err
	}
	if !found {
		return UserLinkResult{}, meeting.ErrNotFound
	}
	if h.c.Directory == nil {
		return UserLinkResult{}, meeting.ErrDirectoryUnavailable
	}
	if err := h.c.Directory.VerifyAppUser(ctx, in.AppID, in.WardUserID, in.AuthHeader); err != nil {
		return UserLinkResult{}, err
	}
	ok, err := h.c.Store.UpsertUserLink(ctx, in.AppID, in.Identity, in.WardUserID)
	if err != nil {
		return UserLinkResult{}, err
	}
	if !ok {
		return UserLinkResult{}, meeting.ErrConflict
	}
	return UserLinkResult{Linked: true}, nil
}

// UnlinkUserCmd removes an existing link between an application identity and a Ward user.
type UnlinkUserCmd struct {
	AppID      string
	SessionID  string
	Identity   string
	WardUserID string
}

// Validate checks session ID, identity, and Ward user UUID.
func (c UnlinkUserCmd) Validate() error {
	if !meeting.ValidUUID(c.SessionID) || !meeting.ValidText(c.Identity, 128) || !meeting.ValidUUID(c.WardUserID) {
		return meeting.ErrInvalidArgument
	}
	return nil
}

type unlinkUserHandler struct{ c *Commands }

func (h unlinkUserHandler) Handle(ctx context.Context, in UnlinkUserCmd) (UserLinkResult, error) {
	found, err := h.c.Store.SessionHasPerson(ctx, in.AppID, in.SessionID, in.Identity)
	if err != nil {
		return UserLinkResult{}, err
	}
	if !found {
		return UserLinkResult{}, meeting.ErrNotFound
	}
	deleted, err := h.c.Store.DeleteUserLink(ctx, in.AppID, in.Identity, in.WardUserID)
	if err != nil {
		return UserLinkResult{}, err
	}
	if !deleted {
		return UserLinkResult{}, meeting.ErrConflict
	}
	return UserLinkResult{Linked: false}, nil
}

// LinkUser runs the LinkUser command.
func (c *Commands) LinkUser(ctx context.Context, cmd LinkUserCmd) (UserLinkResult, error) {
	return c.init().linkUser.Handle(ctx, cmd)
}

// UnlinkUser runs the UnlinkUser command.
func (c *Commands) UnlinkUser(ctx context.Context, cmd UnlinkUserCmd) (UserLinkResult, error) {
	return c.init().unlinkUser.Handle(ctx, cmd)
}
