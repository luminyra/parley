package rtc

import (
	"encoding/binary"
	"math"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pion/rtp"
)

// Lengths of speech are in samples of the RTP clock.
const (
	millisecond = opusRate / 1000

	maxSpeech   = 60 * opusRate          // one piece of speech
	speechPause = 1200 * millisecond     // ends it
	longSpeech  = 45 * opusRate          // from here on, a shorter pause does,
	shortPause  = 400 * millisecond      // rather than the limit in mid-word
	speechOnset = 60 * millisecond       // starts it, which a click does not
	preRoll     = 300 * millisecond      // kept from before the onset
	postRoll    = 400 * millisecond      // kept after the last sound
	leastSpeech = 200 * millisecond      // less than this is not worth sending
	maxReorder  = 1000 * millisecond     // further back, the clock has started over
	stallMargin = 300 * time.Millisecond // for packets that are only late

	// Loudness in -dBov, from 0 to 127 for silence. What is said stays said down
	// to a lower level than it takes to start.
	levelStart = 48
	levelHold  = 55

	// Packets are kept in chunks, which hold no copy of what was there before and
	// make the use of memory easy to count.
	speechChunk     = 8 << 10
	maxSpeechChunks = 112 // leaves room for the framing within 1 MiB
	recordHeader    = 8
)

// speechSegment is what one person said between two pauses.
type speechSegment struct {
	id, identity string
	start        time.Time
	from, to     int64 // on the clock of the tap
	chunks       [][]byte
	heard        int64 // samples with speech
	voiced       int64 // end of the last one
}

// packets lists what the segment holds, in the order of arrival.
func (s *speechSegment) packets() []opusPacket {
	var out []opusPacket
	for _, c := range s.chunks {
		for len(c) > 0 {
			at := s.from + int64(binary.LittleEndian.Uint32(c))
			samples := int64(binary.LittleEndian.Uint16(c[4:]))
			end := recordHeader + int(binary.LittleEndian.Uint16(c[6:]))
			if at+samples <= s.to {
				out = append(out, opusPacket{at, samples, c[recordHeader:end]})
			}
			c = c[end:]
		}
	}
	return out
}

// speechTap cuts the packets of one microphone into segments as they pass. The
// reader of the publication calls push, so nothing here waits: the lock is only
// shared with whoever ends the recording.
type speechTap struct {
	capture  *speechCapture
	session  *speechSession
	identity string
	level    uint8 // ID of the audio level extension, 0 without one

	mu      sync.Mutex
	closed  bool
	started bool
	arrived time.Time // the newest packet
	seq     uint16    // its number, and its time without wrapping around
	at, end int64
	cut     int64 // end of the last segment
	run     int64 // samples of speech in a row while nothing is recorded
	recent  [32]opusPacket
	next    int
	seg     *speechSegment
}

func (t *speechTap) push(p *rtp.Packet, now time.Time) {
	samples := opusSamples(p.Payload)
	if samples == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	t.arrived = now
	at, gap, silent := int64(p.Timestamp), int64(0), false
	if t.started {
		step := int64(int32(p.Timestamp - uint32(t.at)))
		at = t.at + step
		if step <= 0 && step > -maxReorder {
			// Late or repeated. It cannot change what was heard since.
			if step != 0 && t.seg != nil && at >= t.seg.from {
				t.keep(at, samples, p.Payload)
			}
			return
		}
		if step <= 0 {
			t.finish()
			at, t.cut = int64(p.Timestamp), math.MinInt64
			clear(t.recent[:])
		} else {
			// Without lost packets to explain it, the encoder was silent.
			gap = at - t.end
			silent = gap > int64(p.SequenceNumber-t.seq-1)*samples
		}
	} else {
		t.cut = math.MinInt64
	}
	end := at + samples
	// Up to 3 bytes hold digital silence or comfort noise, never speech.
	speech := !silent && len(p.Payload) > 3
	quiet := !speech
	if ext := p.GetExtension(t.level); t.level != 0 && len(ext) > 0 {
		level := ext[0] & 0x7f
		speech, quiet = level <= levelStart, level > levelHold
		if t.seg != nil {
			speech = !quiet
		}
	}
	if t.seg != nil && (gap >= speechPause || end-t.seg.from > maxSpeech || len(t.seg.chunks) == maxSpeechChunks) {
		t.finish()
		if speech && gap < speechPause {
			t.run = speechOnset // still speaking
		}
	}
	t.started, t.seq, t.at, t.end = true, p.SequenceNumber, at, end
	slot := &t.recent[t.next]
	t.next = (t.next + 1) % len(t.recent)
	*slot = opusPacket{at, samples, append(slot.payload[:0], p.Payload...)}

	if t.seg == nil {
		if quiet || gap >= speechPause {
			t.run = 0
		}
		if speech {
			t.run += samples
		}
		if t.run >= speechOnset {
			t.begin(now)
		}
		return
	}
	if !t.keep(at, samples, p.Payload) {
		return
	}
	pause := int64(speechPause)
	if end-t.seg.from >= longSpeech {
		pause = shortPause
	}
	if speech {
		t.seg.heard += samples
		t.seg.voiced = end
	} else if end-t.seg.voiced >= pause {
		t.finish()
	}
}

// begin starts a segment with what came just before the newest packet.
func (t *speechTap) begin(now time.Time) {
	s := &speechSegment{id: uuid.NewString(), identity: t.identity, heard: t.run, voiced: t.end}
	t.seg, t.run = s, 0
	first := max(t.cut, t.at-preRoll)
	for i := range t.recent {
		p := t.recent[(t.next+i)%len(t.recent)]
		if p.samples == 0 || p.at < first {
			continue
		}
		if len(s.chunks) == 0 {
			s.from = p.at
			s.start = now.Add(-time.Duration(t.end-p.at) * time.Second / opusRate)
		}
		if !t.keep(p.at, p.samples, p.payload) {
			return
		}
	}
}

// keep adds a packet to the segment. Without memory for it, the segment is lost.
func (t *speechTap) keep(at, samples int64, payload []byte) bool {
	s := t.seg
	size := recordHeader + len(payload)
	if last := len(s.chunks) - 1; last < 0 || len(s.chunks[last])+size > speechChunk {
		if len(s.chunks) == maxSpeechChunks {
			return true // only this packet, the next one ends the segment
		}
		if !t.capture.reserve(t.session, speechChunk) {
			t.abandon()
			return false
		}
		s.chunks = append(s.chunks, make([]byte, 0, speechChunk))
	}
	c := &s.chunks[len(s.chunks)-1]
	*c = binary.LittleEndian.AppendUint32(*c, uint32(at-s.from))
	*c = binary.LittleEndian.AppendUint16(*c, uint16(samples))
	*c = binary.LittleEndian.AppendUint16(*c, uint16(len(payload)))
	*c = append(*c, payload...)
	return true
}

// finish hands over the segment, without most of the pause that ended it.
func (t *speechTap) finish() {
	s := t.seg
	if s == nil {
		return
	}
	s.to = min(s.voiced+postRoll, t.end)
	t.cut = s.to
	if s.heard < leastSpeech {
		t.abandon()
		return
	}
	t.seg = nil
	t.capture.enqueue(t.session, s)
}

func (t *speechTap) abandon() {
	t.capture.release(t.session, len(t.seg.chunks)*speechChunk)
	t.seg = nil
}

// expire ends a segment when packets stop coming altogether.
func (t *speechTap) expire(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if now.Sub(t.arrived) >= speechPause*time.Second/opusRate+stallMargin {
		t.finish()
	}
}

// close ends the recording. What was said so far is sent, or discarded.
func (t *speechTap) close(send bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return
	}
	if send {
		t.finish()
	} else if t.seg != nil {
		t.abandon()
	}
	t.closed = true
	clear(t.recent[:])
	t.capture.removeTap(t)
}
