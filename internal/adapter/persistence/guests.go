package persistence

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/luminyra/parley/internal/domain/meeting"
)

func (s *Store) CountSessionGuests(ctx context.Context, sessionID string) (int, error) {
	var n int
	err := s.q(ctx).QueryRow(ctx, `SELECT count(*) FROM parley_guests WHERE session_id=$1`, sessionID).Scan(&n)
	return n, err
}

func (s *Store) InsertGuestInvitation(ctx context.Context, sessionID string, invHash []byte) (string, time.Time, error) {
	var id string
	var exp time.Time
	err := s.q(ctx).QueryRow(ctx, `INSERT INTO parley_guests(id,session_id,invitation,state) VALUES(gen_random_uuid(),$1,$2,'invited') RETURNING id::text,invite_until`, sessionID, invHash).Scan(&id, &exp)
	return id, exp, err
}

func (s *Store) RedeemGuestInvitation(ctx context.Context, invHash, credHash []byte, displayName string) (string, string, error) {
	var id, sid string
	err := s.q(ctx).QueryRow(
		ctx,
		`UPDATE parley_guests g SET invitation=NULL,credential=$2,name=$3,state='waiting' FROM parley_sessions s WHERE g.session_id=s.id AND s.ended_at IS NULL AND s.expires_at>now() AND g.invitation=$1 AND g.invite_until>now() AND g.state='invited' RETURNING g.id::text,s.id::text`,
		invHash, credHash, displayName,
	).Scan(&id, &sid)
	return id, sid, mapErr(err)
}

func (s *Store) FindGuestSessionByCredential(ctx context.Context, credHash []byte) (appID, sessionID, guestID string, err error) {
	err = s.q(ctx).QueryRow(ctx, `SELECT s.app_id,s.id::text,g.id::text FROM parley_guests g JOIN parley_sessions s ON g.session_id=s.id WHERE g.credential=$1`, credHash).Scan(&appID, &sessionID, &guestID)
	return appID, sessionID, guestID, mapErr(err)
}

func (s *Store) GuestByID(ctx context.Context, sessionID, guestID string) (meeting.Guest, error) {
	var g meeting.Guest
	var state string
	err := s.q(ctx).QueryRow(ctx, `SELECT id::text,name,state,muted,apply_after IS NOT NULL FROM parley_guests WHERE session_id=$1 AND id=$2`, sessionID, guestID).Scan(&g.ID, &g.Name, &state, &g.Muted, &g.Pending)
	g.State = meeting.GuestState(state)
	return g, mapErr(err)
}

func (s *Store) GuestByCredentialForTicket(ctx context.Context, sessionID string, credHash []byte) (meeting.Guest, error) {
	var g meeting.Guest
	var state string
	err := s.q(ctx).QueryRow(
		ctx,
		`SELECT id::text,name,state,muted,(apply_after IS NOT NULL OR coalesce(ticket_after>clock_timestamp(),false)) FROM parley_guests WHERE credential=$1 AND session_id=$2`,
		credHash, sessionID,
	).Scan(&g.ID, &g.Name, &state, &g.Muted, &g.Pending)
	g.State = meeting.GuestState(state)
	return g, mapErr(err)
}

func (s *Store) ListSessionGuests(ctx context.Context, sessionID string) ([]meeting.Guest, error) {
	rows, err := s.q(ctx).Query(ctx, `SELECT id::text,name,state,muted,apply_after IS NOT NULL FROM parley_guests WHERE session_id=$1 ORDER BY id`, sessionID)
	if err != nil {
		return nil, err
	}
	return collectGuests(rows)
}

func (s *Store) SessionGuests(ctx context.Context, appID, sessionID string) ([]meeting.Guest, error) {
	var out []meeting.Guest
	err := s.Tx(ctx, func(ctx context.Context) error {
		ss, err := s.LockSession(ctx, appID, sessionID)
		if err != nil {
			return err
		}
		out, err = s.ListSessionGuests(ctx, ss.ID)
		return err
	})
	return out, err
}

func collectGuests(rows pgx.Rows) ([]meeting.Guest, error) {
	defer rows.Close()
	out := []meeting.Guest{}
	for rows.Next() {
		var g meeting.Guest
		var state string
		if err := rows.Scan(&g.ID, &g.Name, &state, &g.Muted, &g.Pending); err != nil {
			return nil, err
		}
		g.State = meeting.GuestState(state)
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Store) CountOccupiedGuestSeats(ctx context.Context, sessionID string) (int, error) {
	var n int
	err := s.q(ctx).QueryRow(ctx, `SELECT count(*) FROM parley_guests WHERE session_id=$1 AND state IN ('admitted','removing','releasing')`, sessionID).Scan(&n)
	return n, err
}

func (s *Store) UpdateGuestAdmission(ctx context.Context, guestID string, state meeting.GuestState) error {
	_, err := s.q(ctx).Exec(ctx, `UPDATE parley_guests SET state=$2,absent_since=now() WHERE id=$1`, guestID, string(state))
	return err
}

func (s *Store) UpdateGuestModeration(ctx context.Context, guestID string, state meeting.GuestState, muted, pending bool) error {
	_, err := s.q(ctx).Exec(ctx, `UPDATE parley_guests SET state=$2, muted=$3,apply_after=CASE WHEN $4 THEN now() ELSE NULL END WHERE id=$1`, guestID, string(state), muted, pending)
	return err
}

// LeaseGuestControl reserves a pending control for one media call. The new
// apply_after identifies the lease: any later change to the control replaces it.
func (s *Store) LeaseGuestControl(ctx context.Context, sessionID, guestID string) (meeting.Guest, time.Time, bool, error) {
	g := meeting.Guest{ID: guestID, Pending: true}
	var state string
	var lease time.Time
	err := s.q(ctx).QueryRow(ctx, `UPDATE parley_guests SET apply_after=clock_timestamp()+interval '5 seconds' WHERE id=$1 AND session_id=$2 AND apply_after IS NOT NULL RETURNING state,muted,apply_after`, guestID, sessionID).Scan(&state, &g.Muted, &lease)
	if errors.Is(err, pgx.ErrNoRows) {
		return meeting.Guest{}, time.Time{}, false, nil
	}
	if err != nil {
		return meeting.Guest{}, time.Time{}, false, err
	}
	g.State = meeting.GuestState(state)
	return g, lease, true, nil
}

func (s *Store) CompleteGuestControl(ctx context.Context, guestID string, lease time.Time, state meeting.GuestState, ticketWait time.Duration) (bool, error) {
	tag, err := s.q(ctx).Exec(
		ctx,
		`UPDATE parley_guests SET state=$3,apply_after=NULL,ticket_after=CASE WHEN $4::float8>0 THEN clock_timestamp()+$4::float8*interval '1 second' ELSE ticket_after END WHERE id=$1 AND apply_after=$2`,
		guestID, lease, string(state), ticketWait.Seconds(),
	)
	return tag.RowsAffected() > 0, err
}

func (s *Store) RequeueGuestControl(ctx context.Context, guestID string) error {
	_, err := s.q(ctx).Exec(ctx, `UPDATE parley_guests SET apply_after=now() WHERE id=$1 AND apply_after IS NULL`, guestID)
	return err
}
