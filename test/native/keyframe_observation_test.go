package native_test

import (
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/luminyra/parley/internal/rtc"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// One 16x16 red frame encoded by libvpx, without its IVF container.
func probeTestVP8(t *testing.T) []byte {
	t.Helper()
	frame, err := hex.DecodeString("f002009d012a1000100000470885858899848802020275aa03f803fa020d4dee00fefd6ef3ffe46fe3e746ffc8e3fffc4a9ee389e3fffc4680")
	if err != nil {
		t.Fatal(err)
	}
	return frame
}
func TestProbeKeyframeAssembly(t *testing.T) {
	frame := probeTestVP8(t)
	type packet struct {
		seq              uint16
		ts, ssrc         uint32
		marker           bool
		descriptor, data []byte
	}
	start := packet{65535, 90, 42, false, []byte{0x90, 0x80, 0x12}, frame[:16]}
	end := packet{0, 90, 42, true, []byte{0}, frame[16:]}
	one := packet{99, 180, 42, true, []byte{0x10}, frame}
	changed := func(p packet, change func(*packet)) packet { change(&p); return p }
	for _, tc := range []struct {
		name    string
		packets []packet
		valid   bool
	}{
		{"complete single", []packet{one}, true},
		{"extension and sequence wrap", []packet{start, end}, true},
		{"no start", []packet{end}, false},
		{"no marker", []packet{start}, false},
		{"different timestamp", []packet{start, changed(end, func(p *packet) { p.ts++ })}, false},
		{"different SSRC", []packet{start, changed(end, func(p *packet) { p.ssrc++ })}, false},
		{"missing packet", []packet{start, changed(end, func(p *packet) { p.seq++ })}, false},
		{"repeated continuation", []packet{start, changed(end, func(p *packet) { p.marker = false }), end}, false},
		{"inter frame", []packet{changed(one, func(p *packet) { p.data = []byte{0x11} })}, false},
		{"VP8 frame truncated after valid header", []packet{changed(one, func(p *packet) { p.data = frame[:24] })}, false},
		{"over size limit", []packet{changed(one, func(p *packet) { p.data = make([]byte, (2<<20)+1) })}, false},
		{"invalid descriptor", []packet{start, changed(end, func(p *packet) { p.descriptor = []byte{0x80}; p.data = nil }), end}, false},
		{"recover at next keyframe", []packet{start, one}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var f keyframeAssembly
			var w, h int
			for _, p := range tc.packets {
				w, h = f.add(time.Now(), &rtp.Header{SequenceNumber: p.seq, Timestamp: p.ts, SSRC: p.ssrc, Marker: p.marker}, append(append([]byte(nil), p.descriptor...), p.data...))
			}
			if (w == 16 && h == 16) != tc.valid {
				t.Fatalf("frame=%dx%d want valid=%v", w, h, tc.valid)
			}
		})
	}
}

func TestProbeKeyframeSwitchesAndMonotonicClock(t *testing.T) {
	origin := time.Now().Add(-time.Second)
	log := &keyframeLog{origin: origin}
	w := probeWriter{log: log, meta: rtc.SubscriptionTrace{ID: "sub-1", TrackID: "camera-7", Subscriber: "member", Source: "camera"}}
	frame := probeTestVP8(t)
	for i, layer := range []string{"high", "high", "low", "low", "high"} {
		at := origin.Add(time.Duration(i+1) * 10 * time.Millisecond)
		h := rtp.Header{SequenceNumber: uint16(2 * i), Timestamp: uint32((i + 1) * 3000), SSRC: 17}
		w.observe(layer, at, &h, append([]byte{0x10}, frame[:10]...))
		h.Marker = true
		h.SequenceNumber++
		w.observe(layer, at.Add(3*time.Millisecond), &h, append([]byte{0}, frame[10:]...))
	}
	recorder := httptest.NewRecorder()
	log.serve(recorder, httptest.NewRequest("GET", "/probe-keyframes", nil))
	var res struct {
		NowMS  float64         `json:"nowMs"`
		Events []probeKeyframe `json:"events"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Events) != 5 || res.NowMS < 1000 || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("response %s", recorder.Body.String())
	}
	for i, e := range res.Events {
		want := float64(1+i) * 10
		if e.FirstPacketMS != want || e.CompletedMS != want+3 || e.Layer != []string{"high", "high", "low", "low", "high"}[i] || e.RTPTimestamp != uint32(1+i)*3000 || e.SubscriptionID != "sub-1" || e.TrackID != "camera-7" || e.Subscriber != "member" || e.Source != "camera" || e.Width != 16 || e.Height != 16 {
			t.Fatalf("event[%d] %+v", i, e)
		}
	}
}

type fakeProbeStream struct {
	webrtc.TrackLocalWriter
	n   int
	err error
}

func (f *fakeProbeStream) WriteRTP(*rtp.Header, []byte) (int, error) { return f.n, f.err }
func TestProbeKeyframeRequiresSuccessfulWrite(t *testing.T) {
	stream := &fakeProbeStream{}
	w := probeWriter{TrackLocalWriter: stream, log: &keyframeLog{origin: time.Now()}, meta: rtc.SubscriptionTrace{Layer: func() string { return "low" }}}
	p := append([]byte{0x10}, probeTestVP8(t)...)
	h := &rtp.Header{Marker: true}
	for _, tc := range []struct {
		n      int
		err    error
		events int
	}{{0, nil, 0}, {7, io.ErrClosedPipe, 0}, {len(p) + 12, nil, 1}} {
		stream.n, stream.err = tc.n, tc.err
		n, err := w.WriteRTP(h, p)
		if n != tc.n || err != tc.err || len(w.log.events) != tc.events {
			t.Fatalf("returned %d,%v events=%d", n, err, len(w.log.events))
		}
	}
}

// Use the actual TrackLocalStaticRTP binding. Its WriteRTP may succeed with
// zero bindings; only the bound transport writer proves an outbound write.
type probeBinding struct {
	webrtc.TrackLocalContext
	writer webrtc.TrackLocalWriter
	codec  webrtc.RTPCodecParameters
}

func (c probeBinding) ID() string                              { return "binding" }
func (c probeBinding) SSRC() webrtc.SSRC                       { return 987 }
func (c probeBinding) SSRCRetransmission() webrtc.SSRC         { return 0 }
func (c probeBinding) SSRCForwardErrorCorrection() webrtc.SSRC { return 0 }
func (c probeBinding) WriteStream() webrtc.TrackLocalWriter    { return c.writer }
func (c probeBinding) CodecParameters() []webrtc.RTPCodecParameters {
	return []webrtc.RTPCodecParameters{c.codec}
}

type capturingProbeStream struct {
	webrtc.TrackLocalWriter
	headers []rtp.Header
}

func (w *capturingProbeStream) WriteRTP(h *rtp.Header, b []byte) (int, error) {
	w.headers = append(w.headers, *h)
	return h.MarshalSize() + len(b), nil
}
func TestProbeKeyframeBoundOutboundHeader(t *testing.T) {
	caps := webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000}
	track, err := webrtc.NewTrackLocalStaticRTP(caps, "camera", "host")
	if err != nil {
		t.Fatal(err)
	}
	target := "high"
	log := &keyframeLog{origin: time.Now()}
	wrapper := probeTrack{TrackLocal: track, meta: rtc.SubscriptionTrace{Layer: func() string { return target }}, log: log}
	sink := &capturingProbeStream{}
	ctx := probeBinding{writer: sink, codec: webrtc.RTPCodecParameters{RTPCodecCapability: caps, PayloadType: 103}}
	pkt := &rtp.Packet{Header: rtp.Header{Version: 2, SSRC: 12, PayloadType: 96, Timestamp: 43210, SequenceNumber: 512, Marker: true}, Payload: append([]byte{0x10}, probeTestVP8(t)...)}
	write := func() {
		t.Helper()
		if err := track.WriteRTP(pkt); err != nil {
			t.Fatal(err)
		}
	}
	write()
	if len(log.events) != 0 {
		t.Fatal("event from unbound track")
	}
	if _, err := wrapper.Bind(ctx); err != nil {
		t.Fatal(err)
	}
	write()
	if len(log.events) != 1 || len(sink.headers) != 1 {
		t.Fatalf("events=%v, headers=%v", log.events, sink.headers)
	}
	h := sink.headers[0]
	if h.SSRC != 987 || h.PayloadType != 103 || h.Timestamp != pkt.Timestamp || log.events[0].RTPTimestamp != h.Timestamp {
		t.Fatalf("outbound=%+v event=%+v", h, log.events[0])
	}
	if err := wrapper.Unbind(ctx); err != nil {
		t.Fatal(err)
	}
	target = "low"
	write()
	if len(log.events) != 1 || len(sink.headers) != 1 {
		t.Fatal("event after unbind")
	}
}

func TestProbeKeyframeInterleavedPadding(t *testing.T) {
	frame := probeTestVP8(t)
	for _, tc := range []struct {
		name  string
		seq   uint16
		ssrc  uint32
		valid bool
	}{
		{"contiguous", 0, 42, true},
		{"missing packet", 1, 42, false},
		{"different stream", 0, 43, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			origin := time.Now()
			var f keyframeAssembly
			f.add(origin, &rtp.Header{SSRC: 42, SequenceNumber: 65535, Timestamp: 90}, append([]byte{0x10}, frame[:16]...))
			// Padding can use a different timestamp. Its marker does not finish a VP8 frame.
			if w, _ := f.add(origin.Add(time.Millisecond), &rtp.Header{SSRC: tc.ssrc, SequenceNumber: tc.seq, Timestamp: 45, Marker: true, Padding: true, PaddingSize: 255}, nil); w != 0 {
				t.Fatal("padding completed frame")
			}
			w, h := f.add(origin.Add(2*time.Millisecond), &rtp.Header{SSRC: 42, SequenceNumber: tc.seq + 1, Timestamp: 90, Marker: true}, append([]byte{0}, frame[16:]...))
			if (w == 16 && h == 16) != tc.valid || !f.first.Equal(origin) {
				t.Fatalf("observed %dx%d, first %v", w, h, f.first)
			}
		})
	}
}

func TestProbeKeyframeRetention(t *testing.T) {
	log := keyframeLog{origin: time.Now()}
	for i := 0; i < 2*probeKeyframeLimit+5; i++ {
		log.record(probeKeyframe{RTPTimestamp: uint32(i)})
	}
	w := httptest.NewRecorder()
	log.serve(w, httptest.NewRequest("GET", "/probe-keyframes", nil))
	var res struct{ Events []probeKeyframe }
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Events) != probeKeyframeLimit {
		t.Fatalf("retained %d", len(res.Events))
	}
	for i, e := range res.Events {
		if want := uint32(probeKeyframeLimit + 5 + i); e.RTPTimestamp != want {
			t.Fatalf("event %d timestamp %d, want %d", i, e.RTPTimestamp, want)
		}
	}
}
