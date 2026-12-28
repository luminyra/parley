// parley-rtc serves native v1 two-party audio. Management and signalling have separate listeners.
package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/luminyra/parley/internal/rtc"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	n, e := rtc.New(env("PARLEY_RTC_PUBLIC_URL", "ws://127.0.0.1:7880/rtc/v1"), os.Getenv("PARLEY_RTC_KEY"))
	if e != nil {
		return e
	}
	servers := []*http.Server{{Addr: env("PARLEY_RTC_LISTEN", "127.0.0.1:7880"), Handler: n.Public(), ReadHeaderTimeout: 4 * time.Second, IdleTimeout: time.Minute}, {Addr: env("PARLEY_RTC_ADMIN_LISTEN", "127.0.0.1:7881"), Handler: n.Admin(), ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: time.Minute}}
	ch := make(chan error, 2)
	for _, s := range servers {
		go func() { ch <- s.ListenAndServe() }()
	}
	select {
	case <-ctx.Done():
	case e = <-ch:
	}
	for _, s := range servers {
		_ = s.Close()
	}
	if errors.Is(e, http.ErrServerClosed) {
		return nil
	}
	return e
}
func main() {
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
