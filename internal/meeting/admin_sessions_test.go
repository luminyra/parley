package meeting

import (
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	domain "github.com/luminyra/parley/internal/domain/meeting"
)

// Run against the disposable PostgreSQL instance started by test/integration.sh.
func BenchmarkAdminUserSessions(b *testing.B) {
	dsn := os.Getenv("PARLEY_TEST_DATABASE")
	if dsn == "" {
		b.Skip("requires PARLEY_TEST_DATABASE")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		b.Fatal(err)
	}
	schemaName := pgx.Identifier{"history_" + uuid.NewString()}.Sanitize()
	cfg.ConnConfig.RuntimeParams["search_path"] = schemaName
	db, err := pgxpool.NewWithConfig(b.Context(), cfg)
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	exec := func(sql string) {
		b.Helper()
		if _, err := db.Exec(b.Context(), sql); err != nil {
			b.Fatal(err)
		}
	}
	exec("CREATE SCHEMA " + schemaName)
	defer exec("DROP SCHEMA " + schemaName + " CASCADE")
	s := Service{DB: db}
	if err := s.Migrate(b.Context()); err != nil {
		b.Fatal(err)
	}
	exec(`INSERT INTO parley_apps(id,key_hash) VALUES ('app','app');
INSERT INTO parley_sessions(id,meeting_id,app_id,request_id,title,owner_id,capacity,created_at)
SELECT gen_random_uuid(),gen_random_uuid(),'app',i::text,'room '||i,
       CASE WHEN i%4000=0 THEN 'target' ELSE 'owner-'||i END,10,now()-i*interval '1 second'
FROM generate_series(1,30000) i;
INSERT INTO parley_members(session_id,user_id,state)
SELECT id,CASE WHEN request_id::int%5000=0 THEN 'target' ELSE 'member-'||request_id END,'left' FROM parley_sessions;
INSERT INTO parley_user_links VALUES ('app','target','00000000-0000-0000-0000-000000000001');
ANALYZE parley_sessions; ANALYZE parley_members; ANALYZE parley_user_links;`)
	q := s.queries()
	filter := domain.AdminSessionFilter{
		AppID:      "app",
		WardUserID: "00000000-0000-0000-0000-000000000001",
	}
	for b.Loop() {
		page, err := q.AdminSessions(b.Context(), filter)
		if err != nil {
			b.Fatal(err)
		}
		if len(page.Sessions) != 12 {
			b.Fatalf("unexpected history: %v", page)
		}
	}
}
