package rtc

import (
	"bytes"
	"testing"

	"github.com/pion/rtp"
)

func TestCongestedMicrophoneKeepsRecentAudio(t *testing.T) {
	pub := &mediaPipe{source: "microphone"}
	slow := &mediaPipe{source: pub.source, packets: make(chan *rtp.Packet, 3)}
	fast := &mediaPipe{source: pub.source, packets: make(chan *rtp.Packet, 1)}
	for _, sub := range []*mediaPipe{slow, fast} {
		sub.connected.Store(true)
		pub.changeListener(sub, true)
	}
	for seq := uint16(1); seq <= 10; seq++ {
		pub.relayPacket(&rtp.Packet{Header: rtp.Header{SequenceNumber: seq}}, "")
		if got := (<-fast.packets).SequenceNumber; got != seq {
			t.Fatalf("healthy subscriber received %d, want %d", got, seq)
		}
	}
	for seq := uint16(8); seq <= 10; seq++ {
		if got := (<-slow.packets).SequenceNumber; got != seq {
			t.Fatalf("congested subscriber received %d, want %d", got, seq)
		}
	}
}

func TestRelayPacketOwnsQueuedData(t *testing.T) {
	pub := &mediaPipe{}
	add := func(connected, stopped bool) *mediaPipe {
		s := &mediaPipe{packets: make(chan *rtp.Packet, 2)}
		s.connected.Store(connected)
		s.stopped.Store(stopped)
		pub.changeListener(s, true)
		return s
	}
	first, second, full := add(true, false), add(true, false), add(true, false)
	stopped, disconnected := add(true, true), add(false, false)
	full.packets <- nil
	full.packets <- nil
	in := &rtp.Packet{Header: rtp.Header{Version: 2, CSRC: []uint32{42}, SequenceNumber: 1, Timestamp: 960}, Payload: []byte{10, 11, 12}}
	if err := in.SetExtension(1, []byte{0x81}); err != nil {
		t.Fatal(err)
	}
	pub.relayPacket(in, "")
	pub.changeListener(second, false)
	in.Payload[0] = 20
	in.SequenceNumber = 2
	pub.relayPacket(in, "")
	if len(stopped.packets) != 0 || len(disconnected.packets) != 0 || len(full.packets) != 2 || len(second.packets) != 1 || len(first.packets) != 2 {
		t.Fatal("wrong subscriber routing")
	}
	if <-full.packets != nil || <-full.packets != nil {
		t.Fatal("replaced pending packets in full queue")
	}
	a, b := <-first.packets, <-second.packets
	if a != b || a == in || a.SequenceNumber != 1 || a.Timestamp != 960 || !bytes.Equal(a.Payload, []byte{10, 11, 12}) {
		t.Fatalf("queued packet changed: %+v", a)
	}
	if a.Extension || a.Extensions != nil || a.CSRC != nil || !in.Extension || len(in.CSRC) != 1 {
		t.Fatal("incorrect inbound or outbound header")
	}
	c := <-first.packets
	if c == a || c.SequenceNumber != 2 || !bytes.Equal(c.Payload, []byte{20, 11, 12}) {
		t.Fatalf("wrong second packet: %+v", c)
	}
}
