package meeting

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var schema string

type Service struct {
	DB          *pgxpool.Pool
	Media       Media
	MaxCapacity int // zero uses the original 100-seat limit
}
type Session struct {
	ID       string `json:"sessionId"`
	Meeting  string `json:"meetingId"`
	Owner    string `json:"ownerId"`
	Title    string `json:"title"`
	Capacity int    `json:"capacity"`
	Closed   bool   `json:"closed"`
	AllMuted bool   `json:"allMuted"`
}
type Guest struct {
	ID      string `json:"guestId"`
	Name    string `json:"name"`
	State   string `json:"state"`
	Muted   bool   `json:"muted"`
	Pending bool   `json:"mediaPending"`
}

func secret(prefix string) string {
	b := make([]byte, 32)
	rand.Read(b)
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}
func hash(s string) []byte { b := sha256.Sum256([]byte(s)); return b[:] }
func (s Service) Migrate(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		if _, e := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(672105843)"); e != nil {
			return e
		}
		_, e := tx.Exec(ctx, schema)
		return e
	})
}
func (s Service) AddApp(ctx context.Context, id string) (string, error) {
	if !text(id, 128) {
		return "", invalid
	}
	k := secret("parley_sk_")
	_, e := s.DB.Exec(ctx, "INSERT INTO parley_apps(id,key_hash) VALUES($1,$2)", id, hash(k))
	if e != nil {
		return "", e
	}
	return k, nil
}

const columns = `id::text,meeting_id::text,owner_id,title,capacity,(ended_at IS NOT NULL OR expires_at<=clock_timestamp()),all_muted`

func scan(row pgx.Row) (s Session, e error) {
	e = row.Scan(&s.ID, &s.Meeting, &s.Owner, &s.Title, &s.Capacity, &s.Closed, &s.AllMuted)
	return
}

type Create struct {
	RequestID string `json:"requestId"`
	Owner     string `json:"ownerId"`
	Title     string `json:"title"`
	Capacity  int    `json:"capacity"`
}

func (s Service) create(ctx context.Context, app string, in Create) (out Session, err error) {
	limit := s.MaxCapacity
	if limit == 0 {
		limit = 100
	}
	if in.Capacity == 0 {
		in.Capacity = limit
	}
	if !text(in.Owner, 128) || !text(in.RequestID, 128) || !text(in.Title, 160) || in.Capacity < 1 || in.Capacity > limit || in.Capacity > 100 {
		return out, invalid
	}
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		var limit, n int
		if e := tx.QueryRow(ctx, `SELECT max_open FROM parley_apps WHERE id=$1 FOR UPDATE`, app).Scan(&limit); e != nil {
			return e
		}
		existing, e := scan(tx.QueryRow(ctx, `SELECT `+columns+` FROM parley_sessions WHERE app_id=$1 AND request_id=$2`, app, in.RequestID))
		if e == nil {
			if existing.Owner != in.Owner || existing.Title != in.Title || existing.Capacity != in.Capacity {
				return conflict
			}
			out = existing
			return nil
		}
		if !errors.Is(e, pgx.ErrNoRows) {
			return e
		}
		if e = tx.QueryRow(ctx, `SELECT count(*) FROM parley_sessions WHERE app_id=$1 AND ended_at IS NULL AND expires_at>now()`, app).Scan(&n); e != nil {
			return e
		}
		if n >= limit {
			return quota
		}
		out, e = scan(tx.QueryRow(ctx, `INSERT INTO parley_sessions(id,meeting_id,app_id,request_id,title,owner_id,capacity) VALUES(gen_random_uuid(),gen_random_uuid(),$1,$2,$3,$4,$5) RETURNING `+columns, app, in.RequestID, in.Title, in.Owner, in.Capacity))
		return e
	})
	return
}

// Serialize admission, ticket issuance and room deletion on the same session row.
// Media calls have a short deadline; no network call is made while holding the app lock.
func (s Service) withSession(ctx context.Context, app, id string, fn func(pgx.Tx, Session) error) error {
	return pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		session, e := scan(tx.QueryRow(ctx, `SELECT `+columns+` FROM parley_sessions WHERE app_id=$1 AND id=$2 FOR UPDATE`, app, id))
		if e != nil {
			return e
		}
		return fn(tx, session)
	})
}

// Cleanup is retriable: End commits before DeleteRoom. A failed delete cannot reopen admission.
func (s Service) Cleanup(ctx context.Context) error {
	_, e := s.DB.Exec(ctx, `UPDATE parley_sessions SET ended_at=expires_at WHERE ended_at IS NULL AND expires_at<=now()`)
	if e != nil {
		return e
	}
	rows, e := s.DB.Query(ctx, `SELECT id::text FROM parley_sessions WHERE ended_at IS NOT NULL AND cleaned_at IS NULL ORDER BY ended_at LIMIT 100`)
	if e != nil {
		return e
	}
	ids, e := pgx.CollectRows(rows, pgx.RowTo[string])
	if e != nil {
		return e
	}
	var failed int
	for _, id := range ids {
		op, cancel := context.WithTimeout(ctx, 4*time.Second)
		e = s.Media.Close(op, id)
		cancel()
		if e != nil {
			failed++
			continue
		}
		if _, e = s.DB.Exec(ctx, `UPDATE parley_sessions SET cleaned_at=now() WHERE id=$1`, id); e != nil {
			return e
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d room deletions pending", failed)
	}
	return nil
}
func (s Service) Worker(ctx context.Context) {
	// An unavailable room must not hold up an unrelated meeting's moderation or cleanup loop.
	var wg sync.WaitGroup
	for _, task := range []struct {
		name   string
		period time.Duration
		run    func(context.Context) error
	}{
		{"room checks", 2 * time.Second, func(ctx context.Context) error { return s.runBatch(ctx, false) }},
		{"guest controls", time.Second, func(ctx context.Context) error { return s.runBatch(ctx, true) }},
		{"room cleanup", 5 * time.Second, s.Cleanup},
	} {
		wg.Go(func() {
			timer := time.NewTicker(task.period)
			defer timer.Stop()
			for ctx.Err() == nil {
				if e := task.run(ctx); e != nil && ctx.Err() == nil {
					slog.Warn("media worker incomplete", "task", task.name, "error", e)
				}
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
				}
			}
		})
	}
	wg.Wait()
}
