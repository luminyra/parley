// Package rtc is a two-party Opus forwarder. No media or bearer credential is persisted.
package rtc

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/pion/webrtc/v4"
)

const SignalPath = "/rtc/v1"
const Protocol = "parley-rtc.v1"
const ttl = 90 * time.Second

var opus = webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2, SDPFmtpLine: "minptime=10;useinbandfec=1"}

type grant struct {
	room, id string
	expires  time.Time
	mic      bool
}
type room struct {
	forward  sync.Mutex       // control acknowledgements drain writes for this room only
	peers    map[string]*peer // includes negotiating peers
	tickets  map[string][32]byte
	capacity int
}
type Node struct {
	mu          sync.Mutex
	rooms       map[string]*room
	tickets     map[[32]byte]grant
	api         *webrtc.API
	url, origin string
	controlHash [32]byte
	slots       chan struct{}
}

func New(publicURL, key string) (*Node, error) {
	u, e := url.Parse(publicURL)
	if e != nil || u.Host == "" || u.User != nil || u.Path != SignalPath || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "ws" && u.Scheme != "wss") || len(key) < 32 {
		return nil, errors.New("invalid public RTC signal URL or control key")
	}
	scheme := "http"
	if u.Scheme == "wss" {
		scheme = "https"
	}
	m := &webrtc.MediaEngine{}
	if e = m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: opus, PayloadType: 111}, webrtc.RTPCodecTypeAudio); e != nil {
		return nil, e
	}
	var settings webrtc.SettingEngine
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetICETimeouts(5*time.Second, 10*time.Second, 2*time.Second)
	return &Node{rooms: map[string]*room{}, tickets: map[[32]byte]grant{}, api: webrtc.NewAPI(webrtc.WithSettingEngine(settings), webrtc.WithMediaEngine(m)), url: publicURL, origin: scheme + "://" + u.Host, controlHash: sha256.Sum256([]byte("Bearer " + key)), slots: make(chan struct{}, 128)}, nil
}
func (n *Node) issue(j media.Join) (media.Ticket, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	r := n.rooms[j.SessionID]
	if r == nil {
		r = &room{peers: map[string]*peer{}, tickets: map[string][32]byte{}, capacity: j.Capacity}
		n.rooms[j.SessionID] = r
	}
	if r.capacity != j.Capacity {
		return media.Ticket{}, false
	}
	if old, ok := r.tickets[j.Identity]; ok {
		delete(n.tickets, old)
	}
	b := make([]byte, 32)
	rand.Read(b)
	tok := base64.RawURLEncoding.EncodeToString(b)
	h := sha256.Sum256([]byte(tok))
	r.tickets[j.Identity] = h
	n.tickets[h] = grant{j.SessionID, j.Identity, time.Now().Add(ttl), j.Microphone}
	return media.Ticket{URL: n.url, Token: tok, Role: j.Role, Protocol: Protocol}, true
}
func (n *Node) command(cmd string, t native.Target) media.Snapshot {
	n.mu.Lock()
	r := n.rooms[t.SessionID]
	if r == nil {
		n.mu.Unlock()
		return media.Snapshot{}
	}
	out := media.Snapshot{Exists: true}
	var closing []*peer
	var updated *peer
	reason := "removed"
	switch cmd {
	case "snapshot":
		for _, p := range r.peers {
			if p.connected {
				out.Connections = append(out.Connections, media.Connection{ID: p.sid, Identity: p.id, JoinedAt: p.joined, Access: media.GuestProfile(!p.mic)})
			}
		}
	case "close":
		reason = "ended"
		for _, p := range r.peers {
			closing = append(closing, p)
		}
		for _, h := range r.tickets {
			delete(n.tickets, h)
		}
		delete(n.rooms, t.SessionID)
	case "remove", "mute":
		if h, ok := r.tickets[t.Identity]; ok {
			delete(n.tickets, h)
			delete(r.tickets, t.Identity)
		}
		if p := r.peers[t.Identity]; p != nil {
			if cmd == "remove" {
				delete(r.peers, t.Identity)
				closing = append(closing, p)
			} else {
				p.mic = !t.Muted
				updated = p
			}
		}
	}
	n.mu.Unlock()
	if cmd != "snapshot" { // Drain any packet that already passed the permission check.
		r.forward.Lock()
		r.forward.Unlock()
	}
	for _, p := range closing {
		p.stop(reason)
	}
	if updated != nil {
		if err := n.notify(updated, ""); err != nil {
			updated.stop("")
		}
	}
	return out
}
func (n *Node) Admin() http.Handler {
	mux := http.NewServeMux()
	for _, cmd := range []string{"issue", "snapshot", "mute", "remove", "close"} {
		mux.HandleFunc("POST /v1/"+cmd, func(w http.ResponseWriter, r *http.Request) {
			got := sha256.Sum256([]byte(r.Header.Get("Authorization")))
			if subtle.ConstantTimeCompare(got[:], n.controlHash[:]) != 1 {
				http.Error(w, "unauthorized", 401)
				return
			}
			d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			if cmd == "issue" {
				var j media.Join
				if d.Decode(&j) != nil || !validID(j.SessionID) || j.Identity == "" || j.Capacity < 1 || j.Capacity > 2 {
					http.Error(w, "invalid two-party join", 400)
					return
				}
				ticket, ok := n.issue(j)
				if !ok {
					http.Error(w, "capacity mismatch", 409)
					return
				}
				json.NewEncoder(w).Encode(ticket)
				return
			}
			var t native.Target
			if d.Decode(&t) != nil || !validID(t.SessionID) || ((cmd == "mute" || cmd == "remove") && t.Identity == "") {
				http.Error(w, "invalid target", 400)
				return
			}
			json.NewEncoder(w).Encode(n.command(cmd, t))
		})
	}
	return mux
}
func validID(s string) bool { _, e := uuid.Parse(s); return e == nil }
