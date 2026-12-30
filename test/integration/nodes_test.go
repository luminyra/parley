package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/luminyra/parley/internal/meeting"
	"github.com/luminyra/parley/internal/rtc"
	"golang.org/x/net/websocket"
)

// clusterNode is an RTC node whose private listener can be cut off while its
// peers stay connected.
type clusterNode struct {
	name, url, admin string
	node             *rtc.Node
	unreachable      atomic.Bool
	legacy           bool // answers like 0.3.0, which reports no status
}

func newClusterNode(t *testing.T, name, key string, legacy bool) *clusterNode {
	t.Helper()
	public := httptest.NewUnstartedServer(nil)
	n := &clusterNode{name: name, url: "ws://" + public.Listener.Addr().String() + rtc.ManagedSignalPath, legacy: legacy}
	node, err := rtc.New(n.url, key)
	if err != nil {
		t.Fatal(err)
	}
	n.node = node
	public.Config.Handler = node.Public()
	public.Start()
	t.Cleanup(public.Close)
	control := node.Admin()
	admin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.unreachable.Load() {
			panic(http.ErrAbortHandler)
		}
		if n.legacy && r.URL.Path == "/v1/status" {
			http.NotFound(w, r)
			return
		}
		control.ServeHTTP(w, r)
	}))
	t.Cleanup(admin.Close)
	n.admin = admin.URL
	return n
}

// cluster runs the control plane on the nodes east and west.
func cluster(t *testing.T, lostAfter time.Duration, legacy bool) (f *fixture, nodes map[string]*clusterNode) {
	t.Helper()
	db := testDatabase(t)
	key := uuid.NewString()
	east, west := newClusterNode(t, "east", key, legacy), newClusterNode(t, "west", key, legacy)
	client, active, err := native.NewCluster(native.Config{AdminURL: east.admin, Key: key, Nodes: "east=" + east.admin + ",west=" + west.admin})
	if err != nil {
		t.Fatal(err)
	}
	f = &fixture{t: t, s: meeting.Service{DB: db, Media: client, RTCNodes: active, RTCLostAfter: lostAfter}, app: "app-" + uuid.NewString()}
	if err := f.s.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.key, err = f.s.AddApp(t.Context(), f.app); err != nil {
		t.Fatal(err)
	}
	f.h = f.s.Handler()
	return f, map[string]*clusterNode{"east": east, "west": west}
}

func (f *fixture) check() {
	f.t.Helper()
	if err := f.s.CheckNodes(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) nodeOf(sid string) (name string) {
	f.t.Helper()
	if err := f.s.DB.QueryRow(f.t.Context(), `SELECT rtc_node FROM parley_sessions WHERE id=$1`, sid).Scan(&name); err != nil {
		f.t.Fatal(err)
	}
	return name
}

func (f *fixture) join(ticket map[string]any) (*websocket.Conn, string) {
	f.t.Helper()
	addr := ticket["url"].(string)
	conn, err := websocket.Dial(addr, "", strings.TrimSuffix("http"+strings.TrimPrefix(addr, "ws"), rtc.ManagedSignalPath))
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := websocket.JSON.Send(conn, map[string]any{"type": "join", "token": ticket["token"]}); err != nil {
		f.t.Fatal(err)
	}
	var m struct{ Type string }
	_ = websocket.JSON.Receive(conn, &m)
	return conn, m.Type
}

func TestRoomsMoveOffLostNode(t *testing.T) {
	f, nodes := cluster(t, time.Minute, false)
	sid, base := f.managed("move")
	ticket := func() map[string]any { return f.post(base+"/member-ticket", f.key, `{"userId":"a"}`, 200) }
	old := nodes[f.nodeOf(sid)]
	conn, got := f.join(ticket())
	if got != "joined" {
		t.Fatalf("join: %q", got)
	}
	unused := f.post(base+"/member-ticket", f.key, `{"userId":"b"}`, 200)
	f.check()

	// One failure, or many within the window, moves nothing.
	old.unreachable.Store(true)
	for range 4 {
		f.check()
	}
	if f.nodeOf(sid) != old.name {
		t.Fatal("room moved before the node was confirmed lost")
	}
	// Neither does a node that answers in between, whichever replica it answers.
	f.exec(`UPDATE parley_rtc_nodes SET failing_since=now()-interval '2 minutes' WHERE name=$1`, old.name)
	old.unreachable.Store(false)
	f.check()
	old.unreachable.Store(true)
	f.check()
	if f.nodeOf(sid) != old.name {
		t.Fatal("an earlier outage counted against a node that had recovered")
	}

	f.exec(`UPDATE parley_rtc_nodes SET failing_since=now()-interval '2 minutes' WHERE name=$1`, old.name)
	f.check()
	fresh := nodes[f.nodeOf(sid)]
	if fresh == old {
		t.Fatal("room stranded on a lost node")
	}
	next := ticket()
	if next["url"] != fresh.url {
		t.Fatalf("ticket for %v, want the new node", next["url"])
	}
	if _, got := f.join(next); got != "joined" {
		t.Fatalf("rejoin on the new node: %q", got)
	}

	// The old node returns with the room still in memory. It gives the room up and
	// lets its peers reconnect rather than telling them that the meeting is over.
	old.unreachable.Store(false)
	time.Sleep(5100 * time.Millisecond) // calls stay suspended for a moment
	if err := f.s.Cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	for {
		var m struct{ Type, Reason string }
		if err := websocket.JSON.Receive(conn, &m); err != nil {
			break
		}
		if m.Type == "leave" {
			t.Fatalf("peer of a moved room told %q", m.Reason)
		}
	}
	if _, got := f.join(unused); got != "" {
		t.Fatalf("old node still admits to a moved room: %q", got)
	}
	snap, err := f.s.Media.Snapshot(t.Context(), media.Room{SessionID: sid, Node: fresh.name, Epoch: 2})
	if err != nil || len(snap.Connections) != 1 {
		t.Fatalf("room on the new node disturbed: %+v %v", snap, err)
	}
	var left int
	if err := f.s.DB.QueryRow(t.Context(), `SELECT count(*) FROM parley_moved_rooms`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d moved rooms not settled (%v)", left, err)
	}
}

// A room never returns to a node that may still hold an earlier copy of it.
func TestDrainingNodeHandsOverItsRooms(t *testing.T) {
	f, nodes := cluster(t, time.Hour, false)
	busy, base := f.managed("busy")
	east := nodes[f.nodeOf(busy)]
	ticket := func(base string) map[string]any {
		return f.post(base+"/member-ticket", f.key, `{"userId":"a"}`, 200)
	}
	if _, got := f.join(ticket(base)); got != "joined" {
		t.Fatalf("join: %q", got)
	}
	// Of the other rooms on the node, one was never used and one was left again.
	var unused, left string
	for i := 0; unused == "" || left == ""; i++ {
		sid, base := f.managed(fmt.Sprintf("room-%d", i))
		if f.nodeOf(sid) != east.name {
			continue
		}
		if unused == "" {
			unused = sid
			continue
		}
		left = sid
		conn, got := f.join(ticket(base))
		if got != "joined" {
			t.Fatalf("join: %q", got)
		}
		conn.Close()
		client := f.s.Media
		for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			snap, err := client.Snapshot(t.Context(), media.Room{SessionID: sid, Node: east.name, Managed: true})
			if err != nil || time.Now().After(deadline) {
				t.Fatalf("room still open: %v", err)
			}
			if !snap.Exists {
				break
			}
		}
	}
	f.check()
	if f.nodeOf(unused) != east.name || f.nodeOf(left) != east.name {
		t.Fatal("unused rooms moved off a node that is not draining")
	}

	ctx, cancel := context.WithCancel(t.Context())
	drained := make(chan struct{})
	go func() { east.node.Drain(ctx); close(drained) }()
	defer func() { cancel(); <-drained }()
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if s, err := f.s.Media.Status(t.Context(), east.name); err != nil || time.Now().After(deadline) {
			t.Fatalf("not draining: %v", err)
		} else if s.Draining {
			break
		}
	}
	f.check()
	if f.nodeOf(unused) == east.name || f.nodeOf(left) == east.name {
		t.Fatal("unused rooms wait for a node that takes no new ones")
	}
	if f.nodeOf(busy) != east.name {
		t.Fatal("the room in use was interrupted")
	}
	if _, got := f.join(f.post(base+"/member-ticket", f.key, `{"userId":"b"}`, 200)); got != "joined" {
		t.Fatalf("nobody can join the room in use: %q", got)
	}
	for i := range 4 {
		if sid, _ := f.managed(fmt.Sprintf("late-%d", i)); f.nodeOf(sid) == east.name {
			t.Fatal("placed a new room on a draining node")
		}
	}
	// It announced its end, so its first silence is not taken for a blip.
	east.unreachable.Store(true)
	f.check()
	if f.nodeOf(busy) == east.name {
		t.Fatal("room left on the stopped node")
	}
}

func TestMovedRoomAvoidsUnsettledNode(t *testing.T) {
	f, nodes := cluster(t, time.Minute, true) // Holds for nodes that know no epochs.
	sid, _ := f.managed("avoid")
	first := f.nodeOf(sid)
	f.check()
	lose := func(name string) {
		nodes[name].unreachable.Store(true)
		f.check()
		f.exec(`UPDATE parley_rtc_nodes SET failing_since=now()-interval '2 minutes' WHERE name=$1`, name)
		f.check()
	}
	lose(first)
	second := f.nodeOf(sid)
	if second == first {
		t.Fatal("room not moved")
	}
	nodes[first].unreachable.Store(false)
	f.check()
	lose(second)
	if f.nodeOf(sid) != second {
		t.Fatal("room returned to a node that has not given it up")
	}
	if err := f.s.Cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.check()
	if f.nodeOf(sid) != first {
		t.Fatal("room not moved to the settled node")
	}
}

func (f *fixture) create(request string, capacity int) (int, map[string]any) {
	body, _ := json.Marshal(map[string]any{"title": "room", "ownerId": "host", "capacity": capacity, "requestId": request, "mediaKind": "video"})
	return f.request("/v1/backend/meetings", f.key, string(body))
}

func TestPlacementReservesCapacity(t *testing.T) {
	f, nodes := cluster(t, 0, false)
	f.check()
	var sids []string
	for _, request := range []string{"one", "two"} {
		code, body := f.create(request, 100)
		if code != 200 {
			t.Fatalf("room %s: %d %v", request, code, body)
		}
		sids = append(sids, body["sessionId"].(string))
	}
	if f.nodeOf(sids[0]) == f.nodeOf(sids[1]) {
		t.Fatal("two large rooms on one node")
	}
	if code, body := f.create("three", 100); code != 503 || body["code"] != "PARLEY_NO_CAPACITY" {
		t.Fatalf("overbooked: %d %v", code, body)
	}
	if code, _ := f.create("small", 20); code != 200 {
		t.Fatalf("small room refused: %d", code)
	}
	// Creating again returns the same room, whatever the load is now.
	if code, body := f.create("one", 100); code != 200 || body["sessionId"] != sids[0] {
		t.Fatalf("retry of a created room: %d %v", code, body)
	}
	f.post("/v1/backend/sessions/"+sids[0]+"/end", f.key, "", 200)
	if code, _ := f.create("three", 100); code != 200 {
		t.Fatalf("seats of an ended room not released: %d", code)
	}
	for _, n := range nodes {
		n.unreachable.Store(true)
	}
	f.check()
	if code, _ := f.create("during an outage", 2); code != 200 {
		t.Fatalf("creation needs a reachable node: %d", code)
	}
}

func TestConcurrentPlacementNeverOverbooks(t *testing.T) {
	f, _ := cluster(t, 0, false)
	f.check()
	codes := make(chan int, 16)
	for i := range cap(codes) {
		g := *f
		var err error // Tenants do not share the lock on an app.
		if g.key, err = f.s.AddApp(t.Context(), "app-"+uuid.NewString()); err != nil {
			t.Fatal(err)
		}
		go func() { code, _ := g.create("room-"+string(rune('a'+i)), 60); codes <- code }()
	}
	placed := 0
	for range cap(codes) {
		if <-codes == 200 {
			placed++
		}
	}
	if placed != 4 {
		t.Fatalf("placed %d rooms of 60 on two nodes of 128 seats, want 4", placed)
	}
}

// Upgrading the control plane alone must not introduce a limit, and an operator
// can set one that differs from what the nodes report.
func TestPlacementLimitOverrides(t *testing.T) {
	f, _ := cluster(t, 0, true)
	f.check()
	for _, request := range []string{"a", "b", "c", "d"} {
		if code, body := f.create(request, 100); code != 200 {
			t.Fatalf("old nodes gained a limit: %d %v", code, body)
		}
	}
	f.s.RTCNodeCapacity = 300
	f.h = f.s.Handler()
	for request, want := range map[string]int{"e": 200, "f": 200} {
		if code, _ := f.create(request, 100); code != want {
			t.Fatalf("override ignored: %d", code)
		}
	}
	if code, _ := f.create("g", 100); code != 503 {
		t.Fatalf("override exceeded: %d", code)
	}
}

func TestStatusDistinguishesRefusalFromSilence(t *testing.T) {
	_, nodes := cluster(t, 0, false)
	n := nodes["east"]
	client, err := native.New(n.admin, strings.Repeat("wrong key", 4))
	if err != nil {
		t.Fatal(err)
	}
	if status, err := client.Status(t.Context(), "default"); err != nil || status.Capacity != 0 {
		t.Fatalf("a node that refuses the key is not lost: %+v %v", status, err)
	}
	n.unreachable.Store(true)
	if _, err := client.Status(t.Context(), "default"); err == nil || errors.Is(err, media.ErrUnavailable) {
		t.Fatalf("silent node reported alive: %v", err)
	}
}
