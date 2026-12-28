package rtc

import (
	"encoding/binary"

	"github.com/pion/rtp"
)

// One writer owns each switch. Input packets and their payloads are shared
// between subscriptions and must never be edited in place.
type vp8Switch struct {
	current, target             string
	frame                       vp8Candidate
	started, mediaSeen          bool
	floor, latest               int64 // unwrapped input sequence in the current RID epoch
	seqOffset                   uint16
	tsOffset, lastTS, frameStep uint32
	lastSeq                     uint16
	ssrc                        uint32
	pt                          uint8
	picture, tl0, key           vp8Counter
	widePicture                 bool
	single                      [1]*rtp.Packet
	scratch                     rtp.Packet // current RID only, consumed synchronously
	rewriteBuf                  []byte
}

func newVP8Switch(initial string) *vp8Switch { return &vp8Switch{current: initial, frameStep: 3000} }

func (s *vp8Switch) selectLayer(layer string) {
	if layer == s.current {
		layer = ""
	}
	if s.target != layer {
		s.target = layer
		s.frame = vp8Candidate{}
	}
}

// The caller consumes the returned slice before the next push.
func (s *vp8Switch) push(layer string, p *rtp.Packet) (out []*rtp.Packet, switched, needPLI bool) {
	if p == nil || layer == "" {
		return
	}
	if layer == s.current {
		if q := s.translate(p, false, &s.scratch); q != nil {
			s.single[0] = q
			return s.single[:], false, false
		}
		return
	}
	if layer != s.target {
		return
	}
	frame, pli := s.frame.add(p)
	if len(frame) == 0 {
		return nil, false, pli
	}
	s.current, s.target, s.frame = layer, "", vp8Candidate{}
	for i, pkt := range frame {
		frame[i] = s.translate(pkt, i == 0, nil)
	}
	return frame, true, false
}

// Offsets are constant within an epoch. A reordered packet uses the same
// mapping as its original transmission, without winding back the high water.
type vp8Counter struct {
	seen, epoch bool
	in, out     int
}

func (c *vp8Counter) value(in, mask int, advance bool) int {
	v := in
	if c.seen {
		if !c.epoch {
			v = c.out + 1
		} else {
			half := (mask + 1) / 2
			v = c.out + ((in - c.in + half) & mask) - half
		}
	}
	if advance || !c.epoch {
		c.seen, c.epoch, c.in, c.out = true, true, in, v
	}
	return v
}

// Offsets of optional descriptor fields. Negative indexes mean absent.
type vp8Fields struct {
	id, base, tk, body int
	wide, key          bool
}

func parseVP8(b []byte) (d vp8Fields, ok bool) {
	d.id, d.base, d.tk, d.body = -1, -1, -1, 1
	if len(b) < 2 {
		return
	}
	if b[0]&0x80 != 0 {
		flags := b[1]
		d.body++
		if flags&0x80 != 0 {
			if d.body >= len(b) {
				return
			}
			d.id = d.body
			d.wide = b[d.body]&0x80 != 0
			d.body++
			if d.wide {
				d.body++
			}
		}
		if flags&0x40 != 0 {
			d.base = d.body
			d.body++
		}
		if flags&0x30 != 0 {
			d.tk = d.body
			d.key = flags&0x10 != 0
			d.body++
		}
	}
	return d, d.body < len(b)
}

func (d vp8Fields) picture(b []byte) (id, mask int) {
	if d.wide {
		return int(binary.BigEndian.Uint16(b[d.id:]) & 0x7fff), 32767
	}
	return int(b[d.id]), 127
}

// Padding consumes real sequence numbers, but carries neither a picture nor
// a reliable capture timestamp. Pion strips the padding bytes on Unmarshal.
func vp8Padding(p *rtp.Packet) bool {
	return len(p.Payload) == 0 && p.Padding && (p.Header.PaddingSize != 0 || p.PaddingSize != 0)
}

func (s *vp8Switch) translate(p *rtp.Packet, cut bool, dst *rtp.Packet) *rtp.Packet {
	d, ok := parseVP8(p.Payload)
	padding := vp8Padding(p)
	if !ok && !padding {
		return nil
	}
	seq := int64(p.SequenceNumber)
	advance := true
	if !s.started {
		s.started, s.ssrc, s.pt = true, p.SSRC, p.PayloadType
		s.floor = seq - 32767 // allow ordinary reordering on the original binding
	} else if cut {
		s.seqOffset = s.lastSeq + 1 - p.SequenceNumber
		// Simulcast RIDs normally share a capture clock. Preserve a plausible
		// forward capture delta, otherwise bridge independent clock origins.
		delta := p.Timestamp + s.tsOffset - s.lastTS
		if s.mediaSeen && (delta == 0 || delta > 90000) {
			s.tsOffset = s.lastTS + s.frameStep - p.Timestamp
		}
		s.picture.epoch, s.tl0.epoch, s.key.epoch = false, false, false
	} else {
		seq = s.latest + int64(int16(p.SequenceNumber-uint16(s.latest)))
		if seq < s.floor {
			return nil
		}
		advance = seq > s.latest
	}
	if cut {
		s.floor = seq
	}
	outputSeq, outputTS := p.SequenceNumber+s.seqOffset, p.Timestamp+s.tsOffset
	if padding && s.mediaSeen {
		// Pion also feeds padding to its RTCP sender report clock. Keep the
		// last video timestamp so a probe cannot move its NTP/RTP anchor.
		outputTS = s.lastTS
	}
	if advance {
		if !padding {
			if step := outputTS - s.lastTS; s.mediaSeen && !cut && seq == s.latest+1 && step > 0 && step <= 90000 {
				s.frameStep = step
			}
			s.mediaSeen, s.lastTS = true, outputTS
		}
		s.latest, s.lastSeq = seq, outputSeq
	}
	b := p.Payload
	id, base, key := 0, 0, 0
	changed := false
	if d.id >= 0 {
		raw, mask := d.picture(b)
		if !s.picture.seen {
			s.widePicture = d.wide
		}
		id = s.picture.value(raw, mask, advance)
		if s.widePicture {
			id &= 32767
		} else {
			id &= 127
		}
		changed = raw != id || d.wide != s.widePicture
	}
	if d.base >= 0 {
		base = s.tl0.value(int(b[d.base]), 255, advance) & 255
		changed = changed || byte(base) != b[d.base]
	}
	if d.key {
		key = s.key.value(int(b[d.tk]&31), 31, advance) & 31
		changed = changed || byte(key) != b[d.tk]&31
	}
	// Each pure probe keeps its sequence slot, but its probing budget belongs
	// to the publishing leg. The subscription only needs the padding count byte.
	compact := padding && (p.Header.PaddingSize != 1 || p.PaddingSize != 1)
	if !compact && !changed && s.seqOffset == 0 && outputTS == p.Timestamp && s.ssrc == p.SSRC && s.pt == p.PayloadType {
		return p
	}
	q := dst
	if q == nil {
		q = new(rtp.Packet) // The target frame retains every packet until the batch is written.
	}
	*q = *p
	if compact {
		q.Header.PaddingSize, q.PaddingSize = 1, 1
	}
	q.SequenceNumber, q.Timestamp, q.SSRC, q.PayloadType = outputSeq, outputTS, s.ssrc, s.pt
	if changed {
		delta := 0
		if d.id >= 0 && d.wide != s.widePicture {
			if s.widePicture {
				delta = 1
			} else {
				delta = -1
			}
		}
		size := len(b) + delta
		if dst != nil && size <= receiveMTU+1 {
			// Current packets are written one at a time. Pion copies the payload
			// into its NACK cache before WriteRTP returns. Allow a wider PictureID.
			if s.rewriteBuf == nil {
				s.rewriteBuf = make([]byte, receiveMTU+1)
			}
			q.Payload = s.rewriteBuf[:size]
		} else {
			// All packets in the target keyframe must coexist until it is written.
			q.Payload = make([]byte, size)
		}
		if d.id >= 0 {
			copy(q.Payload[:d.id], b[:d.id])
			n := 1
			if d.wide {
				n++
			}
			copy(q.Payload[d.id+n+delta:], b[d.id+n:])
			if s.widePicture {
				binary.BigEndian.PutUint16(q.Payload[d.id:], uint16(id)|0x8000)
			} else {
				q.Payload[d.id] = byte(id)
			}
		} else {
			copy(q.Payload, b)
		}
		if d.base >= 0 {
			q.Payload[d.base+delta] = byte(base)
		}
		if d.key {
			q.Payload[d.tk+delta] = b[d.tk]&0xe0 | byte(key)
		}
	}
	return q
}

// Hold at most one target picture. Marker-first and middle-packet repairs
// are accepted; no prefix leaves the writer until the entire picture exists.
const vp8MaxPackets = 1024
const vp8MaxBytes = 1 << 20

type vp8Candidate struct {
	seen, rejected, start, end bool
	timestamp, ssrc            uint32
	first, last                uint16
	bytes                      int
	parts                      map[uint16]*rtp.Packet
	// Probe timestamps may be unrelated to any picture. Index the recent
	// sequence slots separately until the real keyframe boundaries are known.
	padding map[uint16]*rtp.Packet
}

func (f *vp8Candidate) reject() { f.rejected = true; f.parts = nil }
func (f *vp8Candidate) paddingAt(seq uint16) *rtp.Packet {
	if p := f.padding[seq%vp8MaxPackets]; p != nil && p.SequenceNumber == seq && p.SSRC == f.ssrc {
		return p
	}
	return nil
}

func (f *vp8Candidate) add(p *rtp.Packet) ([]*rtp.Packet, bool) {
	repair := false
	if vp8Padding(p) {
		if f.seen && p.SSRC != f.ssrc {
			return nil, false
		}
		if f.start && !f.rejected && uint16(p.SequenceNumber-f.first) >= vp8MaxPackets {
			return nil, false
		}
		if f.padding == nil {
			f.padding = make(map[uint16]*rtp.Packet)
		}
		f.padding[p.SequenceNumber%vp8MaxPackets] = p
		if f.rejected || !f.start || !f.end {
			return nil, false
		}
		return f.complete(false)
	}
	if !f.seen || f.timestamp != p.Timestamp {
		if f.seen && int32(p.Timestamp-f.timestamp) <= 0 {
			return nil, false
		}
		repair = f.start && !f.rejected
		// Discard distant probes so old 16-bit sequence slots cannot
		// survive a full wrap and fill a future frame's missing media.
		for slot, probe := range f.padding {
			delta := int(int16(probe.SequenceNumber - p.SequenceNumber))
			if probe.SSRC != p.SSRC || delta <= -vp8MaxPackets || delta >= vp8MaxPackets {
				delete(f.padding, slot)
			}
		}
		*f = vp8Candidate{seen: true, timestamp: p.Timestamp, ssrc: p.SSRC, padding: f.padding}
	}
	if f.rejected {
		return nil, false
	}
	d, ok := parseVP8(p.Payload)
	if !ok || p.SSRC != f.ssrc {
		f.reject()
		return nil, true
	}
	if _, dup := f.parts[p.SequenceNumber]; dup {
		return nil, false
	}
	if p.Payload[0]&0x1f == 0x10 {
		if p.Payload[d.body]&1 != 0 {
			f.reject()
			return nil, repair
		}
		if f.start {
			f.reject()
			return nil, true
		}
		f.start, f.first = true, p.SequenceNumber
	}
	if p.Marker {
		if f.end {
			f.reject()
			return nil, true
		}
		f.end, f.last = true, p.SequenceNumber
	}
	if len(f.parts) >= vp8MaxPackets || len(p.Payload) > vp8MaxBytes-f.bytes {
		f.reject()
		return nil, true
	}
	f.bytes += len(p.Payload)
	if f.parts == nil {
		f.parts = make(map[uint16]*rtp.Packet)
	}
	f.parts[p.SequenceNumber] = p
	if !f.start || !f.end {
		return nil, repair
	}
	return f.complete(repair || p.Marker)
}

func (f *vp8Candidate) complete(repair bool) ([]*rtp.Packet, bool) {
	count := int(uint16(f.last-f.first)) + 1
	if count > vp8MaxPackets || len(f.parts) > count {
		f.reject()
		return nil, true
	}
	if len(f.parts)+len(f.padding) < count {
		return nil, repair
	}
	if len(f.padding) > 0 {
		for i := range count {
			seq := f.first + uint16(i)
			if f.parts[seq] == nil && f.paddingAt(seq) == nil {
				return nil, repair
			}
		}
	}
	frame := make([]*rtp.Packet, count)
	var header [10]byte
	used, total := 0, 0
	pictureID, tl0 := -1, -1
	for i := range frame {
		seq := f.first + uint16(i)
		pkt := f.parts[seq]
		if pkt == nil {
			if frame[i] = f.paddingAt(seq); frame[i] == nil {
				f.reject()
				return nil, true
			}
			continue
		}
		frame[i] = pkt
		desc, _ := parseVP8(pkt.Payload)
		if desc.id >= 0 {
			id, _ := desc.picture(pkt.Payload)
			if pictureID >= 0 && pictureID != id {
				f.reject()
				return nil, true
			}
			pictureID = id
		}
		if desc.base >= 0 {
			base := int(pkt.Payload[desc.base])
			if tl0 >= 0 && tl0 != base {
				f.reject()
				return nil, true
			}
			tl0 = base
		}
		data := pkt.Payload[desc.body:]
		used += copy(header[used:], data)
		total += len(data)
	}
	// VP8 uncompressed keyframe header (RFC 6386 section 9.1). Validate the
	// sync code, dimensions, and advertised first compressed partition length.
	partition := int(header[0])>>5 | int(header[1])<<3 | int(header[2])<<11
	if used != 10 || header[3] != 0x9d || header[4] != 1 || header[5] != 0x2a || binary.LittleEndian.Uint16(header[6:])&0x3fff == 0 || binary.LittleEndian.Uint16(header[8:])&0x3fff == 0 || partition == 0 || total <= 10+partition {
		f.reject()
		return nil, true
	}
	// A probe beyond the marker can arrive before it. Forward its sequence
	// slot after the keyframe, without using it to satisfy an in-frame gap.
	if len(f.padding) > 0 {
		for i := count; i < vp8MaxPackets; i++ {
			if probe := f.paddingAt(f.first + uint16(i)); probe != nil {
				frame = append(frame, probe)
			}
		}
	}
	return frame, false
}
