package integration

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/luminyra/cask/casktest"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/luminyra/parley/internal/meeting"
	"github.com/luminyra/parley/internal/rtc"
	"github.com/pion/webrtc/v4"
	"golang.org/x/net/websocket"
)

type fixture struct {
	t                          *testing.T
	s                          meeting.Service
	ws                         string
	h                          http.Handler
	app, key, other, sid, base string
}

func testDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	const env = "PARLEY_TEST_DATABASE"
	if os.Getenv(env) == "" {
		t.Skip("run test/integration.sh")
	}
	db, e := pgxpool.New(t.Context(), casktest.URL(t, env))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(db.Close)
	return db
}

func setup(t *testing.T) *fixture {
	t.Helper()
	db := testDatabase(t)
	client, ws := localNode(t)
	f := &fixture{t: t, ws: ws, s: meeting.Service{DB: db, Media: client}, app: "app-" + uuid.NewString()}
	var e error
	if e = f.s.Migrate(t.Context()); e != nil {
		t.Fatal(e)
	}
	if f.key, e = f.s.AddApp(t.Context(), f.app); e != nil {
		t.Fatal(e)
	}
	if f.other, e = f.s.AddApp(t.Context(), "app-"+uuid.NewString()); e != nil {
		t.Fatal(e)
	}
	f.h = f.s.Handler()
	f.sid = f.post("/v1/backend/meetings", f.key, `{"title":"moderation","ownerId":"host","capacity":2,"requestId":"1"}`, 200)["sessionId"].(string)
	f.base = "/v1/backend/sessions/" + f.sid
	t.Cleanup(func() { f.post(f.base+"/end", f.key, "", 200) })
	return f
}
func (f *fixture) post(path, key, body string, status int) map[string]any {
	f.t.Helper()
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	var data map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &data)
	if w.Code != status {
		f.t.Fatalf("%s: HTTP %d (%v), expected %d", path, w.Code, data["code"], status)
	}
	return data
}
func (f *fixture) guest() (id, cred string) {
	inv := f.post(f.base+"/invitations", f.key, "", 200)
	g := f.post("/v1/guest/redeem", inv["invitation"].(string), `{"displayName":"Guest"}`, 200)
	return g["guestId"].(string), g["credential"].(string)
}
func (f *fixture) tick() {
	f.t.Helper()
	f.exec(`UPDATE parley_sessions SET check_after=now() WHERE id=$1`, f.sid)
	if e := f.s.Reconcile(f.t.Context()); e != nil {
		f.t.Fatal(e)
	}
}
func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, e := f.s.DB.Exec(f.t.Context(), q, args...); e != nil {
		f.t.Fatal(e)
	}
}
func (f *fixture) state(id string) string {
	f.t.Helper()
	var state string
	if e := f.s.DB.QueryRow(f.t.Context(), `SELECT state FROM parley_guests WHERE id=$1`, id).Scan(&state); e != nil {
		f.t.Fatal(e)
	}
	return state
}

func localNode(t *testing.T) (*native.Client, string) {
	t.Helper()
	public := httptest.NewUnstartedServer(nil)
	url := "ws://" + public.Listener.Addr().String() + rtc.SignalPath
	key := uuid.NewString()
	node, err := rtc.New(url, key)
	if err != nil {
		t.Fatal(err)
	}
	public.Config.Handler = node.Public()
	public.Start()
	t.Cleanup(public.Close)
	admin := httptest.NewServer(node.Admin())
	t.Cleanup(admin.Close)
	client, err := native.New(admin.URL, key)
	if err != nil {
		t.Fatal(err)
	}
	return client, url
}

// joins reports whether the node accepts a managed ticket.
func (f *fixture) joins(token string) bool {
	f.t.Helper()
	addr := strings.TrimSuffix(f.ws, rtc.SignalPath)
	ws, err := websocket.Dial(addr+rtc.ManagedSignalPath, "", "http"+strings.TrimPrefix(addr, "ws"))
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { ws.Close() })
	_ = ws.SetDeadline(time.Now().Add(3 * time.Second))
	if err := websocket.JSON.Send(ws, map[string]string{"type": "join", "token": token}); err != nil {
		f.t.Fatal(err)
	}
	var joined struct{ Type string }
	return websocket.JSON.Receive(ws, &joined) == nil && joined.Type == "joined"
}

type voicePeer struct {
	*websocket.Conn
	pc *webrtc.PeerConnection
}

func (p *voicePeer) Close() error { return errors.Join(p.Conn.Close(), p.pc.Close()) }
func signal(addr, token string) (_ io.Closer, err error) {
	ws, err := websocket.Dial(addr, "", strings.TrimSuffix("http"+strings.TrimPrefix(addr, "ws"), rtc.SignalPath))
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			ws.Close()
		}
	}()
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			pc.Close()
		}
	}()
	connected := make(chan struct{}, 1)
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		if s == webrtc.PeerConnectionStateConnected {
			select {
			case connected <- struct{}{}:
			default:
			}
		}
	})
	if _, err = pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		return nil, err
	}
	gather := webrtc.GatheringCompletePromise(pc)
	if err = pc.SetLocalDescription(offer); err != nil {
		return nil, err
	}
	<-gather
	ws.SetDeadline(time.Now().Add(10 * time.Second))
	if err = websocket.JSON.Send(ws, map[string]string{"type": "offer", "token": token, "sdp": pc.LocalDescription().SDP}); err != nil {
		return nil, err
	}
	var answer struct{ Type, SDP string }
	if err = websocket.JSON.Receive(ws, &answer); err != nil {
		return nil, err
	}
	if answer.Type != "answer" {
		return nil, errors.New("offer rejected")
	}
	if err = pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer.SDP}); err != nil {
		return nil, err
	}
	select {
	case <-connected:
	case <-time.After(8 * time.Second):
		return nil, errors.New("media connection timeout")
	}
	ws.SetDeadline(time.Time{})
	return &voicePeer{ws, pc}, nil
}

// The client and server observe ICE connection completion independently.
func (f *fixture) connectedGuest() media.Connection {
	f.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		snap, err := f.s.Media.Snapshot(f.t.Context(), media.Room{SessionID: f.sid})
		if err != nil {
			f.t.Fatal(err)
		}
		if len(snap.Connections) == 1 {
			return snap.Connections[0]
		}
		if len(snap.Connections) > 1 || time.Now().After(deadline) {
			f.t.Fatalf("unexpected roster: %+v", snap.Connections)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestLiveModeration(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	id, c := f.guest()
	next, _ := f.guest()
	path := f.base + "/guests/" + id + "/"
	f.post(path+"admit", f.key, "", 200)
	ticket := f.post("/v1/guest/ticket", c, "", 200)["token"].(string)
	ws, e := signal(f.ws, ticket)
	if e != nil {
		t.Fatal(e)
	}
	defer ws.Close()
	roster := func(muted bool) {
		t.Helper()
		if p := f.connectedGuest(); p.Access != media.GuestProfile(muted) {
			t.Fatalf("unexpected microphone permission: %+v", p.Access)
		}
	}
	roster(false)
	f.post(path+"mute", f.other, "", 404)
	f.post(path+"remove", c, "", 401)
	f.post(path+"mute", f.key, "", 200)
	f.tick()
	roster(true)
	// Simulate a missed permission change on the SFU; repair must not need another HTTP command.
	if _, err := f.s.Media.Mute(ctx, media.Room{SessionID: f.sid}, "g-"+id, false); err != nil {
		t.Fatal(err)
	}
	f.tick()
	roster(true)
	f.post(f.base+"/microphone-policy", f.key, `{"muted":true}`, 200)
	f.post(path+"unmute", f.key, "", 200)
	f.tick()
	roster(true)
	f.post(f.base+"/microphone-policy", f.key, `{"muted":false}`, 200)
	f.tick()
	roster(false)
	// A snapshot discovers the live connection.
	var n int
	if e = f.s.DB.QueryRow(ctx, `SELECT count(*) FROM parley_presences WHERE session_id=$1 AND left_at IS NULL`, f.sid).Scan(&n); e != nil || n != 1 {
		t.Fatal("presence not repaired", n, e)
	}
	f.post(path+"remove", f.key, "", 200)
	f.post("/v1/guest/ticket", c, "", 403)
	npath := f.base + "/guests/" + next + "/admit"
	f.post(npath, f.key, "", 409)
	f.tick()
	if f.state(id) != "removed" {
		t.Fatal("not removed")
	}
	if again, e := signal(f.ws, ticket); e == nil {
		again.Close()
		t.Fatal("RTC accepted revoked join ticket")
	}
	f.post(path+"remove", f.key, "", 200)
	f.post(npath, f.key, "", 200)
	f.tick()
	if e = f.s.DB.QueryRow(ctx, `SELECT count(*) FROM parley_presences WHERE session_id=$1 AND left_at IS NULL`, f.sid).Scan(&n); e != nil || n != 0 {
		t.Fatal("missing leave not repaired", n, e)
	}
}

type down struct{ meeting.Media }

func (down) Snapshot(context.Context, media.Room) (media.Snapshot, error) {
	return media.Snapshot{}, errors.New("offline")
}
func (down) Remove(context.Context, media.Room, string, int64) (time.Duration, error) {
	return 0, errors.New("offline")
}
func TestReclaimAndRetry(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	id, c := f.guest()
	path := f.base + "/guests/" + id + "/admit"
	f.post(path, f.key, "", 200)
	f.tick()
	if f.state(id) != "admitted" {
		t.Fatal("lost reconnect grace")
	}
	f.exec(`UPDATE parley_guests SET absent_since=now()-interval '3 minutes' WHERE id=$1`, id)
	f.exec(`UPDATE parley_sessions SET check_after=now() WHERE id=$1`, f.sid)
	real := f.s.Media
	f.s.Media = down{real}
	if e := f.s.Reconcile(ctx); e == nil || f.state(id) != "admitted" {
		t.Fatal("failed roster must not reclaim", e)
	}
	f.s.Media = real
	f.tick()
	if f.state(id) != "waiting" {
		t.Fatal("absent guest retained seat")
	}
	f.post(path, f.key, "", 200)
	f.post("/v1/guest/leave", c, "", 200)
	f.s.Media = down{real}
	if e := f.s.Reconcile(ctx); e == nil || f.state(id) != "releasing" {
		t.Fatal("release did not survive failed RPC", e)
	}
	f.s.Media = real
	f.exec(`UPDATE parley_guests SET apply_after=now() WHERE id=$1`, id)
	f.tick()
	if f.state(id) != "waiting" {
		t.Fatal("release not retried")
	}
	f.post("/v1/guest/leave", c, "", 200)
}

func TestMuteBeforeFirstJoin(t *testing.T) {
	f := setup(t)
	id, c := f.guest()
	path := f.base + "/guests/" + id + "/"
	f.post(path+"admit", f.key, "", 200)
	f.post(path+"mute", f.key, "", 200)
	f.tick()
	var pending bool
	if e := f.s.DB.QueryRow(t.Context(), `SELECT apply_after IS NOT NULL FROM parley_guests WHERE id=$1`, id).Scan(&pending); e != nil || pending {
		t.Fatal("offline mute not applied", e)
	}
	time.Sleep(2100 * time.Millisecond)
	ticket := f.post("/v1/guest/ticket", c, "", 200)["token"].(string)
	ws, e := signal(f.ws, ticket)
	if e != nil {
		t.Fatal(e)
	}
	defer ws.Close()
	if p := f.connectedGuest(); p.Access != media.ListenOnly {
		t.Fatalf("fresh join did not inherit mute: %+v", p.Access)
	}
}

func TestConfirmedMissingRoom(t *testing.T) {
	f := setup(t)
	f.tick()
	f.exec(`UPDATE parley_sessions SET missing_since=now()-interval '5 minutes' WHERE id=$1`, f.sid)
	f.tick()
	f.post(f.base+"/host-ticket", f.key, "", 200)
	if e := f.s.Media.Close(t.Context(), media.Room{SessionID: f.sid}); e != nil {
		t.Fatal(e)
	}
	f.tick()
	var open bool
	if e := f.s.DB.QueryRow(t.Context(), `SELECT ended_at IS NULL AND missing_since IS NOT NULL FROM parley_sessions WHERE id=$1`, f.sid).Scan(&open); e != nil || !open {
		t.Fatal("no recovery window", e)
	}
	f.exec(`UPDATE parley_sessions SET missing_since=now()-interval '3 minutes' WHERE id=$1`, f.sid)
	f.tick()
	f.post(f.base+"/host-ticket", f.key, "", 410)
}
