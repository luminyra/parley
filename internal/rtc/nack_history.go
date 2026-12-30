package rtc

import (
	"encoding/binary"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

const (
	// Pion's responder keeps the last 1024 packets of every subscription for as
	// long as it lasts, each in a buffer of full size: 1.5 MiB, whatever the
	// bitrate. A receiver asks again within a few round trips or requests a
	// keyframe, so older packets only cost memory. The count still covers the
	// burst of a large keyframe.
	historyAge     = 2 * time.Second
	historyPackets = 1024 // a power of two

	// A subscription repeats at most half of what it sends, plus a burst for a
	// lost keyframe or a short outage. Beyond that the link is congested, where
	// repeats only make it worse, and all peers share the node's uplink.
	resendBurst    = 256 << 10
	resendShare    = 2  // one byte again for every two sent
	packetOverhead = 50 // IP, UDP, RTP and SRTP

	// Assumed for a peer that reports no round trip, or a shorter one.
	minRoundTrip = 20 * time.Millisecond
)

// newInterceptors is Pion's default chain with a history bounded by age.
func newInterceptors(m *webrtc.MediaEngine) (*interceptor.Registry, error) {
	r := &interceptor.Registry{}
	r.Add(nackResponders{})
	generator, err := nack.NewGeneratorInterceptor()
	if err != nil {
		return nil, err
	}
	r.Add(generator)
	m.RegisterFeedback(webrtc.RTCPFeedback{Type: "nack"}, webrtc.RTPCodecTypeVideo)
	m.RegisterFeedback(webrtc.RTCPFeedback{Type: "nack", Parameter: "pli"}, webrtc.RTPCodecTypeVideo)
	if err := webrtc.ConfigureRTCPReports(r); err != nil {
		return nil, err
	}
	if err := webrtc.ConfigureSimulcastExtensionHeaders(m); err != nil {
		return nil, err
	}
	if err := webrtc.ConfigureStatsInterceptor(r); err != nil {
		return nil, err
	}
	return r, webrtc.ConfigureTWCCSender(m, r)
}

// sentPacket keeps its buffer when it returns to the pool.
type sentPacket struct {
	header     rtp.Header
	sent       time.Time
	resent     time.Time
	size       int
	payloadBuf [receiveMTU + 1]byte // a rewritten PictureID can add one byte
}

var sentPackets = sync.Pool{New: func() any { return new(sentPacket) }}

// packetHistory holds the packets of one stream by sequence number, from tail to
// head. It grows with the traffic, up to historyPackets.
type packetHistory struct {
	slots      []*sentPacket // length is a power of two
	tail, head uint16
}

func (h *packetHistory) slot(seq uint16) **sentPacket { return &h.slots[int(seq)&(len(h.slots)-1)] }

func (h *packetHistory) dropTail() {
	if p := h.slot(h.tail); *p != nil {
		(*p).header = rtp.Header{}
		sentPackets.Put(*p)
		*p = nil
	}
	h.tail++
}

func (h *packetHistory) clear() {
	for h.slots != nil && h.tail != h.head+1 {
		h.dropTail()
	}
	h.slots = nil
}

func (h *packetHistory) add(header *rtp.Header, payload []byte, now time.Time) {
	seq := header.SequenceNumber
	if len(payload) > receiveMTU+1 {
		return
	}
	if h.slots != nil {
		ahead := int16(seq - h.head)
		if ahead >= historyPackets || ahead <= -historyPackets {
			h.clear() // The stream restarted elsewhere.
		} else if ahead <= 0 && seq-h.tail >= historyPackets {
			return // Older than anything still held.
		}
	}
	if h.slots == nil {
		h.slots = make([]*sentPacket, 64)
		h.tail, h.head = seq, seq
	}
	if int16(seq-h.head) > 0 {
		for seq-h.tail >= historyPackets {
			h.dropTail()
		}
		// Gaps leave the tail empty, so they expire with the packet before them.
		for h.tail != h.head {
			if p := *h.slot(h.tail); p != nil && now.Sub(p.sent) <= historyAge {
				break
			}
			h.dropTail()
		}
		if need := int(seq-h.tail) + 1; need > len(h.slots) {
			h.grow(need)
		}
		h.head = seq
	}
	p := h.slot(seq)
	if *p != nil {
		return // A duplicate.
	}
	e := sentPackets.Get().(*sentPacket)
	e.header, e.sent, e.resent = header.Clone(), now, time.Time{}
	e.size = copy(e.payloadBuf[:], payload)
	*p = e
}

func (h *packetHistory) grow(need int) {
	old := *h
	size := len(old.slots)
	for size < need {
		size *= 2
	}
	h.slots = make([]*sentPacket, size)
	for seq := old.tail; seq != old.head+1; seq++ {
		*h.slot(seq) = *old.slot(seq)
	}
}

// get finds a packet that is still recent enough to be worth sending again.
func (h *packetHistory) get(seq uint16, now time.Time) *sentPacket {
	if h.slots == nil || seq-h.tail > h.head-h.tail {
		return nil
	}
	p := *h.slot(seq)
	if p == nil || now.Sub(p.sent) > historyAge {
		return nil
	}
	return p
}

type nackResponders struct{}

func (nackResponders) NewInterceptor(string) (interceptor.Interceptor, error) {
	return &nackResponder{streams: make(map[uint32]*sentStream)}, nil
}

type nackResponder struct {
	interceptor.NoOp
	mu      sync.Mutex
	streams map[uint32]*sentStream
}

type sentStream struct {
	writer  interceptor.RTPWriter
	rtxSSRC uint32
	rtxType uint8
	mu      sync.Mutex // never held across a write
	history packetHistory
	closed  bool
	rtxSeq  uint16
	rtt     time.Duration // smoothed, zero until the first receiver report
	budget  int           // bytes that may be sent again
}

func (n *nackResponder) BindLocalStream(info *interceptor.StreamInfo, writer interceptor.RTPWriter) interceptor.RTPWriter {
	supported := false
	for _, f := range info.RTCPFeedback {
		supported = supported || f.Type == "nack" && f.Parameter == ""
	}
	if !supported {
		return writer
	}
	s := &sentStream{writer: writer, rtxSSRC: info.SSRCRetransmission, rtxType: info.PayloadTypeRetransmission, rtxSeq: uint16(rand.Uint32()), budget: resendBurst}
	ssrc := info.SSRC
	n.mu.Lock()
	n.streams[ssrc] = s
	n.mu.Unlock()
	return interceptor.RTPWriterFunc(func(h *rtp.Header, payload []byte, a interceptor.Attributes) (int, error) {
		if h.SSRC == ssrc {
			s.mu.Lock()
			if !s.closed {
				s.history.add(h, payload, time.Now())
				s.budget = min(s.budget+(len(payload)+packetOverhead)/resendShare, resendBurst)
			}
			s.mu.Unlock()
		}
		return writer.Write(h, payload, a)
	})
}

func (s *sentStream) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.history.clear()
}

func (n *nackResponder) UnbindLocalStream(info *interceptor.StreamInfo) {
	n.mu.Lock()
	s := n.streams[info.SSRC]
	delete(n.streams, info.SSRC)
	n.mu.Unlock()
	if s != nil {
		s.close()
	}
}

func (n *nackResponder) Close() error {
	n.mu.Lock()
	streams := n.streams
	n.streams = make(map[uint32]*sentStream)
	n.mu.Unlock()
	for _, s := range streams {
		s.close()
	}
	return nil
}

func (n *nackResponder) stream(ssrc uint32) *sentStream {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.streams[ssrc]
}

func (n *nackResponder) BindRTCPReader(reader interceptor.RTCPReader) interceptor.RTCPReader {
	return interceptor.RTCPReaderFunc(func(b []byte, a interceptor.Attributes) (int, interceptor.Attributes, error) {
		size, attr, err := reader.Read(b, a)
		if err != nil {
			return 0, nil, err
		}
		if attr == nil {
			attr = make(interceptor.Attributes)
		}
		packets, err := attr.GetRTCPPackets(b[:size])
		if err != nil {
			return 0, nil, err
		}
		for _, packet := range packets {
			switch p := packet.(type) {
			case *rtcp.ReceiverReport:
				n.observe(p.Reports)
			case *rtcp.SenderReport:
				n.observe(p.Reports)
			case *rtcp.TransportLayerNack:
				if s := n.stream(p.MediaSSRC); s != nil {
					s.resend(p.Nacks)
				}
			}
		}
		return size, attr, nil
	})
}

// observe measures the round trip of streams that echo a sender report (RFC
// 3550 section 6.4.1). Report times are the middle 32 bits of an NTP timestamp.
func (n *nackResponder) observe(reports []rtcp.ReceptionReport) {
	now := time.Now()
	const ntpEpoch = 2208988800
	at := uint32(now.Unix()+ntpEpoch)<<16 | uint32(uint64(now.Nanosecond())<<16/1e9)
	for _, r := range reports {
		s := n.stream(r.SSRC)
		trip := at - r.LastSenderReport - r.Delay
		if s == nil || r.LastSenderReport == 0 || trip >= 1<<31 {
			continue
		}
		sample := time.Duration(trip) * time.Second >> 16
		s.mu.Lock()
		if s.rtt == 0 {
			s.rtt = sample
		} else {
			s.rtt += (sample - s.rtt) / 8
		}
		s.mu.Unlock()
	}
}

// resend answers in the goroutine that reads the feedback, so a peer that floods
// NACKs slows down only itself, and the budget bounds what it gets for them. A
// packet sent again less than a round trip ago is probably still under way.
func (s *sentStream) resend(nacks []rtcp.NackPair) {
	var buf [receiveMTU + 3]byte
	for i := range nacks {
		stop := false
		nacks[i].Range(func(seq uint16) bool {
			now := time.Now()
			s.mu.Lock()
			p := s.history.get(seq, now)
			if p == nil || !p.resent.IsZero() && now.Sub(p.resent) < max(s.rtt, minRoundTrip)+5*time.Millisecond {
				s.mu.Unlock()
				return true
			}
			cost := p.size + packetOverhead
			if cost > s.budget {
				s.mu.Unlock()
				stop = true
				return false
			}
			s.budget -= cost
			p.resent = now
			header, payload := p.header.Clone(), buf[:0]
			if s.rtxSSRC != 0 && s.rtxType != 0 { // RFC 4588: the original number leads the payload.
				payload = binary.BigEndian.AppendUint16(payload, seq)
				header.SSRC, header.PayloadType, header.SequenceNumber = s.rtxSSRC, s.rtxType, s.rtxSeq
				header.Padding, header.PaddingSize = false, 0
				s.rtxSeq++
			}
			payload = append(payload, p.payloadBuf[:p.size]...)
			s.mu.Unlock()
			_, err := s.writer.Write(&header, payload, nil)
			stop = err != nil
			return !stop
		})
		if stop {
			return
		}
	}
}
