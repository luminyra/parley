package livekit

import (
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/webhook"
	"github.com/luminyra/parley/internal/media"
)

// DecodePresence verifies the original signed bytes before normalizing them.
// A nil event without an error is a verified event unrelated to Parley presence.
func (a *Adapter) DecodePresence(r *http.Request) (*media.Presence, error) {
	ev, e := webhook.ReceiveWebhookEvent(r, auth.NewSimpleKeyProvider(a.key, a.secret))
	if e != nil {
		return nil, media.ErrUnverifiedEvent
	}
	if ev.Event != "participant_joined" && ev.Event != "participant_left" {
		return nil, nil
	}
	raw, ok := strings.CutPrefix(ev.Room.GetName(), prefix)
	if !ok {
		return nil, nil
	}
	sid, e := uuid.Parse(raw)
	if e != nil {
		return nil, nil
	}
	p := ev.Participant
	if p.GetSid() == "" || ev.CreatedAt <= 0 {
		return nil, media.ErrInvalidEvent
	}
	at := time.Unix(ev.CreatedAt, 0)
	out := &media.Presence{SessionID: sid.String(), ConnectionID: p.Sid, Identity: p.Identity, JoinedAt: at}
	if p.JoinedAt > 0 && p.JoinedAt <= ev.CreatedAt {
		out.JoinedAt = time.Unix(p.JoinedAt, 0)
	}
	if ev.Event == "participant_left" {
		out.LeftAt = &at
	}
	return out, nil
}
