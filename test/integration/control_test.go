package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	lk "github.com/livekit/protocol/livekit"
	"github.com/luminyra/parley/internal/media"
	adapter "github.com/luminyra/parley/internal/media/livekit"
	"github.com/luminyra/parley/internal/meeting"
	"golang.org/x/net/websocket"
	"google.golang.org/protobuf/proto"
)

type fixture struct {
	t                          *testing.T
	s                          meeting.Service
	ws                         string
	h                          http.Handler
	app, key, other, sid, base string
}

func setup(t *testing.T) *fixture {
	t.Helper()
	dsn := os.Getenv("PARLEY_TEST_DATABASE")
	if dsn == "" {
		t.Skip("run test/integration.sh")
	}
	db, e := pgxpool.New(t.Context(), dsn)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(db.Close)
	addr := os.Getenv("PARLEY_TEST_MEDIA")
	ws := "ws" + strings.TrimPrefix(addr, "http")
	f := &fixture{t: t, ws: ws, s: meeting.Service{DB: db, Media: adapter.New(addr, ws, "testkey", os.Getenv("PARLEY_TEST_SECRET"))}, app: "app-" + uuid.NewString()}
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

// Use the normal SDK signalling transport to register a real LiveKit participant;
// no media tracks or hardware devices are needed to inspect its effective grants.
func signal(addr, token string) (*websocket.Conn, error) {
	cfg, e := websocket.NewConfig(addr+"/rtc?protocol=12&auto_subscribe=0", "http://localhost")
	if e != nil {
		return nil, e
	}
	cfg.Header.Set("Authorization", "Bearer "+token)
	ws, e := websocket.DialConfig(cfg)
	if e != nil {
		return nil, e
	}
	ws.SetReadDeadline(time.Now().Add(4 * time.Second))
	var buf []byte
	if e = websocket.Message.Receive(ws, &buf); e == nil {
		var msg lk.SignalResponse
		e = proto.Unmarshal(buf, &msg)
		if e == nil && msg.GetJoin() == nil {
			e = errors.New("no join response")
		}
	}
	if e != nil {
		ws.Close()
		return nil, e
	}
	return ws, nil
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
		snap, e := f.s.Media.Snapshot(ctx, f.sid)
		ps := snap.Connections
		if e != nil || len(ps) != 1 || ps[0].Access != media.GuestProfile(muted) {
			t.Fatalf("unexpected roster/microphone permission: count=%d err=%v", len(ps), e)
		}
	}
	roster(false)
	f.post(path+"mute", f.other, "", 404)
	f.post(path+"remove", c, "", 401)
	f.post(path+"mute", f.key, "", 200)
	f.tick()
	roster(true)
	// Simulate a missed permission change on the SFU; repair must not need another HTTP command.
	if _, err := f.s.Media.SetGuestMuted(ctx, f.sid, "g-"+id, false); err != nil {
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
	// Drop webhook delivery: a snapshot still discovers the live SID.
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
		t.Fatal("LiveKit accepted revoked join ticket")
	}
	f.post(path+"remove", f.key, "", 200)
	f.post(npath, f.key, "", 200)
	f.tick()
	if e = f.s.DB.QueryRow(ctx, `SELECT count(*) FROM parley_presences WHERE session_id=$1 AND left_at IS NULL`, f.sid).Scan(&n); e != nil || n != 0 {
		t.Fatal("missing leave not repaired", n, e)
	}
}

type down struct{ meeting.Media }

func (down) Snapshot(context.Context, string) (media.Snapshot, error) {
	return media.Snapshot{}, errors.New("offline")
}
func (down) Remove(context.Context, string, string) (time.Duration, error) {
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
	snap, e := f.s.Media.Snapshot(t.Context(), f.sid)
	ps := snap.Connections
	if e != nil || len(ps) != 1 || ps[0].Access != media.CameraOnly {
		t.Fatal("fresh join did not inherit mute", e)
	}
}

func TestConfirmedMissingRoom(t *testing.T) {
	f := setup(t)
	f.tick()
	f.exec(`UPDATE parley_sessions SET missing_since=now()-interval '5 minutes' WHERE id=$1`, f.sid)
	f.tick()
	f.post(f.base+"/host-ticket", f.key, "", 200)
	if e := f.s.Media.Close(t.Context(), f.sid); e != nil {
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
