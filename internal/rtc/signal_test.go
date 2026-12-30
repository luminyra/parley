package rtc

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/luminyra/trans/ws"
	"github.com/pion/webrtc/v4"
	"golang.org/x/net/websocket"
)

const testOrigin = "http://localhost:7880"

func dial(t *testing.T, srv *httptest.Server, path string) *websocket.Conn {
	t.Helper()
	ws, e := websocket.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+path, "", testOrigin)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { ws.Close() })
	return ws
}

// A write timeout covers one write, not the rest of the call: idle past it, the
// node must still answer a ping, and the same call must still carry controls.
func TestCallOutlivesWriteTimeout(t *testing.T) {
	local := NetworkConfig{LoopbackOnly: true}
	n, e := NewWithNetwork("ws://localhost:7880/rtc/v1", uuid.NewString(), local)
	if e != nil {
		t.Fatal(e)
	}
	srv := httptest.NewServer(n.Public())
	t.Cleanup(srv.Close)
	room := uuid.NewString()
	ticket, ok := n.issue(media.Join{SessionID: room, Identity: "user", Capacity: 2, Microphone: true})
	if !ok {
		t.Fatal("issue")
	}
	var settings webrtc.SettingEngine
	if e := local.configure(&settings); e != nil {
		t.Fatal(e)
	}
	pc, e := webrtc.NewAPI(webrtc.WithSettingEngine(settings)).NewPeerConnection(webrtc.Configuration{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { pc.Close() })
	connected := make(chan struct{}, 1)
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		if s == webrtc.PeerConnectionStateConnected {
			connected <- struct{}{}
		}
	})
	if _, e = pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio); e != nil {
		t.Fatal(e)
	}
	offer, e := pc.CreateOffer(nil)
	if e != nil {
		t.Fatal(e)
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if e = pc.SetLocalDescription(offer); e != nil {
		t.Fatal(e)
	}
	<-gathered

	ws := dial(t, srv, SignalPath)
	_ = ws.SetDeadline(time.Now().Add(15 * time.Second))
	if e = websocket.JSON.Send(ws, message{Type: "offer", Token: ticket.Token, SDP: pc.LocalDescription().SDP}); e != nil {
		t.Fatal(e)
	}
	var m message
	if e = websocket.JSON.Receive(ws, &m); e != nil || m.Type != "answer" {
		t.Fatal("no answer", m.Type, e)
	}
	if e = pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: m.SDP}); e != nil {
		t.Fatal(e)
	}
	select {
	case <-connected:
	case <-time.After(10 * time.Second):
		t.Fatal("media did not connect")
	}

	ping := websocket.Codec{Marshal: func(v any) ([]byte, byte, error) { return []byte(v.(string)), websocket.PingFrame, nil }}
	// Once after the answer, once after a permissions update.
	for _, muted := range []bool{true, false} {
		time.Sleep(writeTimeout + 200*time.Millisecond)
		if e = ping.Send(ws, "still here"); e != nil {
			t.Fatal(e)
		}
		// Receive would swallow the pong, so read the frame itself.
		frame, e := ws.NewFrameReader()
		if e != nil {
			t.Fatal("call dropped instead of answering a ping: ", e)
		}
		body, _ := io.ReadAll(frame)
		if frame.PayloadType() != websocket.PongFrame || string(body) != "still here" {
			t.Fatalf("want pong, got frame type %d %q", frame.PayloadType(), body)
		}
		n.command("mute", native.Target{SessionID: room, Identity: "user", Muted: muted})
		m = message{}
		if e = websocket.JSON.Receive(ws, &m); e != nil || m.Type != "permissions" || m.Microphone == nil || *m.Microphone == muted {
			t.Fatalf("control lost after ping: %+v %v", m, e)
		}
	}
	if s := n.command("snapshot", native.Target{SessionID: room}); len(s.Connections) != 1 || pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
		t.Fatal("media did not survive", s, pc.ConnectionState())
	}
	n.mu.Lock()
	serverPC := n.rooms[room].peers["user"].pc
	n.mu.Unlock()
	shutdownNode(t, n)
	if serverPC.ConnectionState() != webrtc.PeerConnectionStateClosed {
		t.Fatal("call resources still live after shutdown")
	}
}

// A client that stops reading must neither stall a control nor its own removal.
func TestWritesStayBounded(t *testing.T) {
	conns := make(chan *signalConn, 1)
	node, err := New("ws://localhost:7880"+SignalPath, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := node.signaling.Upgrade(w, r)
		if err == nil {
			conns <- &signalConn{Conn: conn, lifetime: t.Context()}
		}
	}))
	t.Cleanup(srv.Close)
	big := strings.Repeat("x", 4<<20)
	stuck := func() *peer {
		t.Helper()
		dial(t, srv, "/")
		pc, e := webrtc.NewPeerConnection(webrtc.Configuration{})
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { pc.Close() })
		return &peer{ws: <-conns, pc: pc}
	}
	bounded := func(what string, f func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { f(); close(done) }()
		select {
		case <-done:
		case <-time.After(writeTimeout + 2*time.Second):
			t.Fatal(what + " is not bounded")
		}
	}

	p := stuck()
	bounded("send", func() {
		if p.send(message{Type: "answer", SDP: big}) == nil {
			t.Error("send to a stuck client succeeded")
		}
	})
	bounded("stop after a failed send", func() { p.stop("") })

	// Closing must also be bounded while another frame holds the write lock.
	p = stuck()
	blocked := make(chan struct{})
	go func() { _ = p.ws.WriteMessage(ws.Text, []byte(big)); close(blocked) }()
	select {
	case <-blocked:
		t.Fatal("write did not block")
	case <-time.After(300 * time.Millisecond):
	}
	bounded("stop during a blocked write", func() { p.stop("") })
}
