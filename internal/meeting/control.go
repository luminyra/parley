package meeting

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/luminyra/parley/internal/media"
)

func (s Service) issue(ctx context.Context, tx pgx.Tx, ss Session, id, name, role string, muted bool) (any, error) {
	out, e := s.Media.Issue(ctx, media.Join{SessionID: ss.ID, Capacity: ss.Capacity, Identity: id, Name: name, Role: role, Microphone: !muted, ScreenShare: role == "host"})
	if errors.Is(e, media.ErrUnavailable) {
		return nil, unavailable
	}
	if e != nil {
		return nil, e
	}
	_, e = tx.Exec(ctx, `UPDATE parley_sessions SET media_started=true,missing_since=NULL WHERE id=$1`, ss.ID)
	return out, e
}

// All guest transitions take the session lock (also used for the capacity check).
// apply_after is a durable, coalescing job, not evidence that the SFU has acted.
func moderate(ctx context.Context, tx pgx.Tx, sid, gid, cmd string) (any, error) {
	var state string
	var muted, pending bool
	if e := tx.QueryRow(ctx, `SELECT state,muted,apply_after IS NOT NULL FROM parley_guests WHERE session_id=$1 AND id=$2`, sid, gid).Scan(&state, &muted, &pending); e != nil {
		return nil, e
	}
	switch cmd {
	case "remove":
		if state != "removing" && state != "removed" {
			if state != "admitted" && state != "releasing" {
				return nil, conflict
			}
			state = "removing"
			pending = true
		}
	case "leave":
		if state != "waiting" && state != "releasing" {
			if state != "admitted" {
				return nil, forbidden
			}
			state = "releasing"
			pending = true
		}
	case "mute", "unmute":
		if state != "admitted" {
			return nil, conflict
		}
		if want := cmd == "mute"; want != muted {
			muted = want
			pending = true
		}
	default:
		return nil, invalid
	}
	_, e := tx.Exec(ctx, `UPDATE parley_guests SET state=$2, muted=$3,apply_after=CASE WHEN $4 THEN now() ELSE NULL END WHERE id=$1`, gid, state, muted, pending)
	return map[string]any{"state": state, "muted": muted, "mediaPending": pending}, e
}
func (s Service) leave(r *http.Request) (out any, err error) {
	k, e := bearer(r, "parley_guest_")
	if e != nil {
		return nil, e
	}
	ctx := r.Context()
	var app, sid, gid string
	if e = s.DB.QueryRow(ctx, `SELECT app_id,s.id::text,g.id::text FROM parley_guests g JOIN parley_sessions s ON g.session_id=s.id WHERE credential=$1`, hash(k)).Scan(&app, &sid, &gid); e != nil {
		return nil, e
	}
	err = s.withSession(ctx, app, sid, func(tx pgx.Tx, ss Session) error {
		if ss.Closed {
			return closed
		}
		out, e = moderate(ctx, tx, sid, gid, "leave")
		return e
	})
	return
}

// Advance one desired state only after the corresponding media operation succeeds.
// Retrying is safe even after a process crash between RPC success and commit.
func (s Service) apply(ctx context.Context, tx pgx.Tx, ss Session, gid string) error {
	var state string
	var muted bool
	e := tx.QueryRow(ctx, `SELECT state,muted FROM parley_guests WHERE id=$1 AND session_id=$2 AND apply_after IS NOT NULL`, gid, ss.ID).Scan(&state, &muted)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil
	}
	if e != nil {
		return e
	}
	id := "g-" + gid
	var wait time.Duration
	switch state {
	case "admitted":
		wait, e = s.Media.SetGuestMuted(ctx, ss.ID, id, muted || ss.AllMuted)
	case "removed", "removing", "releasing", "waiting", "denied", "invited":
		wait, e = s.Media.Remove(ctx, ss.ID, id)
		if state == "removing" {
			state = "removed"
		} else if state == "releasing" {
			state = "waiting"
		}
	default:
		return conflict
	}
	if e != nil {
		return e
	}
	_, e = tx.Exec(ctx, `UPDATE parley_guests SET state=$2,apply_after=NULL,ticket_after=CASE WHEN $3::float8>0 THEN clock_timestamp()+$3::float8*interval '1 second' ELSE ticket_after END WHERE id=$1`, gid, state, wait.Seconds())
	return e
}

// A room-wide ban is independent of each guest's own ban and never opens a microphone.
func microphonePolicy(r *http.Request, tx pgx.Tx, s Session) (any, error) {
	if s.Closed {
		return nil, closed
	}
	var in struct {
		Muted *bool `json:"muted"`
	}
	if e := body(r, &in); e != nil || in.Muted == nil {
		return nil, invalid
	}
	if s.AllMuted != *in.Muted {
		if _, e := tx.Exec(r.Context(), `UPDATE parley_sessions SET all_muted=$2 WHERE id=$1`, s.ID, *in.Muted); e != nil {
			return nil, e
		}
		if _, e := tx.Exec(r.Context(), `UPDATE parley_guests SET apply_after=now() WHERE session_id=$1 AND state='admitted'`, s.ID); e != nil {
			return nil, e
		}
	}
	return map[string]bool{"allMuted": *in.Muted}, nil
}
