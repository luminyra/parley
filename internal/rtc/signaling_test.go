package rtc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/trans/ws"
	"github.com/pion/webrtc/v4"
	"golang.org/x/net/websocket"
)

func shutdownNode(t *testing.T, n *Node) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := n.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.slots)+len(n.offers)+n.pipes != 0 || len(n.rooms)+len(n.tickets)+len(n.v2Rooms)+len(n.v2Tickets) != 0 {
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
	if cap(n.slots) != 128 || n.signaling.MaxMessageBytes != 64<<10 {
		t.Fatal("unexpected signaling limits")
	}
	n.slots = make(chan struct{}, 1)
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
