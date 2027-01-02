package meetings

import (
	"context"
	"errors"

	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/parley/internal/media"
)

// SetSpeechCmd has the media node deliver what is said in a managed session to
// the application, or stop that.
type SetSpeechCmd struct {
	AppID     string
	SessionID string
	On        bool
}

// Validate checks the session identifier.
func (c SetSpeechCmd) Validate() error {
	if !meeting.ValidUUID(c.SessionID) {
		return meeting.ErrNotFound
	}
	return nil
}

type setSpeechHandler struct{ c *Commands }

func (h setSpeechHandler) Handle(ctx context.Context, in SetSpeechCmd) (AppliedResult, error) {
	sid, err := meeting.ParseUUID(in.SessionID)
	if err != nil {
		return AppliedResult{}, meeting.ErrNotFound
	}
	// Phase 1: commit what the application wants. The room checks bring it to the
	// node if this call does not, and to any node that the room moves to.
	var room media.Room
	var want meeting.Speech
	err = h.c.withSession(ctx, in.AppID, sid, func(ctx context.Context, ss meeting.Session) (err error) {
		if err := ss.EnsureOpenManaged(); err != nil {
			return err
		}
		room = mediaRoom(ss)
		want, err = h.c.Store.UpdateSessionSpeech(ctx, ss.ID, in.On)
		return err
	})
	if err != nil {
		return AppliedResult{}, err
	}
	// Phase 2: tell the node.
	err = h.c.applySpeech(ctx, in.AppID, room, want)
	if errors.Is(err, meeting.ErrSpeechUnsupported) {
		if !in.On {
			return AppliedResult{Applied: true}, nil // It records nothing.
		}
		// The application was refused, so nothing may start later either.
		if err := h.c.withSession(ctx, in.AppID, sid, func(ctx context.Context, ss meeting.Session) error {
			if ss.Speech != want {
				return nil
			}
			_, err := h.c.Store.UpdateSessionSpeech(ctx, ss.ID, false)
			return err
		}); err != nil {
			return AppliedResult{}, err
		}
	}
	if err != nil {
		return AppliedResult{}, err
	}
	return AppliedResult{Applied: true}, nil
}

// applySpeech brings the node to the state of the session. Repeating it is
// harmless: the node keeps a newer one.
func (c *Commands) applySpeech(ctx context.Context, appID string, room media.Room, want meeting.Speech) error {
	if c.Media == nil {
		return meeting.ErrMediaUnavailable
	}
	err := c.Media.Speech(ctx, room, media.Speech(want))
	if errors.Is(err, media.ErrSpeechUnsupported) {
		return meeting.ErrSpeechUnsupported
	}
	if err != nil {
		return meeting.ErrMediaUnavailable
	}
	ended := false
	err = c.withSession(ctx, appID, room.SessionID, func(ctx context.Context, ss meeting.Session) error {
		if ss.Closed {
			// The node may have taken this after it closed the room.
			ended = true
			return c.Store.RequeueSessionCleanup(ctx, ss.ID)
		}
		if mediaRoom(ss) != room {
			return meeting.ErrMediaUnavailable // Moved: the other node learns it from a room check.
		}
		return nil
	})
	if err == nil && ended {
		return meeting.ErrSessionEnded
	}
	return err
}

// SetSpeech runs the SetSpeech command.
func (c *Commands) SetSpeech(ctx context.Context, appID, sessionID string, on bool) (AppliedResult, error) {
	return c.init().setSpeech.Handle(ctx, SetSpeechCmd{AppID: appID, SessionID: sessionID, On: on})
}
