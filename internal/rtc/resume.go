package rtc

import (
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/luminyra/seal"
	"github.com/luminyra/trans/ws"
)

// resumeGrace is how long a peer whose socket broke keeps its seat and media.
// ICE gives up on a dead path after 10 seconds, so a longer blip usually costs
// the media connections anyway, but not the seat or the roster.
const resumeGrace = 20 * time.Second

// closeAbandoned is the close code of a client that gives up on a socket, but
// not on the call.
const closeAbandoned = 4000

// managedLink hands a new socket to the handler of the peer that it resumes.
type managedLink struct {
	ws    *signalConn
	pipes []string      // the media connections the client still has
	done  chan struct{} // closed when the peer is finished with the socket
}

// resumableLocked gives a peer the token for coming back.
func (n *Node) resumableLocked(p *managedPeer) string {
	token, h := seal.GenerateOpaqueToken()
	p.resume, p.next = h, make(chan *managedLink, 1)
	n.resumes[h] = p
	return token
}

// resume passes a socket to the peer named by the token and waits until the peer
// has finished with it. The peer may not have noticed yet that its old one broke.
func (n *Node) resume(ws *signalConn, m wireMessage) {
	link := &managedLink{ws: ws, pipes: m.Pipes, done: make(chan struct{})}
	n.mu.Lock()
	p := n.resumes[seal.HashOpaqueToken(m.Token)]
	if p == nil || n.lifetime.Err() != nil {
		n.mu.Unlock()
		_ = ws.send(wireMessage{Type: "leave", Reason: "expired"})
		return
	}
	select {
	case older := <-p.next:
		close(older.done)
	default:
	}
	p.next <- link
	// The peer's first handler still holds its seat.
	n.stopWaitingLocked(ws.key)
	ws.resumed = true
	p.interrupt()
	n.mu.Unlock()
	<-link.done
}

// awaitResume waits for the client of a broken socket to come back.
func (n *Node) awaitResume(p *managedPeer) *managedLink {
	if p.next == nil {
		return nil
	}
	timer := time.NewTimer(n.resumeGrace)
	defer timer.Stop()
	select {
	case link := <-p.next:
		return link
	case <-p.done:
	case <-n.lifetime.Done():
	case <-timer.C:
	}
	return nil
}

// attach moves a peer to a new socket. Messages may have been lost with the old
// one, so both sides keep only the media connections that both know of, and the
// roster is sent again. It returns false if the socket is of no use any more.
func (n *Node) attach(p *managedPeer, link *managedLink) bool {
	n.mu.Lock()
	if p.room.peers[p.grant.Identity] != p || len(p.next) > 0 {
		n.mu.Unlock()
		return false
	}
	var c retirement
	live := []string{}
	for id, t := range p.pipes {
		if slices.Contains(link.pipes, id) {
			live = append(live, id)
		} else {
			n.dropLocked(t, &c)
		}
	}
	for len(p.outgoing) > 0 {
		<-p.outgoing
	}
	select {
	case <-p.changed:
	default:
	}
	state := p.room.stateLocked()
	p.ws.Store(link.ws)
	p.failed.Store(false)
	n.mu.Unlock()
	p.workers.Go(func() { c.finish(n, "") })
	return p.send(wireMessage{Type: "resumed", Identity: p.grant.Identity, SID: p.sid, Pipes: live}) == nil && p.send(state) == nil
}

// broken reports whether a read failed because the connection did. A close frame
// means that the client left, and an invalid message that it misbehaved.
func broken(err error) bool {
	if closed, ok := errors.AsType[*ws.CloseError](err); ok {
		return closed.Code == closeAbandoned
	}
	_, syntax := errors.AsType[*json.SyntaxError](err)
	_, mismatch := errors.AsType[*json.UnmarshalTypeError](err)
	return !syntax && !mismatch
}
