package native_test

import (
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"
)

//go:embed adaptive-probe.html
var adaptiveProbe []byte

func TestBrowserManagedAdaptiveLayers(t *testing.T) {
	chrome := os.Getenv("PARLEY_TEST_CHROME")
	if chrome == "" {
		t.Skip("run test/native/run.sh for Chromium media tests")
	}
	for _, direction := range []string{"downlink", "uplink"} {
		for _, mode := range []string{"auto", "manual"} {
			t.Run(direction+"/"+mode, func(t *testing.T) {
				kbps := 384
				if direction == "downlink" {
					// Local NACK repair can mask random loss while the high stream still fits.
					kbps = 144
				}
				ice, link := newImpairedRelay(t, direction, kbps, 8)
				mux := http.NewServeMux()
				// Compare two saved SDKs against the same node and browser probe.
				if file := os.Getenv("PARLEY_TEST_ADAPTIVE_SDK"); file != "" {
					sdk, err := os.ReadFile(file)
					if err != nil {
						t.Fatal(err)
					}
					t.Logf("adaptive SDK sha256 %x", sha256.Sum256(sdk))
					mux.HandleFunc("GET /meeting.js", func(w http.ResponseWriter, r *http.Request) {
						w.Header().Set("Content-Type", "text/javascript")
						w.Write(sdk)
					})
				}
				link.handleImpairment(mux)
				mux.HandleFunc("GET /mode", func(w http.ResponseWriter, r *http.Request) {
					json.NewEncoder(w).Encode(map[string]any{"mode": mode, "replacement": os.Getenv("PARLEY_TEST_REPLACE_LAYERS") == "1"})
				})
				runMeetingProbe(t, chrome, direction, ice, adaptiveProbe, mux, []string{"host", "member"}, 90*time.Second, observeKeyframes(mux))
			})
		}
	}
}
