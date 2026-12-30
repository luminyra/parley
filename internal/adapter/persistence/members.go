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

func (s *Store) ActivateMember(ctx context.Context, sessionID, userID string, generation int64) error {
	_, err := s.q(ctx).Exec(
		ctx,
		`INSERT INTO parley_members(session_id,user_id,state,generation) VALUES($1,$2,'active',$3) ON CONFLICT(session_id,user_id) DO UPDATE SET state='active',generation=excluded.generation WHERE parley_members.state<>'active'`,
		sessionID, userID, generation,
	)
	return err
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

// QueueMemberDisconnect raises the member's generation to one observed on the
// node, so that removing up to that generation reaches the observed connection.
func (s *Store) QueueMemberDisconnect(ctx context.Context, sessionID, userID string, state meeting.MemberState, observed int64) error {
	_, err := s.q(ctx).Exec(
		ctx,
		`INSERT INTO parley_members(session_id,user_id,state,disconnect_pending,generation) VALUES($1,$2,$3,true,GREATEST(1,$4::bigint))
 ON CONFLICT(session_id,user_id) DO UPDATE SET state=CASE WHEN parley_members.state='removed' THEN 'removed' ELSE excluded.state END,disconnect_pending=true,generation=GREATEST(parley_members.generation,$4::bigint)`,
		sessionID, userID, string(state), observed,
	)
	return err
}

// LeaseMemberDisconnect reserves a pending disconnect for one media call and
// returns the newest generation it covers.
func (s *Store) LeaseMemberDisconnect(ctx context.Context, sessionID, userID string) (int64, bool, error) {
	var generation int64
	err := s.q(ctx).QueryRow(ctx, `UPDATE parley_members SET apply_after=clock_timestamp()+interval '5 seconds' WHERE session_id=$1 AND user_id=$2 AND disconnect_pending RETURNING generation`, sessionID, userID).Scan(&generation)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	return generation, err == nil, err
}

func (s *Store) CompleteMemberDisconnect(ctx context.Context, sessionID, userID string, generation int64, ticketWait time.Duration) error {
	_, err := s.q(ctx).Exec(
		ctx,
		`UPDATE parley_members SET disconnect_pending=false,ticket_after=GREATEST(ticket_after,clock_timestamp()+$4::float8*interval '1 second') WHERE session_id=$1 AND user_id=$2 AND generation=$3 AND disconnect_pending`,
		sessionID, userID, generation, ticketWait.Seconds(),
	)
	return err
}
