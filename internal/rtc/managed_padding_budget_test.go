package rtc

import (
	"bytes"
	"testing"

	"github.com/pion/rtp"
)

func BenchmarkVP8SwitchProbe(b *testing.B) {
	s := newVP8Switch("high")
	p := &rtp.Packet{Header: rtp.Header{Version: 2, SSRC: 11, PayloadType: 99, Padding: true, PaddingSize: 224}}
	b.ReportAllocs()
	for b.Loop() {
		p.SequenceNumber++
		if out, _, _ := s.push("high", p); len(out) != 1 {
			b.Fatal("missing probe")
		}
	}
}

func TestManagedPaddingBudget(t *testing.T) {
	for _, tc := range []struct {
		name           string
		header, legacy byte
	}{
		{"header", 224, 0}, {"legacy", 0, 224}, {"unmarshaled", 224, 224}, {"header wins", 2, 224}, {"already minimal", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newVP8Switch("high")
			p := &rtp.Packet{Header: rtp.Header{Version: 2, Padding: true, PaddingSize: tc.header, SSRC: 121, PayloadType: 99, Timestamp: 369, Marker: true, CSRC: []uint32{122}}, PaddingSize: tc.legacy}
			if err := p.SetExtension(4, []byte{12, 13}); err != nil {
				t.Fatal(err)
			}
			for _, seq := range []uint16{65534, 0, 65535, 0, 1} {
				p.SequenceNumber = seq
				out, cut, pli := s.push("high", p)
				if cut || pli || len(out) != 1 {
					t.Fatalf("unexpected probe decision: %d %v %v", len(out), cut, pli)
				}
				q := out[0]
				if p.Header.PaddingSize != tc.header || p.PaddingSize != tc.legacy || q.Header.PaddingSize != 1 || q.PaddingSize != 1 {
					t.Fatalf("wrong padding: %d/%d -> %d/%d", p.Header.PaddingSize, p.PaddingSize, q.Header.PaddingSize, q.PaddingSize)
				}
				wire, err := q.Marshal()
				if err != nil {
					t.Fatal(err)
				}
				header, err := p.Header.Marshal()
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(wire, append(header, 1)) {
					t.Fatalf("probe changed beyond padding: %x", wire)
				}
			}
		})
	}
	p := splicePacket(1, 400, true, true, true, 1, 2, 0, spliceFrame(t))
	p.Padding, p.Header.PaddingSize, p.PaddingSize = true, 97, 97
	s := newVP8Switch("high")
	out, _, _ := s.push("high", p)
	if len(out) != 1 || out[0] != p || out[0].Header.PaddingSize != 97 || out[0].PaddingSize != 97 {
		t.Fatal("padded media changed")
	}
	for _, empty := range []*rtp.Packet{{Header: rtp.Header{Padding: true}}, {PaddingSize: 12}} {
		if out, _, _ := s.push("high", empty); len(out) != 0 {
			t.Fatal("invalid empty payload passed as padding")
		}
	}
}
