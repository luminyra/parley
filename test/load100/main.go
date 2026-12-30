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

	"github.com/google/uuid"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"golang.org/x/net/websocket"
)

const n = 100
const api = "http://127.0.0.1:8080"
const ws = "ws://127.0.0.1:7880/rtc/v2"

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

type counts struct{ bytes, pkts, gaps atomic.Uint64 }
type message struct {
	Type, ID, SDP, Reason string
	Participants          []struct {
		Identity string
		Tracks   []struct{ ID, Source string }
	}
}
type client struct {
	socket  *websocket.Conn
	answers chan message
	tracks  [11]string
	mu      sync.Mutex
	flows   [11]counts
	join    time.Duration
	peers   []*webrtc.PeerConnection
}

func report(errs chan<- error, e error) {
	select {
	case errs <- e:
	default:
	}
}
func (c *client) connect(ctx context.Context, token string, errs chan<- error) error {
	conn, e := websocket.Dial(ws, "", "http://127.0.0.1:7880")
	if e != nil {
		return e
	}
	c.socket = conn
	c.answers = make(chan message, 1)
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if e = websocket.JSON.Send(conn, payload{"type": "join", "token": token}); e != nil {
		return e
	}
	var joined message
	if e = websocket.JSON.Receive(conn, &joined); e != nil {
		return e
	}
	if joined.Type != "joined" {
		return errors.New("join rejected")
	}
	conn.SetDeadline(time.Time{})
	go func() {
		for {
			var m message
			if e := websocket.JSON.Receive(conn, &m); e != nil {
				if ctx.Err() == nil {
					report(errs, e)
				}
				return
			}
			switch m.Type {
			case "error", "leave":
				report(errs, fmt.Errorf("%s: %s", m.Type, m.Reason))
				return
			case "answer":
				select {
				case c.answers <- m:
				case <-ctx.Done():
					return
				}
			case "state":
				var tracks [11]string
				for _, p := range m.Participants {
					i, e := strconv.Atoi(p.Identity)
					if e == nil && i >= 0 && i < len(tracks) {
						for _, t := range p.Tracks {
							if t.Source == "camera" {
								tracks[i] = t.ID
							}
						}
					}
				}
				c.mu.Lock()
				c.tracks = tracks
				c.mu.Unlock()
			}
		}
	}()
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if e := websocket.JSON.Send(conn, payload{"type": "ping"}); e != nil {
					return
				}
			}
		}
	}()
	return nil
}
func (c *client) media(ctx context.Context, api *webrtc.API, p int, track string, fs [][]byte, errs chan<- error) error {
	pc, e := api.NewPeerConnection(webrtc.Configuration{})
	if e != nil {
		return e
	}
	c.peers = append(c.peers, pc)
	id := uuid.NewString()
	msg := payload{"id": id}
	var local *webrtc.TrackLocalStaticSample
	if track == "" {
		msg["type"] = "publish"
		msg["source"] = "camera"
		local, e = webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000}, "camera", id)
		if e != nil {
			return e
		}
		_, e = pc.AddTransceiverFromTrack(local, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
	} else {
		msg["type"] = "subscribe"
		msg["track"] = track
		_, e = pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
		pc.OnTrack(func(in *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
			var last uint16
			first := true
			for {
				pkt, _, e := in.ReadRTP()
				if e != nil {
					return
				}
				seq := pkt.SequenceNumber
				delta := int16(seq - last)
				if !first && delta > 1 {
					c.flows[p].gaps.Add(uint64(delta - 1))
				}
				if first || delta > 0 {
					last = seq
					first = false
				}
				c.flows[p].pkts.Add(1)
				c.flows[p].bytes.Add(uint64(len(pkt.Payload)))
			}
		})
	}
	if e != nil {
		return e
	}
	offer, e := pc.CreateOffer(nil)
	if e != nil {
		return e
	}
	g := webrtc.GatheringCompletePromise(pc)
	if e = pc.SetLocalDescription(offer); e != nil {
		return e
	}
	select {
	case <-g:
	case <-time.After(10 * time.Second):
		return errors.New("ICE timeout")
	}
	msg["sdp"] = pc.LocalDescription().SDP
	if e = websocket.JSON.Send(c.socket, msg); e != nil {
		return e
	}
	select {
	case a := <-c.answers:
		if a.ID != id {
			return errors.New("wrong SDP answer")
		}
		if e = pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: a.SDP}); e != nil {
			return e
		}
	case <-time.After(12 * time.Second):
		return errors.New("SDP timeout")
	}
	if local != nil {
		go func() {
			dt := time.Second / 15
			t := time.NewTicker(dt)
			defer t.Stop()
			i := 0
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if e := local.WriteSample(media.Sample{Data: fs[i], Duration: dt}); e != nil {
						report(errs, e)
						return
					}
					i = (i + 1) % len(fs)
				}
			}
		}()
	}
	return nil
}
func metrics(clients *[n]client) (map[string]float64, error) {
	m := map[string]float64{}
	for i := range clients {
		for j := range clients[i].flows {
			f := &clients[i].flows[j]
			m["packets"] += float64(f.pkts.Load())
			m["gaps"] += float64(f.gaps.Load())
		}
	}
	micros, e := nodeStat("usage_usec")
	if e != nil {
		return nil, e
	}
	m["cpu_seconds"] = float64(micros) / 1e6
	return m, nil
}

// nodeStat reads one counter of the node's container: cpu.stat and memory.stat.
func nodeStat(name string) (uint64, error) {
	stat, e := os.ReadFile("/bench-stats/node")
	if e != nil {
		return 0, e
	}
	for line := range strings.Lines(string(stat)) {
		if value, ok := strings.CutPrefix(line, name+" "); ok {
			return strconv.ParseUint(strings.TrimSpace(value), 10, 64)
		}
	}
	return 0, fmt.Errorf("no %s in the node statistics", name)
}

// anonMiB is the memory of the node process, without the page cache.
func anonMiB() (float64, error) {
	bytes, e := nodeStat("anon")
	return float64(bytes) / (1 << 20), e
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
	m, e := post("/v1/backend/meetings", key, payload{"requestId": "benchmark", "title": "local media test", "ownerId": "0", "mediaKind": "video", "capacity": n}, 200)
	if e != nil {
		return e
	}
	base := "/v1/backend/sessions/" + val(m, "sessionId")
	defer post(base+"/end", key, nil, 200)
	var clients [n]client
	errs := make(chan error, 1)
	engine := &webrtc.MediaEngine{}
	if e = engine.RegisterCodec(webrtc.RTPCodecParameters{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000, PayloadType: 96}, webrtc.RTPCodecTypeVideo); e != nil {
		return e
	}
	var settings webrtc.SettingEngine
	settings.SetIncludeLoopbackCandidate(true)
	rtcAPI := webrtc.NewAPI(webrtc.WithMediaEngine(engine), webrtc.WithSettingEngine(settings))
	defer func() {
		cancel()
		for i := range clients {
			c := &clients[i]
			if c.socket != nil {
				c.socket.Close()
			}
			for _, pc := range c.peers {
				pc.Close()
			}
		}
	}()
	start := time.Now()
	batch := func(size int, fn func(int) error) error {
		for first := 0; first < n; first += size {
			var wg sync.WaitGroup
			for i := first; i < min(n, first+size); i++ {
				wg.Go(func() {
					if e := fn(i); e != nil {
						report(errs, fmt.Errorf("client %d: %w", i, e))
					}
				})
			}
			wg.Wait()
			select {
			case e := <-errs:
				return e
			default:
			}
		}
		return nil
	}
	if e = batch(4, func(i int) error {
		now := time.Now()
		t, e := post(base+"/member-ticket", key, payload{"userId": strconv.Itoa(i)}, 200)
		if e != nil {
			return e
		}
		if val(t, "url") != ws || val(t, "protocol") != "parley-rtc.v2" {
			return errors.New("unexpected ticket")
		}
		e = clients[i].connect(ctx, val(t, "token"), errs)
		clients[i].join = time.Since(now)
		return e
	}); e != nil {
		return e
	}
	extra, e := post(base+"/member-ticket", key, payload{"userId": "overflow"}, 409)
	if e != nil {
		return e
	}
	if val(extra, "code") != "PARLEY_FULL" {
		return errors.New("unexpected capacity result")
	}
	lat := make([]time.Duration, n)
	for i := range clients {
		lat[i] = clients[i].join
	}
	slices.Sort(lat)
	emit(payload{"phase": "joined", "participants": n, "ramp_seconds": time.Since(start).Seconds(), "join_p95_ms": lat[94].Milliseconds(), "join_max_ms": lat[n-1].Milliseconds(), "seat_101": extra["code"]})
	for i := range 11 {
		size := 1
		if i < 2 {
			size = 0
		}
		if e := clients[i].media(ctx, rtcAPI, i, "", fs[size], errs); e != nil {
			return e
		}
	}
	var tracks [11]string
	until := time.Now().Add(15 * time.Second)
	for {
		clients[0].mu.Lock()
		tracks = clients[0].tracks
		clients[0].mu.Unlock()
		if !slices.Contains(tracks[:], "") {
			break
		}
		if time.Now().After(until) {
			return errors.New("missing camera tracks")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if e = batch(12, func(i int) error {
		for p, id := range tracks {
			if wants(i, p) {
				if e := clients[i].media(ctx, rtcAPI, p, id, nil, errs); e != nil {
					return e
				}
			}
		}
		return nil
	}); e != nil {
		return e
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
	before, e := metrics(&clients)
	if e != nil {
		return e
	}
	t0 := time.Now()
	var total uint64
	low := 900
	startMem, e := anonMiB()
	if e != nil {
		return e
	}
	peakMem := startMem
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
		mem, e := anonMiB()
		if e != nil {
			return e
		}
		peakMem = max(peakMem, mem)
		if elapsed%15 == 0 {
			emit(payload{"phase": "progress", "steady_seconds": elapsed, "sfu_anon_mib": mem, "active_tracks": got, "window_payload_mbps": float64(bytes) * 8 / float64(step) / 1e6})
		}
		if got < 900 {
			return fmt.Errorf("only %d/900 active tracks at second %d, node at %.0f MiB", got, elapsed, mem)
		}
	}
	dt := time.Since(t0).Seconds()
	after, e := metrics(&clients)
	if e != nil {
		return e
	}
	deltas := map[string]float64{}
	for k, v := range after {
		deltas[k] = v - before[k]
	}
	if deltas["packets"] <= 0 || deltas["gaps"] < 0 {
		return errors.New("missing loss telemetry or counters reset")
	}
	loss := 100 * deltas["gaps"] / (deltas["packets"] + deltas["gaps"])
	cpu := deltas["cpu_seconds"] / dt
	mbps := float64(total) * 8 / dt / 1e6
	connected := 0
	for i := range clients {
		healthy := true
		for _, pc := range clients[i].peers {
			healthy = healthy && pc.ConnectionState() == webrtc.PeerConnectionStateConnected
		}
		if healthy {
			connected++
		}
	}
	emit(payload{"phase": "steady", "seconds": dt, "connected": connected, "min_active_tracks_per_window": low, "received_payload_mbps": mbps, "sfu_cpu_cores": cpu, "sfu_anon_mib_start": startMem, "sfu_anon_mib_peak": peakMem, "sfu_cpu_pct_of_2_cores": 50 * cpu, "receiver_sequence_gap_pct": loss, "counter_deltas": deltas})
	cancel()
	if connected != n || mbps < 243 || math.IsNaN(cpu) || cpu <= 0 || cpu >= 1 || loss >= 0.5 {
		return errors.New("baseline failed: population, delivery (>=90% of 270 Mbps), or SFU CPU (<50% of 2 cores) or receiver sequence gaps (<0.5%)")
	}
	return nil
}
func main() {
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
