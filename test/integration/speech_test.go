package integration

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/luminyra/parley/internal/meeting"
	"github.com/luminyra/parley/internal/rtc"
)

func speechNode(t *testing.T, key, app string) http.Handler {
	t.Helper()
	node, err := rtc.New("ws://localhost"+rtc.ManagedSignalPath, key)
	if err != nil {
		t.Fatal(err)
	}
	if app != "" {
		if err := node.SetSpeech(app, key); err != nil {
			t.Fatal(err)
		}
	}
	return node.Admin()
}

func (f *fixture) speechOn(room media.Room, want bool) {
	f.t.Helper()
	snap, err := f.s.Media.Snapshot(f.t.Context(), room)
	if err != nil || snap.Speech.On != want {
		f.t.Fatalf("speech on the node: %+v, %v; want %v", snap.Speech, err, want)
	}
}

func TestSpeechSurvivesANodeRestart(t *testing.T) {
	db := testDatabase(t)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	t.Cleanup(app.Close)
	key := uuid.NewString()
	var node atomic.Pointer[http.Handler] // nil while it does not answer
	start := func(h http.Handler) { node.Store(&h) }
	admin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := node.Load()
		if h == nil {
			panic(http.ErrAbortHandler)
		}
		(*h).ServeHTTP(w, r)
	}))
	t.Cleanup(admin.Close)
	client, err := native.New(admin.URL, key)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, s: meeting.Service{DB: db, Media: client}, app: "app-" + uuid.NewString()}
	if err := f.s.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.key, err = f.s.AddApp(t.Context(), f.app); err != nil {
		t.Fatal(err)
	}
	f.h = f.s.Handler()
	start(speechNode(t, key, app.URL))
	var base string
	f.sid, base = f.managed("speech")
	room := media.Room{SessionID: f.sid}

	guests := f.post("/v1/backend/meetings", f.key, `{"title":"t","ownerId":"host","capacity":2,"requestId":"g"}`, 200)["sessionId"].(string)
	f.post("/v1/backend/sessions/"+guests+"/speech", f.key, `{"on":true}`, 403)
	f.post(base+"/speech", f.key, `{}`, 400)
	for range 2 {
		if out := f.post(base+"/speech", f.key, `{"on":true}`, 200); out["applied"] != true {
			t.Fatalf("answer %v", out)
		}
	}
	f.speechOn(room, true)

	start(speechNode(t, key, app.URL))
	f.speechOn(room, false)
	f.tick()
	f.speechOn(room, true)

	// What the application wants is kept while the node does not answer.
	lost := node.Swap(nil)
	f.post(base+"/speech", f.key, `{"on":false}`, 503)
	node.Store(lost)
	f.tick()
	f.speechOn(room, false)

	// A node without an address refuses, and nothing is left to start later.
	start(speechNode(t, key, ""))
	if out := f.post(base+"/speech", f.key, `{"on":true}`, 501); out["code"] != "PARLEY_SPEECH_UNSUPPORTED" {
		t.Fatalf("answer %v", out)
	}
	f.post(base+"/speech", f.key, `{"on":false}`, 200)
	start(speechNode(t, key, app.URL))
	f.tick()
	f.speechOn(room, false)

	f.post(base+"/end", f.key, "", 200)
	f.post(base+"/speech", f.key, `{"on":true}`, 410)
}

func TestSpeechFollowsAMovedRoom(t *testing.T) {
	f, nodes := cluster(t, time.Minute, false)
	for _, n := range nodes {
		if err := n.node.SetSpeech("http://127.0.0.1:1/speech", uuid.NewString()); err != nil {
			t.Fatal(err)
		}
	}
	var base string
	f.sid, base = f.managed("speech")
	f.post(base+"/speech", f.key, `{"on":true}`, 200)
	f.check()
	old := f.nodeOf(f.sid)
	nodes[old].unreachable.Store(true)
	f.check()
	f.exec(`UPDATE parley_rtc_nodes SET failing_since=now()-interval '2 minutes' WHERE name=$1`, old)
	f.check()
	next := f.nodeOf(f.sid)
	if next == old {
		t.Fatal("the room did not move")
	}
	f.tick()
	f.speechOn(media.Room{SessionID: f.sid, Node: next, Epoch: 2}, true)
}
