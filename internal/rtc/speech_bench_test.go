package rtc

import (
	"testing"
	"time"
)

// What recording adds to each packet of a microphone: 50 of them make a second.
// A tenth of the time is silence, which ends the segments.
func BenchmarkSpeechTap(b *testing.B) {
	for _, on := range []bool{false, true} {
		b.Run(map[bool]string{false: "off", true: "on"}[on], func(b *testing.B) {
			p := newSpeaker(1)
			pub := &mediaPipe{source: "microphone"}
			if on {
				pub.tap.Store(p.tap)
			}
			loud, silent := p.packet(20), p.packet(127)
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				packet := loud
				if i%1000 >= 900 {
					packet = silent
				}
				packet.SequenceNumber, packet.Timestamp = uint16(i), uint32(i)*960
				p.now = p.now.Add(20 * time.Millisecond)
				pub.relayPacket(packet, "")
				if tap := pub.tap.Load(); tap != nil {
					tap.push(packet, p.now)
				}
				if len(p.c.queue) > 0 { // as if delivered
					p.c.drop(p.tap.session)
				}
			}
		})
	}
}

// One minute of speech as a file, built once for each segment.
func BenchmarkSpeechFile(b *testing.B) {
	p := newSpeaker(1)
	p.talk(time.Minute)
	p.tap.close(true)
	packets := p.c.queue[0].segment.packets
	b.ReportAllocs()
	for b.Loop() {
		oggOpus(packets())
	}
	b.ReportMetric(float64(p.c.bytes), "held-B")
}
