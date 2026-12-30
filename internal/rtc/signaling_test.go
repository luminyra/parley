package rtc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/trans"
	"github.com/luminyra/trans/ws"
	"github.com/pion/webrtc/v4"
	"golang.org/x/net/websocket"
)

func shutdownNode(t *testing.T, n *Node) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 2*time.Second)
	defer cancel()
	if err := n.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.seats+n.pending+len(n.pendingByIP)+len(n.offers)+n.pipes != 0 || len(n.rooms)+len(n.tickets)+len(n.v2Rooms)+len(n.v2Tickets)+len(n.resumes) != 0 {
		t.Fatal("signaling, media or ticket resources survived shutdown")
	}
}

func TestShutdownCancelsAdmission(t *testing.T) {
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	auth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(entered)
		select {
		case <-r.Context().Done():
			close(canceled)
		case <-release:
		}
	}))
	defer auth.Close()
	defer close(release)

	n, err := New("ws://localhost:7880"+ManagedSignalPath, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	if err := n.SetManagedAdmission(auth.URL, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(n.Public())
	defer srv.Close()
	legacy := media.Join{SessionID: uuid.NewString(), Identity: "guest", Capacity: 2}
	if _, ok := n.issue(legacy); !ok {
		t.Fatal("legacy ticket rejected")
	}
	join := media.Join{SessionID: uuid.NewString(), Capacity: 2, Identity: "host", Role: "host", Policy: media.PolicyAudio, Generation: 1}
	ticket, ok := n.issueManaged(join)
	if !ok {
		t.Fatal("managed ticket rejected")
	}
	conn := dial(t, srv, ManagedSignalPath)
	if err := websocket.JSON.Send(conn, wireMessage{Type: "join", Token: ticket.Token}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("admission did not start")
	}
	shutdownNode(t, n)
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("admission still running after shutdown")
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	var frame string
	if err := websocket.Message.Receive(conn, &frame); !errors.Is(err, io.EOF) {
		t.Fatalf("waiting client still open: %v", err)
	}
	if _, ok := n.issue(legacy); ok {
		t.Fatal("accepted legacy ticket after shutdown")
	}
	if _, ok := n.issueManaged(join); ok {
		t.Fatal("accepted managed ticket after shutdown")
	}
	shutdownNode(t, n)
}

func TestManagedLargeRosterAndShutdown(t *testing.T) {
	n, err := New("ws://localhost:7880"+ManagedSignalPath, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(n.Public())
	defer srv.Close()
	// Each name fits an 8 KiB join. JSON-escaped together, they exceed the
	// 64 KiB inbound limit and must still fit a single outgoing state frame.
	join := media.Join{SessionID: uuid.NewString(), Capacity: 2, Name: strings.Repeat("&", 6000), Microphone: true, Role: "member", Policy: media.PolicyAudio, Generation: 1}
	var clients []*websocket.Conn
	for i, id := range []string{"a", "b"} {
		join.Identity = id
		ticket, ok := n.issueManaged(join)
		if !ok {
			t.Fatal("managed ticket rejected")
		}
		conn := dial(t, srv, ManagedSignalPath)
		clients = append(clients, conn)
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		if err := websocket.JSON.Send(conn, wireMessage{Type: "join", Token: ticket.Token}); err != nil {
			t.Fatal(err)
		}
		var joined wireMessage
		if err := websocket.JSON.Receive(conn, &joined); err != nil || joined.Type != "joined" || joined.Identity != id {
			t.Fatalf("join failed: %v", err)
		}
		for _, c := range clients {
			var frame []byte
			if err := websocket.Message.Receive(c, &frame); err != nil {
				t.Fatal(err)
			}
			var state wireMessage
			if err := json.Unmarshal(frame, &state); err != nil || state.Type != "state" || state.Participants == nil || len(*state.Participants) != i+1 {
				t.Fatalf("invalid roster: %v", err)
			}
			if i == 1 && len(frame) <= 64<<10 {
				t.Fatalf("roster too small to exercise outbound limit: %d", len(frame))
			}
			for _, peer := range *state.Participants {
				if peer.Name != join.Name {
					t.Fatal("name truncated")
				}
			}
		}
	}
	// Keep a negotiated publication open with its connection timer running.
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly}); err != nil {
		t.Fatal(err)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if err := websocket.JSON.Send(clients[0], wireMessage{Type: "publish", Source: "microphone", ID: id, SDP: offer.SDP}); err != nil {
		t.Fatal(err)
	}
	var ans wireMessage
	if err := websocket.JSON.Receive(clients[0], &ans); err != nil || ans.ID != id || ans.Type != "answer" {
		t.Fatalf("publish failed: %s %s %v", ans.Type, ans.Reason, err)
	}
	n.mu.Lock()
	serverPC := n.v2Rooms[join.SessionID].peers["a"].pipes[id].pc
	n.mu.Unlock()
	shutdownNode(t, n)
	if serverPC.ConnectionState() != webrtc.PeerConnectionStateClosed {
		t.Fatal("managed publication still live after shutdown")
	}
	for _, c := range clients {
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		var frame string
		if err := websocket.Message.Receive(c, &frame); !errors.Is(err, io.EOF) {
			t.Fatalf("managed client still open: %v", err)
		}
	}
}

func TestSignalingRejectsForeignAndRepeatedOrigins(t *testing.T) {
	n, err := New("ws://localhost:7880"+SignalPath, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(n.Public())
	defer srv.Close()
	for _, origins := range [][]string{{"https://wrong.example"}, {testOrigin, testOrigin}} {
		d := ws.Dialer{Header: http.Header{"Origin": origins}}
		conn, resp, err := d.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http")+ManagedSignalPath)
		if conn != nil {
			conn.Close()
		}
		if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
			t.Fatalf("expected forbidden for %v, got %v, %v", origins, resp, err)
		}
	}
}

func TestSignalingAdmissionAndFrameLimits(t *testing.T) {
	n, err := New("ws://localhost:7880"+SignalPath, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	if n.maxSeats != 128 || n.signaling.MaxMessageBytes != 64<<10 {
		t.Fatal("unexpected signaling limits")
	}
	n.maxPending = 1
	srv := httptest.NewServer(n.Public())
	defer srv.Close()
	base := "ws" + strings.TrimPrefix(srv.URL, "http")
	var d ws.Dialer
	rejected := func(path string, status int) {
		t.Helper()
		conn, resp, err := d.Dial(t.Context(), base+path)
		if conn != nil {
			conn.Close()
		}
		if err == nil || resp == nil || resp.StatusCode != status {
			t.Fatalf("expected %d on %s, got %v, %v", status, path, resp, err)
		}
	}
	// Native clients need no browser origin.
	c, _, err := d.Dial(t.Context(), base+SignalPath)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	rejected(ManagedSignalPath, http.StatusServiceUnavailable)
	shutdownNode(t, n)
	rejected(SignalPath, http.StatusServiceUnavailable)
	_ = c.SetReadDeadline(time.Now().Add(time.Second))
	_, _, err = c.ReadMessage()
	if closed, ok := errors.AsType[*ws.CloseError](err); !ok || closed.Code != ws.CloseGoingAway {
		t.Fatalf("expected going away, got %v", err)
	}
}

// Strangers are limited to their own pool: a full one costs no peer its seat,
// and a full house leaves the ticket usable.
func TestStrangersTakeNoSeat(t *testing.T) {
	n, err := New("ws://localhost:7880"+ManagedSignalPath, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	n.maxSeats = 1
	srv := httptest.NewServer(n.Public())
	defer srv.Close()
	for range 3 {
		dial(t, srv, ManagedSignalPath)
		dial(t, srv, SignalPath)
	}
	join := func(ticket media.Ticket) (*websocket.Conn, string) {
		t.Helper()
		conn := dial(t, srv, ManagedSignalPath)
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		if err := websocket.JSON.Send(conn, wireMessage{Type: "join", Token: ticket.Token}); err != nil {
			t.Fatal(err)
		}
		var m wireMessage
		_ = websocket.JSON.Receive(conn, &m)
		return conn, m.Type
	}
	issue := func(id string, generation int64) media.Ticket {
		t.Helper()
		ticket, ok := n.issueManaged(media.Join{SessionID: "11111111-1111-4111-8111-111111111111", Capacity: 2, Identity: id, Role: "member", Policy: media.PolicyAudio, Generation: generation})
		if !ok {
			t.Fatal("ticket rejected")
		}
		return ticket
	}
	if _, got := join(issue("a", 1)); got != "joined" {
		t.Fatalf("strangers kept a peer out: %q", got)
	}
	late := issue("b", 1)
	if _, got := join(late); got != "" {
		t.Fatalf("joined a full node: %q", got)
	}
	// A peer that reconnects replaces itself even while the node is full.
	conn, got := join(issue("a", 2))
	if got != "joined" {
		t.Fatalf("replacement refused: %q", got)
	}
	conn.Close()
	deadline := time.Now().Add(3 * time.Second)
	for {
		n.mu.Lock()
		seats := n.seats
		n.mu.Unlock()
		if seats == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("seat not released")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, got := join(late); got != "joined" {
		t.Fatalf("ticket consumed by a full node: %q", got)
	}
	shutdownNode(t, n)
}

func TestPendingSocketsAreCountedPerClient(t *testing.T) {
	n, err := New("ws://localhost:7880"+ManagedSignalPath, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	held := make(map[string]int)
	open := func(remote string, forwarded ...string) bool {
		r := httptest.NewRequest("GET", ManagedSignalPath, nil)
		r.RemoteAddr = remote
		r.Header["X-Forwarded-For"] = forwarded
		var key string
		trans.TrustProxies(n.trustedProxies...)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			key = n.admissionKey(r.RemoteAddr)
		})).ServeHTTP(httptest.NewRecorder(), r)
		n.mu.Lock()
		defer n.mu.Unlock()
		ok := n.waitLocked(key)
		if ok {
			held[key]++
		}
		return ok
	}
	fill := func(remote string, forwarded ...string) (accepted int) {
		for range maxPendingPerIP + 4 {
			if open(remote, forwarded...) {
				accepted++
			}
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		for key, count := range held {
			for range count {
				n.stopWaitingLocked(key)
			}
		}
		clear(held)
		if n.pending != 0 || len(n.pendingByIP) != 0 {
			t.Fatal("pending count leaked")
		}
		return accepted
	}
	const all = maxPendingPerIP + 4
	for _, tc := range []struct {
		name, proxy, remote string
		forwarded           []string
		want                int
	}{
		{"public client", "", "198.51.100.7:4000", nil, maxPendingPerIP},
		{"public client cannot choose an address", "", "198.51.100.7:4000", []string{"203.0.113.1"}, maxPendingPerIP},
		{"proxy nobody configured", "", "127.0.0.1:4000", []string{"203.0.113.1"}, all},
		{"client behind a trusted proxy", "127.0.0.0/8", "127.0.0.1:4000", []string{"203.0.113.1"}, maxPendingPerIP},
		{"spoofed hop behind a trusted proxy", "127.0.0.0/8", "127.0.0.1:4000", []string{"10.0.0.1, 203.0.113.1"}, maxPendingPerIP},
		{"trusted proxy without a client", "127.0.0.0/8", "127.0.0.1:4000", nil, all},
		{"private client past the proxies", "127.0.0.0/8", "10.0.0.9:4000", nil, maxPendingPerIP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n.trustedProxies = nil
			if tc.proxy != "" {
				n.trustedProxies = []netip.Prefix{netip.MustParsePrefix(tc.proxy)}
			}
			if got := fill(tc.remote, tc.forwarded...); got != tc.want {
				t.Fatalf("accepted %d sockets, want %d", got, tc.want)
			}
		})
	}
	// One IPv6 client owns a whole /64, and other clients are unaffected.
	n.trustedProxies = nil
	for i := range maxPendingPerIP {
		if !open("[2001:db8::" + strconv.Itoa(i+1) + "]:4000") {
			t.Fatal("refused below the limit")
		}
	}
	if open("[2001:db8::ffff]:4000") || !open("[2001:db8:0:1::1]:4000") {
		t.Fatal("IPv6 clients are not counted per /64")
	}
}
