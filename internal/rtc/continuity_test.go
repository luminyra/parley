package rtc

import (
	"testing"
	"time"

	"github.com/pion/rtp"
)

// A new publisher has unrelated RTP origins, but the subscriber keeps its track.
func TestAudioContinuityAcrossReconnect(t *testing.T) {
	start := time.Now()
	var c continuity
	for _, x := range []struct {
		src     string
		seq     uint16
		ts      uint32
		ms      int
		wantSeq uint16
		wantTS  uint32
		mark    bool
	}{
		{"a", 65534, 2000, 0, 65534, 2000, false},
		{"a", 0, 3920, 40, 0, 3920, false},         // seq wraps, one packet still in flight
		{"a", 65535, 2960, 45, 65535, 2960, false}, // late packet must not move the restart anchor
		{"b", 32000, 800000, 140, 1, 8720, true},
		{"b", 32001, 800960, 160, 2, 9680, false},
	} {
		p := &rtp.Packet{Header: rtp.Header{SequenceNumber: x.seq, Timestamp: x.ts}}
		c.translate(x.src, p, start.Add(time.Duration(x.ms)*time.Millisecond))
		if p.SequenceNumber != x.wantSeq || p.Timestamp != x.wantTS || p.Marker != x.mark {
			t.Fatalf("%s %d: got seq=%d ts=%d marker=%t", x.src, x.seq, p.SequenceNumber, p.Timestamp, p.Marker)
		}
	}
}
