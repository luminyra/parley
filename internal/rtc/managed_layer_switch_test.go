package rtc

import (
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

func switchFixture(t *testing.T) (*Node, *managedPeer, *mediaPipe) {
	t.Helper()
	n := &Node{}
	r := &managedRoom{peers: map[string]*managedPeer{}}
	owner := &managedPeer{grant: media.Join{Identity: "member"}, room: r, pipes: map[string]*mediaPipe{}, outgoing: make(chan wireMessage, 32), done: make(chan struct{}), joined: time.Now()}
	r.peers["member"] = owner
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	pub := &mediaPipe{owner: &managedPeer{grant: media.Join{Identity: "host"}}, source: "camera", pc: pc, layered: true, encodings: map[string]*receivedEncoding{"low": {ssrc: 1}, "high": {ssrc: 2}}}
	sub := &mediaPipe{publisher: pub, source: "camera", id: "sub", owner: owner, layer: "high", switching: newSubscriptionSwitch("high", 8)}
	sub.connected.Store(true)
	owner.pipes[sub.id] = sub
	pub.changeListener(sub, true)
	t.Cleanup(func() {
		n.mu.Lock()
		sub.stopped.Store(true)
		pub.stopped.Store(true)
		if sub.switching.timer != nil {
			sub.switching.timer.Stop()
		}
		for _, e := range pub.encodings {
			if e.pendingPLI != nil {
				e.pendingPLI.Stop()
			}
		}
		n.mu.Unlock()
		pc.Close()
	})
	return n, owner, sub
}
func requireSwitchMessage(t *testing.T, p *managedPeer, typ, rid string, req uint32) {
	t.Helper()
	select {
	case m := <-p.outgoing:
		if m.Type != typ || m.Layer != rid || m.Request != req || m.ID != "sub" {
			t.Fatalf("unexpected %+v", m)
		}
	default:
		t.Fatalf("missing %s %s %d", typ, rid, req)
	}
}
func requireNoSwitchMessage(t *testing.T, p *managedPeer) {
	t.Helper()
	select {
	case m := <-p.outgoing:
		t.Fatalf("unexpected %+v", m)
	default:
	}
}
func switchRequest(n *Node, p *managedPeer, rid string, seq uint32) {
	n.setLayer(p, wireMessage{Type: "set-layer", ID: "sub", Layer: rid, Request: seq})
}
func switchFrame(t *testing.T) []byte {
	t.Helper()
	b, e := hex.DecodeString("f002009d012a1000100000470885858899848802020275aa03f803fa020d4dee00fefd6ef3ffe46fe3e746ffc8e3fffc4a9ee389e3fffc4680")
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func switchPkt(seq uint16, ts uint32, mark bool, desc byte, b []byte) *rtp.Packet {
	return &rtp.Packet{Version: 2, SequenceNumber: seq, Timestamp: ts, Marker: mark, SSRC: 31, Payload: append([]byte{desc}, b...)}
}
func TestManagedSwitchRequestIsolation(t *testing.T) {
	n, p, sub := switchFixture(t)
	s := sub.switching
	for _, id := range []string{"other", "legacy", "publication"} {
		if id == "legacy" {
			p.pipes[id] = &mediaPipe{publisher: sub.publisher}
		}
		if id == "publication" {
			p.pipes[id] = sub.publisher
		}
		n.setLayer(p, wireMessage{ID: id, Layer: "low", Request: 1})
		requireNoSwitchMessage(t, p)
	}
	switchRequest(n, p, "low", 0)
	requireSwitchMessage(t, p, "layer-rejected", "low", 0)
	switchRequest(n, p, "low", 1)
	old := s.route.Load()
	requireNoSwitchMessage(t, p)
	n.mu.Lock()
	correctPLI := !sub.publisher.encodings["low"].lastPLI.IsZero() && sub.publisher.encodings["high"].lastPLI.IsZero()
	n.mu.Unlock()
	if !correctPLI {
		t.Fatal("initial PLI on wrong RID")
	}
	switchRequest(n, p, "low", 1)
	requireSwitchMessage(t, p, "layer-rejected", "low", 1)
	if s.route.Load() != old {
		t.Fatal("replay replaced valid intent")
	}
	switchRequest(n, p, "high", 2)
	requireSwitchMessage(t, p, "layer-changed", "high", 2)
	switchRequest(n, p, "low", 3)
	latest := s.route.Load()
	if latest == old {
		t.Fatal("route not versioned")
	}
	stream := newVP8Switch("high")
	var applied *layerRoute
	err := n.writeLayerPacket(sub, stream, &applied, layerPacket{"low", switchPkt(1, 100, true, 0x10, switchFrame(t)), old}, func(*rtp.Packet) error { t.Fatal("obsolete target frame forwarded"); return nil })
	if err != nil {
		t.Fatal(err)
	}
	n.retryLayer(sub, old, time.Now().Add(-time.Second))
	requireNoSwitchMessage(t, p)
	n.retryLayer(sub, latest, time.Now().Add(-time.Second))
	requireSwitchMessage(t, p, "layer-rejected", "low", 3)
	if s.route.Load().target != "" || sub.currentLayer() != "high" {
		t.Fatalf("route after deadline: %+v", s.route.Load())
	}
	switchRequest(n, p, "medium", 4)
	requireSwitchMessage(t, p, "layer-rejected", "medium", 4)
	n.mu.Lock()
	delete(sub.publisher.encodings, "low")
	n.mu.Unlock()
	switchRequest(n, p, "low", 5)
	requireSwitchMessage(t, p, "layer-rejected", "low", 5)
}
func TestManagedSwitchCommitsAfterFullWrite(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "complete"
		if fail {
			name = "failed tail"
		}
		t.Run(name, func(t *testing.T) {
			n, p, sub := switchFixture(t)
			s := sub.switching
			stream := newVP8Switch("high")
			var applied *layerRoute
			frame := switchFrame(t)
			// Run an actual current-layer frame first, as on the live connection.
			err := n.writeLayerPacket(sub, stream, &applied, layerPacket{"high", switchPkt(23, 38000, true, 0x10, frame), s.route.Load()}, func(*rtp.Packet) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			switchRequest(n, p, "low", 1)
			r := s.route.Load()
			packets := []*rtp.Packet{switchPkt(9, 423000, false, 0x10, frame[:25]), switchPkt(10, 423000, true, 0, frame[25:])}
			writes := 0
			injected := errors.New("write failed")
			for i, pkt := range packets {
				sub.publisher.relayPacket(pkt, "low")
				item := <-s.packets
				err = n.writeLayerPacket(sub, stream, &applied, item, func(*rtp.Packet) error {
					writes++
					requireNoSwitchMessage(t, p)
					if sub.traceLayer() != "low" || sub.currentLayer() != "high" {
						t.Fatalf("during write trace=%q confirmed=%q", sub.traceLayer(), sub.currentLayer())
					}
					if fail && writes == len(packets) {
						return injected
					}
					return nil
				})
				if i == 0 && (writes != 0 || s.route.Load() != r) {
					t.Fatal("incomplete keyframe published")
				}
			}
			if writes != 2 {
				t.Fatalf("writes=%d", writes)
			}
			if fail {
				if !errors.Is(err, injected) || sub.currentLayer() != "high" {
					t.Fatalf("err=%v confirmed=%q", err, sub.currentLayer())
				}
				requireNoSwitchMessage(t, p)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			requireSwitchMessage(t, p, "layer-changed", "low", 1)
			n.mu.Lock()
			snap := n.managedCommandLocked(p.room, "snapshot", native.Target{})
			if got := snap.Connections[0].Subscriptions[0].Layer; got != "low" {
				t.Fatalf("snapshot layer=%s", got)
			}
			sub.publisher.relayPacket(packets[0], "high")
			select {
			case <-s.packets:
				t.Fatal("previous RID still routed")
			default:
			}
		})
	}
}

func TestManagedSwitchConcurrentSnapshotAndCancel(t *testing.T) {
	n, p, sub := switchFixture(t)
	s := sub.switching
	switchRequest(n, p, "low", 1)
	r := s.route.Load()
	entered := make(chan struct{})
	resume := make(chan struct{})
	done := make(chan error, 1)
	stream := newVP8Switch("high")
	var applied *layerRoute
	frame := switchFrame(t)
	go func() {
		done <- n.writeLayerPacket(sub, stream, &applied, layerPacket{"low", switchPkt(1, 1234, true, 0x10, frame), r}, func(*rtp.Packet) error { close(entered); <-resume; return nil })
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("target was not written")
	}
	// A blocked transport neither pins the node lock nor prematurely changes
	// its snapshot. A newer request on this subscription can follow the write.
	n.mu.Lock()
	snapshot := n.managedCommandLocked(p.room, "snapshot", native.Target{})
	if snapshot.Connections[0].Subscriptions[0].Layer != "high" {
		close(resume)
		t.Fatal("premature snapshot")
	}
	canceled := make(chan struct{})
	go func() { switchRequest(n, p, "high", 2); close(canceled) }()
	close(resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	<-canceled
	requireSwitchMessage(t, p, "layer-changed", "low", 1)
	requireNoSwitchMessage(t, p)
	if got := s.route.Load(); got.current != "low" || got.target != "high" || got.request != 2 {
		t.Fatalf("superseding intent lost: %+v", got)
	}
}

func TestManagedSwitchRejectsPacketsFromPreviousActivation(t *testing.T) {
	n, p, sub := switchFixture(t)
	s := sub.switching
	stream := newVP8Switch("high")
	var applied *layerRoute
	initial := s.route.Load()
	frame := switchFrame(t)
	push := func(layer string, route *layerRoute, seq uint16, wantWrites int) {
		t.Helper()
		writes := 0
		item := layerPacket{layer, switchPkt(seq, uint32(seq)*3000, true, 0x10, frame), route}
		err := n.writeLayerPacket(sub, stream, &applied, item, func(*rtp.Packet) error { writes++; return nil })
		if err != nil || writes != wantWrites {
			t.Fatalf("layer=%s request=%d writes=%d want=%d err=%v", layer, route.request, writes, wantWrites, err)
		}
	}
	push("high", initial, 1, 1)
	switchRequest(n, p, "low", 1)
	low := s.route.Load()
	push("low", low, 16, 1)
	requireSwitchMessage(t, p, "layer-changed", "low", 1)
	// A following packet may have been queued before publishing the new route.
	push("low", low, 17, 1)
	switchRequest(n, p, "high", 2)
	high := s.route.Load()
	push("high", high, 40, 1)
	requireSwitchMessage(t, p, "layer-changed", "high", 2)
	// Even a plausible sequence number on the same RID cannot cross two cuts.
	push("high", initial, 41, 0)
	push("high", high, 41, 1)
}
