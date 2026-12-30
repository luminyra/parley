package persistence

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/parley/internal/media"
)

const (
	// placementLock serializes the choice of a node with the reservation it is
	// based on. It is taken after any app or session lock and held briefly.
	placementLock = 7201650713
	// legacyCapacity is the limit of nodes too old to report one. It ranks them,
	// but refuses nothing: upgrading the control plane alone changes no limit.
	legacyCapacity = 128
	// A replica that stopped checking must not let one later failure count for
	// the whole time in between.
	checkGap = `interval '30 seconds'`
)

func (s *Store) PlaceRoom(ctx context.Context, nodes []string, capacity int, move *meeting.Session) (string, error) {
	if _, err := s.q(ctx).Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(placementLock)); err != nil {
		return "", err
	}
	var session *string
	if move != nil {
		session = &move.ID
	}
	// Rooms reserve their whole capacity until they end. A failing node is the
	// last resort for a new room, which can wait for it. A draining one takes none.
	var node string
	err := s.q(ctx).QueryRow(ctx, `
WITH load AS (
 SELECT c.name, n.failing_since IS NULL AS ready, coalesce(NULLIF($3::int,0),n.capacity) IS NULL AS legacy,
  coalesce(NULLIF($3::int,0),n.capacity,$4::int)-coalesce((SELECT sum(s.capacity) FROM parley_sessions s
   WHERE s.rtc_node=c.name AND s.ended_at IS NULL AND s.expires_at>now()),0) AS free
 FROM unnest($1::text[]) c(name) LEFT JOIN parley_rtc_nodes n ON n.name=c.name
 WHERE NOT (coalesce(n.draining,false) AND n.failing_since IS NULL) AND ($5::uuid IS NULL OR n.failing_since IS NULL AND n.checked_at>now()-`+checkGap+`
  AND NOT EXISTS(SELECT 1 FROM parley_moved_rooms m WHERE m.session_id=$5 AND m.rtc_node=c.name)
  AND c.name<>(SELECT rtc_node FROM parley_sessions WHERE id=$5)))
SELECT name FROM load WHERE legacy OR free>=$2 ORDER BY ready DESC,free DESC,random() LIMIT 1`,
		nodes, capacity, s.NodeCapacity, legacyCapacity, session).Scan(&node)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", meeting.ErrNoCapacity
	}
	return node, err
}

// RecordNodeStatus stores the outcome of one check. A nil status is a failure.
// One good check by any replica clears the failures seen by the others.
func (s *Store) RecordNodeStatus(ctx context.Context, node string, status *media.NodeStatus) error {
	if status == nil {
		_, err := s.q(ctx).Exec(ctx, `INSERT INTO parley_rtc_nodes AS n (name,failing_since) VALUES($1,now())
 ON CONFLICT(name) DO UPDATE SET checked_at=now(),failing_since=CASE WHEN n.checked_at<now()-`+checkGap+` THEN now() ELSE coalesce(n.failing_since,now()) END`, node)
		return err
	}
	_, err := s.q(ctx).Exec(ctx, `INSERT INTO parley_rtc_nodes(name,capacity,draining) VALUES($1,NULLIF($2::int,0),$3)
 ON CONFLICT(name) DO UPDATE SET checked_at=now(),failing_since=NULL,capacity=excluded.capacity,draining=excluded.draining`, node, status.Capacity, status.Draining)
	return err
}

// IsNodeLost reports whether the node has failed every check for the given time.
// One that announced its shutdown is lost with the first failure. It also locks the observation, so that a node which just answered is
// not declared lost by the same transaction.
func (s *Store) IsNodeLost(ctx context.Context, node string, after time.Duration) (bool, error) {
	var lost bool
	err := s.q(ctx).QueryRow(ctx, `SELECT coalesce(draining OR failing_since<=now()-$2::float8*interval '1 second',false) AND failing_since IS NOT NULL AND checked_at>now()-`+checkGap+` FROM parley_rtc_nodes WHERE name=$1 FOR SHARE`, node, after.Seconds()).Scan(&lost)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return lost, err
}

// NodesInUse lists the nodes with open rooms, configured or not.
func (s *Store) NodesInUse(ctx context.Context) ([]string, error) {
	rows, err := s.q(ctx).Query(ctx, `SELECT DISTINCT rtc_node FROM parley_sessions WHERE ended_at IS NULL AND expires_at>now()`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// OpenSessionsOn lists rooms to move, those in use first.
func (s *Store) OpenSessionsOn(ctx context.Context, node string, limit int) ([]meeting.ReconcileJob, error) {
	rows, err := s.q(ctx).Query(ctx, `SELECT app_id,id::text,''::text FROM parley_sessions WHERE rtc_node=$1 AND ended_at IS NULL AND expires_at>now() ORDER BY media_started DESC,capacity,created_at DESC,id LIMIT $2`, node, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[meeting.ReconcileJob])
}

// MoveSession assigns a room to another node under a new epoch and remembers
// the old one. Participants get a full window to reconnect.
func (s *Store) MoveSession(ctx context.Context, from meeting.Session, node string) error {
	if _, err := s.q(ctx).Exec(ctx, `INSERT INTO parley_moved_rooms(session_id,media_epoch,rtc_node,managed) VALUES($1,$2,$3,$4)`, from.ID, from.Epoch, from.Node, from.IsManaged()); err != nil {
		return err
	}
	if _, err := s.q(ctx).Exec(ctx, `UPDATE parley_guests SET absent_since=now() WHERE session_id=$1 AND state='admitted'`, from.ID); err != nil {
		return err
	}
	_, err := s.q(ctx).Exec(ctx, `UPDATE parley_sessions SET rtc_node=$2,media_epoch=media_epoch+1,missing_since=NULL,check_after=now() WHERE id=$1`, from.ID, node)
	return err
}

// ExpireMovedRooms forgets rooms that a node has not given back within a day: a
// process that was gone for so long does not hold them any more.
func (s *Store) ExpireMovedRooms(ctx context.Context) error {
	_, err := s.q(ctx).Exec(ctx, `DELETE FROM parley_moved_rooms WHERE moved_at<now()-interval '1 day'`)
	return err
}

func (s *Store) ClaimMovedRooms(ctx context.Context, node string, limit int) ([]meeting.CleanupJob, error) {
	rows, err := s.q(ctx).Query(
		ctx,
		`WITH pick AS (SELECT session_id,media_epoch FROM parley_moved_rooms WHERE rtc_node=$1 AND cleanup_after<=now() ORDER BY cleanup_after LIMIT $2 FOR UPDATE SKIP LOCKED) UPDATE parley_moved_rooms m SET `+cleanupLease+` FROM pick WHERE m.session_id=pick.session_id AND m.media_epoch=pick.media_epoch RETURNING m.session_id::text,rtc_node,m.media_epoch,managed,true,cleanup_after`,
		node, limit,
	)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[meeting.CleanupJob])
}

func (s *Store) CompleteMovedRoom(ctx context.Context, job meeting.CleanupJob) error {
	_, err := s.q(ctx).Exec(ctx, `DELETE FROM parley_moved_rooms WHERE session_id=$1 AND media_epoch=$2`, job.SessionID, job.Epoch)
	return err
}
