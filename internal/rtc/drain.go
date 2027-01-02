package rtc

import (
	"context"
	"log/slog"
	"time"
)

// idle reports whether nobody is in an invitation room or holds a ticket for it.
// Such rooms stay until the control plane closes them.
func (r *room) idle() bool { return len(r.peers) == 0 && len(r.tickets) == 0 }

func (n *Node) roomsInUseLocked() int {
	used := len(n.v2Rooms) // removed with their last peer or ticket
	for _, r := range n.rooms {
		if !r.idle() {
			used++
		}
	}
	return used
}

// Drain takes no new rooms from now on, and waits until those in use have ended
// and their speech is delivered, or ctx does. Participants can still join and
// rejoin a room in use.
func (n *Node) Drain(ctx context.Context) {
	n.mu.Lock()
	n.draining = true
	n.mu.Unlock()
	slog.Info("draining, no new rooms", "rooms", n.forgetIdleRooms())
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		left := n.forgetIdleRooms()
		if left == 0 {
			if n.speech != nil {
				_ = n.finishSpeech(ctx) // Shutdown reports what is lost.
			}
			slog.Info("drained")
			return
		}
		select {
		case <-ctx.Done():
			slog.Warn("drain ended with rooms in use", "rooms", left)
			return
		case <-ticker.C:
		}
	}
}

// forgetIdleRooms drops the invitation rooms that are not in use, so that the
// control plane can see that it may move them. It returns how many rooms are left.
func (n *Node) forgetIdleRooms() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := time.Now()
	for id, r := range n.rooms {
		for identity, h := range r.tickets {
			if !now.Before(n.tickets[h].expires) {
				delete(n.tickets, h)
				delete(r.tickets, identity)
			}
		}
		if r.idle() {
			delete(n.rooms, id)
		}
	}
	return n.roomsInUseLocked()
}
