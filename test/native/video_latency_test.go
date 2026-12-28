package native_test

import (
	_ "embed"
	"net/http"
	"os"
	"testing"
)

//go:embed video-latency-probe.html
var videoLatencyProbe []byte

func TestBrowserManagedVideoLatency(t *testing.T) {
	chrome := os.Getenv("PARLEY_TEST_CHROME")
	if chrome == "" {
		t.Skip("run test/native/run.sh for Chromium media tests")
	}
	target := os.Getenv("PARLEY_TEST_ZERO_VIDEO_BUFFER") == "1"
	for _, path := range []string{"direct", "relay"} {
		t.Run(path, func(t *testing.T) {
			ice := map[string]any{}
			if path == "relay" {
				ice = relay(t)
			}
			mux := http.NewServeMux()
			mux.HandleFunc("GET /latency-options", func(w http.ResponseWriter, r *http.Request) {
				if target {
					w.Write([]byte("zero"))
				} else {
					w.Write([]byte("default"))
				}
			})
			runManagedBrowserProbe(t, chrome, path, ice, videoLatencyProbe, mux)
		})
	}
}
