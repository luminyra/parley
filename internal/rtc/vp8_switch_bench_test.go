package rtc

import (
	"fmt"
	"testing"
)

// After a switch, the output PictureID generally differs from the source.
// Exercise the ordinary inter-frame packets between complete switch frames.
func BenchmarkVP8SwitchAfterCut(b *testing.B) {
	for _, size := range []int{120, 1150} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			s := newVP8Switch("high")
			f := []byte{0x30, 0, 0, 0x9d, 1, 0x2a, 16, 0, 16, 0, 1, 1}
			s.push("high", splicePacket(9, 1, true, true, true, 400, 21, 0, f))
			s.selectLayer("low")
			if _, ok, _ := s.push("low", splicePacket(30, 3001, true, true, true, 100, 40, 0, f)); !ok {
				b.Fatal("missing switch")
			}
			p := splicePacket(31, 6001, true, true, true, 101, 41, 0, make([]byte, size))
			p.Payload[6] = 1 // VP8 inter frame
			b.ReportAllocs()
			for b.Loop() {
				p.SequenceNumber++
				p.Timestamp += 3000
				p.Payload[3]++
				if got, _, _ := s.push("low", p); len(got) != 1 || got[0].Payload[3] == p.Payload[3] {
					b.Fatal("expected mapped picture")
				}
			}
		})
	}
}
