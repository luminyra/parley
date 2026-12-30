package rtc

import (
	"net"
	"testing"

	"github.com/google/uuid"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
)

// Reports that belong to no stream still name a sender, with a port of the
// connection's own as with a shared one.
func TestConnectionLimitsRTCPSenders(t *testing.T) {
	reserve, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(reserve.LocalAddr().(*net.UDPAddr).Port)
	reserve.Close()
	for name, cfg := range map[string]NetworkConfig{"own port": {LoopbackOnly: true}, "shared port": {LoopbackOnly: true, UDPPort: port}} {
		t.Run(name, func(t *testing.T) {
			n, err := NewWithNetwork("ws://localhost"+ManagedSignalPath, uuid.NewString(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { shutdownNode(t, n) })
			l := &streamLimit{mediaBuffer: mediaBuffer, exceeded: func() { t.Error("closed the connection") }}
			server, err := n.connect(l)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { server.Close() })
			pli := make(chan struct{}, 1)
			out, err := webrtc.NewTrackLocalStaticRTP(opus, "audio", "test")
			if err != nil {
				t.Fatal(err)
			}
			sender, err := server.AddTrack(out)
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				for {
					packets, _, err := sender.ReadRTCP()
					if err != nil {
						return
					}
					for _, p := range packets {
						if _, ok := p.(*rtcp.PictureLossIndication); ok {
							select {
							case pli <- struct{}{}:
							default:
							}
						}
					}
				}
			}()
			client := loopbackClient(t)
			if _, err := client.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio); err != nil {
				t.Fatal(err)
			}
			answerOffer(t, server, client)
			eventually(t, "connected", func() bool {
				return client.ConnectionState() == webrtc.PeerConnectionStateConnected && server.ConnectionState() == webrtc.PeerConnectionStateConnected
			})
			feedback := &rtcp.PictureLossIndication{SenderSSRC: 7, MediaSSRC: uint32(sender.GetParameters().Encodings[0].SSRC)}
			known := func() (count int, ok bool) {
				l.senders.mu.Lock()
				defer l.senders.mu.Unlock()
				_, ok = l.senders.seen[7]
				return len(l.senders.seen), ok
			}
			eventually(t, "first feedback", func() bool {
				_ = client.WriteRTCP([]rtcp.Packet{feedback})
				_, ok := known()
				return ok && len(pli) == 1
			})
			for ssrc := range uint32(1000) {
				_ = client.WriteRTCP([]rtcp.Packet{&rtcp.ReceiverReport{SSRC: 1000 + ssrc}})
			}
			<-pli
			eventually(t, "feedback of a known sender", func() bool {
				_ = client.WriteRTCP([]rtcp.Packet{feedback})
				return len(pli) == 1
			})
			if count, _ := known(); count != maxRTCPSenders {
				t.Fatalf("%d senders, want %d", count, maxRTCPSenders)
			}
			if l.senders.admits([]byte{0x80, 201, 0, 1, 1, 2, 3, 4}) || !l.senders.admits([]byte{0x80, 111, 0, 1, 1, 2, 3, 4}) || !l.senders.admits([]byte{22}) {
				t.Fatal("filters the wrong packets")
			}
		})
	}
}
