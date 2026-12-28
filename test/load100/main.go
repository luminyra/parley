// One bounded, loopback-only meeting. No production credentials or remote endpoint options.
package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/livekit/protocol/livekit"
	"github.com/livekit/protocol/logger"
	sdk "github.com/livekit/server-sdk-go/v2"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

const n = 100
const api = "http://127.0.0.1:8080"
const ws = "ws://127.0.0.1:7880"

var httpc = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type payload map[string]any

func post(path, key string, body payload, status int) (payload, error) {
	b, e := json.Marshal(body)
	if e != nil {
		return nil, e
	}
	r, e := http.NewRequest("POST", api+path, bytes.NewReader(b))
	if e != nil {
		return nil, e
	}
	r.Header.Set("Authorization", "Bearer "+key)
	r.Header.Set("Content-Type", "application/json")
	res, e := httpc.Do(r)
	if e != nil {
		return nil, e
	}
	defer res.Body.Close()
	var out payload
	if e = json.NewDecoder(res.Body).Decode(&out); e != nil {
		return nil, e
	}
	if res.StatusCode != status {
		return nil, fmt.Errorf("HTTP %d: %v (expected %d)", res.StatusCode, out["code"], status)
	}
	return out, nil
}
func val(p payload, k string) string { s, _ := p[k].(string); return s }
func guest(base, key string, admit int) (payload, error) {
	i, e := post(base+"/invitations", key, nil, 200)
	if e != nil {
		return nil, e
	}
	g, e := post("/v1/guest/redeem", val(i, "invitation"), payload{"displayName": "load guest"}, 200)
	if e != nil {
		return nil, e
	}
	a, e := post(base+"/guests/"+val(g, "guestId")+"/admit", key, nil, admit)
	if e != nil || admit != 200 {
		return a, e
	}
	return post("/v1/guest/ticket", val(g, "credential"), nil, 200)
}
func frames(path string) ([][]byte, error) {
	b, e := os.ReadFile(path)
	if e != nil {
		return nil, e
	}
	if len(b) < 32 || string(b[:4]) != "DKIF" || string(b[8:12]) != "VP80" {
		return nil, errors.New("not VP8 IVF")
	}
	b = b[32:]
	var f [][]byte
	for len(b) >= 12 {
		size := int(binary.LittleEndian.Uint32(b))
		if size <= 0 || size > len(b)-12 {
			return nil, errors.New("invalid IVF frame")
		}
		f = append(f, b[12:12+size])
		b = b[12+size:]
	}
	if len(f) == 0 || len(b) != 0 {
		return nil, io.ErrUnexpectedEOF
	}
	return f, nil
}

// 2 alternate large publishers + 9 small publishers: even a publisher receives
// nine distinct remote tracks, never a loopback copy of its own camera.
func wants(client, pub int) bool {
	if pub < 0 || pub >= 11 {
		return false
	}
	if pub < 2 {
		return pub == 1-client%2
	}
	omit := 2 + client%9
	if client >= 2 && client < 11 {
		omit = client
	}
	return pub != omit
}

type counts struct{ bytes, pkts atomic.Uint64 }
type client struct {
	room  *sdk.Room
	flows [11]counts
	join  time.Duration
}

func publish(ctx context.Context, r *sdk.Room, idx int, fs [][]byte, errs chan<- error) error {
	t, e := sdk.NewLocalTrack(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000})
	if e != nil {
		return e
	}
	width, height := uint32(320), uint32(180)
	if idx < 2 {
		width, height = 1280, 720
	}
	_, e = r.LocalParticipant.PublishTrack(t, &sdk.TrackPublicationOptions{Name: strconv.Itoa(idx), Source: livekit.TrackSource_CAMERA, VideoWidth: int(width), VideoHeight: int(height)})
	if e != nil {
		return e
	}
	go func() {
		dt := time.Second / 15
		timer := time.NewTicker(dt)
		defer timer.Stop()
		i := 0
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				if e := t.WriteSample(media.Sample{Data: fs[i], Duration: dt}, nil); e != nil {
					select {
					case errs <- e:
					default:
					}
					return
				}
				i = (i + 1) % len(fs)
			}
		}
	}()
	return nil
}
func metrics() (map[string]float64, error) {
	resp, e := httpc.Get("http://127.0.0.1:6789/metrics")
	if e != nil {
		return nil, e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, errors.New("metrics unavailable")
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if e != nil {
		return nil, e
	}
	m := map[string]float64{}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "#") {
			continue
		}
		f := strings.Fields(l)
		if len(f) != 2 {
			continue
		}
		v, e := strconv.ParseFloat(f[1], 64)
		if e != nil {
			continue
		}
		k := f[0]
		if strings.Contains(k, `direction="outgoing"`) {
			switch {
			case strings.HasPrefix(k, "livekit_packet_total{") && strings.Contains(k, `transmission="initial"`):
				m["packets"] += v
			case strings.HasPrefix(k, "livekit_packet_loss_total{"):
				m["lost"] += v
			case strings.HasPrefix(k, "livekit_packet_loss_percent_count{"):
				m["reports"] += v
			case strings.HasPrefix(k, "livekit_packet_bytes{"):
				m["bytes"] += v
			}
		}
	}
	stat, e := os.ReadFile("/bench-stats/cpu")
	if e != nil {
		return nil, e
	}
	var micros uint64
	if _, e = fmt.Sscanf(string(stat), "usage_usec %d", &micros); e != nil {
		return nil, e
	}
	m["cpu_seconds"] = float64(micros) / 1e6
	return m, nil
}
func emit(p payload) { _ = json.NewEncoder(os.Stdout).Encode(p) }
func run() error {
	seconds, e := strconv.Atoi(os.Getenv("STEADY_SECONDS"))
	if e != nil || seconds < 10 || seconds > 1800 {
		return errors.New("steady seconds outside [10,1800]")
	}
	key := os.Getenv("LOAD_APP_KEY")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var fs [2][][]byte
	for i, file := range []string{"large", "small"} {
		fs[i], e = frames("/fixtures/" + file + ".ivf")
		if e != nil {
			return e
		}
	}
	m, e := post("/v1/backend/meetings", key, payload{"requestId": "benchmark", "title": "local media test", "ownerId": "host", "capacity": n}, 200)
	if e != nil {
		return e
	}
	base := "/v1/backend/sessions/" + val(m, "sessionId")
	defer post(base+"/end", key, nil, 200)
	var clients [n]client
	errs := make(chan error, 1)
	var reconnects, disconnects atomic.Uint64
	start := time.Now()
	for first := 0; first < n; first += 4 {
		var wg sync.WaitGroup
		for i := first; i < min(n, first+4); i++ {
			wg.Go(func() {
				c := &clients[i]
				now := time.Now()
				var ticket payload
				var e error
				if i == 0 {
					ticket, e = post(base+"/host-ticket", key, nil, 200)
				} else {
					ticket, e = guest(base, key, 200)
				}
				if e == nil && (val(ticket, "url") != ws || val(ticket, "token") == "") {
					e = errors.New("invalid local ticket")
				}
				if e == nil {
					cb := sdk.NewRoomCallback()
					cb.OnReconnecting = func() { reconnects.Add(1) }
					cb.OnDisconnected = func() { disconnects.Add(1) }
					cb.OnTrackPublished = func(pub *sdk.RemoteTrackPublication, _ *sdk.RemoteParticipant) {
						idx, e := strconv.Atoi(pub.Name())
						if e == nil && wants(i, idx) {
							if e = pub.SetSubscribed(true); e != nil {
								select {
								case errs <- e:
								default:
								}
							}
						}
					}
					cb.OnTrackSubscribed = func(tr *webrtc.TrackRemote, pub *sdk.RemoteTrackPublication, _ *sdk.RemoteParticipant) {
						idx, e := strconv.Atoi(pub.Name())
						if e != nil || !wants(i, idx) {
							select {
							case errs <- errors.New("unexpected track"):
							default:
							}
							return
						}
						go func() {
							for {
								pkt, _, e := tr.ReadRTP()
								if e != nil {
									return
								}
								c.flows[idx].bytes.Add(uint64(len(pkt.Payload)))
								c.flows[idx].pkts.Add(1)
							}
						}()
					}
					c.room, e = sdk.ConnectToRoomWithToken(ws, val(ticket, "token"), cb, sdk.WithAutoSubscribe(false), sdk.WithConnectTimeout(12*time.Second))
				}
				if e != nil {
					select {
					case errs <- fmt.Errorf("join %d: %w", i, e):
					default:
					}
				}
				c.join = time.Since(now)
			})
		}
		wg.Wait()
		select {
		case e := <-errs:
			return e
		default:
		}
	}
	extra, e := guest(base, key, 409)
	if e != nil {
		return e
	}
	if val(extra, "code") != "PARLEY_FULL" {
		return errors.New("unexpected 101st admission result")
	}
	lat := make([]time.Duration, n)
	for i := range clients {
		lat[i] = clients[i].join
	}
	slices.Sort(lat)
	emit(payload{"phase": "joined", "participants": n, "ramp_seconds": time.Since(start).Seconds(), "join_p95_ms": lat[94].Milliseconds(), "join_max_ms": lat[n-1].Milliseconds(), "seat_101": extra["code"]})
	for i := 0; i < 11; i++ {
		size := 1
		if i < 2 {
			size = 0
		}
		if e := publish(ctx, clients[i].room, i, fs[size], errs); e != nil {
			return e
		}
	}
	snap := func() (snap [n][11]uint64) {
		for i := range clients {
			for p := range clients[i].flows {
				snap[i][p] = clients[i].flows[p].bytes.Load()
			}
		}
		return
	}
	diff := func(a, b [n][11]uint64) (int, uint64) {
		var count int
		var bytes uint64
		for i := range b {
			for p, v := range b[i] {
				if v > a[i][p] {
					count++
					bytes += v - a[i][p]
				}
			}
		}
		return count, bytes
	}
	deadline := time.Now().Add(45 * time.Second)
	var active int
	for time.Now().Before(deadline) {
		a := snap()
		time.Sleep(time.Second)
		active, _ = diff(a, snap())
		if active == n*9 {
			break
		}
	}
	emit(payload{"phase": "warmup", "active_tracks": active, "expected": n * 9})
	if active != n*9 {
		return errors.New("incomplete media fanout; no steady-state result")
	}
	before, e := metrics()
	if e != nil {
		return e
	}
	t0 := time.Now()
	var total uint64
	low := 900
	last := snap()
	for elapsed := 0; elapsed < seconds; {
		step := min(5, seconds-elapsed)
		time.Sleep(time.Duration(step) * time.Second)
		elapsed += step
		curr := snap()
		got, bytes := diff(last, curr)
		last = curr
		total += bytes
		low = min(low, got)
		select {
		case e := <-errs:
			return e
		default:
		}
		if elapsed%60 == 0 {
			emit(payload{"phase": "progress", "steady_seconds": elapsed, "active_tracks": got, "window_payload_mbps": float64(bytes) * 8 / float64(step) / 1e6})
		}
		if got < 900 {
			return fmt.Errorf("only %d/900 active tracks at second %d", got, elapsed)
		}
	}
	dt := time.Since(t0).Seconds()
	after, e := metrics()
	if e != nil {
		return e
	}
	deltas := map[string]float64{}
	for k, v := range after {
		deltas[k] = v - before[k]
	}
	if deltas["reports"] <= 0 || deltas["packets"] <= 0 || deltas["lost"] < 0 {
		return errors.New("missing loss telemetry or counters reset")
	}
	loss := 100 * deltas["lost"] / deltas["packets"]
	cpu := deltas["cpu_seconds"] / dt
	mbps := float64(total) * 8 / dt / 1e6
	connected := 0
	for i := range clients {
		if clients[i].room.ConnectionState() == sdk.ConnectionStateConnected {
			connected++
		}
	}
	emit(payload{"phase": "steady", "seconds": dt, "connected": connected, "min_active_tracks_per_window": low, "received_payload_mbps": mbps, "sfu_cpu_cores": cpu, "sfu_cpu_pct_of_2_cores": 50 * cpu, "reconnects": reconnects.Load(), "disconnects": disconnects.Load(), "outgoing_loss_pct": loss, "outgoing_rtp_mbps": deltas["bytes"] * 8 / dt / 1e6, "server_metric_deltas": deltas})
	cancel()
	if connected != n || reconnects.Load()+disconnects.Load() > 0 || mbps < 243 || math.IsNaN(cpu) || cpu <= 0 || cpu >= 1 || loss >= 0.5 {
		return errors.New("baseline failed: population, delivery (>=90% of 270 Mbps), or SFU CPU (<50% of 2 cores) or outgoing packet loss (<0.5%)")
	}
	return nil
}
func main() {
	logger.InitFromConfig(&logger.Config{Level: "error"}, "load100")
	sdk.SetLogger(logger.GetLogger())
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
