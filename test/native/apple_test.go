package native_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/luminyra/parley/internal/rtc"
)

// appleReceiver runs the SDK tests on Catalyst or an explicitly selected iOS simulator.
func appleReceiver(ctx context.Context, suite, environment string) *exec.Cmd {
	destination := "platform=macOS,variant=Mac Catalyst"
	if simulator := os.Getenv("PARLEY_TEST_IOS_SIMULATOR"); simulator != "" {
		destination = "platform=iOS Simulator,id=" + simulator
	}
	cmd := exec.CommandContext(ctx, "xcodebuild", "test", "-scheme", "ParleyVoice-Package", "-destination", destination, "-parallel-testing-enabled", "NO", "-derivedDataPath", "DerivedData", "-only-testing:ParleyVoiceTests/"+suite)
	cmd.Dir = "../../clients/apple"
	cmd.Env = append(os.Environ(), environment)
	return cmd
}

// TestAppleBrowserAudio uses the real Apple and Web voice SDKs with synthetic audio devices.
func TestAppleBrowserAudio(t *testing.T) {
	chrome := os.Getenv("PARLEY_TEST_CHROME")
	if os.Getenv("PARLEY_TEST_APPLE") != "1" || chrome == "" {
		t.Skip("requires Xcode, Mac Catalyst and Chromium")
	}
	mux := http.NewServeMux()
	web := httptest.NewServer(mux)
	defer web.Close()
	key := uuid.NewString()
	node, err := rtc.New("ws"+strings.TrimPrefix(web.URL, "http")+rtc.SignalPath, key)
	if err != nil {
		t.Fatal(err)
	}
	mux.Handle("/", node.Public())
	admin := httptest.NewServer(node.Admin())
	defer admin.Close()
	client, err := native.New(admin.URL, key)
	if err != nil {
		t.Fatal(err)
	}
	sid := uuid.NewString()
	issue := func(r *http.Request, role string) (media.Ticket, error) {
		return client.Issue(r.Context(), media.Join{SessionID: sid, Capacity: 2, Identity: role, Role: role, Microphone: true})
	}
	start := make(chan struct{})
	var once sync.Once
	mux.HandleFunc("POST /apple", func(w http.ResponseWriter, r *http.Request) {
		ticket, err := issue(r, "host")
		if err != nil {
			http.Error(w, "no ticket", 503)
			return
		}
		once.Do(func() { close(start) })
		json.NewEncoder(w).Encode(ticket)
	})
	mux.HandleFunc("GET /probe", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write(probe)
	})
	mux.HandleFunc("GET /probe/config", func(w http.ResponseWriter, r *http.Request) {
		ticket, err := issue(r, "guest")
		if err != nil {
			http.Error(w, "no ticket", 503)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"url": ticket.URL, "token": ticket.Token, "tone": 880, "expected": 440, "ice": map[string]any{}})
	})
	type observation struct {
		Hits, Packets int
		Kind, Codec   string
		HZ            float64
	}
	heard := make(chan observation, 1)
	mux.HandleFunc("POST /probe/result", func(w http.ResponseWriter, r *http.Request) {
		var o observation
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&o); err == nil {
			select {
			case heard <- o:
			default:
			}
		}
	})
	mux.HandleFunc("GET /probe/command", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusGone) })
	both := make(chan observation, 1)
	mux.HandleFunc("POST /heard", func(w http.ResponseWriter, r *http.Request) {
		select {
		case obs := <-heard:
			both <- obs
			w.WriteHeader(http.StatusNoContent)
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
			http.Error(w, "no browser measurement", 503)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	swift := appleReceiver(ctx, "BrowserInteropTests", "TEST_RUNNER_PARLEY_WEB_TICKET="+web.URL+"/apple")
	var log strings.Builder
	swift.Stdout = &log
	swift.Stderr = &log
	if err := swift.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- swift.Wait() }()
	select {
	case <-start:
	case err := <-done:
		t.Fatalf("Apple test never requested a ticket (%v): %s", err, log.String())
	case <-ctx.Done():
		<-done
		t.Fatal(ctx.Err())
	}
	browser := exec.CommandContext(ctx, chrome, "--headless", "--no-first-run", "--autoplay-policy=no-user-gesture-required", "--user-data-dir="+chromeProfile(t), web.URL+"/probe")
	if err := browser.Start(); err != nil {
		cancel()
		<-done
		t.Fatal(err)
	}
	defer func() { browser.Process.Kill(); browser.Wait() }()
	if err := <-done; err != nil || !strings.Contains(log.String(), "✔ Test 浏览器双向语音") {
		t.Fatalf("Apple interop failed (%v): %s", err, log.String())
	}
	select {
	case o := <-both:
		if o.Hits < 4 || o.Packets < 4 || o.Codec != "audio/opus" || o.Kind != "host" || o.HZ < 420 || o.HZ > 460 {
			t.Fatalf("browser observation %+v", o)
		}
		t.Logf("Swift decoded 880 Hz, browser decoded %.1f Hz over %s (%d packets)", o.HZ, o.Kind, o.Packets)
	default:
		t.Fatal("missing reciprocal observation")
	}
}
