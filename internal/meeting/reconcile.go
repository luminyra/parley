package meeting

import (
	"context"
	"errors"
	"fmt"

	"time"

	"github.com/jackc/pgx/v5"
	"github.com/luminyra/parley/internal/media"
)

func (s Service) reconcile(ctx context.Context, tx pgx.Tx, ss Session) error {
	snapshot, e := s.Media.Snapshot(ctx, ss.ID)
	if e != nil {
		return e
	}
	at := time.Now().UTC()
	seen := []string{}
	identities := []string{}
	joins := []time.Time{}
	dirty := []string{}
	online := []string{}
	rows, e := tx.Query(ctx, `SELECT id::text,name,state,muted,apply_after IS NOT NULL FROM parley_guests WHERE session_id=$1`, ss.ID)
	if e != nil {
		return e
	}
	gs, e := pgx.CollectRows(rows, pgx.RowToStructByPos[Guest])
	if e != nil {
		return e
	}
	guests := make(map[string]Guest, len(gs))
	for _, g := range gs {
		guests["g-"+g.ID] = g
	}
	for _, p := range snapshot.Connections {
		g, known := guests[p.Identity]
		if known {
			if g.State != "admitted" || p.Access != media.GuestProfile(g.Muted || ss.AllMuted) {
				dirty = append(dirty, g.ID)
			}
			if g.State != "admitted" {
				continue
			}
			online = append(online, g.ID)
		} else if p.Identity != "u-"+ss.Owner {
			continue
		}
		seen = append(seen, p.ID)
		join := at
		if !p.JoinedAt.IsZero() {
			join = p.JoinedAt
		}
		joins = append(joins, join)
		identities = append(identities, p.Identity)
	}
	if len(dirty) > 0 {
		if _, e = tx.Exec(ctx, `UPDATE parley_guests SET apply_after=coalesce(apply_after,now()) WHERE session_id=$1 AND id::text=ANY($2::text[])`, ss.ID, dirty); e != nil {
			return e
		}
	}
	if len(seen) > 0 {
		if _, e = tx.Exec(ctx, `INSERT INTO parley_presences(session_id,sid,identity,joined_at) SELECT s.id,p.sid,p.identity,greatest(p.joined_at,s.created_at) FROM parley_sessions s CROSS JOIN unnest($2::text[],$3::text[],$4::timestamptz[]) AS p(sid,identity,joined_at) WHERE s.id=$1 ON CONFLICT(session_id,sid) DO UPDATE SET left_at=NULL,joined_at=LEAST(parley_presences.joined_at,EXCLUDED.joined_at)`, ss.ID, seen, identities, joins); e != nil {
			return e
		}
	}
	if _, e = tx.Exec(ctx, `UPDATE parley_presences SET left_at=GREATEST(joined_at,$2) WHERE session_id=$1 AND left_at IS NULL AND NOT(sid=ANY($3::text[]))`, ss.ID, at, seen); e != nil {
		return e
	}
	// Online clears the timer; first confirmed absence starts it. Never reset it
	// on polling for a ticket, repeated admits, or an out-of-order old SID leave.
	if _, e = tx.Exec(ctx, `UPDATE parley_guests SET absent_since=CASE WHEN id::text=ANY($2::text[]) THEN NULL ELSE coalesce(absent_since,now()) END WHERE session_id=$1 AND state='admitted'`, ss.ID, online); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `UPDATE parley_guests SET state='releasing',apply_after=now() WHERE session_id=$1 AND state='admitted' AND absent_since<=now()-interval '2 minutes'`, ss.ID); e != nil {
		return e
	}
	_, e = tx.Exec(ctx, `UPDATE parley_sessions SET media_started=media_started OR $2,missing_since=CASE WHEN $2 OR NOT media_started THEN NULL ELSE coalesce(missing_since,now()) END, ended_at=CASE WHEN NOT $2 AND media_started AND missing_since<=now()-interval '2 minutes' THEN now() ELSE ended_at END WHERE id=$1`, ss.ID, snapshot.Exists)
	return e
}

type job struct{ App, Session, Guest string }

// Claim with a retry deadline, then process under the same per-session lock as
// HTTP. Multiple replicas may work different rooms; abandoned claims expire.
func (s Service) runBatch(ctx context.Context, controls bool) error {
	query := `WITH pick AS (SELECT id FROM parley_sessions WHERE ended_at IS NULL AND expires_at>now() AND check_after<=now() ORDER BY check_after,id LIMIT 32 FOR UPDATE SKIP LOCKED) UPDATE parley_sessions s SET check_after=now()+interval '30 seconds' FROM pick WHERE s.id=pick.id RETURNING app_id,s.id::text,''::text`
	if controls {
		query = `WITH pick AS (SELECT g.id,s.app_id FROM parley_guests g JOIN parley_sessions s ON s.id=g.session_id WHERE s.ended_at IS NULL AND s.expires_at>now() AND g.apply_after<=now() ORDER BY g.apply_after,g.id LIMIT 64 FOR UPDATE OF g SKIP LOCKED) UPDATE parley_guests g SET apply_after=now()+interval '5 seconds' FROM pick WHERE g.id=pick.id RETURNING pick.app_id,g.session_id::text,g.id::text`
	}
	rows, e := s.DB.Query(ctx, query)
	if e != nil {
		return e
	}
	jobs, e := pgx.CollectRows(rows, pgx.RowToStructByPos[job])
	if e != nil {
		return e
	}
	var first error
	for _, j := range jobs {
		op, cancel := context.WithTimeout(ctx, 6*time.Second)
		e = s.withSession(op, j.App, j.Session, func(tx pgx.Tx, ss Session) error {
			if ss.Closed {
				return nil
			}
			if controls {
				return s.apply(op, tx, ss, j.Guest)
			}
			return s.reconcile(op, tx, ss)
		})
		cancel()
		if e != nil && first == nil {
			first = fmt.Errorf("session %s: %w", j.Session, e)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return first
}
func (s Service) Reconcile(ctx context.Context) error {
	scan := s.runBatch(ctx, false)
	return errors.Join(scan, s.runBatch(ctx, true))
}
