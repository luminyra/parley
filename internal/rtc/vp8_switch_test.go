package rtc

import (
	"bytes"
	"encoding/hex"
	"reflect"
	"testing"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	vp8decode "golang.org/x/image/vp8"
)

func spliceFrame(t *testing.T) []byte {
	t.Helper()
	// libvpx intra frame at 16x16, including the compressed residual partition.
	b, err := hex.DecodeString("f002009d012a1000100000470885858899848802020275aa03f803fa020d4dee00fefd6ef3ffe46fe3e746ffc8e3fffc4a9ee389e3fffc4680")
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func splicePacket(seq uint16, ts uint32, head, end, wide bool, id int, base, tk byte, body []byte) *rtp.Packet {
	b := []byte{0x80, 0xf0}
	if head {
		b[0] |= 0x10
	}
	if wide {
		b = append(b, 0x80|byte(id>>8))
	}
	b = append(b, byte(id), base, tk)
	b = append(b, body...)
	return &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 99, SSRC: 11, SequenceNumber: seq, Timestamp: ts, Marker: end}, Payload: b}
}
func spliceFields(t *testing.T, p *rtp.Packet, seq uint16, ts uint32, id uint16, base, tk byte, wide bool) []byte {
	t.Helper()
	var d codecs.VP8Packet
	data, err := d.Unmarshal(p.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if p.SequenceNumber != seq || p.Timestamp != ts || d.PictureID != id || d.TL0PICIDX != base || d.TID<<6|d.Y<<5|d.KEYIDX != tk || (p.Payload[2]&128 != 0) != wide || p.SSRC != 11 || p.PayloadType != 99 {
		t.Fatalf("got seq=%d ts=%d id=%d base=%d tk=%x wide=%v ssrc=%d pt=%d, want %d/%d/%d/%d/%x/%v", p.SequenceNumber, p.Timestamp, d.PictureID, d.TL0PICIDX, d.TID<<6|d.Y<<5|d.KEYIDX, p.Payload[2]&128 != 0, p.SSRC, p.PayloadType, seq, ts, id, base, tk, wide)
	}
	return data
}
func TestVP8SwitchContinuity(t *testing.T) {
	for _, wide := range []bool{false, true} {
		name := "7bit"
		if wide {
			name = "15bit"
		}
		t.Run(name, func(t *testing.T) {
			f := spliceFrame(t)
			mask := 127
			if wide {
				mask = 32767
			}
			s := newVP8Switch("high")
			independent := newVP8Switch("low")
			h1 := splicePacket(65534, 0xfffff000, true, true, wide, mask-1, 254, 30, f)
			h2 := splicePacket(65535, 0xfffffbb8, true, true, wide, mask, 255, 31, f)
			if out, _, _ := s.push("high", h1); len(out) != 1 || out[0] != h1 {
				t.Fatal("unmodified packet not shared")
			}
			s.selectLayer("low")
			// Last packet arrives before the first. Until a complete target picture is
			// available the writer may still send current-layer frames.
			head := splicePacket(65535, 0x77223300, true, false, !wide, 32, 41, 13, f[:4])
			mid := splicePacket(0, head.Timestamp, false, false, !wide, 32, 41, 13, f[4:23])
			tail := splicePacket(1, head.Timestamp, false, true, !wide, 32, 41, 13, f[23:])
			for _, p := range []*rtp.Packet{head, mid, tail} {
				p.SSRC = 22
				p.PayloadType = 100
			}
			original := head.Clone()
			if out, changed, _ := s.push("low", tail); len(out) != 0 || changed {
				t.Fatal("marker without start")
			}
			if out, changed, _ := s.push("low", head); len(out) != 0 || changed {
				t.Fatal("keyframe with a missing sequence number")
			}
			if out, _, _ := s.push("high", h2); len(out) != 1 || out[0] != h2 {
				t.Fatal("lost current layer")
			}
			if out, _, _ := s.push("low", head); len(out) != 0 {
				t.Fatal("duplicate forwarded")
			}
			out, changed, _ := s.push("low", mid)
			if !changed || len(out) != 3 {
				t.Fatalf("commit %v packets %d", changed, len(out))
			}
			var picture []byte
			for i, p := range out {
				picture = append(picture, spliceFields(t, p, uint16(i), 0x770, 0, 0, 0, wide)...)
			}
			if !bytes.Equal(picture, f) || !reflect.DeepEqual(head, original) {
				t.Fatal("compressed frame or shared input changed")
			}
			d := vp8decode.NewDecoder()
			d.Init(bytes.NewReader(picture), len(picture))
			hdr, err := d.DecodeFrameHeader()
			if err != nil || hdr.Width != 16 {
				t.Fatalf("frame header %+v %v", hdr, err)
			}
			if _, err = d.DecodeFrame(); err != nil {
				t.Fatal(err)
			}
			if got, _, _ := independent.push("low", head); len(got) != 1 || got[0] != head {
				t.Fatal("unrelated subscriber saw rewritten identifiers")
			}
			for _, z := range []struct {
				seq       uint16
				pic, base int
				tid       byte
			}{{4, 34, 42, 0}, {3, 33, 41, 1}, {4, 34, 42, 0}} {
				p := splicePacket(z.seq, head.Timestamp+uint32(z.pic-32)*3000, true, true, !wide, z.pic, byte(z.base), z.tid<<6|13, []byte{1})
				out, _, _ := s.push("low", p)
				if len(out) != 1 {
					t.Fatal("lost gap repair")
				}
				spliceFields(t, out[0], z.seq+1, 0x770+uint32(z.pic-32)*3000, uint16(z.pic-32), byte(z.base-41), z.tid<<6, wide)
			}
			stale := splicePacket(65534, head.Timestamp-3000, true, true, !wide, 31, 40, 12, f)
			if out, _, _ := s.push("low", stale); len(out) != 0 {
				t.Fatal("packet preceding switch boundary escaped")
			}
			if out, _, _ := s.push("high", h2); len(out) != 0 {
				t.Fatal("old RID tail escaped")
			}
			s.selectLayer("high")
			out, changed, _ = s.push("high", h2)
			if !changed || len(out) != 1 {
				t.Fatal("reverse switch failed")
			}
			spliceFields(t, out[0], 6, 0x770+9000, 3, 2, 1, wide)
		})
	}
}

// Marshal and unmarshal as Node.forward does. A full-size probe becomes an
// empty payload plus Header.PaddingSize. Losing such a packet invents RTP loss.
func splicePadding(t *testing.T, seq uint16, ts uint32) *rtp.Packet {
	t.Helper()
	p := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 99, SSRC: 11, Padding: true, PaddingSize: 200, SequenceNumber: seq, Timestamp: ts}}
	raw, err := p.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	p = &rtp.Packet{}
	if err = p.Unmarshal(raw); err != nil {
		t.Fatal(err)
	}
	return p
}
func TestVP8SwitchPadding(t *testing.T) {
	f := spliceFrame(t)
	s := newVP8Switch("high")
	s.push("high", splicePacket(18, 1000, true, true, true, 33, 5, 0, f))
	s.push("high", splicePacket(19, 5500, true, true, true, 34, 6, 0, f))
	for i := uint16(20); i < 70; i++ {
		p := splicePadding(t, i, 0)
		out, sw, _ := s.push("high", p)
		if len(out) != 1 || sw || out[0].SequenceNumber != i || !vp8Padding(out[0]) || out[0].Header.PaddingSize != 1 || p.Header.PaddingSize != 200 {
			t.Fatalf("probe %d lost its sequence or padding budget", i)
		}
	}
	s.selectLayer("low")
	h := splicePacket(789, 1000000, true, false, false, 90, 8, 2, f[:11])
	tail := splicePacket(791, h.Timestamp, false, true, false, 90, 8, 2, f[11:])
	s.push("low", h)
	if out, sw, pli := s.push("low", tail); len(out) != 0 || sw || !pli {
		t.Fatal("premature switch or missing repair")
	}
	out, sw, _ := s.push("low", splicePadding(t, 790, 0))
	if !sw || len(out) != 3 {
		t.Fatalf("interleaved padding blocked keyframe %v %d", sw, len(out))
	}
	spliceFields(t, out[0], 70, 10000, 35, 7, 1, true)
	spliceFields(t, out[2], 72, 10000, 35, 7, 1, true)
	if out[1].SequenceNumber != 71 || !vp8Padding(out[1]) {
		t.Fatalf("mapped padding %#v", out[1])
	}
	p := splicePadding(t, 792, 0)
	out, _, _ = s.push("low", p)
	if len(out) != 1 || out[0].SequenceNumber != 73 || !vp8Padding(out[0]) || p.SequenceNumber != 792 {
		t.Fatal("post switch padding lost or mutated")
	}
}
func TestVP8SwitchRejectMixedPicture(t *testing.T) {
	f := spliceFrame(t)
	for _, change := range []string{"picture", "tl0"} {
		s := newVP8Switch("high")
		s.selectLayer("low")
		head := splicePacket(1, 10, true, false, true, 1, 2, 0, f[:6])
		tail := splicePacket(2, 10, false, true, true, 1, 2, 0, f[6:])
		if change == "picture" {
			tail.Payload[3]++
		} else {
			tail.Payload[4]++
		}
		s.push("low", head)
		if out, changed, pli := s.push("low", tail); len(out) != 0 || changed || !pli {
			t.Fatal("mixed frame", change)
		}
	}
}

func TestVP8SwitchRejectAndRecover(t *testing.T) {
	f := spliceFrame(t)
	s := newVP8Switch("high")
	s.selectLayer("low")
	var ts uint32 = 1000
	for _, bad := range [][]byte{{}, {0x80}, {0x90, 0xf0, 0x80}, {0x10, 1}, {0x10, 0}, {0x10, 0xe0, 0xff, 0xff, 0x9d, 1, 0x2a, 16, 0, 16, 0}, append([]byte{0x10}, f[:18]...)} {
		ts += 100
		out, sw, _ := s.push("low", &rtp.Packet{Header: rtp.Header{Timestamp: ts, Marker: true}, Payload: bad})
		if len(out) != 0 || sw {
			t.Fatalf("accepted malformed frame %x", bad)
		}
	}
	ts += 100
	head := splicePacket(1, ts, true, false, true, 7, 1, 1, f[:3])
	s.push("low", head)
	out, changed, pli := s.push("low", splicePacket(100, ts+100, true, true, true, 8, 2, 1, []byte{1}))
	if len(out) != 0 || changed || !pli {
		t.Fatal("incomplete picture should request repair")
	}
	if out, _, _ := s.push("low", splicePacket(2, ts, false, true, true, 7, 1, 1, f[3:])); len(out) != 0 {
		t.Fatal("late marker resurrected old frame")
	}
	for _, cause := range []string{"packets", "bytes"} {
		ts += 1000
		s.push("low", splicePacket(1, ts, true, false, true, 10, 2, 0, f))
		if cause == "packets" {
			for i := 2; i <= vp8MaxPackets+1; i++ {
				_, _, pli = s.push("low", splicePacket(uint16(i), ts, false, false, true, 10, 2, 0, f))
			}
		} else {
			_, _, pli = s.push("low", splicePacket(2, ts, false, true, true, 10, 2, 0, make([]byte, vp8MaxBytes)))
		}
		if !pli || len(s.frame.parts) != 0 {
			t.Fatal("keyframe buffer exceeded cap", cause)
		}
	}
	ts += 1000
	s.push("low", splicePacket(1, ts, true, false, true, 7, 1, 1, f[:3]))
	s.selectLayer("high")
	s.selectLayer("low")
	if out, _, _ := s.push("low", splicePacket(2, ts, false, true, true, 7, 1, 1, f[3:])); len(out) != 0 {
		t.Fatal("canceled frame committed")
	}
	out, changed, _ = s.push("low", splicePacket(3, ts+100, true, true, true, 8, 2, 1, f))
	if !changed || len(out) != 1 {
		t.Fatal("no recovery on complete new frame")
	}
}
func BenchmarkVP8SwitchCurrent(b *testing.B) {
	s := newVP8Switch("high")
	p := splicePacket(1, 1, true, true, true, 32, 1, 0, make([]byte, 1150))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		p.SequenceNumber++
		p.Timestamp += 3000
		if out, _, _ := s.push("high", p); len(out) != 1 {
			b.Fatal("missing packet")
		}
	}
}
