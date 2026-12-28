package rtc

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"golang.org/x/net/websocket"
)

const ManagedSignalPath = "/rtc/v2"
const ManagedProtocol = media.NativeV2Protocol
const managedTTL = 45 * time.Second

type managedGrant struct {
	join    media.Join
	expires time.Time
	timer   *time.Timer
}
type managedRoom struct {
	id, policy string
	capacity   int
	peers      map[string]*managedPeer
	tickets    map[string][32]byte
	tracks     map[string]*mediaPipe
	roster     *[]remoteParticipant // immutable until notify invalidates it under Node.mu
}
type managedPeer struct {
	grant    media.Join
	sid      string
	joined   time.Time
	room     *managedRoom
	ws       *websocket.Conn
	pipes    map[string]*mediaPipe
	retiring map[*mediaPipe]struct{} // removed from routing, still draining I/O
	offers   int                     // guarded by Node.mu
	outgoing chan wireMessage
	changed  chan struct{}
	done     chan struct{}
	write    sync.Mutex
	failed   atomic.Bool
}
type receivedEncoding struct {
	ssrc       webrtc.SSRC
	lastPLI    time.Time
	pendingPLI *time.Timer
}

type mediaPipe struct {
	owner               *managedPeer
	id, source, trackID string
	// For a subscription, publisher is the associated upstream pipe.
	first      *media.FirstMedia // immutable after report, guarded by Node.mu
	publisher  *mediaPipe
	pc         *webrtc.PeerConnection
	output     *webrtc.TrackLocalStaticRTP  // one track per outgoing subscription
	listeners  atomic.Pointer[[]*mediaPipe] // immutable snapshot, changed under Node.mu
	layer      string                       // initial RID; immutable
	switching  *subscriptionSwitch          // allocated only for opted-in simulcast video
	layered    bool                         // publication negotiated the two supported RIDs
	encodings  map[string]*receivedEncoding // guarded by Node.mu
	ready      bool
	connected  atomic.Bool
	stopped    atomic.Bool
	done       chan struct{}
	setupDone  chan struct{}
	packets    chan *rtp.Packet // bounded; the upstream reader never waits for a subscriber
	writerDone chan struct{}
	drained    chan struct{}  // created by dropLocked; includes dependent subscribers
	subs       sync.WaitGroup // Add while routable under Node.mu, Wait after publication removal
	timer      *time.Timer
}

func (pub *mediaPipe) changeListener(sub *mediaPipe, add bool) {
	var next []*mediaPipe
	if old := pub.listeners.Load(); old != nil {
		next = make([]*mediaPipe, 0, len(*old)+1)
		for _, p := range *old {
			if p != sub {
				next = append(next, p)
			}
		}
	}
	if add {
		next = append(next, sub)
	}
	pub.listeners.Store(&next)
}

func (n *Node) issueManaged(j media.Join) (media.Ticket, bool) {
	if !validID(j.SessionID) || j.Identity == "" || j.Capacity < 1 || j.Capacity > 100 ||
		(j.Role != "member" && j.Role != "host") || j.Generation <= 0 ||
		(j.Policy != media.PolicyAudio && j.Policy != media.PolicyVideo) || j.ScreenShare != (j.Policy == media.PolicyVideo) {
		return media.Ticket{}, false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.rooms[j.SessionID] != nil {
		return media.Ticket{}, false
	}
	r := n.v2Rooms[j.SessionID]
	if r == nil {
		r = &managedRoom{id: j.SessionID, policy: j.Policy, capacity: j.Capacity, peers: make(map[string]*managedPeer), tickets: make(map[string][32]byte), tracks: make(map[string]*mediaPipe)}
		n.v2Rooms[r.id] = r
	}
	if r.capacity != j.Capacity || r.policy != j.Policy {
		return media.Ticket{}, false
	}
	if p := r.peers[j.Identity]; p != nil && j.Generation < p.grant.Generation {
		return media.Ticket{}, false
	}
	if h, ok := r.tickets[j.Identity]; ok {
		if j.Generation < n.v2Tickets[h].join.Generation {
			return media.Ticket{}, false
		}
		n.cancelTicketLocked(r, j.Identity)
	}
	token := make([]byte, 32)
	rand.Read(token)
	raw := base64.RawURLEncoding.EncodeToString(token)
	h := sha256.Sum256([]byte(raw))
	g := managedGrant{join: j, expires: time.Now().UTC().Add(managedTTL)}
	r.tickets[j.Identity] = h
	g.timer = time.AfterFunc(managedTTL, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		if r.tickets[j.Identity] == h {
			delete(r.tickets, j.Identity)
			delete(n.v2Tickets, h)
			n.pruneManagedLocked(r)
		}
	})
	n.v2Tickets[h] = g
	return media.Ticket{AdmissionRequired: n.authorizeManaged != nil, Protocol: ManagedProtocol, Role: j.Role, URL: n.v2URL, Token: raw, ExpiresAt: g.expires}, true
}

func (n *Node) cancelTicketLocked(r *managedRoom, id string) {
	if h, ok := r.tickets[id]; ok {
		n.v2Tickets[h].timer.Stop()
		delete(n.v2Tickets, h)
		delete(r.tickets, id)
	}
}

func (n *Node) pruneManagedLocked(r *managedRoom) {
	if len(r.tickets) == 0 && len(r.peers) == 0 && n.v2Rooms[r.id] == r {
		delete(n.v2Rooms, r.id)
	}
}

// All maps and routing decisions live under Node.mu. Closing WebRTC and socket
// resources happens outside it, after removal from the authoritative state.
type retirement struct {
	pipes   []*mediaPipe
	sockets []*managedPeer
	wait    []<-chan struct{}
}

func (n *Node) dropLocked(t *mediaPipe, c *retirement) {
	if t.stopped.Swap(true) {
		return
	}
	p := t.owner
	delete(p.pipes, t.id)
	close(t.done)
	t.drained = make(chan struct{})
	if p.retiring == nil {
		p.retiring = make(map[*mediaPipe]struct{})
	}
	p.retiring[t] = struct{}{}
	if t.switching != nil && t.switching.timer != nil {
		t.switching.timer.Stop()
	}
	if t.timer != nil {
		t.timer.Stop()
	}
	c.pipes = append(c.pipes, t)
	p.emit(wireMessage{Type: "drop", ID: t.id})
	if t.publisher != nil {
		if !t.publisher.stopped.Load() {
			t.publisher.changeListener(t, false)
		}
	} else {
		for _, enc := range t.encodings {
			if enc.pendingPLI != nil {
				enc.pendingPLI.Stop()
			}
		}
		delete(p.room.tracks, t.trackID)
		if subs := t.listeners.Swap(nil); subs != nil {
			for _, sub := range *subs {
				n.dropLocked(sub, c)
			}
		}
		p.room.notify()
	}
}
func (n *Node) removeLocked(p *managedPeer, c *retirement) {
	if p.room.peers[p.grant.Identity] != p {
		return
	}
	delete(p.room.peers, p.grant.Identity)
	close(p.done)
	for t := range p.retiring {
		c.wait = append(c.wait, t.drained)
	}
	c.sockets = append(c.sockets, p)
	for _, t := range p.pipes {
		n.dropLocked(t, c)
	}
	p.room.notify()
	n.pruneManagedLocked(p.room)
}
func (c retirement) finish(n *Node, reason string) {
	// Control waits for setup and any in-flight write without holding Node.mu.
	var wg sync.WaitGroup
	if len(c.pipes) > 0 {
		// Closing a large room should not serialize independent ICE shutdowns.
		jobs := make(chan *mediaPipe, len(c.pipes))
		for _, t := range c.pipes {
			jobs <- t
		}
		close(jobs)
		for range min(16, len(c.pipes)) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for t := range jobs {
					<-t.setupDone
					if t.pc != nil {
						if t.output != nil && t.pc.SCTP() != nil {
							// Interrupt a blocked SRTP write before Close unbinds its track.
							if dtls := t.pc.SCTP().Transport(); dtls != nil && dtls.ICETransport() != nil {
								_ = dtls.ICETransport().Stop()
							}
						}
						_ = t.pc.Close()
					}
					if t.writerDone != nil {
						<-t.writerDone
						t.publisher.subs.Done()
					}
				}
			}()
		}
	}
	for _, p := range c.sockets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p.write.Lock()
			defer p.write.Unlock()
			_ = p.ws.SetWriteDeadline(time.Now().Add(writeTimeout))
			if reason != "" {
				_ = websocket.JSON.Send(p.ws, wireMessage{Type: "leave", Reason: reason})
			}
			_ = p.ws.Close()
		}()
	}
	wg.Wait()
	if len(c.pipes) != 0 {
		// Subscribers already closing in another command can still have a write
		// in flight. All this batch's subscriber jobs finished above, so no
		// worker is held while waiting for those external retirements.
		for _, t := range c.pipes {
			if t.publisher == nil {
				t.subs.Wait()
			}
		}
		n.mu.Lock()
		for _, t := range c.pipes {
			delete(t.owner.retiring, t)
			close(t.drained)
		}
		n.pipes -= len(c.pipes)
		n.mu.Unlock()
	}
	for _, done := range c.wait {
		<-done
	}
}
func (n *Node) managedCommandLocked(r *managedRoom, cmd, id string) media.Snapshot {
	out := media.Snapshot{Exists: true}
	var c retirement
	reason := "removed"
	switch cmd {
	case "snapshot":
		for _, p := range r.peers {
			if !p.joined.IsZero() {
				j := p.grant
				sources := media.PublishedSources{}
				var subs []media.Subscription
				for _, t := range p.pipes {
					if t.publisher != nil {
						subs = append(subs, media.Subscription{Publisher: t.publisher.owner.grant.Identity, Source: t.source, Layer: t.currentLayer(), Connected: t.connected.Load(), First: t.first})
						continue
					}
					if !t.ready {
						continue
					}
					switch t.source {
					case "microphone":
						sources.Microphone = true
					case "camera":
						sources.Camera = true
					case "screen":
						sources.Screen = true
					}
				}
				out.Connections = append(out.Connections, media.Connection{Subscriptions: subs, Published: &sources, ID: p.sid, Identity: j.Identity, JoinedAt: p.joined, Role: j.Role, Policy: j.Policy, Microphone: j.Microphone, Generation: j.Generation})
			}
		}
	case "close":
		reason = "ended"
		for id := range r.tickets {
			n.cancelTicketLocked(r, id)
		}
		for _, p := range r.peers {
			n.removeLocked(p, &c)
		}
		n.pruneManagedLocked(r)
	case "remove":
		n.cancelTicketLocked(r, id)
		if p := r.peers[id]; p != nil {
			n.removeLocked(p, &c)
		}
		n.pruneManagedLocked(r)
	case "mute-microphone":
		if p := r.peers[id]; p != nil {
			for t := range p.retiring {
				if t.publisher == nil && t.source == "microphone" {
					c.wait = append(c.wait, t.drained)
				}
			}
			for _, t := range p.pipes {
				if t.publisher == nil && t.source == "microphone" {
					n.dropLocked(t, &c)
				}
			}
		}
	}
	n.mu.Unlock()
	c.finish(n, reason)
	return out
}

func (n *Node) admit(ws *websocket.Conn, token string) *managedPeer {
	if len(token) != 43 {
		return nil
	}
	h := sha256.Sum256([]byte(token))
	n.mu.Lock()
	g, ok := n.v2Tickets[h]
	r := n.v2Rooms[g.join.SessionID]
	if !ok || r == nil || r.tickets[g.join.Identity] != h || !time.Now().Before(g.expires) {
		n.mu.Unlock()
		return nil
	}
	if n.authorizeManaged != nil {
		n.mu.Unlock()
		allowed := n.authorizeManaged(g.join)
		n.mu.Lock()
		// Removal, replacement or expiration during authorization wins.
		if n.v2Rooms[g.join.SessionID] != r || r.tickets[g.join.Identity] != h {
			n.mu.Unlock()
			return nil
		}
		if !allowed || !time.Now().Before(g.expires) {
			n.cancelTicketLocked(r, g.join.Identity)
			n.pruneManagedLocked(r)
			n.mu.Unlock()
			return nil
		}
	}
	n.cancelTicketLocked(r, g.join.Identity)
	old := r.peers[g.join.Identity]
	if old == nil && len(r.peers) >= r.capacity {
		n.mu.Unlock()
		return nil
	}
	p := &managedPeer{grant: g.join, sid: uuid.NewString(), ws: ws, room: r, pipes: make(map[string]*mediaPipe), outgoing: make(chan wireMessage, max(64, 4*r.capacity)), changed: make(chan struct{}, 1), done: make(chan struct{})}
	var c retirement
	if old != nil {
		n.removeLocked(old, &c)
	}
	n.v2Rooms[r.id] = r
	r.peers[g.join.Identity] = p
	n.mu.Unlock()
	c.finish(n, "replaced")
	return p
}
