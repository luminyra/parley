package rtc

import (
	"encoding/binary"
	"math/rand/v2"
	"slices"
)

// opusRate is the clock of Opus in RTP and of positions in Ogg, whatever the
// encoder's input rate was.
const opusRate = 48000

// opusFrame is the length of one frame in a packet with this first byte
// (RFC 6716, section 3.1).
func opusFrame(toc byte) int64 {
	config := toc >> 3
	switch {
	case config < 12:
		return [4]int64{480, 960, 1920, 2880}[config&3]
	case config < 16:
		return 480 << (config & 1)
	}
	return 120 << (config & 3)
}

// opusSamples is the length of a packet, or zero if it is not a valid one.
func opusSamples(packet []byte) int64 {
	if len(packet) == 0 {
		return 0
	}
	frames := int64(2)
	switch packet[0] & 3 {
	case 0:
		frames = 1
	case 3:
		if len(packet) < 2 {
			return 0
		}
		frames = int64(packet[1] & 0x3f)
	}
	if n := frames * opusFrame(packet[0]); n <= 5760 {
		return n
	}
	return 0
}

var oggChecksums = func() (table [256]uint32) {
	for i := range table {
		r := uint32(i) << 24
		for range 8 {
			if r&(1<<31) != 0 {
				r = r<<1 ^ 0x04c11db7
			} else {
				r <<= 1
			}
		}
		table[i] = r
	}
	return table
}()

// oggWriter builds an Ogg stream in memory (RFC 3533).
type oggWriter struct {
	out           []byte
	serial, page  uint32
	lacing, queue []byte // of the page being filled
	position      int64  // samples up to the end of the queued packets
	since         int64  // position at the start of the page
}

func (w *oggWriter) add(packet []byte, samples int64) {
	if len(w.lacing)+len(packet)/255+1 > 255 || w.position-w.since >= opusRate {
		w.flush(0)
	}
	for range len(packet) / 255 {
		w.lacing = append(w.lacing, 255)
	}
	w.lacing = append(w.lacing, byte(len(packet)%255))
	w.queue = append(w.queue, packet...)
	w.position += samples
}

func (w *oggWriter) flush(flags byte) {
	start := len(w.out)
	w.out = append(w.out, "OggS\x00"...)
	w.out = append(w.out, flags)
	w.out = binary.LittleEndian.AppendUint64(w.out, uint64(w.position))
	w.out = binary.LittleEndian.AppendUint32(w.out, w.serial)
	w.out = binary.LittleEndian.AppendUint32(w.out, w.page)
	w.out = append(w.out, 0, 0, 0, 0, byte(len(w.lacing)))
	w.out = append(w.out, w.lacing...)
	w.out = append(w.out, w.queue...)
	var sum uint32
	for _, b := range w.out[start:] {
		sum = sum<<8 ^ oggChecksums[byte(sum>>24)^b]
	}
	binary.LittleEndian.PutUint32(w.out[start+22:], sum)
	w.page++
	w.lacing, w.queue, w.since = w.lacing[:0], w.queue[:0], w.position
}

type opusPacket struct {
	at, samples int64
	payload     []byte
}

// oggOpus puts packets into a file of its own (RFC 7845) and returns its length
// in samples. Where packets are missing, lost or not sent during silence, it
// writes empty frames, which tell the decoder to conceal them. The file is then
// exactly as long as what was said, for players that ignore positions as well.
func oggOpus(packets []opusPacket) (file []byte, length int64) {
	slices.SortStableFunc(packets, func(a, b opusPacket) int { return int(a.at - b.at) })
	size, channels := 128, byte(1)
	for _, p := range packets {
		size += len(p.payload) + len(p.payload)/255 + 2
		if p.payload[0]&4 != 0 {
			channels = 2
		}
	}
	w := oggWriter{out: make([]byte, 0, size+size/50), serial: rand.Uint32()}
	head := append([]byte("OpusHead\x01"), channels, 0, 0) // nothing to skip at the start
	head = binary.LittleEndian.AppendUint32(head, opusRate)
	w.add(append(head, 0, 0, 0), 0)
	w.flush(2)
	w.add([]byte("OpusTags\x06\x00\x00\x00parley\x00\x00\x00\x00"), 0)
	w.flush(0)
	var toc byte
	for i, p := range packets {
		at := p.at - packets[0].at
		if i > 0 && at+p.samples/2 <= w.position || w.position+p.samples > maxSpeech {
			continue // a duplicate, or one that overlaps too much
		}
		if i > 0 {
			// Measured from the start, a remainder shorter than a frame does
			// not add up.
			for frame := opusFrame(toc); at-w.position >= frame; {
				w.add([]byte{toc &^ 3}, frame)
			}
		}
		toc = p.payload[0]
		w.add(p.payload, p.samples)
	}
	w.flush(4)
	return w.out, w.position
}
