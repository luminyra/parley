package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
)

// UpdateSettingsCmd replaces the settings of an app. Settings.Revision is the
// one that the operator saw, so that nobody undoes a change they did not see.
type UpdateSettingsCmd struct {
	AppID    string
	Actor    string // Ward user ID of the operator
	Via      string // the MCP client that the operator used, if any
	Settings meeting.AppSettings
}

// Validate checks the operator and the ranges of the settings.
func (c UpdateSettingsCmd) Validate() error {
	if !meeting.ValidText(c.Actor, 128) {
		return meeting.ErrInvalidArgument
	}
	return c.Settings.Validate()
}

type updateSettingsHandler struct{ c *Commands }

func (h updateSettingsHandler) Handle(ctx context.Context, in UpdateSettingsCmd) (meeting.AppSettings, error) {
	out := in.Settings
	err := h.c.Store.Tx(ctx, func(ctx context.Context) error {
		app, err := h.c.Store.LockApp(ctx, in.AppID)
		if err != nil {
			return err
		}
		if app.Revision != in.Settings.Revision {
			return meeting.ErrConflict
		}
		if app.AppSettings == in.Settings {
			return nil
		}
		out.Revision++
		return h.c.Store.SaveAppSettings(ctx, in.AppID, in.Actor, in.Via, app.AppSettings, out)
	})
	if err != nil {
		return meeting.AppSettings{}, err
	}
	return out, nil
}

// UpdateSettings runs the UpdateSettings command.
func (c *Commands) UpdateSettings(ctx context.Context, cmd UpdateSettingsCmd) (meeting.AppSettings, error) {
	return c.init().updateSettings.Handle(ctx, cmd)
}
