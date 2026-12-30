package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/luminyra/parley/internal/application/meetings"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
)

// slowMedia parks calls until the test lets them go, like a node that accepts
// connections and never answers. Only the calls named by hold are parked.
type slowMedia struct {
	*native.Client
	hold    string
	entered chan string
	release chan struct{}
}

func (m *slowMedia) pause(ctx context.Context, call string) error {
	if call != m.hold {
		return nil
	}
	m.entered <- call
	select {
	case <-m.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *slowMedia) Issue(ctx context.Context, j media.Join) (media.Ticket, error) {
	if err := m.pause(ctx, "issue"); err != nil {
		return media.Ticket{}, err
	}
	return m.Client.Issue(ctx, j)
}
func (m *slowMedia) Snapshot(ctx context.Context, r media.Room) (media.Snapshot, error) {
	if err := m.pause(ctx, "snapshot"); err != nil {
		return media.Snapshot{}, err
	}
	return m.Client.Snapshot(ctx, r)
}
func (m *slowMedia) Mute(ctx context.Context, r media.Room, identity string, muted bool) (time.Duration, error) {
	if err := m.pause(ctx, "mute"); err != nil {
		return 0, err
	}
	return m.Client.Mute(ctx, r, identity, muted)
}
func (m *slowMedia) Remove(ctx context.Context, r media.Room, identity string, generation int64) (time.Duration, error) {
	if err := m.pause(ctx, "remove"); err != nil {
		return 0, err
	}
	return m.Client.Remove(ctx, r, identity, generation)
}
func (m *slowMedia) Close(ctx context.Context, r media.Room) error {
	if err := m.pause(ctx, "close"); err != nil {
		return err
	}
	return m.Client.Close(ctx, r)
}

// during runs start, waits until its media call is parked, then runs meanwhile
// with the node holding back only calls that were already parked.
func (f *fixture) during(call string, start, meanwhile func()) {
	f.t.Helper()
	slow := &slowMedia{Client: f.s.Media.(*native.Client), hold: call, entered: make(chan string, 8), release: make(chan struct{})}
	plain := f.h
	f.s.Media = slow
	f.h = f.s.Handler()
	done := make(chan struct{})
	go func() { defer close(done); start() }()
	select {
	case <-slow.entered:
	case <-done:
		f.t.Fatalf("no %s call", call)
	case <-time.After(5 * time.Second):
		f.t.Fatalf("no %s call in time", call)
	}
	f.s.Media, f.h = slow.Client, plain
	meanwhile()
	close(slow.release)
	<-done
}

func (f *fixture) request(path, key, body string) (int, map[string]any) {
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	var data map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &data)
	return w.Code, data
}

func (f *fixture) managed(request string) (sid, base string) {
	f.t.Helper()
	sid = f.post("/v1/backend/meetings", f.key, `{"title":"managed","ownerId":"host","capacity":4,"requestId":"`+request+`","mediaKind":"audio"}`, 200)["sessionId"].(string)
	return sid, "/v1/backend/sessions/" + sid
}

// A node that never answers must hold neither a pooled connection nor the lock
// of the session, whatever the call is.
func TestMediaCallsHoldNoDatabaseResources(t *testing.T) {
	f := setup(t)
	config := f.s.DB.Config()
	config.MaxConns = 1
	single, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	shared := f.s
	defer func() { single.Close(); f.s, f.h = shared, shared.Handler() }()
	f.s.DB = single
	f.h = f.s.Handler()

	id, cred := f.guest()
	f.post(f.base+"/guests/"+id+"/admit", f.key, "", 200)
	managed, base := f.managed("hold")
	f.post(base+"/member-ticket", f.key, `{"userId":"host"}`, 200)
	f.post(base+"/member-ticket", f.key, `{"userId":"guest"}`, 200)
	ending, endBase := f.managed("end")

	free := func(sid string) func() {
		return func() {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			if _, err := single.Exec(ctx, `SELECT id FROM parley_sessions WHERE id=$1 FOR UPDATE NOWAIT`, sid); err != nil {
				t.Errorf("connection or session lock held during a media call: %v", err)
			}
		}
	}
	reconcile := func() { _ = f.s.Reconcile(t.Context()) }
	for _, tc := range []struct {
		name, call, sid string
		start           func()
	}{
		{"host ticket", "issue", f.sid, func() { f.request(f.base+"/host-ticket", f.key, "") }},
		{"guest ticket", "issue", f.sid, func() { f.request("/v1/guest/ticket", cred, "") }},
		{"member ticket", "issue", managed, func() { f.request(base+"/member-ticket", f.key, `{"userId":"host"}`) }},
		{"mute member", "mute", managed, func() { f.request(base+"/members/mute", f.key, `{"userId":"host"}`) }},
		{"leave", "remove", managed, func() { f.request(base+"/members/leave", f.key, `{"userId":"guest"}`) }},
		{"end", "close", ending, func() { f.request(endBase+"/end", f.key, "") }},
		{"room check", "snapshot", f.sid, func() {
			f.exec(`UPDATE parley_sessions SET check_after=now()+interval '1 hour' WHERE id<>$1`, f.sid)
			f.exec(`UPDATE parley_sessions SET check_after=now() WHERE id=$1`, f.sid)
			reconcile()
		}},
		{"guest control", "mute", f.sid, func() {
			f.request(f.base+"/guests/"+id+"/mute", f.key, "")
			reconcile()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) { f.during(tc.call, tc.start, free(tc.sid)) })
	}
	t.Run("presence", func(t *testing.T) {
		f.during("snapshot", func() {
			r := httptest.NewRequest("GET", base+"/presence", nil)
			r.Header.Set("Authorization", "Bearer "+f.key)
			f.h.ServeHTTP(httptest.NewRecorder(), r)
		}, free(managed))
	})
	t.Run("cleanup", func(t *testing.T) {
		other, _ := f.managed("cleanup")
		f.exec(`UPDATE parley_sessions SET ended_at=now() WHERE id=$1`, other)
		f.during("close", func() { _ = f.s.Cleanup(t.Context()) }, free(other))
	})
}

// The node's answer counts only if the decision it was asked for still stands.
func TestTicketDiscardedWhenStateMovedOn(t *testing.T) {
	f := setup(t)
	id, cred := f.guest()
	f.post(f.base+"/guests/"+id+"/admit", f.key, "", 200)
	var code int
	var body map[string]any
	issue := func(path, key, in string) func() {
		return func() { code, body = f.request(path, key, in) }
	}

	f.during("issue", issue("/v1/guest/ticket", cred, ""), func() {
		f.post(f.base+"/guests/"+id+"/mute", f.key, "", 200)
		f.tick() // The ban is applied and no longer pending when the ticket returns.
	})
	if code != 200 || body["state"] != "syncing" || body["token"] != nil {
		t.Fatalf("ticket with a revoked microphone handed out: %d %v", code, body)
	}

	_, base := f.managed("moved")
	f.during("issue", issue(base+"/member-ticket", f.key, `{"userId":"a"}`), func() {
		f.post(base+"/members/remove", f.key, `{"userId":"a"}`, 200)
	})
	if code != 403 || body["token"] != nil {
		t.Fatalf("removed member got a ticket: %d %v", code, body)
	}

	sid, base := f.managed("ended")
	f.during("issue", issue(base+"/member-ticket", f.key, `{"userId":"a"}`), func() {
		f.post(base+"/end", f.key, "", 200)
	})
	if code != 410 || body["token"] != nil {
		t.Fatalf("ended session got a ticket: %d %v", code, body)
	}
	// The late ticket recreated the room on the node, so it is closed again.
	if snap, err := f.s.Media.Snapshot(t.Context(), media.Room{SessionID: sid}); err != nil || !snap.Exists {
		t.Fatalf("expected the leftover room: %+v %v", snap, err)
	}
	if err := f.s.Cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if snap, err := f.s.Media.Snapshot(t.Context(), media.Room{SessionID: sid}); err != nil || snap.Exists {
		t.Fatalf("leftover room not closed: %+v %v", snap, err)
	}
}

// Two last-seat tickets may be signed at once, but only one can be committed.
func TestConcurrentTicketsShareNoSeat(t *testing.T) {
	f := setup(t)
	sid := f.post("/v1/backend/meetings", f.key, `{"title":"pair","ownerId":"host","capacity":2,"requestId":"pair","mediaKind":"audio"}`, 200)["sessionId"].(string)
	path := "/v1/backend/sessions/" + sid + "/member-ticket"
	var code int
	f.during("issue", func() { code, _ = f.request(path, f.key, `{"userId":"a"}`) }, func() {
		f.post(path, f.key, `{"userId":"b"}`, 200)
	})
	if code != 409 {
		t.Fatalf("overbooked: HTTP %d", code)
	}
}

// A removal that was slow to arrive leaves a member who came back alone, and a
// slow microphone ban cannot settle over a newer one.
func TestLateControlsDoNotOverrideNewerState(t *testing.T) {
	f := setup(t)
	sid, base := f.managed("late")
	f.post(base+"/member-ticket", f.key, `{"userId":"a"}`, 200)
	var fresh string
	f.during("remove", func() { f.request(base+"/members/leave", f.key, `{"userId":"a"}`) }, func() {
		// Another replica finishes the same disconnect and the member rejoins.
		f.exec(`UPDATE parley_members SET apply_after=now() WHERE session_id=$1`, sid)
		if err := f.s.Reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
		fresh = f.post(base+"/member-ticket", f.key, `{"userId":"a"}`, 200)["token"].(string)
	})
	if !f.joins(fresh) {
		t.Fatal("late removal revoked the ticket of the next generation")
	}

	id, _ := f.guest()
	f.post(f.base+"/guests/"+id+"/admit", f.key, "", 200)
	f.post(f.base+"/guests/"+id+"/mute", f.key, "", 200)
	pending := func() (pending bool) {
		if err := f.s.DB.QueryRow(t.Context(), `SELECT apply_after IS NOT NULL FROM parley_guests WHERE id=$1`, id).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return pending
	}
	f.during("mute", func() { _ = f.s.Reconcile(t.Context()) }, func() {
		f.post(f.base+"/guests/"+id+"/unmute", f.key, "", 200)
		f.tick()
		if pending() {
			t.Fatal("newer control not applied")
		}
	})
	if !pending() {
		t.Fatal("the node may hold the older ban, but nothing will correct it")
	}
}

func TestWorkerIsolatesNodes(t *testing.T) {
	f := setup(t)
	f.exec(`UPDATE parley_apps SET max_open=1000 WHERE id=$1`, f.app)
	f.exec(`INSERT INTO parley_sessions(id,meeting_id,app_id,request_id,title,owner_id,capacity,rtc_node,ended_at,cleanup_after,check_after)
 SELECT gen_random_uuid(),gen_random_uuid(),$1,'lost-'||i,'lost','o',2,'lost',CASE WHEN i>150 THEN NULL ELSE now()-interval '1 hour' END,now()-interval '1 hour',now()-interval '1 hour' FROM generate_series(1,200) i`, f.app)
	sid, _ := f.managed("healthy")
	f.exec(`UPDATE parley_sessions SET check_after=now()+interval '1 hour' WHERE rtc_node<>'lost'`)
	lost := lostNode{f.s.Media.(*native.Client), make(chan struct{})}
	f.s.Media = lost
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() { defer close(stopped); f.s.Worker(ctx) }()
	defer func() { close(lost.release); cancel(); <-stopped }()
	// Give the healthy node work only once the calls to the lost one hang.
	busy := func() (n int) {
		if err := f.s.DB.QueryRow(t.Context(), `SELECT count(*) FROM parley_sessions WHERE rtc_node='lost' AND (cleanup_attempts>0 OR ended_at IS NULL AND check_after>now())`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for start := time.Now(); busy() < 9; time.Sleep(20 * time.Millisecond) {
		if time.Since(start) > 3*time.Second {
			t.Fatal("worker did not reach the lost node")
		}
	}
	f.exec(`UPDATE parley_sessions SET ended_at=now(),cleanup_after=now() WHERE id=$1`, sid)
	f.exec(`UPDATE parley_sessions SET check_after=now() WHERE id=$1`, f.sid)
	deadline := time.Now().Add(10 * time.Second)
	for {
		var cleaned, checked bool
		if err := f.s.DB.QueryRow(t.Context(), `SELECT (SELECT cleaned_at IS NOT NULL FROM parley_sessions WHERE id=$1),(SELECT check_after>now() FROM parley_sessions WHERE id=$2)`, sid, f.sid).Scan(&cleaned, &checked); err != nil {
			t.Fatal(err)
		}
		if cleaned && checked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a lost node holds up the others: cleaned=%v checked=%v", cleaned, checked)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := busy(); n > 16 {
		t.Fatalf("claimed %d jobs of the lost node, want one bounded batch per task", n)
	}
}

// lostNode hangs every call for sessions placed on the node "lost".
type lostNode struct {
	*native.Client
	release chan struct{}
}

func (m lostNode) hang(r media.Room) error {
	if r.Node != "lost" {
		return nil
	}
	<-m.release
	return errors.New("lost node")
}
func (m lostNode) Snapshot(ctx context.Context, r media.Room) (media.Snapshot, error) {
	if err := m.hang(r); err != nil {
		return media.Snapshot{}, err
	}
	return m.Client.Snapshot(ctx, r)
}
func (m lostNode) Close(ctx context.Context, r media.Room) error {
	if err := m.hang(r); err != nil {
		return err
	}
	return m.Client.Close(ctx, r)
}
func (m lostNode) Ready(context.Context, string) error { return nil }

// A failed cleanup waits longer after every attempt and never blocks a claim.
func TestCleanupBacksOff(t *testing.T) {
	f := setup(t)
	sid, _ := f.managed("backoff")
	f.exec(`UPDATE parley_sessions SET ended_at=now() WHERE id=$1`, sid)
	real := f.s.Media
	f.s.Media = closeFails{real.(*native.Client)}
	var last time.Duration
	for attempt := range 4 {
		f.exec(`UPDATE parley_sessions SET cleanup_after=now() WHERE id=$1`, sid)
		if err := f.s.Cleanup(t.Context()); err == nil {
			t.Fatal("cleanup of a failing node reported success")
		}
		var seconds float64
		if err := f.s.DB.QueryRow(t.Context(), `SELECT extract(epoch FROM cleanup_after-now())::float8 FROM parley_sessions WHERE id=$1`, sid).Scan(&seconds); err != nil {
			t.Fatal(err)
		}
		wait := time.Duration(seconds * float64(time.Second))
		if attempt > 0 && wait < last*3/2 {
			t.Fatalf("attempt %d waits %s after %s", attempt, wait, last)
		}
		last = wait
	}
	f.s.Media = real
	f.exec(`UPDATE parley_sessions SET cleanup_after=now() WHERE id=$1`, sid)
	if err := f.s.Cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
}

type closeFails struct{ *native.Client }

func (closeFails) Close(context.Context, media.Room) error { return media.ErrUnavailable }

var _ meetings.NodeHealth = (*native.Client)(nil)
