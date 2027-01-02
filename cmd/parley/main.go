package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/luminyra/conf"
	"github.com/luminyra/parley/cmd/internal/settings"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/luminyra/parley/internal/meeting"
	"github.com/luminyra/srv"
)

func main() { srv.Main(func(ctx context.Context) error { return run(ctx, os.Args[1:]) }) }

func run(ctx context.Context, cmd []string) error {
	if !(len(cmd) == 1 && (cmd[0] == "serve" || cmd[0] == "migrate") || len(cmd) == 2 && cmd[0] == "app-create") {
		return errors.New("usage: parley migrate | app-create APP_ID | serve")
	}
	db, e := conf.Load[databaseConfig](settings.Env())
	if e != nil {
		return errors.New("missing PARLEY_DATABASE_URL")
	}
	pool, e := pgxpool.New(ctx, db.URL)
	if e != nil {
		return errors.New("invalid database configuration")
	}
	defer pool.Close()
	s := meeting.Service{DB: pool, Version: srv.Version()}
	switch cmd[0] {
	case "migrate":
		return s.Migrate(ctx)
	case "app-create":
		k, e := s.AddApp(ctx, cmd[1])
		if e == nil {
			fmt.Println(k)
		}
		return e
	}
	cfg, err := conf.Load[controlConfig](settings.Env())
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	client, active, err := native.NewCluster(native.Config{
		AdminURL: cfg.RTCAdminURL, Key: cfg.Control.Key, Nodes: cfg.RTCNodes,
		NodeKeys: cfg.RTCNodeKeys, AllowPublicHTTP: cfg.RTCAllowPublicHTTP,
	})
	if err != nil {
		return err
	}
	s.Media = client
	s.RTCNodes = active
	s.RTCLostAfter = cfg.RTCLostAfter
	s.RTCNodeCapacity = cfg.RTCNodeCapacity
	if cfg.WardIssuer != "" {
		admin, err := s.AdminHandler(cfg.WardIssuer, cfg.AdminApp, strings.Fields(cfg.AdminTenants))
		if err != nil {
			return errors.New("invalid Parley admin configuration")
		}
		mux.Handle("/v1/admin/", admin)
		mux.Handle(meeting.MCPPath, admin)
	}
	mux.Handle("/", s.Handler())
	if e = pool.Ping(ctx); e != nil {
		return errors.New("database unavailable")
	}
	rpc, err := backendEndpoint(s, cfg.GRPCListen, cfg.GRPCTLSCert, cfg.GRPCTLSKey)
	if err != nil {
		return err
	}
	app, err := srv.New(srv.Config{ShutdownTimeout: 5 * time.Second})
	if err != nil {
		return err
	}
	server := &http.Server{
		Handler: mux, ReadTimeout: 10 * time.Second, WriteTimeout: 12 * time.Second,
		IdleTimeout: time.Minute, MaxHeaderBytes: 16384,
	}
	components := []srv.Component{srv.Serve("http", srv.HTTP(cfg.Listen, server))}
	if rpc != nil {
		components = append(components, srv.Serve("grpc", rpc))
	}
	components = append(components, srv.Worker("meeting", func(ctx context.Context) error {
		s.Worker(ctx)
		return nil
	}))
	app.Add(srv.Together(components...))
	return app.Run(ctx)
}
