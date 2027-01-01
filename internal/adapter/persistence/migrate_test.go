package persistence

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/luminyra/cask"
	"github.com/luminyra/cask/casktest"
	"github.com/luminyra/parley/internal/domain/meeting"
)

func TestUpgradeLegacySchema(t *testing.T) {
	const env = "PARLEY_TEST_DATABASE"
	if os.Getenv(env) == "" {
		t.Skip("set " + env + " to a disposable PostgreSQL database")
	}
	ctx := t.Context()
	url := casktest.URL(t, env)
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store := New(pool)

	// Existing installations have the tables and application data but no migration history.
	schema, err := migrations.ReadFile("migrations/001_parley.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, string(schema)); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO parley_apps(id,key_hash) VALUES ('old','k')`); err != nil {
		t.Fatal(err)
	}

	errs := make(chan error, 3)
	for range cap(errs) {
		go func() { errs <- store.Migrate(ctx) }()
	}
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := store.AppSettings(ctx, "old"); err != nil || got != (meeting.AppSettings{MaxParticipants: 100, MaxInvitations: 500, Revision: 1}) {
		t.Fatalf("an upgrade changed the limits: %+v, %v", got, err)
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM cask_migrations WHERE version=1 AND finished_at IS NOT NULL").Scan(&count); err != nil || count != 1 {
		t.Fatalf("completed migrations = %d, err = %v", count, err)
	}

	other, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	checkRow := func(ctx context.Context, reader *Store) {
		t.Helper()
		var exists bool
		if err := reader.q(ctx).QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM parley_apps WHERE id='old')").Scan(&exists); err != nil || !exists {
			t.Fatalf("legacy row exists = %t, err = %v", exists, err)
		}
	}
	rollback := errors.New("rollback")
	err = store.Tx(ctx, func(tx context.Context) error {
		if err := store.Migrate(tx); err == nil {
			t.Fatal("migration joined application transaction")
		}
		if _, err := store.q(tx).Exec(tx, "DELETE FROM parley_apps WHERE id='old'"); err != nil {
			return err
		}
		// The transaction must not leak to a store backed by another pool.
		checkRow(tx, New(other))
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	checkRow(ctx, store)

	if _, err := pool.Exec(ctx, "UPDATE cask_migrations SET name='001_foreign.sql' WHERE version=1"); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); !errors.Is(err, cask.ErrChecksum) {
		t.Fatalf("foreign migration history: %v", err)
	}
}
