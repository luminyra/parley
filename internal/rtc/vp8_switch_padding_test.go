package rtc

import (
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/report"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

func TestVP8SwitchReorderedPadding(t *testing.T) {
	for _, order := range []string{"PHT", "TPH", "HAPT", "AHTP", "PAPHT", "BTPH"} {
		t.Run(order, func(t *testing.T) {
			s := newVP8Switch("high")
			s.selectLayer("low")
			f := spliceFrame(t)
			packets := map[rune]*rtp.Packet{'H': splicePacket(65535, 90000, true, false, false, 1, 1, 0, f[:15]), 'T': splicePacket(1, 90000, false, true, false, 1, 1, 0, f[15:]), 'P': splicePadding(t, 0, 0), 'A': splicePadding(t, 2, 0), 'B': splicePadding(t, 65534, 0)}
			var got []*rtp.Packet
			for i, kind := range order {
				batch, switched, _ := s.push("low", packets[kind])
				if switched != (i == len(order)-1) || (!switched && len(batch) > 0) {
					t.Fatalf("%c at %d: switched=%v batch=%d", kind, i, switched, len(batch))
				}
				got = batch
			}
			want := 3
			for _, kind := range order {
				if kind == 'A' {
					want = 4
				}
			}
			if len(got) != want {
				t.Fatalf("got %d packets, want %d", len(got), want)
			}
			for i, p := range got {
				if p.SequenceNumber != uint16(65535+i) || p.Timestamp != 90000 {
					t.Fatalf("packet %d got seq=%d ts=%d", i, p.SequenceNumber, p.Timestamp)
				}
			}
		})
	}
}

func TestVP8SwitchPaddingDoesNotMaskMissingMedia(t *testing.T) {
	s := newVP8Switch("high")
	s.selectLayer("low")
	f := spliceFrame(t)
	// Padding from a different SSRC and padding after the marker cannot fill a missing slot.
	other := splicePadding(t, 10, 0)
	other.SSRC++
	for _, p := range []*rtp.Packet{other, splicePacket(9, 100, true, false, false, 1, 1, 0, f[:12]), splicePadding(t, 12, 0), splicePacket(11, 100, false, true, false, 1, 1, 0, f[12:])} {
		if got, sw, _ := s.push("low", p); sw || len(got) != 0 {
			t.Fatal("incomplete frame escaped")
		}
	}
	if got, sw, _ := s.push("low", splicePadding(t, 10, 0)); !sw || len(got) != 4 {
		t.Fatal("lost recovered frame or trailing padding")
	}
}

type vp8ReportTick chan time.Time

func (t vp8ReportTick) Ch() <-chan time.Time { return t }
func (vp8ReportTick) Stop()                  {}

func TestVP8SwitchPaddingSenderReport(t *testing.T) {
	tick := make(vp8ReportTick)
	now := time.Unix(1700000000, 0)
	factory, err := report.NewSenderInterceptor(report.SenderNow(func() time.Time { return now }), report.SenderTicker(func(time.Duration) report.Ticker { return tick }))
	if err != nil {
		t.Fatal(err)
	}
	i, err := factory.NewInterceptor("")
	if err != nil {
		t.Fatal(err)
	}
	defer i.Close()
	writer := i.BindLocalStream(&interceptor.StreamInfo{SSRC: 11, ClockRate: 90000}, interceptor.RTPWriterFunc(func(_ *rtp.Header, _ []byte, _ interceptor.Attributes) (int, error) { return 0, nil }))
	reports := make(chan *rtcp.SenderReport, 1)
	i.BindRTCPWriter(interceptor.RTCPWriterFunc(func(pkts []rtcp.Packet, _ interceptor.Attributes) (int, error) {
		reports <- pkts[0].(*rtcp.SenderReport)
		return 0, nil
	}))
	s := newVP8Switch("high")
	f := spliceFrame(t)
	send := func(p *rtp.Packet) {
		t.Helper()
		out, _, _ := s.push("high", p)
		if len(out) != 1 {
			t.Fatal("missing packet")
		}
		if _, err := writer.Write(&out[0].Header, out[0].Payload, nil); err != nil {
			t.Fatal(err)
		}
	}
	send(splicePacket(65535, 5500, true, true, false, 1, 1, 0, f))
	now = now.Add(100 * time.Millisecond)
	p := splicePadding(t, 0, 0)
	p.Header.PaddingSize, p.PaddingSize = 1, 1
	send(p)
	now = now.Add(100 * time.Millisecond)
	tick <- now
	sr := <-reports
	if sr.PacketCount != 2 || sr.RTPTime != 23500 || p.Timestamp != 0 {
		t.Fatalf("sender report count=%d RTPTime=%d, want 2/23500; original padding ts=%d", sr.PacketCount, sr.RTPTime, p.Timestamp)
	}
}

func TestVP8SwitchPaddingCacheBoundAndCancel(t *testing.T) {
	s := newVP8Switch("high")
	s.selectLayer("low")
	for seq := range 3 * vp8MaxPackets {
		p := splicePadding(t, uint16(seq), 0)
		if out, sw, pli := s.push("low", p); len(out) != 0 || sw || pli {
			t.Fatal("padding alone triggered switch or repair")
		}
	}
	if len(s.frame.padding) > vp8MaxPackets || len(s.frame.parts) != 0 {
		t.Fatal("padding consumed unbounded space or media slots")
	}
	s.selectLayer("high")
	s.selectLayer("low")
	f := spliceFrame(t)
	first := uint16(3*vp8MaxPackets - 2)
	s.push("low", splicePacket(first, 100, true, false, false, 1, 1, 0, f[:15]))
	if out, sw, _ := s.push("low", splicePacket(first+2, 100, false, true, false, 1, 1, 0, f[15:])); sw || len(out) != 0 {
		t.Fatal("canceled request's probe was reused")
	}
	if out, sw, _ := s.push("low", splicePadding(t, first+1, 0)); !sw || len(out) != 3 {
		t.Fatal("replacement request failed to collect its own probe")
	}
}
