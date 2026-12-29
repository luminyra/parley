package persistence

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/luminyra/parley/internal/domain/meeting"
)

// Owners and authorized members have application identities. Guest credentials
// and transient RTC connections do not establish an application identity.
const roomPeopleCTE = `WITH room AS (SELECT id,owner_id FROM parley_sessions WHERE app_id=$1 AND id=$2),
 people AS (SELECT owner_id AS identity, true AS owner FROM room
 UNION ALL SELECT m.user_id,false FROM parley_members m JOIN room ON room.id=m.session_id WHERE m.user_id<>room.owner_id) `

func (s *Store) DailyUsage(ctx context.Context, appID, dayLabel string, start, end time.Time) (meeting.DailyUsage, error) {
	var started, conns, seconds int64
	err := s.q(ctx).QueryRow(
		ctx,
		`SELECT (SELECT count(*) FROM parley_sessions WHERE app_id=$1 AND created_at>=$2 AND created_at<$3),count(*),coalesce(floor(sum(extract(epoch from (LEAST(finish,$3)-GREATEST(joined_at,$2))))),0)::bigint FROM
 (SELECT p.joined_at,LEAST(p.left_at,s.ended_at,s.expires_at,now()) AS finish FROM parley_presences p JOIN parley_sessions s ON p.session_id=s.id WHERE s.app_id=$1 AND s.created_at<$3 AND s.expires_at>$2) spans WHERE joined_at<$3 AND finish>$2 AND finish>joined_at`,
		appID, start, end,
	).Scan(&started, &conns, &seconds)
	if err != nil {
		return meeting.DailyUsage{}, err
	}
	return meeting.DailyUsage{
		Day:         dayLabel,
		Sessions:    started,
		Connections: conns,
		Seconds:     seconds,
	}, nil
}

func (s *Store) AdminOverview(ctx context.Context, appID, usageDay string, dayStart, dayEnd time.Time) (meeting.AdminOverview, error) {
	var maxOpen, open int
	if err := s.q(ctx).QueryRow(
		ctx,
		"SELECT max_open,(SELECT count(*) FROM parley_sessions WHERE app_id=$1 AND ended_at IS NULL AND expires_at>now()) FROM parley_apps WHERE id=$1",
		appID,
	).Scan(&maxOpen, &open); err != nil {
		return meeting.AdminOverview{}, mapErr(err)
	}
	usage, err := s.DailyUsage(ctx, appID, usageDay, dayStart, dayEnd)
	if err != nil {
		return meeting.AdminOverview{}, err
	}
	rows, err := s.q(ctx).Query(ctx, `
		SELECT id::text, title, created_at, capacity,
		       CASE WHEN ended_at IS NOT NULL THEN 'ended'
		            WHEN expires_at <= now() THEN 'expired'
		            ELSE 'open' END
		FROM parley_sessions
		WHERE app_id = $1
		ORDER BY created_at DESC, id DESC
		LIMIT 50`, appID)
	if err != nil {
		return meeting.AdminOverview{}, err
	}
	sessions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[meeting.AdminSessionSummary])
	if err != nil {
		return meeting.AdminOverview{}, err
	}
	if sessions == nil {
		sessions = []meeting.AdminSessionSummary{}
	}
	return meeting.AdminOverview{
		Usage:        usage,
		Sessions:     sessions,
		MaxOpen:      maxOpen,
		OpenSessions: open,
	}, nil
}

func (s *Store) AdminSessions(ctx context.Context, filter meeting.AdminSessionFilter, pageSize int) (meeting.AdminSessionsPage, error) {
	args := []any{filter.AppID, string(filter.Kind), string(filter.Status), filter.Search, filter.Before, pageSize + 1}
	userFilter := ""
	if filter.WardUserID != "" {
		// Start with linked identities. A person may own and attend the same room.
		userFilter = ` AND s.id IN (
      WITH identities AS (SELECT identity FROM parley_user_links WHERE app_id=$1 AND ward_user_id=$7::uuid)
      SELECT owned.id FROM identities l JOIN parley_sessions owned ON owned.app_id=$1 AND owned.owner_id=l.identity
      UNION ALL
      SELECT m.session_id FROM identities l JOIN parley_members m ON m.user_id=l.identity)`
		args = append(args, filter.WardUserID)
	}
	rows, err := s.q(ctx).Query(ctx, `WITH rooms AS (
  SELECT id, title, created_at, expires_at, ended_at, capacity, rtc_node,
         coalesce(nullif(media_kind, ''), 'guest') AS kind,
         CASE WHEN ended_at IS NOT NULL THEN 'ended'
              WHEN expires_at <= now() THEN 'expired' ELSE 'open' END AS status
  FROM parley_sessions s WHERE s.app_id = $1`+userFilter+`
)
SELECT id::text, title, created_at, expires_at, ended_at, capacity, kind, status, rtc_node
FROM rooms r
WHERE ($2 = '' OR kind = $2) AND ($3 = '' OR status = $3)
  AND ($4 = '' OR strpos(lower(title), lower($4)) > 0 OR strpos(id::text, lower($4)) > 0)
  AND ($5 = '' OR (created_at, id) < (SELECT created_at, id FROM parley_sessions WHERE app_id = $1 AND id = nullif($5, '')::uuid))
ORDER BY created_at DESC, r.id DESC LIMIT $6`, args...)
	if err != nil {
		return meeting.AdminSessionsPage{}, err
	}
	rooms, err := pgx.CollectRows(rows, pgx.RowToStructByPos[meeting.RoomRecord])
	if err != nil {
		return meeting.AdminSessionsPage{}, err
	}
	if rooms == nil {
		rooms = []meeting.RoomRecord{}
	}
	next := ""
	if len(rooms) > pageSize {
		rooms = rooms[:pageSize]
		next = rooms[pageSize-1].ID
	}
	return meeting.AdminSessionsPage{Sessions: rooms, Next: next}, nil
}

func (s *Store) SessionPeople(ctx context.Context, appID, sessionID string, limit, offset int) (meeting.AdminPeoplePage, error) {
	rows, err := s.q(ctx).Query(
		ctx,
		roomPeopleCTE+`SELECT p.identity,p.owner,coalesce(l.ward_user_id::text,'') FROM people p LEFT JOIN parley_user_links l ON l.app_id=$1 AND l.identity=p.identity ORDER BY p.owner DESC,p.identity LIMIT $3 OFFSET $4`,
		appID, sessionID, limit+1, offset,
	)
	if err != nil {
		return meeting.AdminPeoplePage{}, err
	}
	people, err := pgx.CollectRows(rows, pgx.RowToStructByPos[meeting.RoomPerson])
	if err != nil {
		return meeting.AdminPeoplePage{}, err
	}
	if people == nil {
		people = []meeting.RoomPerson{}
	}
	more := len(people) > limit
	if more {
		people = people[:limit]
	}
	return meeting.AdminPeoplePage{People: people, More: more}, nil
}

func (s *Store) SessionHasPerson(ctx context.Context, appID, sessionID, identity string) (bool, error) {
	var found bool
	err := s.q(ctx).QueryRow(ctx, roomPeopleCTE+`SELECT EXISTS(SELECT 1 FROM people WHERE identity=$3)`, appID, sessionID, identity).Scan(&found)
	return found, err
}

func (s *Store) UpsertUserLink(ctx context.Context, appID, identity, wardUserID string) (bool, error) {
	tag, err := s.q(ctx).Exec(
		ctx,
		`INSERT INTO parley_user_links (app_id,identity,ward_user_id) VALUES ($1,$2,$3)
    ON CONFLICT (app_id,identity) DO UPDATE SET ward_user_id=excluded.ward_user_id WHERE parley_user_links.ward_user_id=excluded.ward_user_id`,
		appID, identity, wardUserID,
	)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (s *Store) DeleteUserLink(ctx context.Context, appID, identity, wardUserID string) (bool, error) {
	tag, err := s.q(ctx).Exec(ctx, `DELETE FROM parley_user_links WHERE app_id=$1 AND identity=$2 AND ward_user_id=$3`, appID, identity, wardUserID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}
