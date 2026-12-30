package rtc

import (
	"net"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
)

type wireMessage struct {
	VideoLayers      bool                 `json:"videoLayers,omitempty"`
	LayerSwitch      bool                 `json:"layerSwitch,omitempty"`
	Request          uint32               `json:"request,omitempty"`
	Layer            string               `json:"layer,omitempty"`
	ReceptionReports bool                 `json:"receptionReports,omitempty"`
	First            *firstMediaReport    `json:"first,omitempty"`
	Type             string               `json:"type"`
	Token            string               `json:"token,omitempty"`
	Resumable        bool                 `json:"resumable,omitempty"` // join: the client can resume
	Resume           string               `json:"resume,omitempty"`    // joined: the token to do so
	ResumeMS         int64                `json:"resumeMs,omitempty"`  // joined: how long it works after a break
	Pipes            []string             `json:"pipes,omitzero"`      // resume, resumed: media connections still held
	ID               string               `json:"id,omitempty"`
	Identity         string               `json:"identity,omitempty"`
	SID              string               `json:"sid,omitempty"`
	SDP              string               `json:"sdp,omitempty"`
	Source           string               `json:"source,omitempty"`
	Track            string               `json:"track,omitempty"`
	Reason           string               `json:"reason,omitempty"`
	Participants     *[]remoteParticipant `json:"participants,omitempty"`
}
type firstMediaReport struct {
	ElapsedMS *int   `json:"elapsedMs"`
	Path      string `json:"path"`
}

func (n *Node) recordFirst(p *managedPeer, id string, f *firstMediaReport) {
	if f == nil || f.ElapsedMS == nil || *f.ElapsedMS < 0 || *f.ElapsedMS > 30000 || (f.Path != "unknown" && f.Path != "direct" && f.Path != "relay") {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if t := p.pipes[id]; t != nil && t.publisher != nil && t.first == nil {
		t.first = &media.FirstMedia{ElapsedMS: *f.ElapsedMS, Path: f.Path}
	}
}

type remoteTrack struct {
	Layers []string `json:"layers,omitempty"`
	ID     string   `json:"id"`
	Source string   `json:"source"`
}
type remoteParticipant struct {
	Identity string        `json:"identity"`
	Name     string        `json:"name"`
	SID      string        `json:"sid"`
	Tracks   []remoteTrack `json:"tracks"`
}

func (r *managedRoom) notify() {
	r.roster = nil
	for _, p := range r.peers {
		select {
		case p.changed <- struct{}{}:
		default:
		}
	}
}
func (p *managedPeer) emit(m wireMessage) {
	select {
	case <-p.done:
		return
	default:
	}
	select {
	case p.outgoing <- m:
	default: // A slow peer must resynchronize from a fresh ticket.
		p.interrupt()
	}
}

func (p *managedPeer) interrupt() {
	p.failed.Store(true)
	_ = p.ws.Load().SetReadDeadline(time.Now())
}
func (r *managedRoom) stateLocked() wireMessage {
	if r.roster != nil {
		return wireMessage{Type: "state", Participants: r.roster}
	}
	tracks := make(map[*managedPeer][]remoteTrack)
	for _, t := range r.tracks {
		tracks[t.owner] = append(tracks[t.owner], remoteTrack{ID: t.trackID, Source: t.source, Layers: t.availableLayers()})
	}
	members := make([]remoteParticipant, 0, len(r.peers))
	for _, p := range r.peers {
		if p.joined.IsZero() {
			continue
		}
		v := remoteParticipant{Identity: p.grant.Identity, Name: p.grant.Name, SID: p.sid, Tracks: tracks[p]}
		if v.Tracks == nil {
			v.Tracks = []remoteTrack{}
		}
		sort.Slice(v.Tracks, func(i, j int) bool { return v.Tracks[i].ID < v.Tracks[j].ID })
		members = append(members, v)
	}
	sort.Slice(members, func(i, j int) bool { return members[i].Identity < members[j].Identity })
	r.roster = &members
	return wireMessage{Type: "state", Participants: r.roster}
}
func (p *managedPeer) send(m wireMessage) error {
	p.write.Lock()
	defer p.write.Unlock()
	select {
	case <-p.done:
		return net.ErrClosed
	default:
	}
	return p.ws.Load().send(m)
}
func (n *Node) managedSignal(ws *signalConn) {
	var join wireMessage
	if ws.receive(&join) != nil {
		return
	}
	if join.Type == "resume" {
		n.resume(ws, join)
		return
	}
	if join.Type != "join" {
		return
	}
	p := n.admit(ws, join.Token)
	if p == nil {
		return
	}
	defer func() {
		n.mu.Lock()
		var c retirement
		n.removeLocked(p, &c)
		n.mu.Unlock()
		c.finish(n, "")
		p.workers.Wait()
		select {
		case link := <-p.next: // It came too late.
			close(link.done)
		default:
		}
	}()
	joined := wireMessage{Type: "joined", VideoLayers: true, LayerSwitch: true, ReceptionReports: true, Identity: p.grant.Identity, SID: p.sid}
	if join.Resumable {
		n.mu.Lock()
		if p.room.peers[p.grant.Identity] == p {
			joined.Resume, joined.ResumeMS = n.resumableLocked(p), n.resumeGrace.Milliseconds()
		}
		n.mu.Unlock()
	}
	if p.send(joined) != nil {
		return
	}
	n.mu.Lock()
	if p.room.peers[p.grant.Identity] != p {
		n.mu.Unlock()
		return
	}
	p.joined = time.Now().UTC()
	p.room.notify()
	<-p.changed // consume this broadcast; later changes remain queued for the writer
	initial := p.room.stateLocked()
	n.mu.Unlock()
	if p.send(initial) != nil {
		return
	}
	for lost := n.serveManaged(p, ws); lost; {
		link := n.awaitResume(p)
		if link == nil {
			return
		}
		// If the new socket broke as well, the client can try another.
		lost = !n.attach(p, link) || n.serveManaged(p, link.ws)
		close(link.done)
	}
}

// serveManaged exchanges messages over one socket until it ends. It reports
// whether the connection broke, rather than the client or the node ending it.
func (n *Node) serveManaged(p *managedPeer, ws *signalConn) (lost bool) {
	stop, stopped := make(chan struct{}), make(chan struct{})
	defer func() {
		if lost {
			_ = ws.Close() // Also interrupts the writer.
		}
		close(stop)
		<-stopped
	}()
	go func() {
		defer close(stopped)
		for {
			var m wireMessage
			select {
			case <-p.done:
				return
			case <-stop:
				return
			case <-p.changed:
				n.mu.Lock()
				m = p.room.stateLocked()
				n.mu.Unlock()
			case m = <-p.outgoing:
			}
			if p.send(m) != nil {
				p.interrupt()
				return
			}
		}
	}()
	for {
		_ = ws.SetReadDeadline(time.Now().Add(90 * time.Second))
		if p.failed.Load() {
			return true
		}
		var m wireMessage
		if err := ws.receive(&m); err != nil {
			return broken(err)
		}
		switch m.Type {
		case "ping":
			p.emit(wireMessage{Type: "pong"})
		case "leave":
			return false
		case "first-media":
			n.recordFirst(p, m.ID, m.First)
		case "publish", "subscribe", "drop", "set-layer":
			if _, err := uuid.Parse(m.ID); err != nil || len(m.ID) != 36 {
				return false
			}
			if m.Type == "set-layer" {
				if m.Request != 0 {
					n.setLayer(p, m)
				}
				continue
			}
			if m.Type == "drop" {
				n.mu.Lock()
				var c retirement
				if t := p.pipes[m.ID]; t != nil {
					n.dropLocked(t, &c)
				}
				n.mu.Unlock()
				c.finish(n, "")
				continue
			}
			n.offer(p, m)
		default:
			return false
		}
	}
}
