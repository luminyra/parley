package native_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/luminyra/parley/internal/rtc"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"golang.org/x/image/vp8"
)

type probeKeyframe struct {
	SubscriptionID string  `json:"subscriptionId"`
	TrackID        string  `json:"trackId"`
	Subscriber     string  `json:"subscriber"`
	Source         string  `json:"source"`
	Layer          string  `json:"layer"`
	FirstPacketMS  float64 `json:"firstPacketMs"`
	CompletedMS    float64 `json:"completedMs"`
	RTPTimestamp   uint32  `json:"rtpTimestamp"`
	Width          int     `json:"width"`
	Height         int     `json:"height"`
}

type keyframeLog struct {
	origin time.Time
	mu     sync.Mutex
	events []probeKeyframe
	oldest int // first retained event when the ring is full
}

const probeKeyframeLimit = 1024

func (l *keyframeLog) record(e probeKeyframe) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.events) < probeKeyframeLimit {
		l.events = append(l.events, e)
		return
	}
	l.events[l.oldest] = e
	l.oldest = (l.oldest + 1) % probeKeyframeLimit
}

func (l *keyframeLog) ms(at time.Time) float64 {
	return float64(at.Sub(l.origin)) / float64(time.Millisecond)
}
func (l *keyframeLog) serve(w http.ResponseWriter, _ *http.Request) {
	l.mu.Lock()
	events := make([]probeKeyframe, 0, len(l.events))
	events = append(events, l.events[l.oldest:]...)
	events = append(events, l.events[:l.oldest]...)
	l.mu.Unlock()
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		NowMS  float64         `json:"nowMs"`
		Events []probeKeyframe `json:"events"`
	}{l.ms(time.Now()), events})
}
func observeKeyframes(mux *http.ServeMux) func(*rtc.Node) {
	log := &keyframeLog{origin: time.Now()}
	mux.HandleFunc("GET /probe-keyframes", log.serve)
	return func(n *rtc.Node) {
		n.SetVideoSubscriptionTrace(func(meta rtc.SubscriptionTrace, track webrtc.TrackLocal) webrtc.TrackLocal {
			return &probeTrack{track, meta, log}
		})
	}
}

type probeTrack struct {
	webrtc.TrackLocal
	meta rtc.SubscriptionTrace
	log  *keyframeLog
}

func (t *probeTrack) Bind(c webrtc.TrackLocalContext) (webrtc.RTPCodecParameters, error) {
	return t.TrackLocal.Bind(probeTrackContext{c, &probeWriter{TrackLocalWriter: c.WriteStream(), meta: t.meta, log: t.log}})
}

type probeTrackContext struct {
	webrtc.TrackLocalContext
	stream webrtc.TrackLocalWriter
}

func (c probeTrackContext) WriteStream() webrtc.TrackLocalWriter { return c.stream }

type probeWriter struct {
	webrtc.TrackLocalWriter
	meta  rtc.SubscriptionTrace
	log   *keyframeLog
	frame keyframeAssembly
	layer string
}

// TrackLocalStaticRTP calls WriteRTP with the final outgoing header. Each
// subscription has a single writer. Capture the marker time before validation.
func (w *probeWriter) WriteRTP(h *rtp.Header, p []byte) (int, error) {
	n, err := w.TrackLocalWriter.WriteRTP(h, p)
	if n > 0 && err == nil {
		w.observe(w.meta.Layer(), time.Now(), h, p)
	}
	return n, err
}
func (w *probeWriter) observe(layer string, at time.Time, h *rtp.Header, p []byte) {
	if w.layer != layer {
		w.layer, w.frame = layer, keyframeAssembly{}
	}
	width, height := w.frame.add(at, h, p)
	if width == 0 {
		return
	}
	w.log.record(probeKeyframe{SubscriptionID: w.meta.ID, TrackID: w.meta.TrackID, Subscriber: w.meta.Subscriber, Source: w.meta.Source, Layer: layer, FirstPacketMS: w.log.ms(w.frame.first), CompletedMS: w.log.ms(at), RTPTimestamp: h.Timestamp, Width: width, Height: height})
}

type keyframeAssembly struct {
	first    time.Time
	ts, ssrc uint32
	next     uint16
	data     []byte
}

func (f *keyframeAssembly) add(at time.Time, h *rtp.Header, p []byte) (int, int) {
	if len(p) == 0 && h.Padding && h.PaddingSize > 0 {
		if f.data != nil && h.SSRC == f.ssrc && h.SequenceNumber == f.next {
			f.next++
		}
		return 0, 0
	}
	var descriptor codecs.VP8Packet
	b, err := descriptor.Unmarshal(p)
	if err != nil || len(b) == 0 {
		f.data = nil
		return 0, 0
	}
	if descriptor.S == 1 && descriptor.PID == 0 {
		f.data = nil
		if b[0]&1 != 0 {
			return 0, 0
		}
		f.first, f.ts, f.ssrc = at, h.Timestamp, h.SSRC
	} else if f.data == nil || f.ts != h.Timestamp || f.ssrc != h.SSRC || f.next != h.SequenceNumber {
		f.data = nil
		return 0, 0
	}
	// Keep the black-box probe bounded even if the stream never sends a marker.
	if len(f.data)+len(b) > 2<<20 {
		f.data = nil
		return 0, 0
	}
	f.data = append(f.data, b...)
	f.next = h.SequenceNumber + 1
	if !h.Marker {
		return 0, 0
	}
	frame := f.data
	f.data = nil
	d := vp8.NewDecoder()
	d.Init(bytes.NewReader(frame), len(frame))
	hdr, err := d.DecodeFrameHeader()
	if err != nil || !hdr.KeyFrame || !hdr.ShowFrame || hdr.Width <= 0 || hdr.Height <= 0 || hdr.Width > 1920 || hdr.Height > 1080 {
		return 0, 0
	}
	if _, err = d.DecodeFrame(); err != nil {
		return 0, 0
	}
	return hdr.Width, hdr.Height
}
