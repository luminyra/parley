package native_test

import (
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/luminyra/parley/internal/rtc"
)

//go:embed probe-ice.js
var probeICE []byte

//go:embed managed-probe.html
var managedProbe []byte

func TestBrowserManagedMedia(t *testing.T) {
	chrome := os.Getenv("PARLEY_TEST_CHROME")
	if chrome == "" {
		t.Skip("run test/native/run.sh for Chromium media tests")
	}
	for _, path := range []string{"direct", "relay"} {
		t.Run(path, func(t *testing.T) { managedMedia(t, chrome, path) })
	}
}

func managedMedia(t *testing.T, chrome, path string) {
	ice := map[string]any{}
	if path == "relay" {
		ice = relay(t)
	}
	runManagedBrowserProbe(t, chrome, path, ice, managedProbe, http.NewServeMux())
}

func runManagedBrowserProbe(t *testing.T, chrome, path string, ice map[string]any, probe []byte, mux *http.ServeMux) {
	t.Helper()
	runMeetingProbe(t, chrome, path, ice, probe, mux, []string{"host", "member"}, 45*time.Second)
}

func runMeetingProbe(t *testing.T, chrome, path string, ice map[string]any, probe []byte, mux *http.ServeMux, identities []string, timeout time.Duration, setup ...func(*rtc.Node)) {
	t.Helper()
	web := httptest.NewServer(mux)
	defer web.Close()
	key := uuid.NewString()
	network := rtc.NetworkConfig{LoopbackOnly: true}
	if raw := os.Getenv("PARLEY_TEST_UDP_PORT"); raw != "" {
		port, err := strconv.ParseUint(raw, 10, 16)
		if err != nil || port == 0 {
			t.Fatal("invalid PARLEY_TEST_UDP_PORT")
		}
		network.UDPPort = uint16(port)
	}
	node, err := rtc.NewWithNetwork("ws"+strings.TrimPrefix(web.URL, "http")+rtc.ManagedSignalPath, key, network)
	if err != nil {
		t.Fatal(err)
	}
	defer node.Shutdown(t.Context())
	for _, configure := range setup {
		configure(node)
	}
	mux.Handle("/", node.Public())
	admin := httptest.NewServer(node.Admin())
	defer admin.Close()
	client, err := native.New(admin.URL, key)
	if err != nil {
		t.Fatal(err)
	}
	sid := uuid.NewString()
	grant := func(identity string) media.Join {
		role := "member"
		if identity == "host" {
			role = "host"
		}
		return media.Join{SessionID: sid, Capacity: len(identities), Identity: identity, Role: role, Name: identity, Policy: media.PolicyVideo, Generation: 1, Microphone: true, ScreenShare: true}
	}
	var tickets []media.Ticket
	for _, identity := range identities {
		ticket, err := client.Issue(t.Context(), grant(identity))
		if err != nil {
			t.Fatal(err)
		}
		tickets = append(tickets, ticket)
	}
	mux.HandleFunc("GET /probe-ice.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		w.Write(probeICE)
	})
	mux.HandleFunc("GET /probe", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write(probe)
	})
	mux.HandleFunc("GET /tickets", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"tickets": tickets, "ice": ice, "path": path})
	})
	mux.HandleFunc("POST /refresh", func(w http.ResponseWriter, r *http.Request) {
		tkt, err := client.Issue(r.Context(), grant("member"))
		if err != nil {
			http.Error(w, "refresh failed", 503)
			return
		}
		json.NewEncoder(w).Encode(tkt)
	})
	mux.HandleFunc("GET /sources", func(w http.ResponseWriter, r *http.Request) {
		snap, err := client.Snapshot(r.Context(), media.Room{SessionID: sid})
		if err != nil {
			http.Error(w, "snapshot unavailable", http.StatusServiceUnavailable)
			return
		}
		byIdentity := make(map[string]media.Connection, len(snap.Connections))
		for _, p := range snap.Connections {
			byIdentity[p.Identity] = p
		}
		json.NewEncoder(w).Encode(byIdentity)
	})
	result := make(chan string, 1)
	mux.HandleFunc("POST /report", func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
		if err == nil {
			select {
			case result <- string(b):
			default:
			}
		}
	})
	cmd := exec.CommandContext(t.Context(), chrome, localChromeICE, "--headless", "--disable-audio-output", "--use-fake-device-for-media-stream", "--use-fake-ui-for-media-stream", "--no-first-run", "--autoplay-policy=no-user-gesture-required", "--user-data-dir="+chromeProfile(t), web.URL+"/probe")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	select {
	case msg := <-result:
		if !strings.HasPrefix(msg, "ok ") {
			t.Fatal(msg)
		}
		t.Log(msg)
	case <-time.After(timeout):
		t.Fatal("browser did not report managed media results")
	}
}
