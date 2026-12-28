package meeting

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/luminyra/parley/internal/media"
)

// A SID denotes a physical connection. A delayed join must never reopen a closed SID.
// In shared clusters ignore rooms and participant kinds that Parley does not own.
func (s Service) Observe(ctx context.Context, p media.Presence) error {
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		var owner string
		err := tx.QueryRow(ctx, `SELECT owner_id FROM parley_sessions WHERE id=$1 FOR UPDATE`, p.SessionID).Scan(&owner)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		gid := ""
		admitted := false
		if p.Identity != "u-"+owner {
			raw, ok := strings.CutPrefix(p.Identity, "g-")
			if !ok {
				return nil
			}
			id, err := uuid.Parse(raw)
			if err != nil {
				return nil
			}
			gid = id.String()
			if err = tx.QueryRow(ctx, `SELECT state='admitted' FROM parley_guests WHERE id=$1 AND session_id=$2`, gid, p.SessionID).Scan(&admitted); errors.Is(err, pgx.ErrNoRows) {
				return nil
			} else if err != nil {
				return err
			}
			if !admitted && p.LeftAt == nil {
				_, err = tx.Exec(ctx, `UPDATE parley_guests SET apply_after=coalesce(apply_after,now()) WHERE id=$1 AND state IN ('removed','removing','releasing')`, gid)
				return err
			}
		}
		var open bool
		err = tx.QueryRow(ctx, `INSERT INTO parley_presences(session_id,sid,identity,joined_at,left_at)
 SELECT id,$2,$3,GREATEST($4,created_at),$5 FROM parley_sessions WHERE id=$1
 ON CONFLICT(session_id,sid) DO UPDATE SET joined_at=LEAST(parley_presences.joined_at,excluded.joined_at),left_at=LEAST(parley_presences.left_at,excluded.left_at) RETURNING left_at IS NULL`, p.SessionID, p.ConnectionID, p.Identity, p.JoinedAt, p.LeftAt).Scan(&open)
		if err != nil || !admitted {
			return err
		}
		if open {
			_, err = tx.Exec(ctx, `UPDATE parley_guests SET absent_since=NULL WHERE id=$1`, gid)
		} else if p.LeftAt != nil {
			_, err = tx.Exec(ctx, `UPDATE parley_guests SET absent_since=coalesce(absent_since,now()) WHERE id=$1 AND NOT EXISTS(SELECT 1 FROM parley_presences WHERE session_id=$2 AND identity=$3 AND left_at IS NULL)`, gid, p.SessionID, p.Identity)
		}
		return err
	})
}

// This is operational usage, not a billing source: a lost webhook needs reconciliation.
func (s Service) usage(r *http.Request, app string) (any, error) {
	day, e := time.Parse(time.DateOnly, r.URL.Query().Get("day"))
	if e != nil || day.Year() < 2000 || day.Year() > 9998 {
		return nil, invalid
	}
	next := day.AddDate(0, 0, 1)
	var started, conns, seconds int64
	e = s.DB.QueryRow(r.Context(), `SELECT (SELECT count(*) FROM parley_sessions WHERE app_id=$1 AND created_at>=$2 AND created_at<$3),count(*),coalesce(floor(sum(extract(epoch from (LEAST(finish,$3)-GREATEST(joined_at,$2))))),0)::bigint FROM
 (SELECT p.joined_at,LEAST(p.left_at,s.ended_at,s.expires_at,now()) AS finish FROM parley_presences p JOIN parley_sessions s ON p.session_id=s.id WHERE s.app_id=$1 AND s.created_at<$3 AND s.expires_at>$2) spans WHERE joined_at<$3 AND finish>$2 AND finish>joined_at`, app, day, next).Scan(&started, &conns, &seconds)
	return map[string]any{"day": day.Format(time.DateOnly), "sessionsCreated": started, "observedConnections": conns, "observedParticipantSeconds": seconds}, e
}
