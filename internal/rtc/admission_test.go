package rtc

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
)

// A delayed admission decision must never consume a replacement ticket.
func TestManagedAdmissionDuringTicketReplacement(t *testing.T) {
	n, err := New("ws://localhost"+ManagedSignalPath, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	n.authorizeManaged = func(context.Context, media.Join) bool {
		once.Do(func() { close(entered); <-release })
		return true
	}
	join := media.Join{SessionID: uuid.NewString(), Capacity: 2, Identity: "host", Role: "host", Policy: media.PolicyAudio, Generation: 1}
	old, ok := n.issueManaged(join)
	if !ok {
		t.Fatal("initial ticket rejected")
	}
	result := make(chan *managedPeer, 1)
	go func() { result <- n.admit(&signalConn{}, old.Token) }()
	select {
	case <-entered:
	case <-t.Context().Done():
		t.Fatal("authorization did not start")
	}
	fresh, ok := n.issueManaged(join)
	close(release)
	if !ok {
		t.Fatal("replacement ticket rejected")
	}
	if <-result != nil {
		t.Fatal("replaced ticket admitted")
	}
	if n.admit(&signalConn{}, fresh.Token) == nil {
		t.Fatal("replacement ticket lost")
	}
	if n.admit(&signalConn{}, fresh.Token) != nil {
		t.Fatal("replacement ticket reused")
	}
}

// A removal addresses the grants that existed when it was decided. If it
// arrives late, it must not disconnect a member who has rejoined since.
func TestRemovalIsBoundedByGeneration(t *testing.T) {
	n, err := New("ws://localhost"+ManagedSignalPath, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	join := media.Join{SessionID: uuid.NewString(), Capacity: 2, Identity: "member", Role: "member", Policy: media.PolicyAudio, Generation: 2}
	issue := func() string {
		t.Helper()
		ticket, ok := n.issueManaged(join)
		if !ok {
			t.Fatal("ticket rejected")
		}
		return ticket.Token
	}
	target := native.Target{SessionID: join.SessionID, Identity: join.Identity}
	held := func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		r := n.v2Rooms[join.SessionID]
		return r != nil && len(r.tickets) == 1
	}
	for _, tc := range []struct {
		generation int64
		kept       bool
	}{{1, true}, {2, false}, {3, false}, {0, false}} {
		issue()
		target.Generation = tc.generation
		if n.command("remove", target); held() != tc.kept {
			t.Fatalf("removal up to generation %d: ticket kept = %v", tc.generation, held())
		}
	}
}

// A room that left this node and came back shares nothing with what it left
// behind, and requests for one assignment have no effect on another.
func TestRoomEpochs(t *testing.T) {
	n, err := New("ws://localhost"+ManagedSignalPath, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	for _, managed := range []bool{true, false} {
		sid := uuid.NewString()
		issue := func(epoch int64) bool {
			if managed {
				_, ok := n.issueManaged(media.Join{SessionID: sid, Capacity: 2, Identity: "a", Role: "member", Policy: media.PolicyAudio, Generation: 1, Epoch: epoch})
				return ok
			}
			_, ok := n.issue(media.Join{SessionID: sid, Capacity: 2, Identity: "a", Role: "host", Epoch: epoch})
			return ok
		}
		exists := func(epoch int64) bool {
			return n.command("snapshot", native.Target{SessionID: sid, Epoch: epoch}).Exists
		}
		if !issue(3) || !exists(3) || !exists(0) || exists(2) || exists(4) {
			t.Fatal("room visible under another epoch")
		}
		if issue(2) {
			t.Fatal("ticket issued for an earlier assignment")
		}
		n.command("close", native.Target{SessionID: sid, Epoch: 2})
		if !exists(3) {
			t.Fatal("late close for an earlier assignment closed the room")
		}
		if !issue(5) || !exists(5) || exists(3) {
			t.Fatal("room did not start over under a later epoch")
		}
		if tickets := len(n.tickets) + len(n.v2Tickets); tickets != 1 {
			t.Fatalf("%d tickets left, want only the new one", tickets)
		}
		// A control plane that knows no epochs still reaches the room.
		if !issue(0) || !exists(5) {
			t.Fatal("request without an epoch refused")
		}
		n.command("close", native.Target{SessionID: sid, Epoch: 6, Moved: true})
		if exists(0) {
			t.Fatal("close did not cover an earlier assignment")
		}
	}
}
