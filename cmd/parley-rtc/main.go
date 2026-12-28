// parley-rtc serves native voice calls and managed meetings on a public
// signaling listener, with a separate private management listener.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/luminyra/parley/internal/rtc"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func udpPort(key string) (uint16, error) {
	v := os.Getenv(key)
	if v == "" {
		return 0, nil
	}
	port, err := strconv.ParseUint(v, 10, 16)
	if err != nil || port == 0 {
		return 0, fmt.Errorf("%s must be a port between 1 and 65535", key)
	}
	return uint16(port), nil
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	minPort, e := udpPort("PARLEY_RTC_UDP_MIN")
	if e != nil {
		return e
	}
	maxPort, e := udpPort("PARLEY_RTC_UDP_MAX")
	if e != nil {
		return e
	}
	n, e := rtc.NewWithNetwork(env("PARLEY_RTC_PUBLIC_URL", "ws://127.0.0.1:7880/rtc/v1"), os.Getenv("PARLEY_RTC_KEY"), rtc.NetworkConfig{
		AdvertiseIP: os.Getenv("PARLEY_RTC_ADVERTISE_IP"), UDPMin: minPort, UDPMax: maxPort,
	})
	if e != nil {
		return e
	}
	if e = n.SetBrowserOrigins(os.Getenv("PARLEY_RTC_BROWSER_ORIGINS")); e != nil {
		return e
	}
	if e = n.SetManagedAdmission(os.Getenv("PARLEY_RTC_ADMISSION_URL"), os.Getenv("PARLEY_RTC_ADMISSION_KEY")); e != nil {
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
