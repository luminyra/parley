package meeting

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/luminyra/parley/internal/media"
)

// Both transports use the same credential lookup and the same locked session operations.
func (s Service) authenticateBackend(ctx context.Context, auth []string) (string, error) {
	if len(auth) != 1 {
		return "", unauthorized
	}
	k, ok := strings.CutPrefix(auth[0], "Bearer ")
	if !ok || !strings.HasPrefix(k, "parley_sk_") || len(k) != len("parley_sk_")+43 {
		return "", unauthorized
	}
	var app string
	e := s.DB.QueryRow(ctx, `SELECT id FROM parley_apps WHERE key_hash=$1`, hash(k)).Scan(&app)
	if errors.Is(e, pgx.ErrNoRows) {
		return "", unauthorized
	}
	return app, e
}

type invitation struct {
	ID      string    `json:"guestId"`
	Secret  string    `json:"invitation"`
	Expires time.Time `json:"expiresAt"`
}
type guestControl struct {
	State   string `json:"state"`
	Muted   *bool  `json:"muted,omitempty"`
	Pending *bool  `json:"mediaPending,omitempty"`
}
type dailyUsage struct {
	Day         string `json:"day"`
	Sessions    int64  `json:"sessionsCreated"`
	Connections int64  `json:"observedConnections"`
	Seconds     int64  `json:"observedParticipantSeconds"`
}

func (s Service) hostTicket(ctx context.Context, tx pgx.Tx, ss Session) (*media.Ticket, error) {
	if ss.Closed {
		return nil, closed
	}
	return s.issue(ctx, tx, ss, "u-"+ss.Owner, ss.Owner, "host", false)
}
func endSession(ctx context.Context, tx pgx.Tx, ss Session) error {
	_, e := tx.Exec(ctx, `UPDATE parley_sessions SET ended_at=coalesce(ended_at,now()) WHERE id=$1`, ss.ID)
	return e
}
func invite(ctx context.Context, tx pgx.Tx, s Session) (*invitation, error) {
	if s.Closed {
		return nil, closed
	}
	var n int
	if e := tx.QueryRow(ctx, `SELECT count(*) FROM parley_guests WHERE session_id=$1`, s.ID).Scan(&n); e != nil {
		return nil, e
	}
	if n >= 500 {
		return nil, quota
	}
	k := secret("parley_inv_")
	var id string
	var exp time.Time
	e := tx.QueryRow(ctx, `INSERT INTO parley_guests(id,session_id,invitation,state) VALUES(gen_random_uuid(),$1,$2,'invited') RETURNING id::text,invite_until`, s.ID, hash(k)).Scan(&id, &exp)
	return &invitation{id, k, exp}, e
}
func guests(ctx context.Context, tx pgx.Tx, s Session) ([]Guest, error) {
	rows, e := tx.Query(ctx, `SELECT id::text,name,state,muted,apply_after IS NOT NULL FROM parley_guests WHERE session_id=$1 ORDER BY id`, s.ID)
	if e != nil {
		return nil, e
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Guest])
}
func decide(ctx context.Context, tx pgx.Tx, s Session, gid, cmd string) (*guestControl, error) {
	if s.Closed {
		return nil, closed
	}
	id, e := uuid.Parse(gid)
	if e != nil {
		return nil, missing
	}
	state := "admitted"
	switch cmd {
	case "remove", "mute", "unmute":
		return moderate(ctx, tx, s.ID, id.String(), cmd)
	case "admit":
	case "deny":
		state = "denied"
	default:
		return nil, missing
	}
	var old string
	if e := tx.QueryRow(ctx, `SELECT state FROM parley_guests WHERE id=$1 AND session_id=$2`, id.String(), s.ID).Scan(&old); e != nil {
		return nil, e
	}
	if old != state {
		if old != "waiting" {
			return nil, conflict
		}
		if state == "admitted" {
			var n int
			if e := tx.QueryRow(ctx, `SELECT count(*) FROM parley_guests WHERE session_id=$1 AND state IN ('admitted','removing','releasing')`, s.ID).Scan(&n); e != nil {
				return nil, e
			}
			if n+1 >= s.Capacity {
				return nil, full
			}
		}
		if _, e := tx.Exec(ctx, `UPDATE parley_guests SET state=$2,absent_since=now() WHERE id=$1`, id.String(), state); e != nil {
			return nil, e
		}
	}
	return &guestControl{State: state}, nil
}

func setMicrophone(ctx context.Context, tx pgx.Tx, s Session, muted bool) error {
	if s.Closed {
		return closed
	}
	if s.AllMuted != muted {
		if _, e := tx.Exec(ctx, `UPDATE parley_sessions SET all_muted=$2 WHERE id=$1`, s.ID, muted); e != nil {
			return e
		}
		if _, e := tx.Exec(ctx, `UPDATE parley_guests SET apply_after=now() WHERE session_id=$1 AND state='admitted'`, s.ID); e != nil {
			return e
		}
	}
	return nil
}
