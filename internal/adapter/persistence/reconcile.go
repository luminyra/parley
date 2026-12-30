package persistence

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/luminyra/parley/internal/domain/meeting"
)

func (s *Store) SyncPresences(ctx context.Context, sessionID string, presences []meeting.ObservedPresence, at time.Time) error {
	seen := make([]string, len(presences))
	identities := make([]string, len(presences))
	joins := make([]time.Time, len(presences))
	for i, p := range presences {
		seen[i] = p.SID
		identities[i] = p.Identity
		joins[i] = p.JoinedAt
	}
	if len(seen) > 0 {
		if _, err := s.q(ctx).Exec(
			ctx,
			`INSERT INTO parley_presences(session_id,sid,identity,joined_at) SELECT s.id,p.sid,p.identity,greatest(p.joined_at,s.created_at) FROM parley_sessions s CROSS JOIN unnest($2::text[],$3::text[],$4::timestamptz[]) AS p(sid,identity,joined_at) WHERE s.id=$1 ON CONFLICT(session_id,sid) DO UPDATE SET left_at=NULL,joined_at=LEAST(parley_presences.joined_at,EXCLUDED.joined_at)`,
			sessionID, seen, identities, joins,
		); err != nil {
			return err
		}
	}
	_, err := s.q(ctx).Exec(ctx, `UPDATE parley_presences SET left_at=GREATEST(joined_at,$2) WHERE session_id=$1 AND left_at IS NULL AND NOT(sid=ANY($3::text[]))`, sessionID, at, seen)
	return err
}

// ApplyGuestReconcile judges absence as of asked, the database time before the
// snapshot was requested: the snapshot says nothing about the time after it.
func (s *Store) ApplyGuestReconcile(ctx context.Context, sessionID string, plan meeting.GuestReconcilePlan, asked, at time.Time) error {
	if len(plan.DirtyGuestIDs) > 0 {
		if _, err := s.q(ctx).Exec(ctx, `UPDATE parley_guests SET apply_after=coalesce(apply_after,now()) WHERE session_id=$1 AND id::text=ANY($2::text[])`, sessionID, plan.DirtyGuestIDs); err != nil {
			return err
		}
	}
	if err := s.SyncPresences(ctx, sessionID, plan.Presences, at); err != nil {
		return err
	}
	online := plan.OnlineGuestIDs
	if online == nil {
		online = []string{}
	}
	if _, err := s.q(ctx).Exec(ctx, `UPDATE parley_guests SET absent_since=CASE WHEN id::text=ANY($2::text[]) THEN NULL ELSE coalesce(absent_since,now()) END WHERE session_id=$1 AND state='admitted'`, sessionID, online); err != nil {
		return err
	}
	if _, err := s.q(ctx).Exec(ctx, `UPDATE parley_guests SET state='releasing',apply_after=now() WHERE session_id=$1 AND state='admitted' AND absent_since<=$2::timestamptz-interval '2 minutes'`, sessionID, asked); err != nil {
		return err
	}
	_, err := s.q(ctx).Exec(ctx, `UPDATE parley_sessions SET media_started=media_started OR $2,missing_since=CASE WHEN $2 OR NOT media_started THEN NULL ELSE coalesce(missing_since,now()) END, ended_at=CASE WHEN NOT $2 AND media_started AND missing_since<=$3::timestamptz-interval '2 minutes' THEN now() ELSE ended_at END WHERE id=$1`, sessionID, plan.RoomExists, asked)
	return err
}

// dueWork selects the open or ended sessions with work of each kind that is due now.
var dueWork = map[meeting.WorkKind]string{
	meeting.WorkRoomChecks:     `SELECT DISTINCT rtc_node FROM parley_sessions WHERE ended_at IS NULL AND expires_at>now() AND check_after<=now()`,
	meeting.WorkGuestControls:  `SELECT DISTINCT s.rtc_node FROM parley_guests g JOIN parley_sessions s ON s.id=g.session_id WHERE s.ended_at IS NULL AND s.expires_at>now() AND g.apply_after<=now()`,
	meeting.WorkMemberControls: `SELECT DISTINCT s.rtc_node FROM parley_members m JOIN parley_sessions s ON s.id=m.session_id WHERE m.disconnect_pending AND m.apply_after<=now() AND s.ended_at IS NULL AND s.expires_at>now()`,
	meeting.WorkCleanup:        `SELECT DISTINCT rtc_node FROM parley_sessions WHERE ended_at IS NOT NULL AND cleaned_at IS NULL AND cleanup_after<=now()`,
	meeting.WorkMovedRooms:     `SELECT DISTINCT rtc_node FROM parley_moved_rooms WHERE cleanup_after<=now()`,
}

// NodesWithWork lists the nodes that have due work, so each is served on its own.
func (s *Store) NodesWithWork(ctx context.Context, kind meeting.WorkKind) ([]string, error) {
	rows, err := s.q(ctx).Query(ctx, dueWork[kind])
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Store) ClaimSessionChecks(ctx context.Context, node string, limit int) ([]meeting.ReconcileJob, error) {
	rows, err := s.q(ctx).Query(
		ctx,
		`WITH pick AS (SELECT id FROM parley_sessions WHERE rtc_node=$1 AND ended_at IS NULL AND expires_at>now() AND check_after<=now() ORDER BY check_after,id LIMIT $2 FOR UPDATE SKIP LOCKED) UPDATE parley_sessions s SET check_after=now()+interval '30 seconds' FROM pick WHERE s.id=pick.id RETURNING app_id,s.id::text,''::text`,
		node, limit,
	)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[meeting.ReconcileJob])
}

func (s *Store) ClaimGuestControls(ctx context.Context, node string, limit int) ([]meeting.ReconcileJob, error) {
	rows, err := s.q(ctx).Query(
		ctx,
		`WITH pick AS (SELECT g.id,s.app_id FROM parley_guests g JOIN parley_sessions s ON s.id=g.session_id WHERE s.rtc_node=$1 AND s.ended_at IS NULL AND s.expires_at>now() AND g.apply_after<=now() ORDER BY g.apply_after,g.id LIMIT $2 FOR UPDATE OF g SKIP LOCKED) UPDATE parley_guests g SET apply_after=now()+interval '5 seconds' FROM pick WHERE g.id=pick.id RETURNING pick.app_id,g.session_id::text,g.id::text`,
		node, limit,
	)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[meeting.ReconcileJob])
}

func (s *Store) ClaimMemberControls(ctx context.Context, node string, limit int) ([]meeting.ReconcileJob, error) {
	rows, err := s.q(ctx).Query(
		ctx,
		`WITH pick AS (SELECT m.session_id,m.user_id,s.app_id FROM parley_members m JOIN parley_sessions s ON s.id=m.session_id WHERE s.rtc_node=$1 AND m.disconnect_pending AND m.apply_after<=now() AND s.ended_at IS NULL AND s.expires_at>now() ORDER BY m.apply_after LIMIT $2 FOR UPDATE OF m SKIP LOCKED) UPDATE parley_members m SET apply_after=now()+interval '5 seconds' FROM pick WHERE m.session_id=pick.session_id AND m.user_id=pick.user_id RETURNING pick.app_id,m.session_id::text,m.user_id`,
		node, limit,
	)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[meeting.ReconcileJob])
}
