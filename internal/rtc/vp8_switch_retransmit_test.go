package rtc

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// Bind a real static track to the same default interceptor chain as the node.
// Only the negotiated transport and the network writer are test doubles.
type retransmitBinding struct {
	webrtc.TrackLocalContext
	webrtc.TrackLocalWriter
	writer interceptor.RTPWriter
	info   interceptor.StreamInfo
}

func (b retransmitBinding) ID() string        { return "camera" }
func (b retransmitBinding) SSRC() webrtc.SSRC { return webrtc.SSRC(b.info.SSRC) }
func (b retransmitBinding) SSRCRetransmission() webrtc.SSRC {
	return webrtc.SSRC(b.info.SSRCRetransmission)
}
func (b retransmitBinding) SSRCForwardErrorCorrection() webrtc.SSRC { return 0 }
func (b retransmitBinding) WriteStream() webrtc.TrackLocalWriter    { return b }
func (b retransmitBinding) CodecParameters() []webrtc.RTPCodecParameters {
	return []webrtc.RTPCodecParameters{{RTPCodecCapability: vp8, PayloadType: webrtc.PayloadType(b.info.PayloadType)}}
}
func (b retransmitBinding) WriteRTP(h *rtp.Header, p []byte) (int, error) {
	return b.writer.Write(h, p, nil)
}

func TestVP8SwitchRetransmitsOriginalMappedPayload(t *testing.T) {
	for _, mode := range []string{"nack", "rtx"} {
		t.Run(mode, func(t *testing.T) {
			reg := &interceptor.Registry{}
			if err := webrtc.RegisterDefaultInterceptors(&webrtc.MediaEngine{}, reg); err != nil {
				t.Fatal(err)
			}
			chain, err := reg.Build(t.Name())
			if err != nil {
				t.Fatal(err)
			}
			defer chain.Close()
			sent := make(chan *rtp.Packet, 1)
			b := retransmitBinding{info: interceptor.StreamInfo{SSRC: 9876, PayloadType: 96, ClockRate: 90000, MimeType: webrtc.MimeTypeVP8, RTCPFeedback: []interceptor.RTCPFeedback{{Type: "nack"}}}}
			if mode == "rtx" {
				b.info.SSRCRetransmission, b.info.PayloadTypeRetransmission = 8765, 97
			}
			b.writer = chain.BindLocalStream(&b.info, interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, _ interceptor.Attributes) (int, error) {
				sent <- &rtp.Packet{Header: h.Clone(), Payload: bytes.Clone(p)}
				return h.MarshalSize() + len(p), nil
			}))
			track, err := webrtc.NewTrackLocalStaticRTP(vp8, "camera", "host")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = track.Bind(b); err != nil {
				t.Fatal(err)
			}
			s := newVP8Switch("high")
			key := spliceFrame(t)
			s.push("high", splicePacket(9, 1, true, true, true, 400, 21, 0, key))
			s.selectLayer("low")
			if _, ok, _ := s.push("low", splicePacket(30, 3001, true, true, true, 100, 40, 0, key)); !ok {
				t.Fatal("missing cut")
			}
			// Send multiple distinct rewritten payloads of equal length. A delayed
			// NACK must retrieve the first mapped packet after later writes finish.
			var first *rtp.Packet
			for i := range 32 {
				p := splicePacket(31+uint16(i), 6001+uint32(i*3000), true, true, true, 101+i, 41+byte(i), 0, bytes.Repeat([]byte{byte(2*i + 1)}, 128))
				out, _, _ := s.push("low", p)
				if len(out) != 1 {
					t.Fatal("missing media")
				}
				if err = track.WriteRTP(out[0]); err != nil {
					t.Fatal(err)
				}
				select {
				case pkt := <-sent:
					if i == 0 {
						first = pkt
						if first.SequenceNumber != 11 || first.Payload[3] != 0x92 || first.Payload[4] != 23 || !bytes.Equal(first.Payload[6:], p.Payload[6:]) {
							t.Fatalf("unexpected mapped media %v %x", first.Header, first.Payload)
						}
					}
				case <-time.After(time.Second):
					t.Fatal("missing outbound packet")
				}
			}
			req, err := (&rtcp.TransportLayerNack{MediaSSRC: b.info.SSRC, Nacks: []rtcp.NackPair{{PacketID: first.SequenceNumber}}}).Marshal()
			if err != nil {
				t.Fatal(err)
			}
			reader := chain.BindRTCPReader(interceptor.RTCPReaderFunc(func(p []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
				return copy(p, req), a, nil
			}))
			if _, _, err = reader.Read(make([]byte, 1500), nil); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-sent:
				if mode == "rtx" {
					if got.SSRC != b.info.SSRCRetransmission || got.PayloadType != b.info.PayloadTypeRetransmission || len(got.Payload) < 2 || binary.BigEndian.Uint16(got.Payload) != first.SequenceNumber {
						t.Fatalf("unexpected RTX %v %x", got.Header, got.Payload)
					}
					got.Payload = got.Payload[2:]
				} else if got.SequenceNumber != first.SequenceNumber || got.SSRC != first.SSRC || got.PayloadType != first.PayloadType {
					t.Fatal("unexpected NACK header", got.Header)
				}
				if got.Timestamp != first.Timestamp || got.Marker != first.Marker || !bytes.Equal(got.Payload, first.Payload) {
					t.Fatalf("retransmitted media changed: got %x want %x", got.Payload, first.Payload)
				}
			case <-time.After(time.Second):
				t.Fatal("missing retransmission")
			}
		})
	}
}
