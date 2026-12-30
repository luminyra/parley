package rtc

import (
	"bytes"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

func (h *packetHistory) held() (n int) {
	for _, p := range h.slots {
		if p != nil {
			n++
		}
	}
	return n
}

func TestPacketHistoryIsBoundedByAge(t *testing.T) {
	var h packetHistory
	start := time.Now()
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	payload := func(i int) []byte { return bytes.Repeat([]byte{byte(i)}, 100+i%7) }
	seq := func(i int) uint16 { return uint16(65500 + i) } // wraps within the test
	put := func(i, ms int) {
		h.add(&rtp.Header{SequenceNumber: seq(i), Timestamp: uint32(i)}, payload(i), at(ms))
	}
	// 20 packets a second, like a low layer: a minute of it holds two seconds.
	for i := range 1200 {
		put(i, i*50)
	}
	last := 1199
	now := at(last * 50)
	if got := h.held(); got != 41 || len(h.slots) != 64 {
		t.Fatalf("holding %d packets in %d slots, want 41 in 64", got, len(h.slots))
	}
	for i := range 1200 {
		p := h.get(seq(i), now)
		if recent := last-i <= 40; recent != (p != nil) {
			t.Fatalf("packet %d: found = %v", i, p != nil)
		} else if recent && (p.header.Timestamp != uint32(i) || !bytes.Equal(p.payloadBuf[:p.size], payload(i))) {
			t.Fatalf("packet %d returned another one", i)
		}
	}
	if h.get(seq(last+1), now) != nil {
		t.Fatal("found a packet never sent")
	}
	// The burst of a large keyframe is kept whole, up to the packet limit.
	for i := 1200; i < 3000; i++ {
		put(i, last*50+1)
	}
	if got := h.held(); got != historyPackets {
		t.Fatalf("burst holds %d packets, want %d", got, historyPackets)
	}
	if now = at(last*50 + 2); h.get(seq(3000-historyPackets), now) == nil || h.get(seq(3000-historyPackets-1), now) != nil {
		t.Fatal("burst lost its beginning")
	}
	h.clear()
	if h.held() != 0 {
		t.Fatal("packets left after clear")
	}
}

func TestPacketHistoryReorderingAndGaps(t *testing.T) {
	var h packetHistory
	now := time.Now()
	add := func(seq uint16, at time.Time) { h.add(&rtp.Header{SequenceNumber: seq}, []byte{byte(seq)}, at) }
	for _, seq := range []uint16{100, 103, 101, 101} {
		add(seq, now)
	}
	if h.held() != 3 || h.get(101, now) == nil || h.get(102, now) != nil {
		t.Fatal("reordered packet lost or gap filled")
	}
	add(99, now) // before the first packet: harmless, and not found
	if h.get(103, now) == nil {
		t.Fatal("early packet corrupted the history")
	}
	add(40000, now) // an unrelated sequence starts over
	if h.held() != 1 || h.get(40000, now) == nil || h.get(103, now) != nil {
		t.Fatal("restart kept old packets")
	}
	if h.get(40000, now.Add(historyAge+time.Millisecond)) != nil {
		t.Fatal("found an expired packet")
	}
}

// Recovery works for as long as a realistic receiver keeps asking, and repeated
// requests within one round trip cost one packet.
func TestNackRecoveryOverSlowLink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		responder, _ := nackResponders{}.NewInterceptor("")
		var sent []uint16
		writer := responder.BindLocalStream(
			&interceptor.StreamInfo{SSRC: 7, RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}}},
			interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
				sent = append(sent, h.SequenceNumber)
				return len(p), nil
			}),
		)
		feedback := func(packets ...rtcp.Packet) {
			t.Helper()
			raw, err := rtcp.Marshal(packets)
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = responder.BindRTCPReader(interceptor.RTCPReaderFunc(func(b []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
				return copy(b, raw), a, nil
			})).Read(make([]byte, 1500), nil)
			if err != nil {
				t.Fatal(err)
			}
		}
		const rtt = 600 * time.Millisecond
		reportTime := func(at time.Time) uint32 {
			return uint32(at.Unix()+2208988800)<<16 | uint32(uint64(at.Nanosecond())<<16/1e9)
		}
		asked := time.Now()
		time.Sleep(rtt)
		feedback(&rtcp.ReceiverReport{Reports: []rtcp.ReceptionReport{{SSRC: 7, LastSenderReport: reportTime(asked)}}})

		const pps = 400 // about 4 Mbit/s
		for i := range 3 * pps {
			if _, err := writer.Write(&rtp.Header{SSRC: 7, SequenceNumber: uint16(i)}, make([]byte, 1200), nil); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Second / pps)
		}
		request := func(seq int) int {
			before := len(sent)
			feedback(&rtcp.TransportLayerNack{MediaSSRC: 7, Nacks: []rtcp.NackPair{{PacketID: uint16(seq)}}})
			return len(sent) - before
		}
		lost := 3*pps - int(rtt.Seconds()*pps) // sent one round trip ago
		if request(lost) != 1 {
			t.Fatal("packet lost one round trip ago is gone")
		}
		time.Sleep(rtt / 2)
		if request(lost) != 0 {
			t.Fatal("sent again while the first copy was still under way")
		}
		time.Sleep(rtt/2 + 10*time.Millisecond)
		if request(lost) != 1 {
			t.Fatal("second request not answered")
		}
		if request(0) != 0 {
			t.Fatal("expired packet sent again")
		}
		if err := responder.Close(); err != nil || request(lost+1) != 0 {
			t.Fatal("closed responder still answers")
		}
	})
}

func BenchmarkPacketHistory(b *testing.B) {
	var h packetHistory
	payload := make([]byte, 1200)
	now := time.Now()
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		h.add(&rtp.Header{SequenceNumber: uint16(i)}, payload, now.Add(time.Duration(i)*5*time.Millisecond))
	}
}

// Feedback alone cannot make a subscription send its history over and over.
func TestNackRetransmissionIsBudgeted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const size, packets = 1000, 1000
		for _, reports := range []bool{false, true} { // the round trip is the peer's claim
			responder, _ := nackResponders{}.NewInterceptor("")
			total := 0
			writer := responder.BindLocalStream(
				&interceptor.StreamInfo{SSRC: 7, RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}}},
				interceptor.RTPWriterFunc(func(_ *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
					total += len(p) + packetOverhead
					return len(p), nil
				}),
			)
			var all []uint16
			for seq := range uint16(packets) {
				all = append(all, seq)
			}
			feedback := []rtcp.Packet{&rtcp.TransportLayerNack{MediaSSRC: 7, Nacks: rtcp.NackPairsFromSequenceNumbers(all)}}
			raw, err := rtcp.Marshal(feedback)
			if err != nil {
				t.Fatal(err)
			}
			reader := responder.BindRTCPReader(interceptor.RTCPReaderFunc(func(b []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
				return copy(b, raw), a, nil
			}))
			sent := 0
			for seq := range uint16(packets) {
				if _, err := writer.Write(&rtp.Header{SSRC: 7, SequenceNumber: seq}, make([]byte, size), nil); err != nil {
					t.Fatal(err)
				}
				sent += size + packetOverhead
				if reports {
					now := time.Now()
					at := uint32(now.Unix()+2208988800)<<16 | uint32(uint64(now.Nanosecond())<<16/1e9)
					responder.(*nackResponder).observe([]rtcp.ReceptionReport{{SSRC: 7, LastSenderReport: at}})
				}
				if _, _, err := reader.Read(make([]byte, 1500), nil); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Millisecond)
			}
			again := total - sent
			if again > sent/resendShare+resendBurst {
				t.Fatalf("sent %d bytes again for %d bytes of media", again, sent)
			}
			if again < sent/resendShare {
				t.Fatalf("only %d bytes sent again for %d bytes of media", again, sent)
			}
			_ = responder.Close()
		}
	})
}

// Without a usable round trip, a packet still under way is not sent again.
func TestNackAssumesARoundTrip(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sent := 0
		s := &sentStream{budget: resendBurst, writer: interceptor.RTPWriterFunc(func(*rtp.Header, []byte, interceptor.Attributes) (int, error) {
			sent++
			return 0, nil
		})}
		s.history.add(&rtp.Header{SequenceNumber: 1}, []byte{1}, time.Now())
		for _, want := range []int{1, 1, 2} {
			s.resend([]rtcp.NackPair{{PacketID: 1}})
			if sent != want {
				t.Fatalf("sent %d times, want %d", sent, want)
			}
			time.Sleep(minRoundTrip/2 + 3*time.Millisecond)
		}
	})
}
