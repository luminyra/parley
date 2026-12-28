package meetings

import (
	"context"

	"github.com/luminyra/parley/internal/domain/meeting"
)

// SetMicrophonePolicyCmd updates the room-wide guest microphone ban for an invitation session.
type SetMicrophonePolicyCmd struct {
	AppID     string
	SessionID string
	Muted     bool
}

// Validate checks the session identifier.
func (c SetMicrophonePolicyCmd) Validate() error {
	if !meeting.ValidUUID(c.SessionID) {
		return meeting.ErrNotFound
	}
	return nil
}

// MicrophonePolicyResult reports the active room-wide mute policy.
type MicrophonePolicyResult struct {
	AllMuted bool `json:"allMuted"`
}

type setMicrophonePolicyHandler struct{ c *Commands }

func (h setMicrophonePolicyHandler) Handle(ctx context.Context, in SetMicrophonePolicyCmd) (MicrophonePolicyResult, error) {
	sid, err := meeting.ParseUUID(in.SessionID)
	if err != nil {
		return MicrophonePolicyResult{}, meeting.ErrNotFound
	}
	err = h.c.withSession(ctx, in.AppID, sid, func(ctx context.Context, ss meeting.Session) error {
		changed, err := ss.SetAllMuted(in.Muted)
		if err != nil {
			return err
		}
		if !changed {
			return nil
		}
		return h.c.Store.UpdateSessionAllMuted(ctx, ss.ID, in.Muted)
	})
	if err != nil {
		return MicrophonePolicyResult{}, err
	}
	return MicrophonePolicyResult{AllMuted: in.Muted}, nil
}

// SetMicrophonePolicy runs the SetMicrophonePolicy command.
func (c *Commands) SetMicrophonePolicy(ctx context.Context, appID, sessionID string, muted bool) (MicrophonePolicyResult, error) {
	return c.init().setMicrophonePolicy.Handle(ctx, SetMicrophonePolicyCmd{
		AppID:     appID,
		SessionID: sessionID,
		Muted:     muted,
	})
}
