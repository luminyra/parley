// Package native_test verifies two independent Chromium WebRTC endpoints using real
// Parley HTTP admission, a disposable PostgreSQL and the native node only.
package native_test

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/luminyra/parley/internal/rtc"
	"github.com/pion/turn/v5"
)

//go:embed probe.html
var probe []byte

// Let Chromium route UDP to the local TURN listener instead of making an
// allocation from every interface (e.g. VPNs). Host UDP stays available.
const localChromeICE = "--webrtc-ip-handling-policy=default_public_and_private_interfaces"

// chromeProfile is a directory for a browser that is killed at the end. Its
// child processes still write there for a moment, which fails t.TempDir.
func chromeProfile(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "parley-chrome-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// They can also create it again, so it has to stay away for a while.
		for gone := 0; gone < 5; time.Sleep(100 * time.Millisecond) {
			if _, err := os.Stat(dir); os.IsNotExist(err) {
				gone++
				continue
			}
			gone = 0
			_ = os.RemoveAll(dir)
		}
	})
	return dir
}

func relay(t *testing.T) map[string]any {
	t.Helper()
	sock, e := net.ListenPacket("udp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	return relayOn(t, sock, loopbackRelayGenerator())
}

func loopbackRelayGenerator() turn.RelayAddressGenerator {
	return &turn.RelayAddressGeneratorStatic{RelayAddress: net.IPv4(127, 0, 0, 1), Address: "127.0.0.1"}
}

func relayOn(t *testing.T, sock net.PacketConn, generator turn.RelayAddressGenerator) map[string]any {
	t.Helper()
	pass := uuid.NewString()
	srv, e := turn.NewServer(turn.ServerConfig{Realm: "local.test", EventHandler: turn.EventHandler{
		OnAllocationCreated: func(src, dst net.Addr, _, _, _ string, relay net.Addr, _ int) {
			for _, addr := range []net.Addr{src, dst, relay} {
				if udp, ok := addr.(*net.UDPAddr); !ok || !udp.IP.IsLoopback() {
					t.Errorf("TURN allocation left loopback: client=%v server=%v relay=%v", src, dst, relay)
					return
				}
			}
		},
	}, AuthHandler: func(a *turn.RequestAttributes) (string, []byte, bool) {
		return "probe", turn.GenerateAuthKey("probe", "local.test", pass), a.Username == "probe"
	}, PacketConnConfigs: []turn.PacketConnConfig{{PacketConn: sock, RelayAddressGenerator: generator, PermissionHandler: func(_ net.Addr, ip net.IP) bool { return ip.IsLoopback() }}}})
	if e != nil {
		sock.Close()
		t.Fatal(e)
	}
	t.Cleanup(func() { srv.Close() })
	return map[string]any{"iceTransportPolicy": "relay", "iceServers": []any{map[string]any{"urls": "turn:" + sock.LocalAddr().String() + "?transport=udp", "username": "probe", "credential": pass}}}
}
func address(t *testing.T) string {
	t.Helper()
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	return l.Addr().String()
}
func start(t *testing.T, bin string, env []string, addr string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), bin, args...)
	cmd.Env = env
	cmd.Stderr = os.Stderr
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	for range 100 {
		c, e := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if e == nil {
			c.Close()
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("listener did not start")
}
func TestBrowserAudio(t *testing.T) {
	chrome := os.Getenv("PARLEY_TEST_CHROME")
	dburl := os.Getenv("PARLEY_TEST_DATABASE")
	if chrome == "" || dburl == "" || os.Getenv("PARLEY_TEST_BIN") == "" {
		t.Skip("run test/native/run.sh for disposable two-browser audio test")
	}
	for _, mode := range []string{"direct", "relay"} {
		t.Run(mode, func(t *testing.T) {
			mux := http.NewServeMux()
			web := httptest.NewServer(mux)
			t.Cleanup(web.Close)
			signal := "ws" + strings.TrimPrefix(web.URL, "http") + rtc.SignalPath
			secret := uuid.NewString()
			adminAddr, pubAddr, apiAddr := address(t), address(t), address(t)
			bin := os.Getenv("PARLEY_TEST_BIN")
			env := append(os.Environ(), "PARLEY_DATABASE_URL="+dburl, "PARLEY_RTC_KEY="+secret, "PARLEY_RTC_ADMIN_URL=http://"+adminAddr, "PARLEY_LISTEN="+apiAddr, "PARLEY_RTC_LISTEN="+pubAddr, "PARLEY_RTC_ADMIN_LISTEN="+adminAddr, "PARLEY_RTC_PUBLIC_URL="+signal)
			run := func(args ...string) string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), bin+"/parley", args...)
				cmd.Env = env
				cmd.Stderr = os.Stderr
				b, e := cmd.Output()
				if e != nil {
					t.Fatal(e)
				}
				return strings.TrimSpace(string(b))
			}
			run("migrate")
			key := run("app-create", uuid.NewString())
			start(t, bin+"/parley-rtc", env, pubAddr)
			start(t, bin+"/parley", env, apiAddr, "serve")
			public, _ := url.Parse("http://" + pubAddr)
			mux.Handle("/", httputil.NewSingleHostReverseProxy(public))
			client, e := native.New("http://"+adminAddr, secret)
			if e != nil {
				t.Fatal(e)
			}
			type obj map[string]any
			post := func(path, k string, body obj, status int) obj {
				t.Helper()
				b, _ := json.Marshal(body)
				req, _ := http.NewRequest("POST", "http://"+apiAddr+path, bytes.NewReader(b))
				req.Header.Set("Authorization", "Bearer "+k)
				resp, e := http.DefaultClient.Do(req)
				if e != nil {
					t.Fatal(e)
				}
				defer resp.Body.Close()
				var v obj
				if e = json.NewDecoder(resp.Body).Decode(&v); e != nil || resp.StatusCode != status {
					t.Fatalf("%s: status %d %v", path, resp.StatusCode, e)
				}
				return v
			}
			sid := post("/v1/backend/meetings", key, obj{"ownerId": "host", "requestId": "1", "title": "audio"}, 200)["sessionId"].(string)
			post("/v1/backend/meetings", key, obj{"ownerId": "host", "requestId": "over-limit", "title": "audio", "capacity": 3}, 400)
			base := "/v1/backend/sessions/" + sid
			host := post(base+"/host-ticket", key, nil, 200)
			inv := post(base+"/invitations", key, nil, 200)
			g := post("/v1/guest/redeem", inv["invitation"].(string), obj{"displayName": "Guest"}, 200)
			cred := g["credential"].(string)
			if post("/v1/guest/ticket", cred, nil, 200)["state"] != "waiting" {
				t.Fatal("unapproved guest received ticket")
			}
			post(base+"/guests/"+g["guestId"].(string)+"/admit", key, nil, 200)
			guest := post("/v1/guest/ticket", cred, nil, 200)
			type result struct {
				HZ                                     float64
				Hits, Packets                          int
				Kind, Codec, Error, State, Diagnostics string
				Allowed, Enabled                       bool
			}
			ice := map[string]any{}
			if mode == "relay" {
				ice = relay(t)
			}
			commands := []chan string{}
			var renewals [2]atomic.Int32
			paths := []string{}
			results := []chan result{}
			for i, ticket := range []obj{host, guest} {
				if ticket["protocol"] != rtc.Protocol || ticket["url"] != signal {
					t.Fatal("wrong native ticket")
				}
				path := "/probe/" + uuid.NewString()
				paths = append(paths, path)
				ch := make(chan result, 1)
				results = append(results, ch)
				tone := 440 * (i + 1)
				cfg := obj{"url": ticket["url"], "token": ticket["token"], "tone": tone, "expected": 1320 - tone, "ice": ice}
				mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/html")
					w.Write(probe)
				})
				mux.HandleFunc("GET "+path+"/config", func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(cfg) })
				mux.HandleFunc("POST "+path+"/result", func(w http.ResponseWriter, r *http.Request) {
					var res result
					_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&res)
					select {
					case ch <- res:
					default:
					}
				})
				cmds := make(chan string)
				commands = append(commands, cmds)
				mux.HandleFunc("GET "+path+"/command", func(w http.ResponseWriter, r *http.Request) {
					select {
					case cmd := <-cmds:
						w.Write([]byte(cmd))
					case <-t.Context().Done():
						w.WriteHeader(410)
					case <-r.Context().Done():
					}
				})
				// Stand-in for the application's authenticated host handler or guest credential.
				// Forward Parley's actual decision, not a cached or node-issued ticket.
				mux.HandleFunc("POST "+path+"/ticket", func(w http.ResponseWriter, r *http.Request) {
					renewals[i].Add(1)
					endpoint, k := "/v1/guest/ticket", cred
					if i == 0 {
						endpoint, k = base+"/host-ticket", key
					}
					req, _ := http.NewRequestWithContext(r.Context(), "POST", "http://"+apiAddr+endpoint, nil)
					req.Header.Set("Authorization", "Bearer "+k)
					resp, err := http.DefaultClient.Do(req)
					if err != nil {
						http.Error(w, "unavailable", 503)
						return
					}
					defer resp.Body.Close()
					w.WriteHeader(resp.StatusCode)
					io.Copy(w, resp.Body)
				})
			}
			for _, path := range paths {
				args := []string{"--headless", "--disable-audio-output", "--use-fake-device-for-media-stream", "--no-first-run", "--disable-background-networking", "--disable-sync", "--disable-extensions", "--no-default-browser-check", "--autoplay-policy=no-user-gesture-required", "--user-data-dir=" + chromeProfile(t), web.URL + path}
				if mode == "relay" {
					args = append([]string{localChromeICE}, args...)
				}
				cmd := exec.CommandContext(t.Context(), chrome, args...)
				if e = cmd.Start(); e != nil {
					t.Fatal(e)
				}
				t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
			}
			for i, ch := range results {
				select {
				case res := <-ch:
					t.Logf("peer %d: %+v", i, res)
					if res.Error != "" || res.Hits != 4 || res.Packets < 4 || res.Codec != "audio/opus" || (mode == "relay" && res.Kind != "relay") || (mode == "direct" && res.Kind != "host") {
						t.Fatal("did not decode the other peer's Opus tone over expected ICE path")
					}
				case <-time.After(30 * time.Second):
					t.Fatal("browser test timed out")
				}
			}
			snap, e := client.Snapshot(t.Context(), media.Room{SessionID: sid})
			if e != nil || len(snap.Connections) != 2 {
				t.Fatal("wrong native roster", e)
			}
			ask := func(i int, cmd string) result {
				t.Helper()
				select {
				case commands[i] <- cmd:
				case <-time.After(4 * time.Second):
					t.Fatalf("peer %d not polling", i)
				}
				select {
				case r := <-results[i]:
					if r.Error != "" {
						t.Fatal(r.Error)
					}
					return r
				case <-time.After(15 * time.Second):
					t.Fatalf("peer %d did not answer %s", i, cmd)
				}
				return result{}
			}
			until := func(check func() bool) {
				t.Helper()
				deadline := time.Now().Add(8 * time.Second)
				for !check() {
					if time.Now().After(deadline) {
						t.Fatal("state did not converge")
					}
					time.Sleep(100 * time.Millisecond)
				}
			}
			sidFor := func(id string) string {
				t.Helper()
				ss, err := client.Snapshot(t.Context(), media.Room{SessionID: sid})
				if err != nil {
					t.Fatal(err)
				}
				for _, c := range ss.Connections {
					if c.Identity == id {
						return c.ID
					}
				}
				return ""
			}
			identity := "g-" + g["guestId"].(string)
			oldSID := sidFor(identity)
			hostSID := sidFor("u-host")
			guestPath := base + "/guests/" + g["guestId"].(string) + "/"
			post(guestPath+"mute", key, nil, 200)
			until(func() bool { return !ask(1, "status").Allowed })
			ask(1, "force-send")
			silent := func() {
				t.Helper()
				time.Sleep(250 * time.Millisecond)
				first := ask(0, "status").Packets
				time.Sleep(550 * time.Millisecond)
				if last := ask(0, "status").Packets; last != first || first == 0 {
					t.Fatalf("muted packets still reaching host: %d -> %d", first, last)
				}
			}
			silent()
			ask(1, "cut")
			until(func() bool {
				fresh := sidFor(identity)
				return renewals[1].Load() > 0 && fresh != "" && fresh != oldSID && ask(1, "status").State == "connected"
			})
			if ask(1, "status").Allowed {
				t.Fatal("reconnect lost mute")
			}
			ask(1, "force-send")
			silent()
			if sidFor("u-host") != hostSID {
				t.Fatal("unaffected host reconnected")
			}
			if r := ask(1, "audio"); r.Hits != 4 {
				t.Fatal("guest stopped receiving host audio")
			}
			ask(1, "mic-off")
			post(base+"/microphone-policy", key, obj{"muted": true}, 200)
			post(guestPath+"unmute", key, nil, 200)
			// Wait for the asynchronous personal unmute to finish under the room ban.
			until(func() bool {
				req, _ := http.NewRequest("GET", "http://"+apiAddr+base+"/guests", nil)
				req.Header.Set("Authorization", "Bearer "+key)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				var list struct {
					Guests []struct {
						ID      string `json:"guestId"`
						Muted   bool
						Pending bool `json:"mediaPending"`
					}
				}
				if json.NewDecoder(resp.Body).Decode(&list) != nil {
					t.Fatal("bad guest roster")
				}
				for _, item := range list.Guests {
					if item.ID == g["guestId"] {
						return !item.Muted && !item.Pending
					}
				}
				return false
			})
			if r := ask(1, "mic-on"); r.Allowed || r.Enabled {
				t.Fatal("individual unmute bypassed room mute")
			}
			post(base+"/microphone-policy", key, obj{"muted": false}, 200)
			until(func() bool { return ask(1, "status").Allowed })
			if ask(1, "status").Enabled {
				t.Fatal("lifting policy remotely enabled microphone")
			}
			ask(1, "mic-on")
			if r := ask(0, "audio"); r.Hits != 4 {
				t.Fatal("host did not decode new guest stream")
			}
			// Keep an unused ticket across removal; it must not be usable afterwards.
			spare := post("/v1/guest/ticket", cred, nil, 200)
			mux.HandleFunc("GET "+paths[1]+"/stale", func(w http.ResponseWriter, r *http.Request) { json.NewEncoder(w).Encode(spare) })
			before := renewals[1].Load()
			post(guestPath+"remove", key, nil, 200)
			until(func() bool { return ask(1, "status").State == "removed" && sidFor(identity) == "" })
			post("/v1/guest/ticket", cred, nil, 403)
			if renewals[1].Load() != before {
				t.Fatal("terminal removal triggered reconnect")
			}
			if r := ask(1, "replay"); r.State != "rejected" {
				t.Fatal("removed guest joined with previously issued ticket")
			}
			t.Log("verified media mute, fresh-ticket reconnect while muted, recovery of Opus, removal and old ticket rejection")

			post(base+"/end", key, nil, 200)
			for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
				snap, e = client.Snapshot(t.Context(), media.Room{SessionID: sid})
				if e != nil || !snap.Exists {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			until(func() bool { return ask(0, "status").State == "ended" })
			if renewals[0].Load() != 0 {
				t.Fatal("end triggered host reconnect")
			}
			if e != nil || snap.Exists {
				t.Fatal("native room not closed", e)
			}
		})
	}
}
