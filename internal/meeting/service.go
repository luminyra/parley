// Package meeting is the composition root and compatibility facade for Parley's
// meeting control plane, wiring the 4-layer DDD + CQS architecture:
//   - internal/domain/meeting      (pure domain aggregates, invariants, errors)
//   - internal/application/meetings (writ.Command write handlers + direct Queries)
//   - internal/adapter/persistence  (PostgreSQL pgx repository + Cask migrations)
//   - internal/adapter/directory    (Ward user directory verifier)
//   - internal/port/http            (backend, guest, and admin HTTP handlers)
//   - internal/port/grpc            (BackendService gRPC server)
package meeting

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/luminyra/parley/internal/adapter/directory"
	"github.com/luminyra/parley/internal/adapter/persistence"
	"github.com/luminyra/parley/internal/application/meetings"
	domain "github.com/luminyra/parley/internal/domain/meeting"
	portgrpc "github.com/luminyra/parley/internal/port/grpc"
	porthttp "github.com/luminyra/parley/internal/port/http"
	"google.golang.org/grpc"
)

// Media is the meeting service's media boundary.
type Media = meetings.MediaClient

// Session and Guest re-export the core domain aggregates for callers inspecting
// control-plane models.
type (
	Session = domain.Session
	Guest   = domain.Guest
)

// Service composes Parley's control-plane persistence, media, directory,
// application commands/queries, and inbound HTTP/gRPC transports.
type Service struct {
	DB          *pgxpool.Pool
	Media       Media
	RTCNodes []string // candidates for new sessions only
	MaxCapacity int // zero uses the default 100-seat limit
}

func (s Service) store() *persistence.Store {
	store := persistence.New(s.DB)
	store.RTCNodes = s.RTCNodes
	return store
}

// RTCNode resolves the persisted assignment, including within a command transaction.
func (s Service) RTCNode(ctx context.Context, sessionID string) (string, error) {
	return s.store().RTCNode(ctx, sessionID)
}

func (s Service) commands(dir meetings.Directory) *meetings.Commands {
	return &meetings.Commands{
		Store:       s.store(),
		Media:       s.Media,
		Directory:   dir,
		MaxCapacity: s.MaxCapacity,
	}
}

func (s Service) queries() meetings.Queries {
	return meetings.Queries{
		Reader: s.store(),
		Media:  s.Media,
	}
}

// Migrate applies the idempotent PostgreSQL schema for Parley.
func (s Service) Migrate(ctx context.Context) error {
	return s.store().Migrate(ctx)
}

// AddApp enrolls a tenant application and returns its one-time backend key.
func (s Service) AddApp(ctx context.Context, id string) (string, error) {
	return s.commands(nil).AddApp(ctx, id)
}

// Handler returns the HTTP handler for tenant backend and guest endpoints.
func (s Service) Handler() http.Handler {
	return porthttp.Handler(s.commands(nil), s.queries())
}

// AdminHandler exposes the Ward-authenticated operator HTTP API for the
// explicitly delegated tenants.
func (s Service) AdminHandler(issuer, audience string, apps []string) (http.Handler, error) {
	dir := directory.NewWardClient(issuer)
	return porthttp.AdminHandler(s.commands(dir), s.queries(), issuer, audience, apps)
}

// RegisterBackend registers the tenant-authenticated gRPC BackendService.
func (s Service) RegisterBackend(reg grpc.ServiceRegistrar) {
	portgrpc.RegisterBackend(reg, s.commands(nil), s.queries())
}

// Cleanup expires overdue sessions and closes ended rooms on the media node.
func (s Service) Cleanup(ctx context.Context) error {
	return s.commands(nil).Cleanup(ctx)
}

// Reconcile runs one pass of room checks, guest controls, and member controls.
func (s Service) Reconcile(ctx context.Context) error {
	return s.commands(nil).Reconcile(ctx)
}

// Worker runs the background reconciliation, control convergence, and room
// cleanup loops until ctx is canceled.
func (s Service) Worker(ctx context.Context) {
	cmds := s.commands(nil)
	var wg sync.WaitGroup
	for _, task := range []struct {
		name   string
		period time.Duration
		run    func(context.Context) error
	}{
		{"room checks", 2 * time.Second, cmds.RunRoomChecks},
		{"guest controls", time.Second, cmds.RunGuestControls},
		{"member controls", time.Second, cmds.RunMemberControls},
		{"room cleanup", 5 * time.Second, cmds.Cleanup},
	} {
		wg.Go(func() {
			timer := time.NewTicker(task.period)
			defer timer.Stop()
			for ctx.Err() == nil {
				if err := task.run(ctx); err != nil && ctx.Err() == nil {
					slog.Warn("media worker incomplete", "task", task.name, "error", err)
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
