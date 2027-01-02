// parley-rtc serves native voice calls and managed meetings on a public
// signaling listener, with a separate private management listener.
package main

import (
	"context"
	"net/http"
	"time"

	"github.com/luminyra/parley/internal/rtc"
	"github.com/luminyra/srv"
)

func main() { srv.Main(run) }

func run(ctx context.Context) error {
	cfg, e := loadConfig()
	if e != nil {
		return e
	}
	n, e := rtc.NewWithNetwork(cfg.PublicURL, cfg.Control.Key, cfg.network())
	if e != nil {
		return e
	}
	defer n.Shutdown(ctx)
	if e = n.SetBrowserOrigins(cfg.BrowserOrigins); e != nil {
		return e
	}
	if e = n.SetManagedAdmission(cfg.AdmissionURL, cfg.AdmissionKey); e != nil {
		return e
	}
	if e = n.SetSpeech(cfg.SpeechURL, cfg.SpeechKey); e != nil {
		return e
	}
	n.SetTrustedProxies(cfg.TrustedProxies)
	app, err := srv.New(srv.Config{ShutdownTimeout: 5 * time.Second})
	if err != nil {
		return err
	}
	public := &http.Server{
		Handler: n.Public(), ReadHeaderTimeout: 4 * time.Second, IdleTimeout: time.Minute,
	}
	admin := &http.Server{
		Handler: n.Admin(), ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: time.Minute,
	}
	app.Add(srv.Together(
		srv.Drain("signaling", n),
		srv.Serve("public", srv.HTTP(cfg.Listen, public)),
		srv.Serve("admin", srv.HTTP(cfg.AdminListen, admin)),
	))
	if cfg.DrainWait > 0 {
		var stop context.CancelFunc
		signaled := ctx
		ctx, stop = context.WithCancel(context.WithoutCancel(ctx))
		defer stop()
		// A second signal ends the process at once.
		context.AfterFunc(signaled, func() {
			defer stop()
			wait, cancel := context.WithTimeout(ctx, cfg.DrainWait)
			defer cancel()
			n.Drain(wait)
		})
	}
	return app.Run(ctx)
}
