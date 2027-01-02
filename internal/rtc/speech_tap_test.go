package rtc

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4/pkg/media/oggreader"
)

// speaker feeds a tap with 20 ms packets on a clock of its own.
type speaker struct {
	c   *speechCapture
	tap *speechTap
	now time.Time
	seq uint16
	ts  uint32
}

// newSpeaker holds deliveries back, so that the queue shows the segments.
func newSpeaker(level uint8) *speaker {
	c := newSpeechCapture(nil, "", "")
	c.active = speechSenders
	// Near the end, both counters of RTP start over within the test.
	return &speaker{c: c, tap: c.addTap(&speechSession{id: "room"}, "ann", level), now: time.Unix(1800000000, 0), seq: 65500, ts: 1<<32 - 48000}
}

func (s *speaker) packet(level uint8) *rtp.Packet {
	p := &rtp.Packet{Version: 2, SequenceNumber: s.seq, Timestamp: s.ts, Payload: bytes.Repeat([]byte{byte(s.seq)}, 80)}
	p.Payload[0] = 31 << 3 // one frame of 20 ms
	if s.tap.level != 0 {
		if err := p.SetExtension(s.tap.level, []byte{level}); err != nil {
			panic(err)
		}
	}
	return p
}

func (s *speaker) pass(d time.Duration) {
	s.now = s.now.Add(d)
	s.ts += uint32(d * opusRate / time.Second)
}

func (s *speaker) send(d time.Duration, level uint8) {
	for range d / (20 * time.Millisecond) {
		s.pass(20 * time.Millisecond)
		s.tap.push(s.packet(level), s.now)
		s.seq++
	}
}

func (s *speaker) talk(d time.Duration)  { s.send(d, 20) }
func (s *speaker) quiet(d time.Duration) { s.send(d, 90) }
func (s *speaker) lose(d time.Duration) {
	s.pass(d)
	s.seq += uint16(d / (20 * time.Millisecond))
}

func (s *speaker) segments() []time.Duration {
	s.tap.close(true)
	var out []time.Duration
	for _, d := range s.c.queue {
		_, length := oggOpus(d.segment.packets())
		out = append(out, time.Duration(length)*time.Second/opusRate)
	}
	return out
}

func TestSpeechSegments(t *testing.T) {
	const ms, s = time.Millisecond, time.Second
	for _, tc := range []struct {
		name  string
		level uint8
		say   func(*speaker)
		want  []time.Duration
	}{
		{"short pauses stay, a real one cuts", 1, func(p *speaker) {
			p.quiet(2 * s)
			p.talk(2 * s)
			p.quiet(800 * ms)
			p.talk(1 * s)
			p.quiet(3 * s)
			p.talk(1 * s)
			p.quiet(2 * s)
		}, []time.Duration{preRollTime + 3800*ms + 400*ms, preRollTime + 1*s + 400*ms}},
		{"the limit loses nothing", 1, func(p *speaker) { p.talk(150 * s) }, []time.Duration{60 * s, 60 * s, 30 * s}},
		{"a shorter pause is enough near the limit", 1, func(p *speaker) {
			p.talk(50 * s)
			p.quiet(500 * ms)
			p.talk(20 * s)
		}, []time.Duration{50400 * ms, 20*s + 100*ms}},
		{"lost packets leave no hole", 1, func(p *speaker) {
			p.talk(1 * s)
			p.lose(300 * ms)
			p.talk(1 * s)
		}, []time.Duration{2300 * ms}},
		{"a long outage cuts", 1, func(p *speaker) {
			p.talk(1 * s)
			p.lose(5 * s)
			p.talk(1 * s)
		}, []time.Duration{1 * s, 1 * s}},
		{"clicks and silence are dropped", 1, func(p *speaker) {
			p.talk(40 * ms)
			p.quiet(5 * s)
			p.talk(100 * ms)
			p.quiet(5 * s)
		}, nil},
		{"a quieter end belongs to it", 1, func(p *speaker) {
			p.talk(1 * s)
			p.send(1*s, 52)
			p.quiet(2 * s)
			p.send(5*s, 52)
		}, []time.Duration{2400 * ms}},
		{"DTX with levels", 1, func(p *speaker) {
			p.talk(1 * s)
			for range 10 {
				p.pass(380 * ms)
				p.quiet(20 * ms)
			}
			p.talk(1 * s)
		}, []time.Duration{1400 * ms, 1 * s}},
		{"DTX without levels", 0, func(p *speaker) {
			p.talk(1 * s)
			for range 10 {
				p.pass(380 * ms)
				p.talk(20 * ms)
			}
			p.talk(1 * s)
		}, []time.Duration{1400 * ms, 1*s + 20*ms}},
		{"no levels, cut by time", 0, func(p *speaker) {
			p.talk(70 * s)
			p.pass(2 * s)
			p.talk(1 * s)
		}, []time.Duration{60 * s, 10 * s, 1 * s}},
		{"digital silence without levels", 0, func(p *speaker) {
			p.talk(1 * s)
			for range 150 { // what a muted browser sends
				p.pass(20 * ms)
				silence := p.packet(0)
				silence.Payload = []byte{0xf8, 0xff, 0xfe}
				p.tap.push(silence, p.now)
				p.seq++
			}
		}, []time.Duration{1400 * ms}},
		{"the clock starts over", 1, func(p *speaker) {
			p.talk(1 * s)
			p.ts -= 1 << 30
			p.talk(1 * s)
		}, []time.Duration{1 * s, 1 * s}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newSpeaker(tc.level)
			tc.say(p)
			got := p.segments()
			if len(got) != len(tc.want) {
				t.Fatalf("segments %v, want %v", got, tc.want)
			}
			for i, want := range tc.want {
				// Where speech starts and a clock restarts is known to a few packets.
				if diff := got[i] - want; diff < -60*ms || diff > 60*ms || got[i] > 60*s {
					t.Errorf("segments %v, want %v", got, tc.want)
				}
			}
		})
	}
}

const preRollTime = preRoll * time.Second / opusRate

func TestSpeechEndsWithoutPackets(t *testing.T) {
	p := newSpeaker(1)
	p.talk(time.Second)
	p.tap.expire(p.now.Add(time.Second))
	if len(p.c.queue) != 0 {
		t.Fatal("cut before the pause was over")
	}
	p.tap.expire(p.now.Add(2 * time.Second))
	if len(p.c.queue) != 1 {
		t.Fatal("a microphone that fell silent kept its segment")
	}
	// The first packet came 20 ms after the epoch and ends then.
	if start := p.c.queue[0].segment.start; !start.Equal(time.Unix(1800000000, 0)) {
		t.Fatalf("start %v", start)
	}
}

func TestSpeechFile(t *testing.T) {
	p := newSpeaker(1)
	p.talk(time.Second)
	late := p.packet(20)
	p.pass(20 * time.Millisecond)
	p.seq++
	p.talk(20 * time.Millisecond)
	late.Timestamp += 960
	p.tap.push(late, p.now) // out of order
	p.tap.push(late, p.now) // and repeated
	p.lose(100 * time.Millisecond)
	p.talk(3 * time.Second)
	p.tap.close(true)
	file, length := oggOpus(p.c.queue[0].segment.packets())
	const want = (1000 + 20 + 20 + 100 + 3000) * millisecond
	if length != want {
		t.Fatalf("length %d, want %d", length, want)
	}
	// The reader verifies the checksum of each page.
	r, head, err := oggreader.NewWith(bytes.NewReader(file))
	if err != nil || head.Channels != 1 || head.PreSkip != 0 || head.SampleRate != opusRate {
		t.Fatalf("header %+v, %v", head, err)
	}
	var position uint64
	for pages := 0; ; pages++ {
		_, page, err := r.ParseNextPage()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if page.GranulePosition < position || page.GranulePosition > position+opusRate+960 {
			t.Fatalf("position %d after %d", page.GranulePosition, position)
		}
		position = page.GranulePosition
	}
	if position != want {
		t.Fatalf("the file ends at %d, want %d", position, want)
	}
	if file[len(file)-1] != byte(p.seq-1) {
		t.Fatal("the last packet is missing")
	}
}

func TestOpusSamples(t *testing.T) {
	for want, packet := range map[int64][]byte{
		960:  {31 << 3},
		2880: {3 << 3},
		1920: {31<<3 | 1, 0},
		5760: {3<<3 | 3, 2},
		120:  {16 << 3},
		480:  {12 << 3},
		0:    {3<<3 | 3, 3}, // 180 ms
	} {
		if got := opusSamples(packet); got != want {
			t.Errorf("%v: %d samples, want %d", packet, got, want)
		}
	}
	if opusSamples(nil) != 0 || opusSamples([]byte{3}) != 0 {
		t.Error("accepted an invalid packet")
	}
}

// The oldest speech gives way, and never more is held than allowed.
func TestSpeechMemoryIsBounded(t *testing.T) {
	p := newSpeaker(1)
	p.c.roomLimit = 20 * speechChunk
	for range 40 {
		p.talk(2 * time.Second)
		p.quiet(2 * time.Second)
		if held := p.tap.session.bytes; held > p.c.roomLimit || held != p.c.bytes {
			t.Fatalf("holds %d bytes, %d on the node, limit %d", held, p.c.bytes, p.c.roomLimit)
		}
	}
	if n := len(p.c.queue); n < 5 || n >= 40 {
		t.Fatalf("%d segments held", n)
	}
	if last := p.c.queue[len(p.c.queue)-1].segment.start; p.now.Sub(last) > 5*time.Second {
		t.Fatal("the newest segment was dropped")
	}
	if p.c.lost["room"] != 40-len(p.c.queue) {
		t.Fatalf("lost %d, kept %d of 40", p.c.lost["room"], len(p.c.queue))
	}
	p.tap.close(false)
	p.c.drop(p.tap.session)
	if p.c.bytes != 0 || p.tap.session.bytes != 0 || p.tap.session.left != 0 {
		t.Fatalf("%d bytes and %d segments left", p.c.bytes, p.tap.session.left)
	}
}
