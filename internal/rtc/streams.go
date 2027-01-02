package rtc

import (
	"io"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/pion/transport/v5/packetio"
	"github.com/pion/webrtc/v4"
)

// Pion opens a stream for every SSRC a peer sends RTP from or addresses RTCP to,
// and keeps it until the connection closes. A connection carries one source, so
// a publisher needs at most two encodings, each with RTX and FEC, and SSRC 0 that
// Chrome probes with. Every RTP stream comes with an RTCP stream.
const (
	maxRTPStreams  = 10
	maxRTCPStreams = 16

	// Unread packets a stream may hold. The node reads media at once, so this
	// only has to cover a stall. Subscriptions have no use for incoming RTP.
	mediaBuffer  = 256 << 10
	unusedBuffer = 8 << 10
	rtcpBuffer   = 32 << 10
)

// streamLimit counts the streams of one connection and filters its packets.
type streamLimit struct {
	mediaBuffer int
	levels      bool        // negotiate the audio levels of a microphone
	exceeded    func()      // called once, on its own goroutine, and closes the connection
	closed      func() bool // whether it did
	rtp, rtcp   atomic.Int32
	closing     atomic.Bool
	filter      packetFilter
}

func (l *streamLimit) buffer(kind packetio.BufferPacketType, _ uint32) io.ReadWriteCloser {
	count, most, size := &l.rtp, int32(maxRTPStreams), l.mediaBuffer
	if kind == packetio.RTCPBufferPacket {
		count, most, size = &l.rtcp, maxRTCPStreams, rtcpBuffer
	}
	if count.Add(1) > most {
		size = 1 // Too small for any packet. Pion drops what does not fit.
		if !l.closing.Swap(true) {
			go l.exceeded()
		}
		// Hold back the session's reader meanwhile: what a peer sends now would
		// only open more streams. Pion discards new ones once Close has begun, but
		// may wait for itself if Close meets one that it is still registering.
		for !l.closed() {
			time.Sleep(time.Millisecond)
		}
	}
	b := packetio.NewBuffer()
	b.SetLimitSize(size)
	return streamBuffer{b}
}

// streamBuffer is a packetio.Buffer without packet attributes, as Pion expects.
type streamBuffer struct{ *packetio.Buffer }

func (b streamBuffer) Read(p []byte) (int, error) {
	n, _, err := b.Buffer.Read(p, nil)
	return n, err
}

func (b streamBuffer) Write(p []byte) (int, error) { return b.Buffer.Write(p, nil) }

// newPeerConnection creates a connection with a bounded number of streams. A peer
// that exceeds it loses the connection: stop has to close it, with what belongs to it.
func (n *Node) newPeerConnection(receivesMedia bool, stop func()) (*webrtc.PeerConnection, error) {
	return n.connect(newStreamLimit(receivesMedia, stop))
}

func newStreamLimit(receivesMedia bool, stop func()) *streamLimit {
	l := &streamLimit{mediaBuffer: unusedBuffer, exceeded: func() {
		slog.Warn("closing a media connection with too many streams")
		stop()
	}}
	if receivesMedia {
		l.mediaBuffer = mediaBuffer
	}
	return l
}

func (n *Node) connect(l *streamLimit) (pc *webrtc.PeerConnection, err error) {
	l.closed = func() bool { return pc.SignalingState() == webrtc.SignalingStateClosed }
	settings := n.settings
	settings.BufferFactory = l.buffer
	if err := l.filter.configure(&settings, n.mux); err != nil {
		return nil, err
	}
	engine, interceptors := n.media, n.interceptors
	if l.levels {
		engine, interceptors = n.speech.media, n.speech.interceptors
	}
	api := webrtc.NewAPI(webrtc.WithSettingEngine(settings), webrtc.WithMediaEngine(engine), webrtc.WithInterceptorRegistry(interceptors))
	pc, err = api.NewPeerConnection(webrtc.Configuration{})
	return pc, err
}
