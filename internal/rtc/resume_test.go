package rtc

import (
	"net"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/pion/webrtc/v4"
	"golang.org/x/net/websocket"
)

// rawClient is a signaling client whose connection can break without a close frame.
type rawClient struct {
	*websocket.Conn
	t   *testing.T
	tcp net.Conn
}

func (c rawClient) sendMessage(m wireMessage) {
	c.t.Helper()
	if err := websocket.JSON.Send(c.Conn, m); err != nil {
		c.t.Fatal(err)
	}
}

func (c rawClient) receive(want string) wireMessage {
	c.t.Helper()
	var m wireMessage
	if err := websocket.JSON.Receive(c.Conn, &m); err != nil || m.Type != want {
		c.t.Fatalf("got %q (%s), %v; want %q", m.Type, m.Reason, err, want)
	}
	return m
}

type resumeFixture struct {
	t   *testing.T
	n   *Node
	srv *httptest.Server
	sid string
}

func newResumeFixture(t *testing.T) *resumeFixture {
	t.Helper()
	n, err := New("ws://localhost:7880"+ManagedSignalPath, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(n.Public())
	t.Cleanup(srv.Close)
	t.Cleanup(func() { shutdownNode(t, n) })
	return &resumeFixture{t: t, n: n, srv: srv, sid: uuid.NewString()}
}

func (f *resumeFixture) dial() rawClient {
	f.t.Helper()
	tcp, err := net.Dial("tcp", f.srv.Listener.Addr().String())
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { tcp.Close() })
	config, err := websocket.NewConfig("ws"+strings.TrimPrefix(f.srv.URL, "http")+ManagedSignalPath, "http://localhost:7880")
	if err != nil {
		f.t.Fatal(err)
	}
	conn, err := websocket.NewClient(config, tcp)
	if err != nil {
		f.t.Fatal(err)
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	return rawClient{conn, f.t, tcp}
}

func (f *resumeFixture) join(id string, resumable bool) (rawClient, wireMessage) {
	f.t.Helper()
	ticket, ok := f.n.issueManaged(media.Join{SessionID: f.sid, Capacity: 3, Identity: id, Role: "member", Policy: media.PolicyAudio, Microphone: true, Generation: 1})
	if !ok {
		f.t.Fatal("ticket rejected")
	}
	c := f.dial()
	c.sendMessage(wireMessage{Type: "join", Token: ticket.Token, Resumable: resumable})
	joined := c.receive("joined")
	c.receive("state")
	return c, joined
}

func (f *resumeFixture) resume(token string, pipes ...string) rawClient {
	f.t.Helper()
	c := f.dial()
	c.sendMessage(wireMessage{Type: "resume", Token: token, Pipes: pipes})
	return c
}

func (f *resumeFixture) publish(c rawClient) (id string, pc *webrtc.PeerConnection) {
	f.t.Helper()
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { pc.Close() })
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly}); err != nil {
		f.t.Fatal(err)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		f.t.Fatal(err)
	}
	id = uuid.NewString()
	c.sendMessage(wireMessage{Type: "publish", Source: "microphone", ID: id, SDP: offer.SDP})
	if got := c.receive("answer"); got.ID != id {
		f.t.Fatalf("answer for %q", got.ID)
	}
	return id, pc
}

func (f *resumeFixture) peer(id string) *managedPeer {
	f.n.mu.Lock()
	defer f.n.mu.Unlock()
	if r := f.n.v2Rooms[f.sid]; r != nil {
		return r.peers[id]
	}
	return nil
}

func (f *resumeFixture) gone(id string) {
	f.t.Helper()
	for deadline := time.Now().Add(3 * time.Second); f.peer(id) != nil; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			f.t.Fatalf("%s kept its seat", id)
		}
	}
}

func TestResumeKeepsSeatAndMedia(t *testing.T) {
	f := newResumeFixture(t)
	a, joined := f.join("a", true)
	if joined.Resume == "" || joined.ResumeMS != resumeGrace.Milliseconds() {
		t.Fatalf("not resumable: %+v", joined)
	}
	kept, _ := f.publish(a)
	b, _ := f.join("b", false)
	a.receive("state")
	peer := f.peer("a")
	f.n.mu.Lock()
	pc := peer.pipes[kept].pc
	f.n.mu.Unlock()

	a.tcp.Close()
	a = f.resume(joined.Resume, kept)
	if m := a.receive("resumed"); m.SID != joined.SID || !slices.Equal(m.Pipes, []string{kept}) {
		t.Fatalf("resumed: %+v", m)
	}
	if m := a.receive("state"); len(*m.Participants) != 2 {
		t.Fatalf("roster: %+v", *m.Participants)
	}
	if f.peer("a") != peer || pc.ConnectionState() == webrtc.PeerConnectionStateClosed {
		t.Fatal("the resumed peer lost its media")
	}
	a.sendMessage(wireMessage{Type: "ping"})
	a.receive("pong")

	// The other side may notice first: the old socket still looks fine here.
	old := a
	a = f.resume(joined.Resume)
	if m := a.receive("resumed"); m.Pipes == nil || len(m.Pipes) != 0 {
		t.Fatalf("a connection the client does not know survived: %v", m.Pipes)
	}
	a.receive("state")
	if err := websocket.JSON.Receive(old.Conn, new(wireMessage)); err == nil {
		t.Fatal("the replaced socket is still served")
	}
	// Its answer might have been lost, so the client offers again under the same ID.
	if again, _ := f.publish(a); again == kept {
		t.Fatal("duplicate ID")
	}
	f.n.mu.Lock()
	seats, pending := f.n.seats, f.n.pending
	f.n.mu.Unlock()
	if seats != 2 || pending != 0 {
		t.Fatalf("%d seats and %d pending sockets for two peers", seats, pending)
	}
	// The other participant never saw the peer leave.
	b.sendMessage(wireMessage{Type: "ping"})
	for {
		var m wireMessage
		if err := websocket.JSON.Receive(b.Conn, &m); err != nil {
			t.Fatal(err)
		}
		if m.Type == "pong" {
			break
		}
		if m.Type != "state" || len(*m.Participants) != 2 {
			t.Fatalf("unexpected %+v", m)
		}
	}
}

func TestResumeEndsWithThePeer(t *testing.T) {
	expired := func(f *resumeFixture, token string) {
		f.t.Helper()
		if m := f.resume(token).receive("leave"); m.Reason != "expired" {
			f.t.Fatalf("reason %q", m.Reason)
		}
	}
	for name, end := range map[string]func(*resumeFixture, rawClient){
		"client left": func(_ *resumeFixture, c rawClient) { c.Close() },
		"client said so": func(_ *resumeFixture, c rawClient) {
			c.sendMessage(wireMessage{Type: "leave"})
		},
		"protocol violation": func(_ *resumeFixture, c rawClient) {
			c.sendMessage(wireMessage{Type: "nonsense"})
		},
		"grace over": func(_ *resumeFixture, c rawClient) { c.tcp.Close() },
		"removed while away": func(f *resumeFixture, c rawClient) {
			c.tcp.Close()
			f.n.command("remove", native.Target{SessionID: f.sid, Identity: "a"})
		},
		"room moved while away": func(f *resumeFixture, c rawClient) {
			c.tcp.Close()
			f.n.command("close", native.Target{SessionID: f.sid, Moved: true})
		},
		"joined again": func(f *resumeFixture, c rawClient) {
			before := f.peer("a")
			f.join("a", true)
			if f.peer("a") == before {
				f.t.Error("not replaced")
			}
			f.n.command("remove", native.Target{SessionID: f.sid, Identity: "a"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeFixture(t)
			if name == "grace over" {
				f.n.resumeGrace = 20 * time.Millisecond
			}
			c, joined := f.join("a", true)
			end(f, c)
			f.gone("a")
			expired(f, joined.Resume)
		})
	}
	t.Run("client without support", func(t *testing.T) {
		f := newResumeFixture(t)
		c, joined := f.join("a", false)
		if joined.Resume != "" || joined.ResumeMS != 0 {
			t.Fatalf("offered: %+v", joined)
		}
		c.tcp.Close()
		f.gone("a")
	})
	t.Run("unknown token", func(t *testing.T) {
		f := newResumeFixture(t)
		expired(f, "")
		expired(f, strings.Repeat("x", 43))
	})
}

func TestResumeSurvivesAbandonedAttempts(t *testing.T) {
	f := newResumeFixture(t)
	a, joined := f.join("a", true)
	peer := f.peer("a")
	a.tcp.Close()
	for range 5 {
		c := f.resume(joined.Resume)
		// A client that gives up on a slow socket does not leave the call.
		c.PayloadType = websocket.CloseFrame
		if _, err := c.Write([]byte{closeAbandoned >> 8, closeAbandoned & 0xff}); err != nil {
			t.Fatal(err)
		}
	}
	c := f.resume(joined.Resume)
	c.receive("resumed")
	c.receive("state")
	if f.peer("a") != peer {
		t.Fatal("peer replaced")
	}
}
