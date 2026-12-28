package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/luminyra/parley/internal/meeting"
)

func main() {
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cmd := os.Args[1:]
	if !(len(cmd) == 1 && (cmd[0] == "serve" || cmd[0] == "migrate") || len(cmd) == 2 && cmd[0] == "app-create") {
		return errors.New("usage: parley migrate | app-create APP_ID | serve")
	}
	dsn := os.Getenv("PARLEY_DATABASE_URL")
	if dsn == "" {
		return errors.New("missing PARLEY_DATABASE_URL")
	}
	pool, e := pgxpool.New(ctx, dsn)
	if e != nil {
		return errors.New("invalid database configuration")
	}
	defer pool.Close()
	s := meeting.Service{DB: pool}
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
	mux := http.NewServeMux()
	client, err := native.New(os.Getenv("PARLEY_RTC_ADMIN_URL"), os.Getenv("PARLEY_RTC_KEY"))
	if err != nil {
		return err
	}
	s.Media = client
	issuer, audience, tenants := os.Getenv("PARLEY_WARD_ISSUER"), os.Getenv("PARLEY_ADMIN_APP"), os.Getenv("PARLEY_ADMIN_TENANTS")
	if issuer != "" || audience != "" || tenants != "" {
		admin, err := s.AdminHandler(issuer, audience, strings.Fields(tenants))
		if err != nil {
			return err
		}
		mux.Handle("/v1/admin/", admin)
	}
	mux.Handle("/", s.Handler())
	if e = pool.Ping(ctx); e != nil {
		return errors.New("database unavailable")
	}
	addr := os.Getenv("PARLEY_LISTEN")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	server := http.Server{Addr: addr, Handler: mux, ReadTimeout: 10 * time.Second, WriteTimeout: 12 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 16384}
	httpListener, e := net.Listen("tcp", addr)
	if e != nil {
		return e
	}
	defer httpListener.Close()
	rpc, rl, e := backendListener(s, os.Getenv("PARLEY_GRPC_LISTEN"), os.Getenv("PARLEY_GRPC_TLS_CERT"), os.Getenv("PARLEY_GRPC_TLS_KEY"))
	if e != nil {
		return e
	}
	done := make(chan struct{})
	go func() { defer close(done); s.Worker(ctx) }()
	served := make(chan error, 2)
	go func() { served <- server.Serve(httpListener) }()
	if rpc != nil {
		go func() { served <- rpc.Serve(rl) }()
	}
	select {
	case <-ctx.Done():
	case e = <-served:
	}
	stop()
	drain, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if rpc != nil {
		timer := time.AfterFunc(5*time.Second, rpc.Stop)
		rpc.GracefulStop()
		timer.Stop()
	}
	if err := server.Shutdown(drain); err != nil {
		_ = server.Close()
	}
	<-done
	return e
}
