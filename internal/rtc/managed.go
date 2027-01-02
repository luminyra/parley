package rtc

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/luminyra/seal"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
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
	epoch      int64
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
	ws       atomic.Pointer[signalConn]
	resume   [32]byte          // key in Node.resumes, for clients that can resume
	next     chan *managedLink // their next socket; nil for other clients
	pipes    map[string]*mediaPipe
	retiring map[*mediaPipe]struct{} // removed from routing, still draining I/O
	offers   int                     // guarded by Node.mu
	outgoing chan wireMessage
	changed  chan struct{}
	done     chan struct{}
	write    sync.Mutex
	failed   atomic.Bool
	workers  sync.WaitGroup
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
	level      uint8                     // ID of the audio level extension, guarded by Node.mu
	tap        atomic.Pointer[speechTap] // while a microphone is recorded, changed under Node.mu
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
	if !validID(j.SessionID) || j.Identity == "" || j.Capacity < 1 || j.Capacity > maxParticipants ||
		(j.Role != "member" && j.Role != "host") || j.Generation <= 0 ||
		(j.Policy != media.PolicyAudio && j.Policy != media.PolicyVideo) || j.ScreenShare != (j.Policy == media.PolicyVideo) {
		return media.Ticket{}, false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.lifetime.Err() != nil || n.rooms[j.SessionID] != nil {
		return media.Ticket{}, false
	}
	r := n.v2Rooms[j.SessionID]
	for r != nil && j.Epoch != 0 && r.epoch != 0 && j.Epoch != r.epoch {
		if j.Epoch < r.epoch {
			return media.Ticket{}, false
		}
		// The room left this node and came back. What is left of the earlier
		// assignment is not part of it.
		var c retirement
		n.dropManagedLocked(r, &c)
		n.mu.Unlock()
		c.finish(n, "")
		n.mu.Lock()
		if n.lifetime.Err() != nil {
			return media.Ticket{}, false
		}
		r = n.v2Rooms[j.SessionID]
	}
	if r == nil {
		if n.draining {
			return media.Ticket{}, false
		}
		r = &managedRoom{id: j.SessionID, policy: j.Policy, capacity: j.Capacity, peers: make(map[string]*managedPeer), tickets: make(map[string][32]byte), tracks: make(map[string]*mediaPipe)}
		n.v2Rooms[r.id] = r
	}
	r.epoch = max(r.epoch, j.Epoch)
	if r.capacity != j.Capacity || r.policy != j.Policy {
		return media.Ticket{}, false
	}
	if p := r.peers[j.Identity]; p != nil && j.Generation < p.grant.Generation {
		return media.Ticket{}, false
	}
	n.joinSpeechLocked(j)
	if h, ok := r.tickets[j.Identity]; ok {
		if j.Generation < n.v2Tickets[h].join.Generation {
			return media.Ticket{}, false
		}
		n.cancelTicketLocked(r, j.Identity)
	}
	raw, h := seal.GenerateOpaqueToken()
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

func (n *Node) dropManagedLocked(r *managedRoom, c *retirement) {
	for id := range r.tickets {
		n.cancelTicketLocked(r, id)
	}
	for _, p := range r.peers {
		n.removeLocked(p, c)
	}
	n.pruneManagedLocked(r)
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
		t.stopRecording(true)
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
	// A concurrent command may already have removed this peer. The
	// signaling handler must still wait for its in-flight retirements.
	for t := range p.retiring {
		c.wait = append(c.wait, t.drained)
	}
	if p.room.peers[p.grant.Identity] != p {
		return
	}
	delete(p.room.peers, p.grant.Identity)
	delete(n.resumes, p.resume)
	close(p.done)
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
			wg.Go(func() {
				for t := range jobs {
					<-t.setupDone
					if t.pc != nil {
						if t.writerDone != nil {
							select {
							case <-t.writerDone:
							case <-time.After(100 * time.Millisecond):
								// Interrupt a blocked SRTP write before Close unbinds its track. Only
								// then: Close can hang if ICE stops before it with new streams queued.
								if t.pc.SCTP() != nil {
									if dtls := t.pc.SCTP().Transport(); dtls != nil && dtls.ICETransport() != nil {
										_ = dtls.ICETransport().Stop()
									}
								}
							}
						}
						_ = t.pc.Close()
					}
					if t.writerDone != nil {
						<-t.writerDone
						t.publisher.subs.Done()
					}
				}
			})
		}
	}
	for _, p := range c.sockets {
		wg.Go(func() {
			p.write.Lock()
			defer p.write.Unlock()
			if reason != "" {
				_ = p.ws.Load().send(wireMessage{Type: "leave", Reason: reason})
			}
			p.ws.Load().close()
		})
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
func (n *Node) managedCommandLocked(r *managedRoom, cmd string, target native.Target) media.Snapshot {
	id := target.Identity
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
		if target.Moved {
			reason = ""
		}
		n.dropManagedLocked(r, &c)
	case "remove":
		// A delayed removal must not reach a member who has rejoined since.
		revoked := func(j media.Join) bool { return target.Generation == 0 || j.Generation <= target.Generation }
		if h, ok := r.tickets[id]; ok && revoked(n.v2Tickets[h].join) {
			n.cancelTicketLocked(r, id)
		}
		if p := r.peers[id]; p != nil && revoked(p.grant) {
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

func (n *Node) admit(ws *signalConn, token string) *managedPeer {
	if len(token) != 43 {
		return nil
	}
	h := seal.HashOpaqueToken(token)
	n.mu.Lock()
	g, ok := n.v2Tickets[h]
	r := n.v2Rooms[g.join.SessionID]
	if !ok || r == nil || r.tickets[g.join.Identity] != h || !time.Now().Before(g.expires) {
		n.mu.Unlock()
		return nil
	}
	if n.authorizeManaged != nil {
		n.mu.Unlock()
		allowed := n.authorizeManaged(n.lifetime, g.join)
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
	old := r.peers[g.join.Identity]
	if !n.seatLocked(ws, old != nil) {
		n.mu.Unlock()
		return nil // The ticket stays valid for another try.
	}
	n.cancelTicketLocked(r, g.join.Identity)
	if old == nil && len(r.peers) >= r.capacity {
		n.mu.Unlock()
		return nil
	}
	p := &managedPeer{grant: g.join, sid: uuid.NewString(), room: r, pipes: make(map[string]*mediaPipe), outgoing: make(chan wireMessage, max(64, 4*r.capacity)), changed: make(chan struct{}, 1), done: make(chan struct{})}
	p.ws.Store(ws)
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
