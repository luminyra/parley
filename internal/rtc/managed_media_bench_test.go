package rtc

import (
	"fmt"
	"testing"

	"github.com/pion/rtp"
)

// Exercise the application receive buffer, RTP decode and subscriber queues.
// A fixed wire datagram stands in for TrackRemote.Read, excluding ICE and SRTP.
func BenchmarkManagedRTP(b *testing.B) {
	for _, size := range []int{80, 1200} {
		for _, count := range []int{0, 1, 8} {
			b.Run(fmt.Sprintf("payload%d/subs%d", size, count), func(b *testing.B) {
				wire := make([]byte, 12+size)
				wire[0], wire[1] = 0x80, 96
				pub := &mediaPipe{}
				subs := make([]*mediaPipe, count)
				for i := range subs {
					sub := &mediaPipe{packets: make(chan *rtp.Packet, 1)}
					sub.connected.Store(true)
					subs[i] = sub
					pub.changeListener(sub, true)
				}
				var buf [receiveMTU]byte
				var p rtp.Packet
				b.ReportAllocs()
				for b.Loop() {
					n := copy(buf[:], wire)
					if err := p.Unmarshal(buf[:n]); err != nil {
						b.Fatal(err)
					}
					if !pub.stopped.Load() {
						pub.relayPacket(&p, "")
					}
					for _, sub := range subs {
						<-sub.packets
					}
				}
			})
		}
	}
}

// The sender's low and high packets share the same listener list. Measure the
// actual cost of skipping a RID and forwarding to the matching subscriptions.
func BenchmarkManagedLayerRTP(b *testing.B) {
	for _, matches := range []int{0, 1, 4, 8} {
		b.Run(fmt.Sprintf("subs8/matching%d", matches), func(b *testing.B) {
			pub := &mediaPipe{source: "camera", layered: true}
			var matching []*mediaPipe
			for i := range 8 {
				s := &mediaPipe{layer: "low", packets: make(chan *rtp.Packet, 1)}
				if i < matches {
					s.layer = "high"
					matching = append(matching, s)
				}
				s.connected.Store(true)
				pub.changeListener(s, true)
			}
			pkt := &rtp.Packet{Header: rtp.Header{Version: 2, SSRC: 2}, Payload: make([]byte, 1200)}
			b.ReportAllocs()
			for b.Loop() {
				pub.relayPacket(pkt, "high")
				for _, s := range matching {
					<-s.packets
				}
			}
		})
	}
}
