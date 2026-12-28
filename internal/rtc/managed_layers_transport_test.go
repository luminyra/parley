package rtc

import (
	"encoding/binary"
	"encoding/hex"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/parley/internal/media"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

// A publisher may negotiate both RIDs but send only low for an arbitrary time.
// Exercise the actual ICE/DTLS/SRTP paths and legacy subscription without a
// decoder. A distinct RTP payload byte identifies each sender at the receiver.
func TestManagedLowOnlyTransport(t *testing.T) {
	n, err := New("ws://localhost"+ManagedSignalPath, strings.Repeat("x", 32))
	if err != nil {
		t.Fatal(err)
	}
	r := &managedRoom{tracks: map[string]*mediaPipe{}, peers: map[string]*managedPeer{}}
	peer := func(id string) *managedPeer {
		p := &managedPeer{grant: media.Join{Identity: id, Policy: media.PolicyVideo}, sid: id, room: r, joined: time.Now(), pipes: map[string]*mediaPipe{}, outgoing: make(chan wireMessage, 16), changed: make(chan struct{}, 1), done: make(chan struct{})}
		r.peers[id] = p
		return p
	}
	host, member, late, adaptive := peer("host"), peer("member"), peer("late"), peer("adaptive")
	var settings webrtc.SettingEngine
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(net.IP.IsLoopback)
	clients := webrtc.NewAPI(webrtc.WithSettingEngine(settings))
	pc := func() *webrtc.PeerConnection {
		p, e := clients.NewPeerConnection(webrtc.Configuration{})
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { p.Close() })
		return p
	}
	sender, receiver, lateReceiver := pc(), pc(), pc()
	t.Cleanup(func() {
		n.mu.Lock()
		var c retirement
		for _, p := range r.peers {
			for _, pipe := range p.pipes {
				n.dropLocked(pipe, &c)
			}
		}
		n.mu.Unlock()
		c.finish(n, "")
	})
	negotiate := func(p *managedPeer, pc *webrtc.PeerConnection, m wireMessage) wireMessage {
		t.Helper()
		offer, e := pc.CreateOffer(nil)
		if e != nil {
			t.Fatal(e)
		}
		gather := webrtc.GatheringCompletePromise(pc)
		if e = pc.SetLocalDescription(offer); e != nil {
			t.Fatal(e)
		}
		select {
		case <-gather:
		case <-time.After(3 * time.Second):
			t.Fatal("ICE gathering timeout")
		}
		m.SDP = pc.LocalDescription().SDP
		n.offer(p, m)
		select {
		case ans := <-p.outgoing:
			if ans.Type != "answer" {
				t.Fatalf("%s: %s (%s)", m.Type, ans.Type, ans.Reason)
			}
			if e = pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: ans.SDP}); e != nil {
				t.Fatal(e)
			}
			return ans
		case <-time.After(5 * time.Second):
			t.Fatal("answer timeout")
		}
		return wireMessage{}
	}
	low, err := webrtc.NewTrackLocalStaticRTP(vp8, "camera", "host", webrtc.WithRTPStreamID("low"))
	if err != nil {
		t.Fatal(err)
	}
	high, err := webrtc.NewTrackLocalStaticRTP(vp8, "camera", "host", webrtc.WithRTPStreamID("high"))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := sender.AddTransceiverFromTrack(low, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Sender().AddEncoding(high); err != nil {
		t.Fatal(err)
	}
	if ans := negotiate(host, sender, wireMessage{Type: "publish", ID: "pub", Source: "camera"}); ans.Layer != "" {
		t.Fatal("unexpected publish layer")
	}
	var midID, ridID uint8
	for _, ext := range tx.Sender().GetParameters().HeaderExtensions {
		switch ext.URI {
		case sdp.SDESMidURI:
			midID = uint8(ext.ID)
		case sdp.SDESRTPStreamIDURI:
			ridID = uint8(ext.ID)
		}
	}
	if midID == 0 || ridID == 0 {
		t.Fatal("missing MID/RID extensions")
	}
	var seq [2]uint16
	writeFrame := func(track *webrtc.TrackLocalStaticRTP, layer byte, payload []byte) {
		t.Helper()
		i := layer - 1
		seq[i]++
		pkt := &rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: seq[i], Timestamp: uint32(seq[i]) * 3000, Marker: true}, Payload: payload}
		if payload == nil {
			pkt.Marker, pkt.Padding, pkt.Header.PaddingSize = false, true, 37
		}
		if e := pkt.SetExtension(midID, []byte(tx.Mid())); e != nil {
			t.Fatal(e)
		}
		if e := pkt.SetExtension(ridID, []byte(track.RID())); e != nil {
			t.Fatal(e)
		}
		if e := track.WriteRTP(pkt); e != nil {
			t.Fatal(e)
		}
	}
	write := func(track *webrtc.TrackLocalStaticRTP, layer byte) { writeFrame(track, layer, []byte{0x10, layer}) }
	until := func(label string, check func() bool) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			if check() {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		n.mu.Lock()
		if pipe := host.pipes["pub"]; pipe != nil {
			t.Logf("sender=%s ice=%s node=%s layered=%v enc=%v", sender.ConnectionState(), sender.ICEConnectionState(), pipe.pc.ConnectionState(), pipe.layered, pipe.availableLayers())
		}
		n.mu.Unlock()
		select {
		case m := <-host.outgoing:
			t.Log(m.Type, m.Reason)
		default:
		}
		t.Fatalf("timed out: %s", label)
	}
	var trackID string
	layers := func() []string {
		n.mu.Lock()
		defer n.mu.Unlock()
		for id, p := range r.tracks {
			trackID = id
			return p.availableLayers()
		}
		return nil
	}
	until("publisher ICE/DTLS", func() bool { return sender.ConnectionState() == webrtc.PeerConnectionStateConnected })
	until("only low visible", func() bool { write(low, 1); return slices.Equal(layers(), []string{"low"}) })
	subscribeDefault := func(p *managedPeer, recv *webrtc.PeerConnection, want string) <-chan byte {
		t.Helper()
		if _, e := recv.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); e != nil {
			t.Fatal(e)
		}
		received := make(chan byte, 128)
		recv.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
			for {
				pkt, _, e := tr.ReadRTP()
				if e != nil {
					return
				}
				if len(pkt.Payload) == 2 {
					select {
					case received <- pkt.Payload[1]:
					default:
					}
				}
			}
		})
		if ans := negotiate(p, recv, wireMessage{Type: "subscribe", ID: "sub", Track: trackID}); ans.Layer != want || ans.LayerSwitch {
			t.Fatalf("default answer layer = %q, want %q", ans.Layer, want)
		}
		return received
	}
	read := func(received <-chan byte, want byte) bool {
		t.Helper()
		select {
		case b := <-received:
			if b != want {
				t.Fatalf("forwarded RTP from layer %d, want %d", b, want)
			}
			return true
		default:
			return false
		}
	}
	// Both subscribers omit layer as a legacy receiver does.
	first := subscribeDefault(member, receiver, "low")
	until("low RTP reaches subscriber", func() bool { write(low, 1); return read(first, 1) })
	t.Run("receiver requests another keyframe after missing the first", func(t *testing.T) {
		s := tx.Sender()
		readPLI := func() uint32 {
			t.Helper()
			if err := s.SetReadDeadlineSimulcast(time.Now().Add(time.Second), "low"); err != nil {
				t.Fatal(err)
			}
			for {
				packets, _, err := s.ReadSimulcastRTCP("low")
				if err != nil {
					t.Fatalf("publisher did not receive low-layer PLI: %v", err)
				}
				for _, packet := range packets {
					if pli, ok := packet.(*rtcp.PictureLossIndication); ok {
						return pli.MediaSSRC
					}
				}
			}
		}
		initial := readPLI() // Node requests a keyframe when the subscriber connects.
		ssrc := uint32(receiver.GetReceivers()[0].Track().SSRC())
		start := time.Now()
		if err := receiver.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: ssrc}}); err != nil {
			t.Fatal(err)
		}
		if next := readPLI(); next != initial {
			t.Fatalf("repair requested for SSRC %d, expected %d", next, initial)
		}
		t.Logf("publisher received the receiver's repair PLI in %v", time.Since(start))
	})
	until("high starts", func() bool { write(high, 2); return slices.Equal(layers(), []string{"low", "high"}) })
	second := subscribeDefault(late, lateReceiver, "high")
	for range 10 {
		until("original subscriber remains on low", func() bool { write(high, 2); write(low, 1); return read(first, 1) })
		until("new subscriber receives high", func() bool { write(high, 2); write(low, 1); return read(second, 2) })
	}
	t.Run("opted in receiver switches both ways on its original binding", func(t *testing.T) {
		recv := pc()
		if _, err := recv.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
			t.Fatal(err)
		}
		type sample struct {
			width int
			ssrc  uint32
		}
		received := make(chan sample, 64)
		padding := make(chan uint16, 8)
		recv.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
			for {
				pkt, _, e := remote.ReadRTP()
				if e != nil {
					return
				}
				if pkt.Padding && pkt.Header.PaddingSize == 1 && len(pkt.Payload) == 0 && pkt.SSRC != 0 {
					select {
					case padding <- pkt.SequenceNumber:
					default:
					}
				}
				var d codecs.VP8Packet
				b, e := d.Unmarshal(pkt.Payload)
				if e == nil && len(b) >= 10 && b[0]&1 == 0 {
					select {
					case received <- sample{int(binary.LittleEndian.Uint16(b[6:8]) & 0x3fff), pkt.SSRC}:
					default:
					}
				}
			}
		})
		if ans := negotiate(adaptive, recv, wireMessage{Type: "subscribe", ID: "sub", Track: trackID, Layer: "high", LayerSwitch: true}); !ans.LayerSwitch || ans.Layer != "high" {
			t.Fatalf("capability not confirmed: switch=%v layer=%q", ans.LayerSwitch, ans.Layer)
		}
		// Two actual libvpx intra frames; the receiver identifies the source
		// by the width inside the VP8 payload, independent of signaling.
		big, e := hex.DecodeString("b002009d012a2000100000470885858899848802020275aa03f80209c254b0feff4d12fffc4aa7f12a9fc4aa7ff12a9ffd187f0c3f861fde10")
		if e != nil {
			t.Fatal(e)
		}
		lo := append([]byte{0x10}, switchFrame(t)...)
		hi := append([]byte{0x10}, big...)
		var firstSSRC uint32
		for i, layer := range []string{"high", "low", "high"} {
			if i > 0 {
				switchRequest(n, adaptive, layer, uint32(i))
			}
			width := 32
			if layer == "low" {
				width = 16
			}
			until("media on "+layer, func() bool {
				writeFrame(low, 1, lo)
				writeFrame(high, 2, hi)
				select {
				case got := <-received:
					if got.width != width {
						return false
					}
					if firstSSRC == 0 {
						firstSSRC = got.ssrc
					} else if got.ssrc != firstSSRC {
						t.Fatalf("SSRC changed: %d -> %d", firstSSRC, got.ssrc)
					}
					return true
				default:
					return false
				}
			})
			if i > 0 {
				requireSwitchMessage(t, adaptive, "layer-changed", layer, uint32(i))
			}
		}
		// Chrome uses padding-only RTP for bandwidth probing. Those sequence
		// numbers still belong to the output SSRC and must survive the switch.
		for range 3 {
			writeFrame(high, 2, nil)
		}
		var previous uint16
		for i := range 3 {
			select {
			case seq := <-padding:
				if i > 0 && seq != previous+1 {
					t.Fatalf("padding sequence discontinuity: %d then %d", previous, seq)
				}
				previous = seq
			case <-time.After(time.Second):
				t.Fatalf("received only %d of 3 padding packets on the current RID", i)
			}
		}
	})
}
