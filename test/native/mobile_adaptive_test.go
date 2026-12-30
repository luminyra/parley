package native_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luminyra/parley/internal/media"
)

// The native renderer acknowledges dimensions; the independent node snapshot
// confirms the selected RID and a connected microphone with first media at each step.
func TestMobileAdaptiveVideo(t *testing.T) {
	chrome := os.Getenv("PARLEY_TEST_CHROME")
	apple, serial := os.Getenv("PARLEY_TEST_APPLE") == "1", os.Getenv("PARLEY_TEST_SERIAL")
	if chrome == "" || (!apple && serial == "") {
		t.Skip("requires Chromium and Catalyst or the Android emulator fixture")
	}
	mux, web, client, sid := mobileVideoRoom(t)
	ice, link := newImpairedRelay(t, "uplink", 384, 12)
	link.handleImpairment(mux)
	mux.HandleFunc("GET /ice", func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(ice) })
	mux.HandleFunc("GET /camera", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<!doctype html><script type="module">
 import {joinMeeting} from '/meeting.js';
 const ticket=await (await fetch('/host',{method:'POST'})).json(),ice=await (await fetch('/ice')).json();
 const call=await joinMeeting({ticket,ice,autoSubscribe:false});
 await Promise.all(['microphone','camera'].map(source=>call.setSource(source,true)));
 </script>`)
	})
	var mu sync.Mutex
	var layers []string
	var origin time.Time
	mux.HandleFunc("POST /decoded/{layer}", func(w http.ResponseWriter, r *http.Request) {
		layer := r.PathValue("layer")
		if layer != "low" && layer != "high" {
			http.NotFound(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		for ctx.Err() == nil {
			snap, err := client.Snapshot(ctx, media.Room{SessionID: sid})
			if err != nil {
				break
			}
			for _, p := range snap.Connections {
				if p.Identity != "member" {
					continue
				}
				var audio, video bool
				for _, s := range p.Subscriptions {
					if !s.Connected || s.Publisher != "host" || s.First == nil {
						continue
					}
					audio = audio || s.Source == "microphone"
					video = video || (s.Source == "camera" && s.Layer == layer)
				}
				if audio && video {
					mu.Lock()
					if origin.IsZero() {
						origin = time.Now()
					}
					layers = append(layers, layer)
					t.Logf("native renderer and node confirmed %s; elapsed %d ms, microphone connected", layer, time.Since(origin).Milliseconds())
					mu.Unlock()
					w.WriteHeader(204)
					return
				}
			}
			select {
			case <-ctx.Done():
			case <-time.After(100 * time.Millisecond):
			}
		}
		http.Error(w, "native decoded size lacks corresponding node video and microphone observations", 504)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 160*time.Second)
	defer cancel()
	browser := exec.CommandContext(ctx, chrome, localChromeICE, "--headless", "--no-first-run", "--use-fake-device-for-media-stream", "--use-fake-ui-for-media-stream", "--user-data-dir="+chromeProfile(t), web.URL+"/camera")
	if err := browser.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { browser.Process.Kill(); browser.Wait() }()
	var receiver *exec.Cmd
	marker := "OK (1 test)"
	if apple {
		receiver = appleReceiver(ctx, "ManagedAdaptiveTests", "TEST_RUNNER_PARLEY_ADAPTIVE_TICKET="+web.URL+"/member")
		marker = "✔ Test 原生自动选择视频层"
	} else {
		receiver = androidVideoClient(t, ctx, web.URL, serial, "ManagedAdaptiveTest", "member")
	}
	if out, err := receiver.CombinedOutput(); err != nil || !strings.Contains(string(out), marker) {
		t.Fatalf("native adaptive receiver (%v): %s", err, out)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(layers, []string{"high", "low", "high"}) {
		t.Fatalf("unexpected native decoder confirmations: %v", layers)
	}
	link.mu.Lock()
	defer link.mu.Unlock()
	m := link.metrics
	if link.active || m.LossDrops == 0 || m.Delivered == 0 || m.RateWaits == 0 || m.Errors != 0 || m.Offered != m.LossDrops+m.QueueDrops+m.Delivered {
		t.Fatalf("invalid impairment: active=%t metrics=%+v", link.active, m)
	}
	t.Logf("TURN uplink %d kbps, loss every %d, metrics %+v", link.kbps, link.dropEvery, m)
}
