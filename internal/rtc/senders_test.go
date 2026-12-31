package rtc

import (
	"net"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/pion/ice/v4"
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
			answer := acceptOffer(t, server, client)
			// Reports from anyone else do not count, even if they come first.
			stranger, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer stranger.Close()
			for ssrc := range byte(2 * maxRTCPSenders) {
				if _, err := stranger.WriteToUDPAddrPort([]byte{0x80, 201, 0, 1, 9, 9, 9, ssrc}, hostCandidate(t, answer.SDP)); err != nil {
					t.Fatal(err)
				}
			}
			if err := client.SetRemoteDescription(answer); err != nil {
				t.Fatal(err)
			}
			eventually(t, "connected", func() bool {
				return client.ConnectionState() == webrtc.PeerConnectionStateConnected && server.ConnectionState() == webrtc.PeerConnectionStateConnected
			})
			feedback := &rtcp.PictureLossIndication{SenderSSRC: 7, MediaSSRC: uint32(sender.GetParameters().Encodings[0].SSRC)}
			known := func() (count int, ok bool) {
				l.filter.mu.Lock()
				defer l.filter.mu.Unlock()
				_, ok = l.filter.senders[7]
				return len(l.filter.senders), ok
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
		})
	}
}

func hostCandidate(t *testing.T, sdp string) netip.AddrPort {
	t.Helper()
	for line := range strings.Lines(sdp) {
		if strings.HasPrefix(line, "a=candidate:") {
			fields := strings.Fields(line)
			return netip.MustParseAddrPort(net.JoinHostPort(fields[4], fields[5]))
		}
	}
	t.Fatal("no candidate")
	return netip.AddrPort{}
}

func TestPacketFilter(t *testing.T) {
	var (
		f        packetFilter
		check    = []byte{0, 1, 0, 0}
		media    = []byte{0x80, 111, 0, 1, 1, 2, 3, 4}
		report   = func(ssrc byte) []byte { return []byte{0x80, 201, 0, 1, 0, 0, 0, ssrc} }
		peer     = netip.MustParseAddrPort("192.0.2.1:5000")
		stranger = netip.MustParseAddrPort("192.0.2.2:5000")
	)
	expect := func(want bool, p []byte, from netip.AddrPort) {
		t.Helper()
		if f.admits(p, from) != want {
			t.Fatalf("admits %v from %s: %v", p, from, !want)
		}
	}
	expect(true, check, peer) // not known yet, but may prove itself
	expect(false, nil, peer)
	f.sendingTo(netip.MustParseAddrPort("[::ffff:192.0.2.1]:5000")) // as a socket for both families has it
	for ssrc := range byte(2 * maxRTCPSenders) {
		expect(false, report(ssrc), stranger)
	}
	for ssrc := range byte(2 * maxRTCPSenders) {
		expect(ssrc < maxRTCPSenders, report(ssrc), peer)
	}
	expect(true, report(1), peer)
	expect(true, media, peer)
	expect(true, []byte{22}, peer)
	expect(false, media, stranger)
	expect(false, []byte{22}, stranger)
	for port := range uint16(maxAddresses - 1) {
		expect(true, check, stranger)
		f.sendingTo(netip.AddrPortFrom(netip.MustParseAddr("2001:db8::1"), 1000+port))
	}
	expect(false, check, stranger)
	expect(true, check, peer)
	expect(true, media, netip.MustParseAddrPort("[2001:db8::1]:1000"))
}

// Strangers do not use up the checks of the peer, nor do checks hold up its media.
func TestPacketFilterLimitsChecks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var (
			f        packetFilter
			check    = []byte{0, 1, 0, 0}
			peer     = netip.MustParseAddrPort("192.0.2.1:5000")
			stranger = netip.MustParseAddrPort("192.0.2.2:5000")
		)
		f.sendingTo(peer)
		for range 2 {
			for _, from := range []netip.AddrPort{stranger, peer} {
				admitted := 0
				for range 2 * maxChecks {
					if f.admits(check, from) {
						admitted++
					}
				}
				if admitted != maxChecks {
					t.Fatalf("%d checks from %s, want %d", admitted, from, maxChecks)
				}
			}
			if !f.admits([]byte{0x80, 111, 0, 1, 1, 2, 3, 4}, peer) {
				t.Fatal("media held up")
			}
			time.Sleep(time.Second)
		}
	})
}

// Nobody reads the connection, as when a flood keeps ICE busy.
func TestSharedPortQueueIsBounded(t *testing.T) {
	listen := func() *net.UDPConn {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		return conn
	}
	mux := ice.NewUDPMuxDefault(ice.UDPMuxParams{UDPConn: listen()})
	t.Cleanup(func() { mux.Close() })
	conn, err := filteredMux{mux, &packetFilter{}}.GetConn("ufrag", mux.LocalAddr())
	if err != nil {
		t.Fatal(err)
	}
	peer := listen()
	shared := conn.(ice.AddrPortReaderWriter)
	if _, err := shared.WriteToAddrPort([]byte{0}, peer.LocalAddr().(*net.UDPAddr).AddrPort()); err != nil {
		t.Fatal(err)
	}
	const sent = 4 * maxQueuedPackets
	for i := range sent {
		if _, err := peer.WriteTo([]byte{0x80, 111, byte(i >> 8), byte(i)}, mux.LocalAddr()); err != nil {
			t.Fatal(err)
		}
		if i%64 == 63 {
			time.Sleep(time.Millisecond) // for the socket's own buffer
		}
	}
	time.Sleep(50 * time.Millisecond)
	conn.Close()
	held := 0
	for {
		n, from, err := shared.ReadFromAddrPort(make([]byte, receiveMTU))
		if err != nil {
			break
		}
		if n != 4 || from != peer.LocalAddr().(*net.UDPAddr).AddrPort() {
			t.Fatal("wrong packet: ", n, from)
		}
		held++
	}
	if held != maxQueuedPackets {
		t.Fatalf("%d of %d packets held, want %d", held, sent, maxQueuedPackets)
	}
}
