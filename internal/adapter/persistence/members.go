package persistence

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/luminyra/parley/internal/domain/meeting"
)

func (s *Store) Member(ctx context.Context, sessionID, userID string) (meeting.Member, bool, error) {
	m := meeting.Member{SessionID: sessionID, UserID: userID}
	var state string
	err := s.q(ctx).QueryRow(
		ctx,
		`SELECT generation,state,disconnect_pending,disconnect_pending OR coalesce(ticket_after>clock_timestamp(),false) FROM parley_members WHERE session_id=$1 AND user_id=$2`,
		sessionID, userID,
	).Scan(&m.Generation, &state, &m.DisconnectPending, &m.TicketBlocked)
	if errors.Is(err, pgx.ErrNoRows) {
		return meeting.Member{}, false, nil
	}
	if err != nil {
		return meeting.Member{}, false, err
	}
	m.State = meeting.MemberState(state)
	return m, true, nil
}

func (s *Store) CountOccupiedNonOwnerMembers(ctx context.Context, sessionID, ownerID string) (int, error) {
	var n int
	err := s.q(ctx).QueryRow(ctx, `SELECT count(*) FROM parley_members WHERE session_id=$1 AND user_id<>$2 AND (state='active' OR disconnect_pending)`, sessionID, ownerID).Scan(&n)
	return n, err
}

func (s *Store) ActivateMember(ctx context.Context, sessionID, userID string) (int64, error) {
	var generation int64
	err := s.q(ctx).QueryRow(
		ctx,
		`INSERT INTO parley_members(session_id,user_id,state) VALUES($1,$2,'active') ON CONFLICT(session_id,user_id) DO UPDATE SET state='active',generation=parley_members.generation+1 RETURNING generation`,
		sessionID, userID,
	).Scan(&generation)
	return generation, err
}

func (s *Store) IsMemberAuthorized(ctx context.Context, sessionID, userID string, generation int64) (bool, error) {
	var active bool
	err := s.q(ctx).QueryRow(
		ctx,
		`SELECT EXISTS(SELECT FROM parley_members WHERE session_id=$1 AND user_id=$2 AND state='active' AND generation=$3 AND NOT disconnect_pending)`,
		sessionID, userID, generation,
	).Scan(&active)
	return active, err
}

func (s *Store) IsMemberActive(ctx context.Context, sessionID, userID string) (bool, error) {
	var active bool
	err := s.q(ctx).QueryRow(ctx, `SELECT EXISTS(SELECT FROM parley_members WHERE session_id=$1 AND user_id=$2 AND state='active')`, sessionID, userID).Scan(&active)
	return active, err
}

func (s *Store) ListSessionMembers(ctx context.Context, sessionID string) (map[string]meeting.Member, error) {
	rows, err := s.q(ctx).Query(ctx, `SELECT user_id,state,generation FROM parley_members WHERE session_id=$1`, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]meeting.Member)
	for rows.Next() {
		var uid, state string
		var gen int64
		if err := rows.Scan(&uid, &state, &gen); err != nil {
			return nil, err
		}
		out[uid] = meeting.Member{
			SessionID:  sessionID,
			UserID:     uid,
			State:      meeting.MemberState(state),
			Generation: gen,
		}
	}
	return out, rows.Err()
}

func (s *Store) QueueMemberDisconnect(ctx context.Context, sessionID, userID string, state meeting.MemberState) error {
	_, err := s.q(ctx).Exec(
		ctx,
		`INSERT INTO parley_members(session_id,user_id,state,disconnect_pending) VALUES($1,$2,$3,true)
 ON CONFLICT(session_id,user_id) DO UPDATE SET state=CASE WHEN parley_members.state='removed' THEN 'removed' ELSE excluded.state END,disconnect_pending=true`,
		sessionID, userID, string(state),
	)
	return err
}

func (s *Store) IsMemberDisconnectPending(ctx context.Context, sessionID, userID string) (bool, error) {
	var pending bool
	err := s.q(ctx).QueryRow(ctx, `SELECT disconnect_pending FROM parley_members WHERE session_id=$1 AND user_id=$2`, sessionID, userID).Scan(&pending)
	return pending, mapErr(err)
}

func (s *Store) CompleteMemberDisconnect(ctx context.Context, sessionID, userID string, ticketWait time.Duration) error {
	_, err := s.q(ctx).Exec(
		ctx,
		`UPDATE parley_members SET disconnect_pending=false,ticket_after=GREATEST(ticket_after,clock_timestamp()+$3::float8*interval '1 second') WHERE session_id=$1 AND user_id=$2`,
		sessionID, userID, ticketWait.Seconds(),
	)
	return err
}
