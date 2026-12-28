package rtc

import (
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
	"golang.org/x/net/websocket"
)

//go:embed demo.html
var demo []byte

//go:embed meeting.js
var meetingJS []byte

//go:embed meeting.html
var meetingHTML []byte

//go:embed voice.js
var voice []byte

type peer struct {
	id, sid        string
	ws             *websocket.Conn
	pc             *webrtc.PeerConnection
	out            *webrtc.TrackLocalStaticRTP
	joined         time.Time
	mic, connected bool
	once           sync.Once
	write          sync.Mutex // serialize the SDP answer, policy and terminal signals
	answered       bool       // guarded by write
	audio          continuity // guarded by room.forward
}

// writeTimeout bounds each signalling write on its own.
const writeTimeout = time.Second

func (p *peer) stop(reason string) {
	p.once.Do(func() {
		p.write.Lock()
		if reason != "" {
			_ = p.send(message{Type: "leave", Reason: reason})
		}
		// Close writes a frame too, and may wait behind a pong the client is not
		// reading. Under write, no send can clear this deadline.
		_ = p.ws.SetWriteDeadline(time.Now().Add(writeTimeout))
		_ = p.ws.Close()
		p.write.Unlock()
		_ = p.pc.Close()
	})
}

// send is only called under write; a slow browser cannot stall controls forever.
func (p *peer) send(m message) error {
	_ = p.ws.SetWriteDeadline(time.Now().Add(writeTimeout))
	// Left in place, it would fail the next pong and drop a healthy call.
	defer p.ws.SetWriteDeadline(time.Time{})
	return websocket.JSON.Send(p.ws, m)
}

// Sample policy under the write lock: a concurrent mute is either included in
// the initial answer, or notified after it, never overwritten by stale state.
func (n *Node) notify(p *peer, answer string) error {
	p.write.Lock()
	defer p.write.Unlock()
	if answer == "" && !p.answered {
		return nil
	}
	n.mu.Lock()
	mic := p.mic
	n.mu.Unlock()
	m := message{Type: "permissions", Microphone: &mic}
	if answer != "" {
		m.Type = "answer"
		m.SDP = answer
	}
	e := p.send(m)
	if e == nil {
		p.answered = true
	}
	return e
}

type message struct {
	Type       string `json:"type"`
	Token      string `json:"token,omitempty"`
	SDP        string `json:"sdp,omitempty"`
	Microphone *bool  `json:"microphone,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// A receiving PC keeps its SSRC when its partner reconnects with new RTP
// sequence/timestamp origins. Preserve gaps and reordering within each source.
type continuity struct {
	source         string
	seq, seqOffset uint16
	ts, tsOffset   uint32
	last           time.Time
}

func (c *continuity) translate(source string, p *rtp.Packet, now time.Time) {
	changed := source != c.source
	if changed && c.source != "" {
		c.seqOffset = c.seq + 1 - p.SequenceNumber
		elapsed := now.Sub(c.last)
		ticks := uint32(max(1, elapsed.Microseconds()*48/1000))
		c.tsOffset = c.ts + ticks - p.Timestamp
		p.Marker = true
	}
	c.source = source
	p.SequenceNumber += c.seqOffset
	p.Timestamp += c.tsOffset
	if changed || int16(p.SequenceNumber-c.seq) > 0 {
		c.seq = p.SequenceNumber
		c.ts = p.Timestamp
		c.last = now
	}
}

func (n *Node) Public() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /meeting.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		w.Write(meetingJS)
	})
	mux.HandleFunc("GET /meeting", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(meetingHTML)
	})
	mux.HandleFunc("GET /voice.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		w.Write(voice)
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(demo)
	})
	ws := websocket.Server{Handshake: func(_ *websocket.Config, r *http.Request) error {
		if o := r.Header.Get("Origin"); o != "" && !n.allowsOrigin(o) {
			return errors.New("wrong origin")
		}
		return nil
	}, Handler: n.signal}
	serve := func(path string, ws websocket.Server) {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			select {
			case n.slots <- struct{}{}:
				defer func() { <-n.slots }()
				ws.ServeHTTP(w, r)
			default:
				http.Error(w, "busy", 503)
			}
		})
	}
	serve(SignalPath, ws)
	ws.Handler = n.managedSignal
	serve(ManagedSignalPath, ws)
	return mux
}
func onlyAudio(raw string) bool {
	var s sdp.SessionDescription
	return s.Unmarshal([]byte(raw)) == nil && len(s.MediaDescriptions) == 1 && s.MediaDescriptions[0].MediaName.Media == "audio"
}
func (n *Node) signal(ws *websocket.Conn) {
	ws.MaxPayloadBytes = 64 << 10
	_ = ws.SetDeadline(time.Now().Add(12 * time.Second))
	var offer message
	if websocket.JSON.Receive(ws, &offer) != nil || offer.Type != "offer" || len(offer.Token) != 43 {
		return
	}
	key := sha256.Sum256([]byte(offer.Token))
	n.mu.Lock()
	g, ok := n.tickets[key]
	if !ok || !time.Now().Before(g.expires) {
		n.mu.Unlock()
		return
	}
	n.mu.Unlock()
	if !onlyAudio(offer.SDP) {
		return
	}
	pc, e := n.api.NewPeerConnection(webrtc.Configuration{})
	if e != nil {
		return
	}
	defer pc.Close()
	out, e := webrtc.NewTrackLocalStaticRTP(opus, "remote-audio", "parley")
	if e != nil {
		return
	}
	sender, e := pc.AddTrack(out)
	if e != nil {
		return
	}
	p := &peer{id: g.id, sid: uuid.NewString(), ws: ws, pc: pc, out: out, mic: g.mic}
	// Consume only once and recheck after allocating: a concurrent kick/close may have revoked the ticket.
	n.mu.Lock()
	r := n.rooms[g.room]
	_, ok = n.tickets[key]
	if !ok || r == nil || !time.Now().Before(g.expires) {
		n.mu.Unlock()
		return
	}
	delete(n.tickets, key)
	delete(r.tickets, g.id)
	old := r.peers[g.id]
	if old == nil && len(r.peers) >= r.capacity {
		n.mu.Unlock()
		return
	}
	r.peers[g.id] = p
	n.mu.Unlock()
	if old != nil {
		old.stop("replaced")
	}
	defer func() {
		n.mu.Lock()
		if r.peers[g.id] == p {
			delete(r.peers, g.id)
		}
		n.mu.Unlock()
		p.stop("")
	}()
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateConnected:
			n.mu.Lock()
			p.connected = true
			if p.joined.IsZero() {
				p.joined = time.Now().UTC()
			}
			n.mu.Unlock()
		case webrtc.PeerConnectionStateFailed:
			go p.stop("")
		}
	})
	pc.OnTrack(func(in *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			pkt, _, err := in.ReadRTP()
			if err != nil {
				return
			}
			r.forward.Lock()
			n.mu.Lock()
			var dst *peer
			if n.rooms[g.room] == r && r.peers[g.id] == p && p.mic {
				for id, other := range r.peers {
					if id != g.id && other.connected {
						dst = other
						break
					}
				}
			}
			n.mu.Unlock()
			if dst != nil { // Incoming RTP extensions do not belong to the downstream negotiation.
				pkt.Header.Extension = false
				pkt.Header.Extensions = nil
				dst.audio.translate(p.sid, pkt, time.Now())
				_ = dst.out.WriteRTP(pkt)
			}
			r.forward.Unlock()
		}
	})
	go func() {
		buf := make([]byte, 1500)
		for {
			if _, _, err := sender.Read(buf); err != nil {
				return
			}
		}
	}()
	if pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer.SDP}) != nil {
		return
	}
	answer, e := pc.CreateAnswer(nil)
	if e != nil {
		return
	}
	done := webrtc.GatheringCompletePromise(pc)
	if pc.SetLocalDescription(answer) != nil {
		return
	}
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		return
	}
	if n.notify(p, pc.LocalDescription().SDP) != nil {
		return
	}
	_ = ws.SetReadDeadline(time.Time{})
	timer := time.AfterFunc(15*time.Second, func() {
		n.mu.Lock()
		connected := p.connected
		n.mu.Unlock()
		if !connected {
			p.stop("")
		}
	})
	defer timer.Stop()
	var end json.RawMessage
	_ = websocket.JSON.Receive(ws, &end) // next frame or a closed signalling socket leaves the call
}
