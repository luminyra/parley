//go:build !parley_native

package main

import (
	"errors"
	"net/http"
	"net/url"
	"os"

	"github.com/luminyra/parley/internal/media/livekit"
	"github.com/luminyra/parley/internal/meeting"
)

func configureLiveKit(s *meeting.Service, mux *http.ServeMux) error {
	api, ws := os.Getenv("PARLEY_LIVEKIT_HTTP"), os.Getenv("PARLEY_LIVEKIT_WS")
	key, sec := os.Getenv("PARLEY_LIVEKIT_KEY"), os.Getenv("PARLEY_LIVEKIT_SECRET")
	for _, endpoint := range [][3]string{{api, "http", "https"}, {ws, "ws", "wss"}} {
		u, e := url.Parse(endpoint[0])
		if e != nil || u.Host == "" || u.User != nil || (u.Scheme != endpoint[1] && u.Scheme != endpoint[2]) {
			return errors.New("invalid LiveKit endpoint")
		}
	}
	if key == "" || len(sec) < 32 {
		return errors.New("LiveKit key and >=32-byte secret required")
	}
	adapter := livekit.New(api, ws, key, sec)
	s.Media = adapter
	mux.Handle("POST /hooks/livekit", s.PresenceHandler(adapter.DecodePresence))
	return nil
}
