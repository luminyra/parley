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
type Media = meetings.Media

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
	RTCNodes    []string // candidates for new and moved rooms
	MaxCapacity int      // zero uses the default 100-seat limit
	// RTCLostAfter is how long a node must fail every check before its rooms
	// move to other nodes. Zero never moves a room.
	RTCLostAfter time.Duration
	// RTCNodeCapacity overrides the seats that rooms can reserve on each node.
	// Zero uses the limit reported by the node.
	RTCNodeCapacity int
	// Version is Parley's own, which MCP clients are told.
	Version string
}

func (s Service) store() *persistence.Store {
	store := persistence.New(s.DB)
	store.NodeCapacity = s.RTCNodeCapacity
	return store
}

func (s Service) commands(dir meetings.Directory) *meetings.Commands {
	return &meetings.Commands{
		Store:       s.store(),
		Media:       s.Media,
		Nodes:       s.RTCNodes,
		LostAfter:   s.RTCLostAfter,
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

// MCPPath is where AdminHandler serves its API as MCP tools.
const MCPPath = porthttp.MCPPath

// AdminHandler exposes the Ward-authenticated operator HTTP API for the
// explicitly delegated tenants, and the same as MCP tools at MCPPath.
func (s Service) AdminHandler(issuer, audience string, apps []string) (http.Handler, error) {
	dir := directory.NewWardClient(issuer)
	return porthttp.AdminHandler(s.commands(dir), s.queries(), issuer, audience, apps, s.Version)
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

// CheckNodes runs one pass of node checks, and moves the rooms of lost nodes.
func (s Service) CheckNodes(ctx context.Context) error {
	return s.commands(nil).CheckNodes(ctx)
}

// Worker runs the background reconciliation, control convergence, and room
// cleanup loops until ctx is canceled.
func (s Service) Worker(ctx context.Context) {
	var wg sync.WaitGroup
	cmds := s.commands(nil)
	for _, task := range cmds.NodeTasks() {
		wg.Go(func() { task.Run(ctx) })
	}
	wg.Go(func() { cmds.WatchNodes(ctx) })
	wg.Wait()
}
