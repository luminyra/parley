// Package persistence implements the PostgreSQL (pgx) persistence adapter for
// Parley's meeting control plane ports (meetings.Store and meetings.Reader).
package persistence

import (
	"context"
	"embed"
	"errors"
	"io/fs"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/luminyra/cask/postgres"
	"github.com/luminyra/parley/internal/application/meetings"
	"github.com/luminyra/parley/internal/domain/meeting"
)

//go:embed migrations/*.sql
var migrations embed.FS

var (
	_ meetings.Store  = (*Store)(nil)
	_ meetings.Reader = (*Store)(nil)
)

type txKey struct{ pool *pgxpool.Pool }

// Store implements meetings.Store and meetings.Reader backed by PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
	// NodeCapacity is the number of seats that rooms can reserve on each RTC
	// node. Zero uses the limit reported by the node.
	NodeCapacity int
}

// New wraps pool in a persistence Store. A nil pool is allowed until a DB
// method is invoked (e.g. for auth-rejection tests).
func New(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

type querier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *Store) q(ctx context.Context) querier {
	if tx, ok := ctx.Value(txKey{s.pool}).(pgx.Tx); ok && tx != nil {
		return tx
	}
	return s.pool
}

// Migrate applies Parley migrations once per schema, outside application transactions.
func (s *Store) Migrate(ctx context.Context) error {
	if _, ok := ctx.Value(txKey{s.pool}).(pgx.Tx); ok {
		return errors.New("cannot migrate inside an application transaction")
	}
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return err
	}
	return postgres.MigratePool(ctx, s.pool, files)
}

// Tx runs fn in a PostgreSQL transaction carried in ctx. If ctx already carries
// a transaction, fn joins it.
func (s *Store) Tx(ctx context.Context, fn func(ctx context.Context) error) error {
	if _, ok := ctx.Value(txKey{s.pool}).(pgx.Tx); ok {
		return fn(ctx)
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return fn(context.WithValue(ctx, txKey{s.pool}, tx))
	})
}

func mapErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return meeting.ErrNotFound
	}
	return err
}

const sessionColumns = `id::text,meeting_id::text,owner_id,title,capacity,(ended_at IS NOT NULL OR expires_at<=clock_timestamp()),all_muted,media_kind,rtc_node,media_epoch,clock_timestamp(),default_capacity,speech,speech_revision`

func scanSession(row pgx.Row) (meeting.Session, error) {
	var ss meeting.Session
	var kind string
	err := row.Scan(&ss.ID, &ss.MeetingID, &ss.OwnerID, &ss.Title, &ss.Capacity, &ss.Closed, &ss.AllMuted, &kind, &ss.Node, &ss.Epoch, &ss.ReadAt, &ss.DefaultCapacity, &ss.Speech.On, &ss.Speech.Revision)
	ss.MediaKind = meeting.MediaKind(kind)
	return ss, mapErr(err)
}

func (s *Store) InsertApp(ctx context.Context, appID string, keyHash []byte) (bool, error) {
	tag, err := s.q(ctx).Exec(ctx, "INSERT INTO parley_apps(id,key_hash) VALUES($1,$2) ON CONFLICT (id) DO NOTHING", appID, keyHash)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (s *Store) AppByKeyHash(ctx context.Context, keyHash []byte) (string, error) {
	var app string
	err := s.q(ctx).QueryRow(ctx, `SELECT id FROM parley_apps WHERE key_hash=$1`, keyHash).Scan(&app)
	return app, mapErr(err)
}

func (s *Store) ExistingApps(ctx context.Context, appIDs []string) ([]string, error) {
	rows, err := s.q(ctx).Query(ctx, "SELECT id FROM parley_apps WHERE id=ANY($1) ORDER BY id", appIDs)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if ids == nil {
		ids = []string{}
	}
	return ids, nil
}

func (s *Store) AppExists(ctx context.Context, appID string) (bool, error) {
	var exists bool
	err := s.q(ctx).QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM parley_apps WHERE id=$1)", appID).Scan(&exists)
	return exists, err
}

func (s *Store) LockApp(ctx context.Context, appID string) (meeting.AppLimits, error) {
	var app meeting.AppLimits
	err := s.q(ctx).QueryRow(ctx, `SELECT max_open,max_participants,max_invitations,settings_revision FROM parley_apps WHERE id=$1 FOR UPDATE`, appID).
		Scan(&app.MaxOpen, &app.MaxParticipants, &app.MaxInvitations, &app.Revision)
	return app, mapErr(err)
}

func (s *Store) FindSessionByRequest(ctx context.Context, appID, requestID string) (meeting.Session, bool, error) {
	ss, err := scanSession(s.q(ctx).QueryRow(ctx, `SELECT `+sessionColumns+` FROM parley_sessions WHERE app_id=$1 AND request_id=$2`, appID, requestID))
	if errors.Is(err, meeting.ErrNotFound) {
		return meeting.Session{}, false, nil
	}
	if err != nil {
		return meeting.Session{}, false, err
	}
	return ss, true, nil
}

func (s *Store) SessionByRequest(ctx context.Context, appID, requestID string) (meeting.Session, error) {
	var out meeting.Session
	err := s.Tx(ctx, func(ctx context.Context) error {
		if _, err := s.q(ctx).Exec(ctx, `SELECT id FROM parley_apps WHERE id=$1 FOR UPDATE`, appID); err != nil {
			return err
		}
		var err error
		out, err = scanSession(s.q(ctx).QueryRow(ctx, `SELECT `+sessionColumns+` FROM parley_sessions WHERE app_id=$1 AND request_id=$2`, appID, requestID))
		return err
	})
	return out, err
}

func (s *Store) CountOpenSessions(ctx context.Context, appID string) (int, error) {
	var n int
	err := s.q(ctx).QueryRow(ctx, `SELECT count(*) FROM parley_sessions WHERE app_id=$1 AND ended_at IS NULL AND expires_at>now()`, appID).Scan(&n)
	return n, err
}

func (s *Store) InsertSession(ctx context.Context, appID string, spec meeting.CreateSessionSpec, node string) (meeting.Session, error) {
	return scanSession(s.q(ctx).QueryRow(
		ctx,
		`INSERT INTO parley_sessions(id,meeting_id,app_id,request_id,title,owner_id,capacity,media_kind,rtc_node,default_capacity) VALUES(gen_random_uuid(),gen_random_uuid(),$1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+sessionColumns,
		appID, spec.RequestID, spec.Title, spec.OwnerID, spec.Capacity, string(spec.MediaKind), node, spec.DefaultCapacity,
	))
}

func (s *Store) LockSession(ctx context.Context, appID, sessionID string) (meeting.Session, error) {
	return scanSession(s.q(ctx).QueryRow(ctx, `SELECT `+sessionColumns+` FROM parley_sessions WHERE app_id=$1 AND id=$2 FOR UPDATE`, appID, sessionID))
}

func (s *Store) MarkSessionMediaStarted(ctx context.Context, sessionID string) error {
	_, err := s.q(ctx).Exec(ctx, `UPDATE parley_sessions SET media_started=true,missing_since=NULL WHERE id=$1`, sessionID)
	return err
}

func (s *Store) MarkSessionEnded(ctx context.Context, sessionID string) error {
	_, err := s.q(ctx).Exec(ctx, `UPDATE parley_sessions SET ended_at=coalesce(ended_at,now()) WHERE id=$1`, sessionID)
	return err
}

// cleanupLease outlasts one media call. The wait doubles with every attempt,
// up to about five minutes, so a dead node costs little however many rooms it had.
const cleanupLease = `cleanup_after=clock_timestamp()+LEAST(300,5*2^LEAST(cleanup_attempts,6))*interval '1 second',cleanup_attempts=cleanup_attempts+1`

func (s *Store) LeaseSessionCleanup(ctx context.Context, sessionID string) (meeting.CleanupJob, bool, error) {
	job := meeting.CleanupJob{SessionID: sessionID}
	err := s.q(ctx).QueryRow(ctx, `UPDATE parley_sessions SET `+cleanupLease+` WHERE id=$1 AND ended_at IS NOT NULL AND cleaned_at IS NULL RETURNING rtc_node,media_epoch,media_kind<>'',cleanup_after`, sessionID).Scan(&job.Node, &job.Epoch, &job.Managed, &job.Lease)
	if errors.Is(err, pgx.ErrNoRows) {
		return meeting.CleanupJob{}, false, nil
	}
	return job, err == nil, err
}

func (s *Store) ClaimSessionCleanups(ctx context.Context, node string, limit int) ([]meeting.CleanupJob, error) {
	rows, err := s.q(ctx).Query(
		ctx,
		`WITH pick AS (SELECT id FROM parley_sessions WHERE rtc_node=$1 AND ended_at IS NOT NULL AND cleaned_at IS NULL AND cleanup_after<=now() ORDER BY cleanup_after,id LIMIT $2 FOR UPDATE SKIP LOCKED) UPDATE parley_sessions s SET `+cleanupLease+` FROM pick WHERE s.id=pick.id RETURNING s.id::text,rtc_node,media_epoch,media_kind<>'',false,cleanup_after`,
		node, limit,
	)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[meeting.CleanupJob])
}

func (s *Store) CompleteSessionCleanup(ctx context.Context, job meeting.CleanupJob) error {
	_, err := s.q(ctx).Exec(ctx, `UPDATE parley_sessions SET cleaned_at=now() WHERE id=$1 AND cleanup_after=$2 AND cleaned_at IS NULL`, job.SessionID, job.Lease)
	return err
}

func (s *Store) RequeueSessionCleanup(ctx context.Context, sessionID string) error {
	_, err := s.q(ctx).Exec(ctx, `UPDATE parley_sessions SET cleaned_at=NULL,cleanup_after=clock_timestamp(),cleanup_attempts=0 WHERE id=$1 AND ended_at IS NOT NULL`, sessionID)
	return err
}

func (s *Store) UpdateSessionAllMuted(ctx context.Context, sessionID string, allMuted bool) error {
	if _, err := s.q(ctx).Exec(ctx, `UPDATE parley_sessions SET all_muted=$2 WHERE id=$1`, sessionID, allMuted); err != nil {
		return err
	}
	_, err := s.q(ctx).Exec(ctx, `UPDATE parley_guests SET apply_after=now() WHERE session_id=$1 AND state='admitted'`, sessionID)
	return err
}

func (s *Store) UpdateSessionSpeech(ctx context.Context, sessionID string, on bool) (meeting.Speech, error) {
	want := meeting.Speech{On: on}
	err := s.q(ctx).QueryRow(ctx, `UPDATE parley_sessions SET speech=$2,speech_revision=speech_revision+1,check_after=now() WHERE id=$1 RETURNING speech_revision`, sessionID, on).Scan(&want.Revision)
	return want, mapErr(err)
}

// RenewManagedSession extends expiry by 24h at most hourly.
func (s *Store) RenewManagedSession(ctx context.Context, sessionID string) error {
	_, err := s.q(ctx).Exec(ctx, `UPDATE parley_sessions SET expires_at=clock_timestamp()+interval '24 hours' WHERE id=$1 AND expires_at<=clock_timestamp()+interval '23 hours'`, sessionID)
	return err
}

func (s *Store) ExpireOverdueSessions(ctx context.Context) error {
	_, err := s.q(ctx).Exec(ctx, `UPDATE parley_sessions SET ended_at=expires_at WHERE ended_at IS NULL AND expires_at<=now()`)
	return err
}

func (s *Store) SessionExists(ctx context.Context, appID, sessionID string) (bool, error) {
	var found bool
	err := s.q(ctx).QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM parley_sessions WHERE app_id=$1 AND id=$2)", appID, sessionID).Scan(&found)
	return found, err
}

func (s *Store) SessionByID(ctx context.Context, appID, sessionID string) (meeting.Session, error) {
	return scanSession(s.q(ctx).QueryRow(ctx, `SELECT `+sessionColumns+` FROM parley_sessions WHERE app_id=$1 AND id=$2`, appID, sessionID))
}
