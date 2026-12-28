package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
)

// AddAppCmd enrolls a tenant application and issues its one-time backend key.
type AddAppCmd struct {
	AppID string
}

// Validate checks the application identifier.
func (c AddAppCmd) Validate() error {
	if !meeting.ValidText(c.AppID, 128) {
		return meeting.ErrInvalidArgument
	}
	return nil
}

// AddAppResult returns the newly minted plaintext backend key.
type AddAppResult struct {
	Key string
}

type addAppHandler struct{ c *Commands }

func (h addAppHandler) Handle(ctx context.Context, in AddAppCmd) (AddAppResult, error) {
	key := meeting.NewSecret(meeting.AppKeyPrefix)
	inserted, err := h.c.Store.InsertApp(ctx, in.AppID, meeting.HashSecret(key))
	if err != nil {
		return AddAppResult{}, err
	}
	if !inserted {
		return AddAppResult{}, meeting.ErrConflict
	}
	return AddAppResult{Key: key}, nil
}

// AddApp enrolls appID and returns its one-time backend key.
func (c *Commands) AddApp(ctx context.Context, appID string) (string, error) {
	res, err := c.init().addApp.Handle(ctx, AddAppCmd{AppID: appID})
	return res.Key, err
}
