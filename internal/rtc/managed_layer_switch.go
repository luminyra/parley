package rtc

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/rtp"
)

// Immutable route shared by both publisher RID readers. Tag queued target
// packets with their route so a canceled request cannot seed a later switch.
type layerRoute struct {
	current, target string
	request         uint32
	activated       uint32 // request that installed current, preserved across canceled intents
}
type layerPacket struct {
	layer  string
	packet *rtp.Packet
	route  *layerRoute
}
type subscriptionSwitch struct {
	route   atomic.Pointer[layerRoute]
	packets chan layerPacket
	// Serialize control with the write of a complete target keyframe. Never
	// hold the node lock across an RTP write or while waiting for this lock.
	commit  sync.Mutex
	timer   *time.Timer // Node.mu
	writing string      // writer goroutine, including its synchronous trace callback
}

func newSubscriptionSwitch(layer string, depth int) *subscriptionSwitch {
	s := &subscriptionSwitch{packets: make(chan layerPacket, depth), writing: layer}
	s.route.Store(&layerRoute{current: layer})
	return s
}
func (t *mediaPipe) currentLayer() string {
	if t.switching != nil {
		return t.switching.route.Load().current
	}
	return t.layer
}
func (t *mediaPipe) traceLayer() string {
	if t.switching != nil {
		return t.switching.writing
	}
	return t.layer
}
func (n *Node) subscriptionPLI(t *mediaPipe) {
	if s := t.switching; s != nil {
		r := s.route.Load()
		n.keyframe(t.publisher, r.current)
		if r.target != "" {
			n.keyframe(t.publisher, r.target)
		}
		return
	}
	n.keyframe(t.publisher, t.layer)
}

const layerWait = 4 * time.Second
const layerPLIRetry = 600 * time.Millisecond

func (n *Node) setLayer(p *managedPeer, m wireMessage) {
	n.mu.Lock()
	t := p.pipes[m.ID]
	n.mu.Unlock()
	if t == nil || t.switching == nil {
		return
	}
	s := t.switching
	s.commit.Lock()
	defer s.commit.Unlock()
	n.mu.Lock()
	if p.room.peers[p.grant.Identity] != p || p.pipes[m.ID] != t || t.stopped.Load() {
		n.mu.Unlock()
		return
	}
	r := s.route.Load()
	if m.Request == 0 || m.Request <= r.request {
		p.emit(wireMessage{Type: "layer-rejected", ID: t.id, Request: m.Request, Layer: m.Layer, Reason: "stale_request"})
		n.mu.Unlock()
		return
	}
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	next := &layerRoute{current: r.current, activated: r.activated, request: m.Request}
	if (m.Layer != "low" && m.Layer != "high") || t.publisher.encodings[m.Layer] == nil {
		s.route.Store(next)
		p.emit(wireMessage{Type: "layer-rejected", ID: t.id, Request: m.Request, Layer: m.Layer, Reason: "unavailable"})
		n.mu.Unlock()
		return
	}
	if m.Layer == r.current {
		s.route.Store(next)
		p.emit(wireMessage{Type: "layer-changed", ID: t.id, Request: m.Request, Layer: m.Layer})
		n.mu.Unlock()
		return
	}
	next.target = m.Layer
	s.route.Store(next)
	deadline := time.Now().Add(layerWait)
	s.timer = time.AfterFunc(layerPLIRetry, func() { n.retryLayer(t, next, deadline) })
	n.mu.Unlock()
	n.keyframe(t.publisher, next.target)
}
func (n *Node) retryLayer(t *mediaPipe, r *layerRoute, deadline time.Time) {
	s := t.switching
	s.commit.Lock()
	defer s.commit.Unlock()
	n.mu.Lock()
	if t.stopped.Load() || s.route.Load() != r {
		n.mu.Unlock()
		return
	}
	delay := time.Until(deadline)
	if delay <= 0 {
		s.timer = nil
		s.route.Store(&layerRoute{current: r.current, activated: r.activated, request: r.request})
		t.owner.emit(wireMessage{Type: "layer-rejected", ID: t.id, Request: r.request, Layer: r.target, Reason: "keyframe_timeout"})
		n.mu.Unlock()
		return
	}
	s.timer = time.AfterFunc(min(delay, layerPLIRetry), func() { n.retryLayer(t, r, deadline) })
	n.mu.Unlock()
	n.keyframe(t.publisher, r.target)
}

func (n *Node) writeSwitchingSubscription(t *mediaPipe) {
	defer close(t.writerDone)
	s := t.switching
	stream := newVP8Switch(t.layer)
	var applied *layerRoute
	for {
		select {
		case <-t.done:
			return
		case item := <-s.packets:
			if t.stopped.Load() || t.publisher.stopped.Load() {
				return
			}
			if !t.connected.Load() {
				continue
			}
			if err := n.writeLayerPacket(t, stream, &applied, item, t.output.WriteRTP); err != nil {
				go n.fail(t, "transport_failed")
				return
			}
		}
	}
}
func (n *Node) writeLayerPacket(t *mediaPipe, stream *vp8Switch, applied **layerRoute, item layerPacket, write func(*rtp.Packet) error) error {
	s := t.switching
	r := s.route.Load()
	if item.layer == r.current {
		// Packets queued before the commit are valid if produced on this
		// activation or on the request whose keyframe just installed it.
		if !(item.route.current == r.current && item.route.activated == r.activated) &&
			!(item.route.target == r.current && item.route.request == r.activated) {
			return nil
		}
	} else {
		if item.layer != r.target || item.route != r {
			return nil
		}
		s.commit.Lock()
		defer s.commit.Unlock()
		if s.route.Load() != r || t.stopped.Load() {
			return nil
		}
	}
	if *applied != r {
		stream.selectLayer(r.current)
		if r.target != "" {
			stream.selectLayer(r.target)
		}
		*applied = r
	}
	out, changed, requestPLI := stream.push(item.layer, item.packet)
	if requestPLI && r.target != "" {
		n.keyframe(t.publisher, r.target)
	}
	if len(out) == 0 {
		return nil
	}
	s.writing = item.layer
	for _, packet := range out {
		if err := write(packet); err != nil {
			return err
		}
	}
	if changed {
		n.mu.Lock()
		defer n.mu.Unlock()
		if !t.stopped.Load() {
			if s.timer != nil {
				s.timer.Stop()
				s.timer = nil
			}
			s.route.Store(&layerRoute{current: item.layer, activated: r.request, request: r.request})
			t.owner.emit(wireMessage{Type: "layer-changed", ID: t.id, Layer: item.layer, Request: r.request})
		}
	}
	return nil
}
