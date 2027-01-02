// Package rtc serves invitation-based voice calls and managed multiparty rooms. No media or bearer credential is persisted.
package rtc

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/luminyra/seal"
	"github.com/luminyra/trans"
	"github.com/luminyra/trans/ws"
	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
)

const SignalPath = "/rtc/v1"
const Protocol = media.NativeV1Protocol
const ttl = 90 * time.Second
const maxControlBytes = 8192
const maxParticipants = 100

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
	epoch    int64
}

// SubscriptionTrace identifies a video subscription in a media test. Layer is
// sampled at packet write time so a long-lived binding can change layers.
type SubscriptionTrace struct {
	ID, TrackID, Subscriber, Source string
	Layer                           func() string
}

type Node struct {
	closeMux         func()
	traceVideo       func(SubscriptionTrace, webrtc.TrackLocal) webrtc.TrackLocal
	authorizeManaged func(context.Context, media.Join) bool
	signaling        ws.Server
	lifetime         context.Context
	cancel           context.CancelFunc
	drained          chan struct{}
	mu               sync.Mutex
	rooms            map[string]*room
	tickets          map[[32]byte]grant
	media            *webrtc.MediaEngine
	interceptors     *interceptor.Registry
	settings         webrtc.SettingEngine // each connection adds its own limits
	mux              ice.UDPMux           // nil without a shared port
	url, origin      string
	controlHash      [32]byte
	seats, maxSeats  int // admitted sockets, including peers still retiring
	pending          int
	maxPending       int
	pendingByIP      map[string]int
	trustedProxies   []netip.Prefix
	browserOrigins   map[string]struct{}
	v2Rooms          map[string]*managedRoom
	v2Tickets        map[[32]byte]managedGrant
	resumes          map[[32]byte]*managedPeer
	resumeGrace      time.Duration
	v2URL            string
	offers           chan struct{}
	pipes            int
	draining         bool
	speech           *speechCapture // nil without an application to deliver to
}

// SetVideoSubscriptionTrace installs an optional test observer before serving peers.
// The default passes the original track to Pion without wrapping the RTP path.
func (n *Node) SetVideoSubscriptionTrace(wrap func(SubscriptionTrace, webrtc.TrackLocal) webrtc.TrackLocal) {
	n.traceVideo = wrap
}

func New(publicURL, key string) (*Node, error) {
	return NewWithNetwork(publicURL, key, NetworkConfig{})
}

// NewWithNetwork applies the same ICE configuration to both signaling versions.
func NewWithNetwork(publicURL, key string, network NetworkConfig) (*Node, error) {
	u, e := url.Parse(publicURL)
	if e != nil || u.Host == "" || u.User != nil || (u.Path != SignalPath && u.Path != ManagedSignalPath) || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "ws" && u.Scheme != "wss") || len(key) < 32 {
		return nil, errors.New("invalid public RTC signal URL or control key")
	}
	scheme := "http"
	if u.Scheme == "wss" {
		scheme = "https"
	}
	m, interceptors, e := newMediaEngine()
	if e != nil {
		return nil, e
	}
	base := u.Scheme + "://" + u.Host
	var settings webrtc.SettingEngine
	if e := network.configure(&settings); e != nil {
		return nil, e
	}
	var closeMux func()
	var shared ice.UDPMux
	if network.UDPPort != 0 {
		mux, err := network.listenMux()
		if err != nil {
			return nil, err
		}
		shared = mux
		closeMux = sync.OnceFunc(func() { _ = mux.Close() })
	}
	settings.SetICETimeouts(5*time.Second, 10*time.Second, 2*time.Second)
	lifetime, cancel := context.WithCancel(context.Background())
	n := &Node{
		closeMux:     closeMux,
		lifetime:     lifetime,
		cancel:       cancel,
		drained:      make(chan struct{}),
		rooms:        make(map[string]*room),
		tickets:      make(map[[32]byte]grant),
		v2Rooms:      make(map[string]*managedRoom),
		v2Tickets:    make(map[[32]byte]managedGrant),
		resumes:      make(map[[32]byte]*managedPeer),
		resumeGrace:  resumeGrace,
		media:        m,
		interceptors: interceptors,
		settings:     settings,
		mux:          shared,
		url:          base + SignalPath,
		v2URL:        base + ManagedSignalPath,
		origin:       scheme + "://" + u.Host,
		controlHash:  sha256.Sum256([]byte("Bearer " + key)),
		maxSeats:     maxSeats,
		maxPending:   maxPending,
		pendingByIP:  make(map[string]int),
		offers:       make(chan struct{}, 32),
	}
	n.signaling = ws.Server{
		MaxMessageBytes: 64 << 10,
		// The roster can contain every join's identity and name, each byte
		// escaped as \uXXXX, plus SID and three track descriptions per peer.
		MaxWriteMessageBytes: maxParticipants * (6*maxControlBytes + 1024),
		WriteTimeout:         writeTimeout,
		PingInterval:         -1,
		CheckOrigin: func(r *http.Request) bool {
			origins := r.Header.Values("Origin")
			return len(origins) == 0 || len(origins) == 1 && n.allowsOrigin(origins[0])
		},
	}
	return n, nil
}

func newMediaEngine() (*webrtc.MediaEngine, *interceptor.Registry, error) {
	m := &webrtc.MediaEngine{}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: opus, PayloadType: 111}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, nil, err
	}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: vp8, PayloadType: 96}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, nil, err
	}
	interceptors, err := newInterceptors(m)
	return m, interceptors, err
}

func (n *Node) issue(j media.Join) (media.Ticket, bool) {
	if j.Policy != "" || (j.Role != "" && j.Role != "host" && j.Role != "guest") || j.Generation != 0 {
		return media.Ticket{}, false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.lifetime.Err() != nil || n.v2Rooms[j.SessionID] != nil {
		return media.Ticket{}, false
	}
	r := n.rooms[j.SessionID]
	if r != nil && j.Epoch != 0 && r.epoch != 0 && j.Epoch != r.epoch {
		if j.Epoch < r.epoch {
			return media.Ticket{}, false
		}
		// The room left this node and came back. What is left of the earlier
		// assignment is not part of it.
		go n.dropRoomLocked(j.SessionID, r, "")()
		r = nil
	}
	if n.draining && (r == nil || r.idle()) {
		return media.Ticket{}, false
	}
	if r == nil {
		r = &room{peers: map[string]*peer{}, tickets: map[string][32]byte{}, capacity: j.Capacity}
		n.rooms[j.SessionID] = r
	}
	r.epoch = max(r.epoch, j.Epoch)
	if r.capacity != j.Capacity {
		return media.Ticket{}, false
	}
	if old, ok := r.tickets[j.Identity]; ok {
		delete(n.tickets, old)
	}
	tok, h := seal.GenerateOpaqueToken()
	r.tickets[j.Identity] = h
	expires := time.Now().UTC().Add(ttl)
	n.tickets[h] = grant{j.SessionID, j.Identity, expires, j.Microphone}
	return media.Ticket{URL: n.url, Token: tok, Role: j.Role, Protocol: Protocol, ExpiresAt: expires}, true
}

// dropRoomLocked removes a room and returns the rest of the work, to be
// done without the lock.
func (n *Node) dropRoomLocked(id string, r *room, reason string) (finish func()) {
	for _, h := range r.tickets {
		delete(n.tickets, h)
	}
	if n.rooms[id] == r {
		delete(n.rooms, id)
	}
	closing := slices.Collect(maps.Values(r.peers))
	return func() {
		for _, p := range closing {
			p.stop(reason)
		}
	}
}

// current reports whether a request is for the assignment the node holds. A room
// of another epoch does not exist as far as the request is concerned.
func current(cmd string, requested, held int64) bool {
	if requested == 0 || held == 0 || requested == held {
		return true
	}
	// Closing also covers what is left of earlier assignments.
	return cmd == "close" && requested > held
}

func (n *Node) command(cmd string, t native.Target) media.Snapshot {
	snap, _ := n.applyCommand(cmd, t)
	return snap
}

func (n *Node) applyCommand(cmd string, t native.Target) (media.Snapshot, bool) {
	snap, ok := n.applyRoomCommand(cmd, t)
	if n.speech != nil {
		switch cmd {
		case "close":
			n.closeSpeech(t)
		case "snapshot":
			snap.Speech = n.speechState(t)
		}
	}
	return snap, ok
}

func (n *Node) applyRoomCommand(cmd string, t native.Target) (media.Snapshot, bool) {
	n.mu.Lock()
	if managed := n.v2Rooms[t.SessionID]; managed != nil {
		if !current(cmd, t.Epoch, managed.epoch) {
			n.mu.Unlock()
			return media.Snapshot{}, cmd != "mute-microphone"
		}
		p := managed.peers[t.Identity]
		if cmd == "mute" || (cmd == "mute-microphone" && (p == nil || p.joined.IsZero())) {
			n.mu.Unlock()
			return media.Snapshot{}, false
		}
		return n.managedCommandLocked(managed, cmd, t), true
	}
	r := n.rooms[t.SessionID]
	if r == nil || !current(cmd, t.Epoch, r.epoch) {
		n.mu.Unlock()
		return media.Snapshot{}, cmd != "mute-microphone"
	}
	if cmd == "mute-microphone" {
		n.mu.Unlock()
		return media.Snapshot{}, false
	}
	out := media.Snapshot{Exists: true}
	var closing []*peer
	var updated *peer
	finish := func() {}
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
		if t.Moved {
			reason = ""
		}
		finish = n.dropRoomLocked(t.SessionID, r, reason)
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
	finish()
	for _, p := range closing {
		p.stop(reason)
	}
	if updated != nil {
		if err := n.notify(updated, ""); err != nil {
			updated.stop("")
		}
	}
	return out, true
}
func (n *Node) Admin() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/status", func(w http.ResponseWriter, r *http.Request) {
		if !n.controls(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(n.status())
	})
	mux.HandleFunc("POST /v1/speech", func(w http.ResponseWriter, r *http.Request) {
		if !n.controls(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var t native.Target
		body := trans.JSONBody{MaxBytes: maxControlBytes}
		if body.Decode(r.Body, &t) != nil || !validID(t.SessionID) || t.Speech == nil || t.Speech.Revision <= 0 {
			http.Error(w, "invalid target", http.StatusBadRequest)
			return
		}
		switch n.setSpeech(t) {
		case speechUnsupported:
			// The same answer as from a node that does not know the request.
			http.Error(w, "speech is not configured", http.StatusNotFound)
		case speechElsewhere:
			http.Error(w, "the room is not on this node in that assignment", http.StatusConflict)
		default:
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"applied":true}`))
		}
	})
	for _, cmd := range []string{"issue", "managed-issue", "snapshot", "mute", "mute-microphone", "remove", "close"} {
		route := "POST /v1/" + cmd
		if cmd == "managed-issue" {
			route = "POST /v2/issue"
		}
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			if !n.controls(r) {
				http.Error(w, "unauthorized", 401)
				return
			}
			body := trans.JSONBody{MaxBytes: maxControlBytes}
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "application/json")
			if cmd == "issue" || cmd == "managed-issue" {
				var j media.Join
				if body.Decode(r.Body, &j) != nil || !validID(j.SessionID) || j.Identity == "" || j.Capacity < 1 || j.Capacity > maxParticipants || (cmd == "issue" && j.Capacity > 2) {
					http.Error(w, "invalid join", 400)
					return
				}
				issue := n.issue
				if cmd == "managed-issue" {
					issue = n.issueManaged
				}
				ticket, ok := issue(j)
				if !ok {
					http.Error(w, "unsupported room policy or capacity mismatch", 409)
					return
				}
				json.NewEncoder(w).Encode(ticket)
				return
			}
			var t native.Target
			if body.Decode(r.Body, &t) != nil || !validID(t.SessionID) || ((cmd == "mute" || cmd == "mute-microphone" || cmd == "remove") && t.Identity == "") {
				http.Error(w, "invalid target", 400)
				return
			}
			snap, ok := n.applyCommand(cmd, t)
			if !ok {
				http.Error(w, "room policy or participant state does not allow this operation", http.StatusConflict)
				return
			}
			json.NewEncoder(w).Encode(snap)
		})
	}
	return mux
}

// controls authenticates a request of the control plane.
func (n *Node) controls(r *http.Request) bool {
	got := sha256.Sum256([]byte(r.Header.Get("Authorization")))
	return subtle.ConstantTimeCompare(got[:], n.controlHash[:]) == 1
}

func (n *Node) status() media.NodeStatus {
	n.mu.Lock()
	defer n.mu.Unlock()
	return media.NodeStatus{
		Rooms: n.roomsInUseLocked(), Peers: n.seats, Capacity: n.maxSeats,
		Draining: n.draining || n.lifetime.Err() != nil,
	}
}
func validID(s string) bool { _, e := uuid.Parse(s); return e == nil }
