package rtc

import (
	"io"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/transport/v5/packetio"
	"github.com/pion/webrtc/v4"
	"golang.org/x/net/websocket"
)

// rawTrack can send RTP from any SSRC.
type rawTrack struct {
	*webrtc.TrackLocalStaticRTP
	stream webrtc.TrackLocalWriter
	ssrc   uint32
	bound  atomic.Bool
}

func (r *rawTrack) Bind(ctx webrtc.TrackLocalContext) (webrtc.RTPCodecParameters, error) {
	r.stream, r.ssrc = ctx.WriteStream(), uint32(ctx.SSRC())
	defer r.bound.Store(true)
	return r.TrackLocalStaticRTP.Bind(ctx)
}

func (r *rawTrack) send(ssrc uint32, seq uint16) {
	_, _ = r.stream.WriteRTP(&rtp.Header{Version: 2, PayloadType: 111, SSRC: ssrc, SequenceNumber: seq}, []byte{1})
}

func newRawTrack(t *testing.T) *rawTrack {
	t.Helper()
	track, err := webrtc.NewTrackLocalStaticRTP(opus, "microphone", "test")
	if err != nil {
		t.Fatal(err)
	}
	return &rawTrack{TrackLocalStaticRTP: track}
}

func loopbackClient(t *testing.T) *webrtc.PeerConnection {
	t.Helper()
	var settings webrtc.SettingEngine
	if err := (NetworkConfig{LoopbackOnly: true}).configure(&settings); err != nil {
		t.Fatal(err)
	}
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(settings)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	return pc
}

func localOffer(t *testing.T, pc *webrtc.PeerConnection) string {
	t.Helper()
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gathered
	return pc.LocalDescription().SDP
}

func answerOffer(t *testing.T, server, client *webrtc.PeerConnection) {
	t.Helper()
	if err := client.SetRemoteDescription(acceptOffer(t, server, client)); err != nil {
		t.Fatal(err)
	}
}

func acceptOffer(t *testing.T, server, client *webrtc.PeerConnection) webrtc.SessionDescription {
	t.Helper()
	if err := server.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: localOffer(t, client)}); err != nil {
		t.Fatal(err)
	}
	answer, err := server.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(server)
	if err := server.SetLocalDescription(answer); err != nil {
		t.Fatal(err)
	}
	<-gathered
	return *server.LocalDescription()
}

func eventually(t *testing.T, what string, check func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !check(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out: " + what)
		}
	}
}

// reports addresses RTCP to count SSRCs, several in one packet.
func reports(pc *webrtc.PeerConnection, count int) {
	var out []rtcp.Packet
	for i := range count {
		out = append(out, &rtcp.PictureLossIndication{MediaSSRC: uint32(50000 + i)})
	}
	_ = pc.WriteRTCP(out)
}

func TestManagedConnectionStreamLimit(t *testing.T) {
	n, err := NewWithNetwork("ws://localhost"+ManagedSignalPath, uuid.NewString(), NetworkConfig{LoopbackOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	r := &managedRoom{tracks: map[string]*mediaPipe{}, peers: map[string]*managedPeer{}}
	connect := func(id string, pc *webrtc.PeerConnection, m wireMessage) (*managedPeer, *mediaPipe) {
		t.Helper()
		p := &managedPeer{grant: media.Join{Identity: id, Microphone: true}, sid: id, room: r, joined: time.Now(), pipes: map[string]*mediaPipe{}, outgoing: make(chan wireMessage, 16), changed: make(chan struct{}, 1), done: make(chan struct{})}
		n.mu.Lock()
		r.peers[id] = p
		n.mu.Unlock()
		m.ID, m.SDP = id, localOffer(t, pc)
		if m.Type == "subscribe" {
			m.SDP = strings.Replace(m.SDP, "a=sendrecv", "a=recvonly", 1)
		}
		n.offer(p, m)
		answer := <-p.outgoing
		if answer.Type != "answer" {
			t.Fatal(answer.Type, answer.Reason)
		}
		if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer.SDP}); err != nil {
			t.Fatal(err)
		}
		n.mu.Lock()
		pipe := p.pipes[id]
		n.mu.Unlock()
		eventually(t, "connected", func() bool {
			return pc.ConnectionState() == webrtc.PeerConnectionStateConnected && pipe.connected.Load()
		})
		return p, pipe
	}
	publish := func(id string) (*webrtc.PeerConnection, *rawTrack, *managedPeer, *mediaPipe) {
		t.Helper()
		pc, track := loopbackClient(t), newRawTrack(t)
		if _, err := pc.AddTransceiverFromTrack(track, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly}); err != nil {
			t.Fatal(err)
		}
		p, pipe := connect(id, pc, wireMessage{Type: "publish", Source: "microphone"})
		seq := uint16(0)
		eventually(t, "published", func() bool {
			seq++
			track.send(track.ssrc, seq)
			n.mu.Lock()
			defer n.mu.Unlock()
			return pipe.ready
		})
		return pc, track, p, pipe
	}
	closed := func(p *managedPeer, pipe *mediaPipe) {
		t.Helper()
		eventually(t, "connection released", func() bool {
			n.mu.Lock()
			defer n.mu.Unlock()
			return len(p.pipes)+len(p.retiring) == 0 && pipe.pc.ConnectionState() == webrtc.PeerConnectionStateClosed
		})
		found := false
		for len(p.outgoing) > 0 {
			m := <-p.outgoing
			found = found || m.Type == "error" && m.Reason == "transport_failed"
		}
		if !found {
			t.Fatal("the client was not told")
		}
	}

	_, track, host, pub := publish("host")
	// RTX and FEC of two encodings, and Chrome's probes on SSRC 0.
	for ssrc := range uint32(7) {
		track.send(ssrc, 1)
	}
	listener := loopbackClient(t)
	if _, err := listener.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	member, sub := connect("member", listener, wireMessage{Type: "subscribe", Track: pub.trackID})
	reports(listener, 8)
	time.Sleep(200 * time.Millisecond)
	if pub.stopped.Load() || sub.stopped.Load() {
		t.Fatal("closed a connection within the limit")
	}

	reports(listener, 60)
	closed(member, sub)

	// A subscriber has no business sending media, so its offer hides the track.
	talker, hidden := loopbackClient(t), newRawTrack(t)
	if _, err := talker.AddTrack(hidden); err != nil {
		t.Fatal(err)
	}
	member, sub = connect("talker", talker, wireMessage{Type: "subscribe", Track: pub.trackID})
	eventually(t, "track bound", func() bool { return hidden.bound.Load() })
	for ssrc := range uint32(2000) {
		hidden.send(1000+ssrc, 1)
	}
	closed(member, sub)
	if pub.stopped.Load() {
		t.Fatal("a subscriber closed the publication")
	}
	// So few more that the RTCP streams that come with them stay within their limit.
	for seq := range uint16(3) {
		for ssrc := range uint32(maxRTPStreams - 7) {
			track.send(1000+ssrc, seq+1)
		}
	}
	closed(host, pub)

	pc, _, other, pipe := publish("other")
	reports(pc, 60)
	closed(other, pipe)
	eventually(t, "all pipes released", func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.pipes == 0
	})
}

func TestVoiceConnectionStreamLimit(t *testing.T) {
	for _, kind := range []string{"rtp", "rtcp"} {
		t.Run(kind, func(t *testing.T) {
			n, err := NewWithNetwork("ws://localhost:7880"+SignalPath, uuid.NewString(), NetworkConfig{LoopbackOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(n.Public())
			t.Cleanup(srv.Close)
			ticket, ok := n.issue(media.Join{SessionID: uuid.NewString(), Identity: "user", Capacity: 2, Microphone: true})
			if !ok {
				t.Fatal("issue")
			}
			pc, track := loopbackClient(t), newRawTrack(t)
			if _, err := pc.AddTrack(track); err != nil {
				t.Fatal(err)
			}
			ws := dial(t, srv, SignalPath)
			_ = ws.SetDeadline(time.Now().Add(15 * time.Second))
			if err := websocket.JSON.Send(ws, message{Type: "offer", Token: ticket.Token, SDP: localOffer(t, pc)}); err != nil {
				t.Fatal(err)
			}
			var m message
			if err := websocket.JSON.Receive(ws, &m); err != nil || m.Type != "answer" {
				t.Fatal("no answer", m.Type, err)
			}
			if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: m.SDP}); err != nil {
				t.Fatal(err)
			}
			eventually(t, "connected", func() bool { return pc.ConnectionState() == webrtc.PeerConnectionStateConnected })
			if kind == "rtp" {
				for ssrc := range uint32(2000) {
					track.send(1000+ssrc, 1)
				}
			} else {
				reports(pc, 60)
			}
			if err := websocket.JSON.Receive(ws, &m); err == nil {
				t.Fatal("call still open: ", m.Type)
			}
			eventually(t, "seat released", func() bool {
				n.mu.Lock()
				defer n.mu.Unlock()
				return n.seats == 0
			})
		})
	}
}

// With its own buffers, a connection still delivers a simulcast layer from the
// packet that announced it.
func TestSimulcastKeepsItsFirstPacket(t *testing.T) {
	n, err := NewWithNetwork("ws://localhost"+ManagedSignalPath, uuid.NewString(), NetworkConfig{LoopbackOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	server, err := n.newPeerConnection(true, func() { t.Error("stream limit exceeded") })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	first := make(chan [2]any, 2)
	server.OnTrack(func(in *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if pkt, _, err := in.ReadRTP(); err == nil {
			first <- [2]any{in.RID(), pkt.SequenceNumber}
		}
	})
	client := loopbackClient(t)
	layer := func(rid string) *webrtc.TrackLocalStaticRTP {
		track, err := webrtc.NewTrackLocalStaticRTP(vp8, "camera", "test", webrtc.WithRTPStreamID(rid))
		if err != nil {
			t.Fatal(err)
		}
		return track
	}
	low, high := layer("low"), layer("high")
	tx, err := client.AddTransceiverFromTrack(low, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Sender().AddEncoding(high); err != nil {
		t.Fatal(err)
	}
	answerOffer(t, server, client)
	connected := func(pc *webrtc.PeerConnection) bool {
		return pc.ConnectionState() == webrtc.PeerConnectionStateConnected
	}
	eventually(t, "connected", func() bool { return connected(client) && connected(server) })
	for i, track := range []*webrtc.TrackLocalStaticRTP{low, high} {
		for seq := range uint16(3) {
			pkt := &rtp.Packet{Version: 2, SequenceNumber: uint16(100*i) + seq, Payload: []byte{0x10, 0}}
			for _, ext := range tx.Sender().GetParameters().HeaderExtensions {
				switch ext.URI {
				case sdp.SDESMidURI:
					err = pkt.SetExtension(uint8(ext.ID), []byte(tx.Mid()))
				case sdp.SDESRTPStreamIDURI:
					err = pkt.SetExtension(uint8(ext.ID), []byte(track.RID()))
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := track.WriteRTP(pkt); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case got := <-first:
			if got != [2]any{track.RID(), uint16(100 * i)} {
				t.Fatalf("first packet of %s is %v", track.RID(), got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no packet of " + track.RID())
		}
	}
}

func TestStreamLimitBuffers(t *testing.T) {
	calls := make(chan struct{}, 2)
	l := &streamLimit{mediaBuffer: mediaBuffer, closed: func() bool { return true }, exceeded: func() { calls <- struct{}{} }}
	for i := range uint32(maxRTPStreams) {
		b := l.buffer(packetio.RTPBufferPacket, i)
		if n, err := b.Write([]byte{1, 2}); n != 2 || err != nil {
			t.Fatal(n, err)
		}
		if n, err := b.Read(make([]byte, 8)); n != 2 || err != nil {
			t.Fatal(n, err)
		}
		_ = b.Close()
		if _, err := b.Read(make([]byte, 8)); err != io.EOF {
			t.Fatal(err)
		}
	}
	select {
	case <-calls:
		t.Fatal("limit reached early")
	default:
	}
	for i := range uint32(3) {
		if _, err := l.buffer(packetio.RTPBufferPacket, 100+i).Write([]byte{1}); err != packetio.ErrFull {
			t.Fatal("kept a packet beyond the limit: ", err)
		}
	}
	<-calls
	time.Sleep(20 * time.Millisecond)
	if len(calls) != 0 {
		t.Fatal("closed twice")
	}
}
